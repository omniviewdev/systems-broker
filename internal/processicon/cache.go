package processicon

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxLifetimes      = 1024
	maxApps           = 128
	maxAssets         = 128
	maxHintedLookups  = 24
	maxSpareLookups   = 4
	spareBuckets      = 32
	maxHints          = 256
	positiveLifetime  = 20 * time.Second
	negativeLifetime  = 8 * time.Second
	appLifetime       = time.Minute
	assetLifetime     = 2 * time.Minute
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

type app struct {
	host, boot, namespace string
	path                  string
	uid                   uint32
}

type memo struct {
	lifetime
	image   Image
	key     string
	expires time.Time
}

type appIcon struct {
	key     string
	expires time.Time
}

type asset struct {
	png     []byte
	expires time.Time
}

// Store belongs to one explicitly granted broker runtime; it never retains
// paths in asset keys or supplies pixels to a different runtime.
type Store struct {
	mu        sync.Mutex
	secret    [sha256.Size]byte
	rotation  atomic.Uint32
	lifetimes fifo[uint32, memo]
	apps      fifo[app, appIcon]
	assets    fifo[string, asset]
}

func NewStore() *Store {
	s := new(Store)
	_, _ = rand.Read(s.secret[:]) // crypto/rand is fail-stop if its source fails.
	return s
}

func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lifetimes = fifo[uint32, memo]{}
	s.apps = fifo[app, appIcon]{}
	s.assets = fifo[string, asset]{}
}

// Asset returns immutable pixels from an observed app, not a native lookup.
func (s *Store) Asset(now time.Time, key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asset(now, key)
}

func (s *Store) asset(now time.Time, key string) []byte {
	entry := s.assets.values[key]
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
	bucket     uint32
	hinted     int
	spare      int
	hints      []int32
	haveHints  bool
}

func WithScan(ctx context.Context, store *Store, now time.Time) context.Context {
	return context.WithValue(ctx, scanContextKey{}, &Scan{
		store: store, now: now, bucket: store.rotation.Add(1) % spareBuckets,
	})
}

func FromContext(ctx context.Context) *Scan {
	s, _ := ctx.Value(scanContextKey{}).(*Scan)
	return s
}

// Resolve binds an icon to a current native image before remembering it. Hints
// are only a work priority: a rotating spare budget reaches apps they miss.
func (s *Scan) Resolve(
	ref *v1.ProcessRef, uid uint32, hints func() []int32, image func() Image,
	path func(Image) string, lookup func(string, []byte) ([]byte, bool), verify func(Image) bool,
) string {
	if !s.haveHints {
		pids := hints()
		s.hints = pids[:min(len(pids), maxHints)]
		slices.Sort(s.hints)
		s.haveHints = true
	}
	pid := ref.GetPid()
	_, hinted := slices.BinarySearch(s.hints, int32(pid))
	life := lifetime{ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(), ref.GetStartToken(), uid}
	prior := s.memo(pid, life)
	if prior.key == "" && !hinted && pid%spareBuckets != s.bucket {
		return ""
	}
	generation := image()
	if generation.UniqueID == 0 {
		return ""
	}
	if generation == prior.image {
		return prior.key
	}
	if hinted || prior.key != "" {
		if s.hinted >= maxHintedLookups {
			return ""
		}
		s.hinted++
	} else {
		if s.spare >= maxSpareLookups {
			return ""
		}
		s.spare++
	}
	outcome := memo{lifetime: life, image: generation, expires: s.now.Add(negativeLifetime)}
	executable := path(generation)
	if executable != "" {
		a := app{life.host, life.boot, life.namespace, executable, uid}
		key, cached := s.appIcon(a)
		fresh, isApp := lookup(executable, cached)
		if !verify(generation) {
			return ""
		}
		if isApp {
			switch {
			case len(cached) != 0:
				outcome.key = key
			case ValidPNG(fresh):
				outcome.key = s.saveIcon(a, fresh)
			}
		}
	}
	if outcome.key != "" {
		outcome.expires = s.now.Add(positiveLifetime)
	}
	s.store.mu.Lock()
	s.store.lifetimes.put(pid, outcome, maxLifetimes)
	s.store.mu.Unlock()
	return outcome.key
}

func (s *Scan) memo(pid uint32, life lifetime) memo {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	prior := s.store.lifetimes.values[pid]
	if prior.lifetime != life {
		return memo{}
	}
	if !s.now.Before(prior.expires) || (prior.key != "" && s.store.asset(s.now, prior.key) == nil) {
		// Keep only the candidate hint; never reuse an expired image proof.
		return memo{key: prior.key}
	}
	return prior
}

func (s *Scan) appIcon(a app) (string, []byte) {
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	entry := s.store.apps.values[a]
	if !s.now.Before(entry.expires) {
		return "", nil
	}
	return entry.key, s.store.asset(s.now, entry.key)
}

func (s *Scan) saveIcon(a app, png []byte) string {
	hash := hmac.New(sha256.New, s.store.secret[:])
	hash.Write(png)
	var sum [sha256.Size]byte
	key := hex.EncodeToString(hash.Sum(sum[:0]))
	s.store.mu.Lock()
	defer s.store.mu.Unlock()
	if cached := s.store.asset(s.now, key); cached != nil {
		png = cached
	}
	s.store.assets.put(key, asset{png, s.now.Add(assetLifetime)}, maxAssets)
	s.store.apps.put(a, appIcon{key, s.now.Add(appLifetime)}, maxApps)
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
