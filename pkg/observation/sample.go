package observation

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	maxRows             = 4096
	maxProcessNameBytes = 255
	maxFrameBytes       = 1 << 20
	maxSafeInt          = 1<<53 - 1
	scanTimeout         = 6 * time.Second
	maxLabelBytes       = 32
	maxCPUClockGap      = 30 * time.Second
)

var errCut = errors.New("incomplete or discontinuous observation")

var errInvalidInterval = errors.New("process sampling interval must be positive")

// This is an explicit allowlist. Never serialize a broker record, metadata,
// diagnostic, executable, command line, environment or machine identifier.
type frame[H any] struct {
	Epoch        string              `json:"epoch"`
	Sequence     int64               `json:"sequence"`
	SampledAtMs  int64               `json:"sampledAtMs"`
	IntervalMs   int32               `json:"intervalMs"`
	Partial      bool                `json:"partial"`
	Truncated    bool                `json:"truncated"`
	Host         H                   `json:"host"`
	Rows         []row               `json:"rows"`
	Icons        []iconAsset         `json:"icons,omitempty"`
	Capabilities *CapabilitySnapshot `json:"capabilities,omitempty"`

	// True only when every verified lifetime in a complete native enumeration was admitted.
	EnumerationComplete bool `json:"enumerationComplete,omitempty"`
}

type hostSample struct {
	SampledAtMs          int64    `json:"sampledAtMs"`
	CPUPercent           *float64 `json:"cpuPercent"`
	LogicalCPUs          *uint32  `json:"logicalCPUs"`
	MemoryTotalBytes     *uint64  `json:"memoryTotalBytes"`
	MemoryAvailableBytes *uint64  `json:"memoryAvailableBytes"`
	Load1                *float64 `json:"load1"`
	Load5                *float64 `json:"load5"`
	Load15               *float64 `json:"load15"`
}

type row struct {
	ID          string   `json:"id"`
	ParentID    *string  `json:"parentId"`
	PID         uint32   `json:"pid"`
	PPID        uint32   `json:"ppid"`
	Name        string   `json:"name"`
	IconKey     string   `json:"iconKey,omitempty"`
	State       *string  `json:"state"`
	UserID      *string  `json:"userId"`
	CPUPercent  *float64 `json:"cpuPercent"`
	RSSBytes    *uint64  `json:"rssBytes"`
	Threads     *uint32  `json:"threads"`
	StartedAtMs *int64   `json:"startedAtMs"`
	birth       uint64
}

type target struct{ host, boot, namespace string }
type lifetime struct {
	pid   uint32
	birth uint64
}

func source(m *v1.Metadata) target {
	return target{m.GetHostId(), m.GetBootId(), m.GetNamespace()}
}

// Keep the complete native start token scoped to the observed PID namespace
// in Go, never in a JS number.
func (s *hostSource) key(ref *v1.ProcessRef) (lifetime, bool) {
	return lifetime{ref.GetPid(), ref.GetStartToken()}, ref.GetPid() != 0 &&
		(ref.GetStartToken() != 0 || s.collector == linuxProcessSource) &&
		ref.GetHostId() == s.host && ref.GetBootId() == s.boot && ref.GetNamespace() == s.namespace
}

func text(s string, limit int) string {
	if p := strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'
	}); p >= 0 {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
				return '\ufffd'
			}
			return r
		}, s)
	}
	if len(s) <= limit {
		return s
	}
	for !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit]
}

func nullableText(s string) *string {
	if s == "" {
		return nil
	}
	return new(text(s, maxLabelBytes))
}

func finite(n float64) bool { return n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0) }

type processCut struct {
	hostSource

	started, ended bool
	sequence       uint64
	lastID         string
	sampledAt      int64
	partial        bool
	truncated      bool
	rows           []row
	parents        []lifetime
	indices        map[lifetime]int
	allowIcons     bool

	enumerationComplete bool
}

// Take exactly one initial watch snapshot for this credit. LIST pagination can
// cross scans. Closing the watch at END leaves no active native poll, while the
// session retains the broker's monotonic CPU baseline for the next credit.
func processes(ctx context.Context, c *client.Client, interval int32, allowIcons, fresh bool) (processCut, error) {
	if interval <= 0 {
		return processCut{}, errInvalidInterval
	}
	fields := []string{"cpu_cores"}
	if allowIcons {
		fields = append(fields, client.ProcessIconField)
	}
	watch, err := c.Watch(ctx, &v1.Request{
		Probe: "processes", Operation: v1.Operation_WATCH,
		Fields: fields, IntervalMs: uint32(interval), RequireFresh: fresh,
	})
	if err != nil {
		return processCut{}, err
	}
	defer watch.Close()
	cut := processCut{rows: make([]row, 0), indices: make(map[lifetime]int), allowIcons: allowIcons}
	for !cut.ended {
		batches, recvBatchErr := watch.RecvBatch(ctx)
		if recvBatchErr != nil {
			return processCut{}, recvBatchErr
		}
		for _, batch := range batches {
			if acceptErr := cut.accept(c.InstanceID(), batch); acceptErr != nil {
				return processCut{}, acceptErr
			}
			if cut.ended {
				break // Subsequent deltas are not part of this cut.
			}
		}
	}
	return cut, nil
}

func (c *processCut) accept(instance string, b *v1.Batch) error {
	route := sampleSource(b)
	if !route.valid(instance, b) || b.GetNextCursor() != "" || c.ended {
		return errCut
	}
	m := b.GetMetadata()
	if !c.started {
		if b.GetKind() != v1.EventKind_SNAPSHOT_START || len(b.GetRecords()) != 0 {
			return errCut
		}
		c.started, c.hostSource, c.sequence = true, route, b.GetSequence()
		c.enumerationComplete = m.GetEnumerationComplete()
		c.sampledAt, c.partial = m.GetObservedUnixNano()/int64(time.Millisecond), !c.enumerationComplete
		return nil
	}
	if route != c.hostSource || b.GetSequence() != c.sequence ||
		m.GetObservedUnixNano()/int64(time.Millisecond) != c.sampledAt {
		return errCut
	}
	switch b.GetKind() {
	case v1.EventKind_SNAPSHOT_END:
		if len(b.GetRecords()) != 0 {
			return errCut
		}
		c.ended = true
	case v1.EventKind_SNAPSHOT:
		return c.admitRecords(b.GetRecords())
	case v1.EventKind_SNAPSHOT_START, v1.EventKind_CREATE, v1.EventKind_UPDATE, v1.EventKind_DELETE,
		v1.EventKind_RESET, v1.EventKind_GAP, v1.EventKind_PROGRESS:
		return errCut
	default:
		return errCut
	}
	return nil
}

// admitRecords takes one page of the cut's rows. Rows beyond maxRows only mark the cut truncated.
func (c *processCut) admitRecords(records []*v1.Record) error {
	for _, record := range records {
		id := record.GetId()
		// The broker streams its immutable snapshot in opaque ID order.
		if id <= c.lastID || !validSelectionID(id) {
			return errCut
		}
		c.lastID = id
		if len(c.rows) == maxRows {
			c.truncated = true
			continue
		}
		if err := c.admitProcess(id, record.GetProcess()); err != nil {
			return err
		}
	}
	return nil
}

// admitProcess adds one row. A row of another lifetime scope makes the cut partial and is skipped.
func (c *processCut) admitProcess(id string, p *v1.Process) error {
	if p == nil {
		return errCut
	}
	key, ok := c.key(p.GetRef())
	if !ok {
		c.partial = true
		c.enumerationComplete = false
		return nil
	}
	if _, duplicate := c.indices[key]; duplicate {
		return errCut
	}
	c.indices[key] = len(c.rows)
	c.parents = append(c.parents, c.parentLifetime(key, p))
	r := c.projectRow(id, key, p)
	// A first CPU interval is warming, not partial. Distinguish native
	// permissions from irrelevant limitations (e.g. unrequested disk I/O).
	c.partial = c.partial || r.RSSBytes == nil || r.Threads == nil || p.CpuUserNs == nil ||
		p.CpuSystemNs == nil ||
		r.State == nil ||
		r.UserID == nil
	c.rows = append(c.rows, r)
	return nil
}

// parentLifetime is the qualified parent, or the zero lifetime when the
// reference is foreign, inconsistent, self-referential, or younger than the child.
func (c *processCut) parentLifetime(key lifetime, p *v1.Process) lifetime {
	parent, ok := c.key(p.GetParent())
	if !ok || parent.pid != p.GetParentPid() || parent.pid == key.pid || parent.birth > key.birth {
		return lifetime{}
	}
	return parent
}

// projectRow copies only the allowlisted, bounded fields of a verified process.
func (c *processCut) projectRow(id string, key lifetime, p *v1.Process) row {
	name := p.GetName()
	if c.collector != linuxProcessSource {
		name = path.Base(name)
		if name == "/" || name == "." {
			name = ""
		}
	}
	name = text(name, maxProcessNameBytes)
	if name == "" {
		name = "Unnamed process"
	}
	r := row{
		ID:      id,
		PID:     key.pid,
		PPID:    p.GetParentPid(),
		Name:    name,
		State:   nullableText(p.GetState()),
		UserID:  nullableText(p.GetUserId()),
		Threads: p.Threads,
		birth:   key.birth,
	}
	if icon := p.GetIconKey(); c.allowIcons && client.ValidProcessIconKey(icon) {
		r.IconKey = icon
	}
	if p.RssBytes != nil && p.GetRssBytes() <= maxSafeInt {
		r.RSSBytes = p.RssBytes
	}
	if p.CpuCores != nil && finite(p.GetCpuCores()*percentMax) {
		r.CPUPercent = new(p.GetCpuCores() * percentMax)
	}
	if p.GetStartUnixNano() > 0 {
		r.StartedAtMs = new(p.GetStartUnixNano() / int64(time.Millisecond))
	}
	return r
}

type cpuPoint struct {
	mono     uint64
	counters cpuCounters
	skew     int64
	cores    uint32
	os       string
}

func hostCPUPoint(b *v1.Batch, h *v1.Host) cpuPoint {
	window := capture(b)
	skew := int64(-1)
	if span := window.end - window.start; window.start != 0 && span <= math.MaxInt64 {
		skew = int64(span) // An unrepresentable span stays unknown (-1).
	}
	return cpuPoint{mono: h.GetMonotonicNs(), cores: h.GetLogicalCpus(), skew: skew, os: h.GetOs()}
}

type cpuCounters [8]uint64

func hostCounters(os string, cpu *v1.CPU) cpuCounters {
	counters := cpuCounters{cpu.GetUserNs(), cpu.GetNiceNs(), cpu.GetSystemNs(), cpu.GetIdleNs()}
	if os == osLinux {
		// Linux user/nice already include guest CPU. Steal counts toward
		// elapsed CPU time, but the observed machine did not execute it.
		counters[4], counters[5], counters[6], counters[7] = cpu.GetIowaitNs(), cpu.GetIrqNs(), cpu.GetSoftirqNs(), cpu.GetStealNs()
	}
	return counters
}

func continuousCPUClock(prev, curr *cpuPoint) bool {
	if prev.os != curr.os || prev.mono == 0 || curr.mono <= prev.mono || prev.skew < 0 || curr.skew < 0 {
		return false
	}
	elapsed := curr.mono - prev.mono
	return elapsed <= uint64(maxCPUClockGap) && uint64(max(prev.skew, curr.skew)) <= elapsed/4
}

func cpuPercent(prev, curr cpuCounters) (float64, bool) {
	var total, busy float64
	for i, n := range curr {
		if n < prev[i] {
			return 0, false // Reset, wrap, or Linux iowait regression.
		}
		delta := float64(n - prev[i])
		total += delta
		if i != 3 && i != 4 && i != 7 { // Idle, I/O wait, and stolen time do not execute work.
			busy += delta
		}
	}
	if total == 0 {
		return 0, false
	}
	return (busy / total) * percentMax, true
}

func cpuRate(prev, curr *cpuPoint) *float64 {
	if curr.cores != prev.cores || !continuousCPUClock(prev, curr) {
		return nil
	}
	rate, ok := cpuPercent(prev.counters, curr.counters)
	if !ok {
		return nil
	}
	return &rate
}

func projectHost(b *v1.Batch, route *hostSource, previous *cpuPoint) (hostSample, cpuPoint, hostSource, error) {
	from, h := observedHost(route.instance, b)
	// On Linux, the process view and host metrics use different native
	// namespaces. They still must belong to the same broker, host and boot.
	if h == nil || from.host != route.host || from.boot != route.boot {
		return hostSample{}, cpuPoint{}, hostSource{}, errCut
	}
	out := hostGauges(b.GetMetadata(), h)
	var aggregate *v1.CPU
	for _, cpu := range h.GetCpus() {
		if cpu.GetIndex() != math.MaxUint32 {
			continue
		}
		if aggregate != nil {
			return hostSample{}, cpuPoint{}, hostSource{}, errCut
		}
		aggregate = cpu
	}
	if aggregate == nil {
		return out, cpuPoint{}, from, nil
	}
	current := hostCPUPoint(b, h)
	current.counters = hostCounters(h.GetOs(), aggregate)
	out.CPUPercent = cpuRate(previous, &current)
	return out, current, from, nil
}

func hostGauges(m *v1.Metadata, h *v1.Host) hostSample {
	out := hostSample{SampledAtMs: m.GetObservedUnixNano() / int64(time.Millisecond)}
	if h.GetLogicalCpus() > 0 {
		out.LogicalCPUs = &h.LogicalCpus
	}
	if h.GetMemoryTotalBytes() > 0 && h.GetMemoryTotalBytes() <= maxSafeInt &&
		h.GetMemoryAvailableBytes() <= h.GetMemoryTotalBytes() {
		out.MemoryTotalBytes, out.MemoryAvailableBytes = &h.MemoryTotalBytes, &h.MemoryAvailableBytes
	}
	out.Load1, out.Load5, out.Load15 = loadAverage(h.Load1), loadAverage(h.Load5), loadAverage(h.Load15)
	return out
}

func loadAverage(value *float64) *float64 {
	if value == nil || !finite(*value) || *value < 0 {
		return nil
	}
	return value
}

type sampler struct {
	client     *client.Client
	selection  *processSelection
	allowIcons bool
	listOnly   bool
	owner      *Sampler
	source     hostSource
	hostSource hostSource
	sequence   int64
	baseline   cpuPoint
	icons      iconDelivery
}

func (s *sampler) sample(ctx context.Context, cadence int32) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, scanTimeout)
	defer cancel()
	var capSnapshot *CapabilitySnapshot
	if s.owner != nil {
		capSnapshot = s.owner.capabilitySnapshot(ctx, Process)
	}
	cut, err := processes(ctx, s.client, cadence, s.allowIcons, false)
	if err != nil && s.selection != nil {
		s.selection.clear()
	}
	if capSnapshot != nil && ctx.Err() == nil {
		listing := capabilityOutcome(CapabilityProcessList, cut.partial || cut.truncated, err)
		s.owner.updateCapability(capSnapshot, &listing)
	}
	if err != nil {
		return s.recoverListFailure(ctx, capSnapshot, cadence, err)
	}
	if s.sequence == maxSafeInt || s.source != (hostSource{}) && s.source != cut.hostSource {
		return nil, errCut
	}
	host := hostSample{SampledAtMs: cut.sampledAt}
	partial := cut.partial || cut.truncated
	if !s.listOnly {
		var hostPartial bool
		var hostErr error
		host, hostPartial, hostErr = s.projectProcessHost(ctx, &cut.hostSource)
		if hostErr != nil {
			return nil, hostErr
		}
		partial = partial || hostPartial
	}
	s.source = cut.hostSource
	s.sequence++
	f := frame[hostSample]{Epoch: cut.instance, Sequence: s.sequence, SampledAtMs: cut.sampledAt,
		IntervalMs: cadence, Host: host, Truncated: cut.truncated, Partial: partial, Capabilities: capSnapshot}
	if s.allowIcons {
		f.Icons = s.icons.fetch(ctx, s.client, cut.rows)
	}
	data, err := cut.encode(&f)
	if err == nil {
		s.icons.sent(f.Icons, f.Rows)
		if s.selection != nil {
			// Only the row prefix actually included in the frame is eligible.
			s.selection.accept(s.client, &cut.hostSource, f.Rows)
		}
	}
	return data, err
}

// recoverListFailure turns a recoverable refusal of the process list into an
// empty, partial frame that keeps the stream, or returns the original error.
func (s *sampler) recoverListFailure(
	ctx context.Context, capSnapshot *CapabilitySnapshot, cadence int32, err error,
) ([]byte, error) {
	if capSnapshot == nil || !recoverableObservationError(err) || ctx.Err() != nil || s.sequence == maxSafeInt {
		return nil, err
	}
	s.sequence++
	s.baseline = cpuPoint{}
	now := time.Now().UnixMilli()
	return json.Marshal(frame[hostSample]{
		Epoch:        s.client.InstanceID(),
		Sequence:     s.sequence,
		SampledAtMs:  now,
		IntervalMs:   cadence,
		Host:         hostSample{SampledAtMs: now},
		Partial:      true,
		Rows:         []row{},
		Capabilities: capSnapshot,
	})
}

// projectProcessHost reads the host gauges that accompany a process cut. The
// returned flag says that some gauge, or the CPU baseline, is missing.
func (s *sampler) projectProcessHost(ctx context.Context, route *hostSource) (hostSample, bool, error) {
	h, err := s.client.HostMetrics(ctx)
	if err != nil {
		return hostSample{}, false, err
	}
	projected, baseline, hostRoute, err := projectHost(h, route, &s.baseline)
	if err != nil || s.hostSource != (hostSource{}) && hostRoute != s.hostSource {
		return hostSample{}, false, errCut
	}
	s.hostSource, s.baseline = hostRoute, baseline
	partial := projected.MemoryTotalBytes == nil || projected.LogicalCPUs == nil ||
		projected.Load1 == nil || projected.Load5 == nil || projected.Load15 == nil || baseline.mono == 0 ||
		baseline.skew < 0
	return projected, partial, nil
}

func (c *processCut) encode(f *frame[hostSample]) ([]byte, error) {
	// Only resolve qualified parent lifetimes within the final admitted cut.
	// Most frames encode once. Oversize tables contract by measured byte cost;
	// no duplicate scans, cross-snapshot pagination or unbounded output queue.
	n := len(c.rows)
	for {
		f.Rows = c.rows[:n]
		f.EnumerationComplete = c.enumerationComplete && !f.Truncated
		if n != len(c.rows) && len(f.Icons) != 0 {
			f.Icons = slices.DeleteFunc(f.Icons, func(icon iconAsset) bool {
				return !slices.ContainsFunc(f.Rows, func(row row) bool { return row.IconKey == icon.Key })
			})
		}
		for i, parent := range c.parents[:n] {
			f.Rows[i].ParentID = nil
			if j, ok := c.indices[parent]; ok && j < n {
				f.Rows[i].ParentID = &f.Rows[j].ID
			}
		}
		b, err := json.Marshal(f)
		if err != nil || len(b) <= maxFrameBytes {
			return b, err
		}
		f.Truncated, f.Partial = true, true
		n = min(n-1, n*maxFrameBytes/len(b))
	}
}
