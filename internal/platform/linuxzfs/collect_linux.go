//go:build linux

package linuxzfs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	sourceName        = "linux:spl-kstat"
	maxArcstatsBytes  = 64 << 10
	maxSmallBytes     = 64
	maxPools          = 1024
	maxPoolNameBytes  = 255 // ZFS_MAX_DATASET_NAME_LEN without the terminator.
	maxStateTextBytes = 32
	maxCollectionTime = 2 * time.Second
	kstatHeaderLines  = 2
	kstatFields       = 3   // name, type, data
	arcstatsNames     = 160 // about 150 names in OpenZFS 2.3
	kstatTypeInt64    = "3" // KSTAT_DATA_INT64
	kstatTypeUint64   = "4" // KSTAT_DATA_UINT64
	maxLimitations    = 16
)

type probe struct {
	kstat, module string
	gate          chan struct{}
}

var _ extension.Probe = (*probe)(nil)

// New reads /proc/spl/kstat/zfs and /sys/module/zfs.
func New() extension.Probe { return newProbe("/proc/spl/kstat/zfs", "/sys/module/zfs") }

func newProbe(kstat, module string) *probe {
	return &probe{kstat: kstat, module: module, gate: make(chan struct{}, 1)}
}

func (p *probe) Descriptor() *v1.Descriptor { return descriptor() }

// Capability checks only that the kernel statistics directory exists.
func (p *probe) Capability(ctx context.Context) *v1.Capability {
	c := &v1.Capability{Descriptor_: descriptor(), Source: sourceName, Requirements: []string{
		"zfs kernel module loaded", "/proc/spl/kstat/zfs readable",
	}}
	if ctx.Err() != nil {
		c.Status = v1.CapabilityStatus_CAP_NOT_ASSESSED
		return c
	}
	if _, err := os.Stat(filepath.Join(p.kstat, "arcstats")); err != nil {
		c.Status, c.Reason = openStatus(err)
	}
	return c
}

func openStatus(err error) (v1.CapabilityStatus, string) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return v1.CapabilityStatus_CAP_API_MISSING, "ZFS kernel statistics are absent; the zfs module is not loaded"
	case errors.Is(err, fs.ErrPermission):
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, "ZFS kernel statistics are not readable"
	default:
		return v1.CapabilityStatus_FAILED, "ZFS kernel statistics could not be checked"
	}
}

func (p *probe) Collect(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
	if op := req.GetOperation(); op == v1.Operation_EXECUTE || op == v1.Operation_HISTORY {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "the ZFS probe provides snapshots only")
	}
	ctx, cancel := context.WithTimeout(ctx, maxCollectionTime)
	defer cancel()
	select {
	case p.gate <- struct{}{}:
	default:
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "previous ZFS collection still running")
	}
	type result struct {
		batch *v1.Batch
		err   error
	}
	// kstat reads cannot be cancelled; the gate stays held until the read returns.
	done := make(chan result, 1)
	go func() {
		defer func() { <-p.gate }()
		b, err := p.collect(ctx)
		done <- result{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, contextError(ctx)
	case r := <-done:
		return r.batch, r.err
	}
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "ZFS collection deadline exceeded")
	}
	return extension.Status(v1.Code_CANCELLED, "ZFS collection cancelled")
}

type collection struct {
	metadata *v1.Metadata
}

func (c *collection) limit(message string) {
	m := c.metadata
	m.Partial = true
	if slices.Contains(m.GetLimitations(), message) {
		return
	}
	if len(m.GetLimitations()) < maxLimitations {
		m.Limitations = append(m.GetLimitations(), message)
	}
}

func (c *collection) gap(message string) {
	c.metadata.EnumerationComplete = new(false)
	c.limit(message)
}

func (p *probe) collect(ctx context.Context) (*v1.Batch, error) {
	start := time.Now().UnixNano()
	entries, err := os.ReadDir(p.kstat)
	if err != nil {
		_, reason := openStatus(err)
		code := v1.Code_INTERNAL
		switch {
		case errors.Is(err, fs.ErrNotExist):
			code = v1.Code_NOT_FOUND
		case errors.Is(err, fs.ErrPermission):
			code = v1.Code_PERMISSION_DENIED
		}
		return nil, extension.Status(code, "%s", reason)
	}
	identity := procfs.Identity()
	c := &collection{metadata: &v1.Metadata{
		Source: sourceName, ObservedUnixNano: start, EnumerationComplete: new(true),
		HostId: identity.Host, BootId: identity.Boot, Namespace: identity.Namespace,
	}}
	if identity.Host == "" || identity.Boot == "" {
		c.limit("host or boot identity unavailable")
	}
	b := &v1.Batch{Metadata: c.metadata, Kind: v1.EventKind_SNAPSHOT, SourceType: "native-snapshot",
		CollectionStartUnixNano: start}
	if arc := p.readArc(c); arc != nil {
		b.Records = append(b.Records, &v1.Record{Id: ArcRecordID, Value: &v1.Record_ZfsArc{ZfsArc: arc}})
	}
	pools := 0
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, contextError(ctx)
		}
		// Pools are the directories. OpenZFS names its internal import pools with '$'.
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), "$") {
			continue
		}
		if pools == maxPools {
			c.gap("pool scan reached its 1024-pool bound")
			break
		}
		if record := p.readPool(c, entry.Name()); record != nil {
			b.Records = append(b.Records, record)
			pools++
		}
	}
	slices.SortFunc(b.GetRecords(), func(x, y *v1.Record) int { return strings.Compare(x.GetId(), y.GetId()) })
	if c.metadata.GetPartial() {
		b.SyncState = v1.SyncState_PARTIAL
	}
	b.CollectionEndUnixNano = time.Now().UnixNano()
	return b, nil
}

func (p *probe) readArc(c *collection) *v1.ZfsArc {
	f, err := os.Open(filepath.Join(p.kstat, "arcstats"))
	if err != nil {
		c.limit("ZFS cache statistics unavailable")
		return nil
	}
	defer func() { _ = f.Close() }()
	r := &io.LimitedReader{R: f, N: maxArcstatsBytes + 1}
	arc, err := parseArcstats(bufio.NewScanner(r))
	if err != nil || r.N <= 0 {
		c.limit("ZFS cache statistics malformed or above 64 KiB")
		return nil
	}
	if version, ok := readSmall(filepath.Join(p.module, "version")); ok && printable(version) {
		arc.ModuleVersion = new(version)
	}
	if raw, ok := readSmall(filepath.Join(p.module, "parameters", "zfs_arc_pc_percent")); ok {
		if percent, parseErr := strconv.ParseUint(raw, 10, 32); parseErr == nil {
			arc.PageCachePercent = new(uint32(percent))
		}
	}
	return arc
}

func (p *probe) readPool(c *collection, name string) *v1.Record {
	if len(name) > maxPoolNameBytes || !utf8.ValidString(name) || !printable(name) {
		c.gap("a pool with an invalid name was omitted")
		return nil
	}
	dir := filepath.Join(p.kstat, name)
	raw, err := readBounded(filepath.Join(dir, "state"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil // Not a pool directory, or the pool was exported during the scan.
	case err != nil:
		c.gap("state of a pool could not be read")
		return nil
	}
	pool := &v1.ZfsPool{Name: name}
	pool.State, pool.StateText = parsePoolState(raw)
	if pool.GetStateText() == "" {
		c.limit("a pool state file held unexpected text")
	}
	id := PoolRecordPrefix + name
	// The guid kstat exists from OpenZFS 2.2; it separates a recreated pool of the same name.
	if guid, ok := readSmall(filepath.Join(dir, "guid")); ok {
		if _, parseErr := strconv.ParseUint(guid, 10, 64); parseErr == nil {
			id += "/" + guid
		}
	}
	return &v1.Record{Id: id, Value: &v1.Record_ZfsPool{ZfsPool: pool}}
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxSmallBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSmallBytes {
		return nil, errors.New("value exceeds its bound")
	}
	return raw, nil
}

func readSmall(path string) (string, bool) {
	raw, err := readBounded(path)
	if err != nil {
		return "", false
	}
	return string(bytes.TrimSpace(raw)), true
}

func printable(s string) bool {
	return s != "" && strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

// parsePoolState accepts one upper-case word, the format of spa_state_to_name().
func parsePoolState(raw []byte) (v1.ZfsPoolState, string) {
	text := string(bytes.TrimSuffix(raw, []byte("\n")))
	if text == "" || len(text) > maxStateTextBytes ||
		strings.IndexFunc(text, func(r rune) bool { return r < 'A' || r > 'Z' }) >= 0 {
		return v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED, ""
	}
	state, ok := v1.ZfsPoolState_value["ZFS_POOL_STATE_"+text]
	if !ok || state == int32(v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED) {
		return v1.ZfsPoolState_ZFS_POOL_STATE_UNSPECIFIED, text
	}
	return v1.ZfsPoolState(state), text
}

// arcField maps a named arcstats counter to its ZfsArc field.
func arcField(arc *v1.ZfsArc, name string) **uint64 {
	switch name {
	case "size":
		return &arc.SizeBytes
	case "c":
		return &arc.TargetBytes
	case "c_min":
		return &arc.MinBytes
	case "c_max":
		return &arc.MaxBytes
	case "data_size":
		return &arc.DataBytes
	case "metadata_size":
		return &arc.MetadataBytes
	case "hits":
		return &arc.Hits
	case "misses":
		return &arc.Misses
	case "demand_data_hits":
		return &arc.DemandDataHits
	case "demand_data_misses":
		return &arc.DemandDataMisses
	case "demand_metadata_hits":
		return &arc.DemandMetadataHits
	case "demand_metadata_misses":
		return &arc.DemandMetadataMisses
	case "prefetch_data_hits":
		return &arc.PrefetchDataHits
	case "prefetch_data_misses":
		return &arc.PrefetchDataMisses
	case "prefetch_metadata_hits":
		return &arc.PrefetchMetadataHits
	case "prefetch_metadata_misses":
		return &arc.PrefetchMetadataMisses
	case "l2_size":
		return &arc.L2SizeBytes
	case "l2_hits":
		return &arc.L2Hits
	case "l2_misses":
		return &arc.L2Misses
	case "memory_throttle_count":
		return &arc.MemoryThrottleCount
	default:
		return nil
	}
}

// The evictable lists the Linux shrinker counts as clean (arc_evictable_memory).
const (
	evictableMRUData = iota
	evictableMRUMetadata
	evictableMFUData
	evictableMFUMetadata
	evictableLists
)

func evictableIndex(name string) int {
	switch name {
	case "mru_evictable_data":
		return evictableMRUData
	case "mru_evictable_metadata":
		return evictableMRUMetadata
	case "mfu_evictable_data":
		return evictableMFUData
	case "mfu_evictable_metadata":
		return evictableMFUMetadata
	default:
		return -1
	}
}

var errArcstats = errors.New("malformed arcstats")

type arcParser struct {
	arc       *v1.ZfsArc
	seen      map[string]int
	evictable [evictableLists]*uint64
}

// parseArcstats reads the named kstat text: two header lines, then "name type data".
// A repeated name is ambiguous and leaves that value absent.
func parseArcstats(s *bufio.Scanner) (*v1.ZfsArc, error) {
	p := arcParser{arc: &v1.ZfsArc{}, seen: make(map[string]int, arcstatsNames)}
	for line := 0; s.Scan(); line++ {
		if line < kstatHeaderLines {
			continue
		}
		fields := strings.Fields(s.Text())
		if len(fields) != kstatFields {
			return nil, errArcstats
		}
		p.add(fields[0], fields[1], fields[2])
	}
	if s.Err() != nil {
		return nil, s.Err()
	}
	p.arc.EvictableBytes = p.evictableSum()
	return p.arc, nil
}

func (p *arcParser) add(name, kind, raw string) {
	if p.seen[name]++; p.seen[name] > 1 {
		p.clear(name)
		return
	}
	switch {
	case name == "memory_available_bytes" && kind == kstatTypeInt64:
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			p.arc.MemoryAvailableBytes = &n
		}
	case name == "arc_no_grow" && kind == kstatTypeUint64:
		if n, err := strconv.ParseUint(raw, 10, 64); err == nil && n <= 1 {
			p.arc.NoGrow = new(n == 1)
		}
	case kind == kstatTypeUint64:
		n, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return
		}
		if field := arcField(p.arc, name); field != nil {
			*field = &n
		} else if i := evictableIndex(name); i >= 0 {
			p.evictable[i] = &n
		}
	}
}

func (p *arcParser) clear(name string) {
	switch name {
	case "memory_available_bytes":
		p.arc.MemoryAvailableBytes = nil
	case "arc_no_grow":
		p.arc.NoGrow = nil
	default:
		if field := arcField(p.arc, name); field != nil {
			*field = nil
		} else if i := evictableIndex(name); i >= 0 {
			p.evictable[i] = nil
		}
	}
}

// evictableSum is absent unless all four lists are present.
func (p *arcParser) evictableSum() *uint64 {
	sum := uint64(0)
	for _, part := range p.evictable {
		if part == nil || sum+*part < sum {
			return nil
		}
		sum += *part
	}
	return &sum
}
