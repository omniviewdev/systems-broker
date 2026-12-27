package processicon

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"slices"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxMisses        = 1024
	maxApps          = 128
	maxHintedLookups = 24
	maxSpareLookups  = 4
	maxChangeLookups = 4
	maxHints         = 256
	negativeLifetime = 8 * time.Second
	assetLifetime    = 2 * time.Minute
)

// Image identifies an exec generation, including same-name execs within a PID
// lifetime. It is not part of the wire contract.
type Image struct {
	UniqueID uint64
	Version  int32
}

type lifetime struct {
	host, boot, namespace string
	birth                 uint64
	uid                   uint32
}

type observedApp struct {
	lifetime

	image     Image
	path, key string
	cut       uint64
}

type miss struct {
	lifetime

	image   Image
	hinted  bool
	expires time.Time
}

type asset struct {
	png     []byte
	expires time.Time
	refs    int
}

// Store belongs to one explicitly granted broker runtime; it never retains
// paths in asset keys or supplies pixels to a different runtime.
type Store struct {
	mu         sync.Mutex
	secret     [sha256.Size]byte
	rotation   uint64
	finished   uint64
	spareAfter uint32
	apps       map[uint32]observedApp
	misses     fifo[uint32, miss]
	assets     map[string]asset
}

func NewStore() *Store {
	s := new(Store)
	_, _ = rand.Read(s.secret[:]) // crypto/rand is fail-stop if its source fails.
	return s
}

func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finished = s.rotation
	s.spareAfter = 0
	s.apps = nil
	s.misses = fifo[uint32, miss]{}
	s.assets = nil
}

// Asset returns immutable pixels from an observed app, not a native lookup.
func (s *Store) Asset(now time.Time, key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := s.assets[key]
	if now.Before(entry.expires) {
		return entry.png
	}
	return nil
}

type scanContextKey struct{}

// Scan has one cold-work budget per collected cut. Reading a warm icon never
// opens a path or asks the icon provider to redraw it.
type Scan struct {
	store      *Store
	now        time.Time
	cut        uint64
	hinted     int
	spare      int
	changed    int
	hints      []int32
	haveHints  bool
	spareAfter uint32
	sparePIDs  [maxSpareLookups]uint32
	spareCount int
}

func WithScan(ctx context.Context, store *Store, now time.Time) context.Context {
	store.mu.Lock()
	store.rotation++
	scan := &Scan{store: store, now: now, cut: store.rotation, spareAfter: store.spareAfter}
	store.mu.Unlock()
	return context.WithValue(ctx, scanContextKey{}, scan)
}

func FromContext(ctx context.Context) *Scan {
	s, _ := ctx.Value(scanContextKey{}).(*Scan)
	return s
}

// ScheduleSpare admits the next few PIDs in cyclic PID order, independent of
// process-table churn or AppKit's potentially stale headless hint snapshot.
func (s *Scan) ScheduleSpare(pid uint32) {
	distance := pid - s.spareAfter - 1
	i := slices.IndexFunc(s.sparePIDs[:s.spareCount], func(old uint32) bool {
		return distance < old-s.spareAfter-1
	})
	if i < 0 {
		i = s.spareCount
	}
	if i == len(s.sparePIDs) {
		return
	}
	s.spareCount = min(s.spareCount+1, len(s.sparePIDs))
	copy(s.sparePIDs[i+1:s.spareCount], s.sparePIDs[i:s.spareCount-1])
	s.sparePIDs[i] = pid
}

// hint reports whether pid is a hinted app and whether this cut schedules its lookup.
func (s *Scan) hint(pid uint32, hints func() []int32) (bool, bool) {
	if !s.haveHints {
		pids := hints()
		s.hints = pids[:min(len(pids), maxHints)]
		slices.Sort(s.hints)
		s.haveHints = true
	}
	if pid > math.MaxInt32 {
		return false, false // The hint list holds only int32 PIDs.
	}
	i, hinted := slices.BinarySearch(s.hints, int32(pid))
	if !hinted || len(s.hints) <= maxHintedLookups {
		return hinted, hinted
	}
	n := len(s.hints)
	if n <= 0 {
		return hinted, hinted
	}
	offset := (s.cut - 1) * maxHintedLookups % uint64(n)
	if offset > math.MaxInt32 {
		return true, false
	}
	start := int(offset)
	return true, (i+n-start)%n < maxHintedLookups
}

// Resolve rechecks registration and the native image on every cut. Those
// checks have a separate budget from discovery and never redraw a warm icon.
func (s *Scan) Resolve(
	ref *v1.ProcessRef, uid uint32, hints func() []int32, image func() Image,
	path func(Image) string, lookup func(string, []byte) ([]byte, bool), verify func(Image) bool,
) string {
	pid := ref.GetPid()
	life := lifetime{ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(), ref.GetStartToken(), uid}
	prior, cached := s.observed(pid)
	wasObserved := prior.key != "" || (prior.cut != 0 && prior.lifetime == life)
	key, generation, done := s.revalidate(pid, life, &prior, cached, image, lookup, verify)
	if done {
		return key
	}
	hinted, scheduled := s.hint(pid, hints)
	budget := s.lookupBudget(pid, wasObserved, scheduled)
	if budget == nil {
		return ""
	}
	if generation.UniqueID == 0 {
		generation = image()
	}
	if generation.UniqueID == 0 {
		return ""
	}
	if !wasObserved && s.knownMiss(pid, life, generation, hinted) {
		return ""
	}
	(*budget)++
	executable := path(generation)
	if executable != "" {
		// A new lifetime or exec at the same path must supply new pixels.
		fresh, isApp := lookup(executable, nil)
		if !verify(generation) {
			return ""
		}
		if isApp && ValidPNG(fresh) {
			return s.saveIcon(pid, life, generation, executable, fresh)
		}
	}
	s.store.mu.Lock()
	if s.cut > s.store.finished {
		s.store.misses.put(pid, miss{life, generation, hinted, s.now.Add(negativeLifetime)}, maxMisses)
	}
	s.store.mu.Unlock()
	return ""
}

// revalidate rechecks a cached icon for the same lifetime. It reports done with
// the final result when the cache answers, and otherwise returns the freshly read
// image generation, which is zero when the image was not read.
func (s *Scan) revalidate(
	pid uint32, life lifetime, prior *observedApp, cached []byte,
	image func() Image, lookup func(string, []byte) ([]byte, bool), verify func(Image) bool,
) (string, Image, bool) {
	if prior.key == "" {
		return "", Image{}, false
	}
	if prior.lifetime != life {
		s.invalidate(pid, life)
		return "", Image{}, false
	}
	generation := image()
	if generation == prior.image {
		_, isApp := lookup(prior.path, cached)
		if isApp && verify(generation) && s.keep(pid, prior) {
			return prior.key, generation, true
		}
		s.invalidate(pid, life)
		return "", generation, true
	}
	s.invalidate(pid, life)
	return "", generation, generation.UniqueID == 0
}

// lookupBudget selects the per-cut allowance that pays for a new lookup of pid.
func (s *Scan) lookupBudget(pid uint32, wasObserved, scheduled bool) *int {
	switch {
	case wasObserved && s.changed < maxChangeLookups:
		return &s.changed
	case scheduled && s.hinted < maxHintedLookups:
		return &s.hinted
	case s.spare < maxSpareLookups && slices.Contains(s.sparePIDs[:s.spareCount], pid):
		return &s.spare
	default:
		return nil
	}
}

func (s *Scan) observed(pid uint32) (observedApp, []byte) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	prior := s.store.apps[pid]
	return prior, s.store.assets[prior.key].png
}

func (s *Scan) knownMiss(pid uint32, life lifetime, image Image, hinted bool) bool {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	prior := s.store.misses.values[pid]
	return prior.lifetime == life && prior.image == image && (!hinted || prior.hinted) && s.now.Before(prior.expires)
}

func (s *Scan) keep(pid uint32, prior *observedApp) bool {
	store := s.store
	store.mu.Lock()
	defer store.mu.Unlock()
	current := store.apps[pid]
	if s.cut <= store.finished || current.cut > s.cut || current.lifetime != prior.lifetime ||
		current.image != prior.image || current.key != prior.key {
		return false
	}
	kept := *prior
	kept.cut = s.cut
	store.apps[pid] = kept
	pixels := store.assets[prior.key]
	pixels.expires = s.now.Add(assetLifetime)
	store.assets[prior.key] = pixels
	return true
}

func (s *Scan) invalidate(pid uint32, life lifetime) {
	store := s.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if prior, ok := store.apps[pid]; ok && prior.cut <= s.cut && s.cut > store.finished {
		store.retire(pid, prior.key)
		// Prioritize one more observation, without carrying image proof or pixels.
		store.apps[pid] = observedApp{lifetime: life, cut: s.cut}
	}
}

// Finish retires artwork not reverified in this complete collection pass.
// An incomplete native enumeration can retain a row, but not its icon proof.
func (s *Scan) Finish() {
	store := s.store
	store.mu.Lock()
	defer store.mu.Unlock()
	if s.cut <= store.finished {
		return
	}
	for pid, app := range store.apps {
		if app.cut < s.cut {
			store.retire(pid, app.key)
		}
	}
	if s.spareCount != 0 {
		store.spareAfter = s.sparePIDs[s.spareCount-1]
	}
	store.finished = s.cut
}

func (s *Store) retire(pid uint32, key string) {
	delete(s.apps, pid)
	if key == "" {
		return
	}
	pixels := s.assets[key]
	if pixels.refs == 1 {
		delete(s.assets, key)
	} else {
		pixels.refs--
		s.assets[key] = pixels
	}
}

func (s *Scan) saveIcon(pid uint32, life lifetime, image Image, executable string, png []byte) string {
	store := s.store
	hash := hmac.New(sha256.New, store.secret[:])
	hash.Write(png)
	var sum [sha256.Size]byte
	key := hex.EncodeToString(hash.Sum(sum[:0]))
	store.mu.Lock()
	defer store.mu.Unlock()
	prior, exists := store.apps[pid]
	if s.cut <= store.finished || prior.cut > s.cut || (!exists && len(store.apps) == maxApps) {
		return ""
	}
	if exists {
		store.retire(pid, prior.key)
	}
	if store.apps == nil {
		store.apps = make(map[uint32]observedApp)
		store.assets = make(map[string]asset)
	}
	pixels := store.assets[key]
	if pixels.refs == 0 {
		pixels.png = png
	}
	pixels.refs++
	pixels.expires = s.now.Add(assetLifetime)
	store.assets[key] = pixels
	store.apps[pid] = observedApp{life, image, executable, key, s.cut}
	if _, missed := store.misses.values[pid]; missed {
		store.misses.values[pid] = miss{}
	}
	return key
}

// fifo overwrites known keys without growing or reordering its admission ring.
type fifo[K comparable, V any] struct {
	values map[K]V
	keys   []K
	next   int
}

func (q *fifo[K, V]) put(key K, value V, limit int) {
	if q.values == nil {
		q.values = make(map[K]V)
		q.keys = make([]K, 0, limit)
	}
	if _, ok := q.values[key]; !ok {
		if len(q.keys) == limit {
			delete(q.values, q.keys[q.next])
			q.keys[q.next] = key
			q.next = (q.next + 1) % limit
		} else {
			q.keys = append(q.keys, key)
		}
	}
	q.values[key] = value
}
