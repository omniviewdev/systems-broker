// Package host collects native host, filesystem, and disk snapshots.
package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxRecords                   = 65536
	maxCollectionTime            = 2 * time.Second
	maxLimitations               = 16
	maxLimitationBytes           = 1024
	hostDomain                   = "host"
	osLinux                      = "linux"
	osDarwin                     = "darwin"
	osWindows                    = "windows"
	logicalCPUTopologyLimitation = "CPU topology is logical index only; physical package/core topology is not represented"
	// AggregateCPUIndex distinguishes the aggregate from native logical CPU indices.
	AggregateCPUIndex = math.MaxUint32
)

const (
	metricsKind = iota
	filesystemsKind
	disksKind
	probeKindCount
)

// Gates are shared by every constructor. A stuck native call cannot accumulate
// workers across repeated requests or repeated New calls.
//
//nolint:gochecknoglobals // Process-wide gates bound uncancellable native workers across constructors.
var nativeGates = [probeKindCount]chan struct{}{
	make(chan struct{}, 1),
	make(chan struct{}, 1),
	make(chan struct{}, 1),
}

type probe struct{ kind int }

// New returns the compiled-in native host probes. The runtime owns pagination
// and sampled watch diffs; collectors always return a bounded complete scan.
func New() []extension.Probe {
	return []extension.Probe{&probe{kind: metricsKind}, &probe{kind: filesystemsKind}, &probe{kind: disksKind}}
}

func (p *probe) Descriptor() *v1.Descriptor {
	ids := [...]string{"host.metrics", "host.filesystems", "host.disks"}
	descriptions := [...]string{
		"Native host and cumulative CPU/memory metrics",
		"Native mount and filesystem statistics",
		"Native cumulative disk I/O counters",
	}
	return &v1.Descriptor{
		Id:             ids[p.kind],
		Version:        "1",
		Description:    descriptions[p.kind],
		Domain:         hostDomain,
		Platforms:      []string{osLinux, osDarwin, osWindows},
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:           "snapshot",
		Facilities:     []string{nativeSource()},
		Cost:           "bounded native snapshot; 2s collection budget",
		Sensitivity:    "host metadata and mount/device names",
		DefaultEnabled: true,
		Fallback:       "none",
	}
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	c := &v1.Capability{Descriptor_: p.Descriptor(), Source: nativeSource()}
	if runtime.GOOS != osLinux && runtime.GOOS != osDarwin && runtime.GOOS != osWindows {
		c.Status, c.Reason = v1.CapabilityStatus_UNSUPPORTED_OS, "native host collector unavailable on this OS"
		return c
	}
	b, err := p.Collect(ctx, &v1.Request{})
	if err != nil {
		c.Status, c.Reason = v1.CapabilityStatus_FAILED, err.Error()
		if status, ok := errors.AsType[*extension.Error](err); ok {
			switch status.Code {
			case v1.Code_PERMISSION_DENIED:
				c.Status = v1.CapabilityStatus_CAP_PERMISSION_DENIED
			case v1.Code_RESOURCE_EXHAUSTED:
				c.Status = v1.CapabilityStatus_RESOURCE_LIMIT
			case v1.Code_UNSUPPORTED:
				c.Status = v1.CapabilityStatus_UNSUPPORTED_OS
			case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_POLICY_DENIED,
				v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE, v1.Code_STALE_IDENTITY,
				v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
				v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED,
				v1.Code_INCOMPATIBLE_VERSION:
				// Other codes do not refine the failed collection status.
			}
		}
		return c
	}
	if b.GetMetadata().GetPartial() {
		c.Status, c.Reason = v1.CapabilityStatus_DEGRADED, strings.Join(b.GetMetadata().GetLimitations(), "; ")
	}
	return c
}

func (p *probe) Collect(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
	if req.GetOperation() == v1.Operation_EXECUTE || req.GetOperation() == v1.Operation_HISTORY {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "host probes provide snapshots only")
	}
	if runtime.GOOS != osLinux && runtime.GOOS != osDarwin && runtime.GOOS != osWindows {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native host collector unavailable on this OS")
	}
	ctx, cancel := context.WithTimeout(ctx, maxCollectionTime)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, contextError(err)
	}
	gate := nativeGates[p.kind]
	select {
	case gate <- struct{}{}:
	default:
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "previous native host collection still running")
	}
	type result struct {
		batch *v1.Batch
		err   error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-gate }()
		b, err := p.collectNative(ctx)
		done <- result{b, err}
	}()
	select {
	case <-ctx.Done():
		return nil, contextError(ctx.Err())
	case r := <-done:
		if err := ctx.Err(); err != nil {
			return nil, contextError(err)
		}
		return r.batch, r.err
	}
}

func contextError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "native host collection deadline exceeded")
	}
	return extension.Status(v1.Code_CANCELLED, "native host collection cancelled")
}

func (p *probe) collectNative(ctx context.Context) (*v1.Batch, error) {
	start := time.Now().UnixNano()
	b := &v1.Batch{
		Metadata: &v1.Metadata{
			Source: nativeSource(), ObservedUnixNano: start, EnumerationComplete: new(true),
		},
		Kind:                    v1.EventKind_SNAPSHOT,
		SourceType:              "native-snapshot",
		CollectionStartUnixNano: start,
	}
	collectIdentity(ctx, b.GetMetadata())
	var err error
	switch p.kind {
	case metricsKind:
		err = collectMetrics(ctx, b)
	case filesystemsKind:
		err = collectFilesystems(ctx, b)
	case disksKind:
		err = collectDisks(ctx, b)
	}
	if ctx.Err() != nil {
		return nil, contextError(ctx.Err())
	}
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return nil, extension.Status(v1.Code_PERMISSION_DENIED, "native host telemetry permission denied")
		}
		if _, ok := errors.AsType[*extension.Error](err); ok {
			return nil, err
		}
		return nil, extension.Status(v1.Code_INTERNAL, "native host collection failed: %v", err)
	}
	if b.GetMetadata().GetPartial() {
		b.SyncState = v1.SyncState_PARTIAL
	}
	b.CollectionEndUnixNano = time.Now().UnixNano()
	return b, nil
}

func limitation(m *v1.Metadata, message string) {
	m.Partial = true
	if len(message) > maxLimitationBytes {
		message = message[:maxLimitationBytes] + " [truncated]"
	}
	if slices.Contains(m.GetLimitations(), message) {
		return
	}
	if len(m.GetLimitations()) < maxLimitations {
		m.Limitations = append(m.GetLimitations(), message)
		return
	}
	m.Limitations[maxLimitations-1] = "additional native collection limitations omitted"
}

func enumerationGap(m *v1.Metadata, message string) {
	m.EnumerationComplete = new(false)
	limitation(m, message)
}

func collectMetrics(ctx context.Context, b *v1.Batch) error {
	h := &v1.Host{Os: runtime.GOOS, Arch: runtime.GOARCH}
	hostname, hostnameErr := os.Hostname()
	if hostnameErr != nil {
		limitation(b.GetMetadata(), "hostname unavailable")
	}
	h.Hostname = hostname
	collectPlatformMetrics(ctx, h, b.GetMetadata())
	if err := collectCPUs(ctx, h, b.GetMetadata()); err != nil {
		return err
	}
	collectMemory(ctx, h, b.GetMetadata())
	b.Records = []*v1.Record{{Id: hostDomain, Value: &v1.Record_Host{Host: h}}}
	return nil
}

func collectCPUs(ctx context.Context, h *v1.Host, m *v1.Metadata) error {
	for _, perCPU := range []bool{false, true} {
		if err := ctx.Err(); err != nil {
			return err
		}
		times, timesErr := nativeCPUTimes(ctx, perCPU, m)
		if timesErr != nil {
			limitation(m, fmt.Sprintf("CPU counters unavailable (per_cpu=%t)", perCPU))
			continue
		}
		if len(times) > maxRecords-1 {
			times = times[:maxRecords-1]
			limitation(m, "CPU scan reached 65536-entry cap")
		}
		if err := appendCPUs(ctx, h, m, times, perCPU); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func appendCPUs(ctx context.Context, h *v1.Host, m *v1.Metadata, times []cpu.TimesStat, perCPU bool) error {
	for i := range times {
		if err := ctx.Err(); err != nil {
			return err
		}
		index := uint32(AggregateCPUIndex)
		if perCPU {
			h.LogicalCpus++
			var indexErr error
			index, indexErr = cpuIndex(times[i].CPU)
			if indexErr != nil {
				limitation(m, "unrecognized native CPU index")
				continue
			}
		}
		converted, valid := convertCPU(index, &times[i])
		if !valid {
			limitation(m, "invalid or overflowing CPU counter omitted")
			continue
		}
		h.Cpus = append(h.GetCpus(), converted)
	}
	return nil
}

func collectMemory(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	total, available, memoryErr := nativePhysicalMemory(ctx, m)
	if memoryErr != nil {
		limitation(m, "physical memory counters unavailable")
	} else {
		h.MemoryTotalBytes, h.MemoryAvailableBytes = total, available
	}
	if runtime.GOOS == osWindows || ctx.Err() != nil {
		return
	}
	swap, swapErr := mem.SwapMemoryWithContext(ctx)
	if swapErr != nil {
		limitation(m, "swap counters unavailable")
	} else {
		h.SwapTotalBytes, h.SwapFreeBytes = swap.Total, swap.Free
	}
}

func cpuIndex(name string) (uint32, error) {
	name = strings.TrimPrefix(name, "cpu")
	n, err := strconv.ParseUint(name, 10, 32)
	if err != nil || n == AggregateCPUIndex {
		return 0, errors.New("invalid native CPU index")
	}
	return uint32(n), nil
}

func clockTimesToNS(seconds, nanoseconds int64) (uint64, bool) {
	if seconds < 0 || nanoseconds < 0 || nanoseconds >= int64(time.Second) {
		return 0, false
	}
	base, ok := multiply(uint64(seconds), uint64(time.Second))
	if !ok || base > math.MaxUint64-uint64(nanoseconds) {
		return 0, false
	}
	return base + uint64(nanoseconds), true
}

func secondsToNS(seconds float64) (uint64, bool) {
	if seconds < 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, false
	}
	n := seconds * float64(time.Second)
	// float64(MaxUint64) rounds upward to 2^64; equality must be rejected.
	if n >= float64(math.MaxUint64) {
		return 0, false
	}
	return uint64(n), true
}

func convertCPU(index uint32, t *cpu.TimesStat) (*v1.CPU, bool) {
	values := [...]float64{t.User, t.System, t.Idle, t.Iowait, t.Nice, t.Irq, t.Softirq, t.Steal}
	var ns [8]uint64
	for i, value := range values {
		var ok bool
		ns[i], ok = secondsToNS(value)
		if !ok {
			return nil, false
		}
	}
	return &v1.CPU{
		Index:     index,
		UserNs:    ns[0],
		SystemNs:  ns[1],
		IdleNs:    ns[2],
		IowaitNs:  ns[3],
		NiceNs:    ns[4],
		IrqNs:     ns[5],
		SoftirqNs: ns[6],
		StealNs:   ns[7],
	}, true
}

func multiply(a, b uint64) (uint64, bool) {
	if b != 0 && a > math.MaxUint64/b {
		return 0, false
	}
	return a * b, true
}

func sortRecords(b *v1.Batch) {
	slices.SortFunc(b.GetRecords(), func(a, c *v1.Record) int { return cmp.Compare(a.GetId(), c.GetId()) })
}
