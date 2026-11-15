package portable

import (
	"context"
	"runtime"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxProcessCPUSamples = 65536
	maxProcessCPUGap     = 30 * time.Second
)

type nativeCollector func(
	context.Context, string, *v1.Request, *processSampling,
) (nativeIdentity, []*v1.Record, limitations, error)

type processCPUKey struct {
	host, boot, namespace, source string
	pid                           uint32
	token                         uint64
}

type processCPUSample struct {
	when         time.Duration
	user, system uint64
	valid        bool
}

type processSampling struct {
	epoch    time.Time
	clock    func() time.Duration
	source   string
	current  map[processCPUKey]processCPUSample
	overflow bool
}

type processCPUHistory struct {
	gate       sync.Mutex
	sampling   processSampling
	previous   map[processCPUKey]processCPUSample
	lastEnd    time.Duration
	hasLastEnd bool
}

func (p *probe) snapshot(
	ctx context.Context,
	request *v1.Request,
) (nativeIdentity, []*v1.Record, limitations, error) {
	collect := p.native
	if collect == nil {
		collect = nativeCollect
	}
	if p.id != processProbe {
		return collect(ctx, p.id, request, nil)
	}
	// Hold admission through native completion. A cancelled or stuck native call
	// cannot race a newer collection or accumulate waiters on this probe.
	if !p.cpu.gate.TryLock() {
		return nativeIdentity{}, nil, limitations{}, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED, "native process collection already in progress",
		)
	}
	defer p.cpu.gate.Unlock()
	sampling := p.cpu.begin(wants(request, "cpu_cores"), runtime.GOOS+"/native/"+processProbe)
	started := sampling.now()
	identity, records, notes, err := collect(ctx, p.id, request, sampling)
	if err != nil || ctx.Err() != nil {
		if sampling != nil {
			p.cpu.reset()
		}
		return identity, records, notes, err
	}
	if sampling != nil {
		p.cpu.finish(identity, records, started, sampling.now(), &notes)
	}
	return identity, records, notes, nil
}

func (h *processCPUHistory) begin(requested bool, source string) *processSampling {
	if !requested {
		return nil
	}
	if h.sampling.epoch.IsZero() {
		h.sampling.epoch = time.Now()
	}
	if h.sampling.current == nil {
		h.sampling.current = make(map[processCPUKey]processCPUSample)
	}
	clear(h.sampling.current)
	h.sampling.source = source
	h.sampling.overflow = false
	return &h.sampling
}

func (h *processCPUHistory) reset() {
	clear(h.previous)
	clear(h.sampling.current)
	h.hasLastEnd = false
}

func (s *processSampling) now() time.Duration {
	if s == nil {
		return 0
	}
	if s.clock != nil {
		return s.clock()
	}
	// time.Since uses Go's monotonic reading, not Unix or process start time.
	return time.Since(s.epoch)
}

func (s *processSampling) capture(entry *v1.Process, when time.Duration) {
	if s == nil {
		return
	}
	key, qualified := processCPUIdentity(entry, s.source)
	if !qualified {
		return
	}
	if _, duplicate := s.current[key]; duplicate {
		s.current[key] = processCPUSample{}
		return
	}
	if len(s.current) >= maxProcessCPUSamples {
		s.overflow = true
		return
	}
	s.current[key] = processCPUSample{
		when: when, user: entry.GetCpuUserNs(), system: entry.GetCpuSystemNs(),
		valid: entry.CpuUserNs != nil && entry.CpuSystemNs != nil,
	}
}

func processCPUIdentity(entry *v1.Process, source string) (processCPUKey, bool) {
	ref := entry.GetRef()
	key := processCPUKey{
		host: ref.GetHostId(), boot: ref.GetBootId(), namespace: ref.GetNamespace(), source: source,
		pid: ref.GetPid(), token: ref.GetStartToken(),
	}
	return key, key.host != "" && key.boot != "" && key.namespace != "" && key.source != "" &&
		key.pid != 0 && key.token != 0
}

func (h *processCPUHistory) finish(
	identity nativeIdentity,
	records []*v1.Record,
	started, ended time.Duration,
	notes *limitations,
) {
	if h.sampling.overflow || len(records) > maxProcessCPUSamples {
		h.reset()
		notes.add("native process CPU history exceeded its record bound; CPU rates are unknown")
		return
	}
	if started < 0 || ended < started || (h.hasLastEnd && started <= h.lastEnd) {
		// Never replace a newer baseline with a stale or reversed collection.
		notes.add("native process sampling clock did not advance; CPU rates are unknown")
		clear(h.sampling.current)
		return
	}
	if h.hasLastEnd && started-h.lastEnd > maxProcessCPUGap {
		clear(h.previous)
		notes.add("native process sampling gap exceeded 30 seconds; CPU rates need a new baseline")
	}
	h.apply(identity, records, started, ended, notes)
	h.previous, h.sampling.current = h.sampling.current, h.previous
	h.lastEnd, h.hasLastEnd = ended, true
}

func (h *processCPUHistory) apply(
	identity nativeIdentity,
	records []*v1.Record,
	started, ended time.Duration,
	notes *limitations,
) {
	var values []float64
	for index, record := range records {
		entry := record.GetProcess()
		key, qualified := processCPUIdentity(entry, h.sampling.source)
		if !qualified || key.host != identity.host || key.boot != identity.boot || key.namespace != identity.namespace {
			notes.add("native process lifetime identity is incomplete or inconsistent; affected CPU rates are unknown")
			delete(h.sampling.current, key)
			continue
		}
		sample, observed := h.sampling.current[key]
		if !observed || !sample.valid || sample.when < started || sample.when > ended {
			notes.add("native process cumulative CPU sample is unavailable; affected CPU rates are unknown")
			delete(h.sampling.current, key)
			continue
		}
		previous, known := h.previous[key]
		if !known {
			continue
		}
		cores, valid := processCPUChange(previous, sample)
		if !valid {
			notes.add(
				"native process CPU counter reset or sample discontinuity; affected CPU rates need a new baseline",
			)
			continue
		}
		if values == nil {
			// One owned backing array per returned batch, never one allocation per
			// process, and never pointers into mutable retained history.
			values = make([]float64, len(records))
		}
		values[index] = cores
		entry.CpuCores = &values[index]
	}
}

func processCPUChange(previous, current processCPUSample) (float64, bool) {
	elapsed := current.when - previous.when
	if !previous.valid || elapsed <= 0 || elapsed > maxProcessCPUGap ||
		current.user < previous.user || current.system < previous.system {
		return 0, false
	}
	// Subtract each cumulative counter before floating conversion. Adding two
	// uint64 counters or deltas first could wrap; multicore rates are not capped.
	delta := float64(current.user-previous.user) + float64(current.system-previous.system)
	return delta / float64(elapsed), true
}
