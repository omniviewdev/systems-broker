//nolint:testpackage // Tests exercise private conversion, limitation, and process-wide gate invariants.
package host

import (
	"context"
	"errors"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestSecondsToNS(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seconds float64
		want    uint64
		valid   bool
	}{
		{"zero", 0, 0, true}, {"fraction", 1.25, 1250000000, true}, {"subnanosecond", 0.4e-9, 0, true},
		{"negative", -1, 0, false}, {"nan", math.NaN(), 0, false}, {"positive infinity", math.Inf(1), 0, false}, {"negative infinity", math.Inf(-1), 0, false}, {"overflow", math.Exp2(64) / 1e9, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, valid := secondsToNS(tc.seconds)
			if got != tc.want || valid != tc.valid {
				t.Fatalf("secondsToNS(%v) = %d,%t; want %d,%t", tc.seconds, got, valid, tc.want, tc.valid)
			}
		})
	}
}

func TestConvertCPUIncludesEveryRepresentedCounter(t *testing.T) {
	t.Parallel()
	got, ok := convertCPU(
		17,
		&cpu.TimesStat{
			User:      1,
			System:    2,
			Idle:      3,
			Iowait:    4,
			Nice:      5,
			Irq:       6,
			Softirq:   7,
			Steal:     8,
			Guest:     20,
			GuestNice: 30,
		},
	)
	if !ok || got.GetIndex() != 17 {
		t.Fatal("CPU identity lost")
	}
	values := []uint64{
		got.GetUserNs(),
		got.GetSystemNs(),
		got.GetIdleNs(),
		got.GetIowaitNs(),
		got.GetNiceNs(),
		got.GetIrqNs(),
		got.GetSoftirqNs(),
		got.GetStealNs(),
	}
	for i, value := range values {
		if value != uint64(i+1)*1e9 {
			t.Fatalf("counter %d = %d", i, value)
		}
	}
	// Linux user/nice already include guest time. Do not add guest twice.
	if got.GetUserNs() != 1e9 || got.GetNiceNs() != 5e9 {
		t.Fatal("guest time counted twice")
	}
	if record, valid := convertCPU(0, &cpu.TimesStat{Idle: math.NaN()}); valid || record != nil {
		t.Fatal("invalid native counter exposed")
	}
}

func TestCPUIndexPreservesSparseNativeIndices(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]uint32{"cpu0": 0, "cpu63": 63, "cpu4096": 4096, "12": 12} {
		got, err := cpuIndex(name)
		if err != nil || got != want {
			t.Fatalf("%q: %d %v", name, got, err)
		}
	}
	for _, name := range []string{"cpu", "cpu-total", "cpu-1", "cpu4294967295", "cpu4294967296", "other0"} {
		if _, err := cpuIndex(name); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}

func TestMultiplyRejectsOverflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a, b, want uint64
		valid      bool
	}{{0, math.MaxUint64, 0, true}, {math.MaxUint64, 1, math.MaxUint64, true}, {math.MaxUint64, 2, 0, false}, {512, 7, 3584, true}} {
		got, ok := multiply(tc.a, tc.b)
		if got != tc.want || ok != tc.valid {
			t.Fatalf("multiply(%d,%d) = %d,%t", tc.a, tc.b, got, ok)
		}
	}
}

func TestLimitationsAreBoundedAndDeduplicated(t *testing.T) {
	t.Parallel()
	m := &v1.Metadata{}
	limitation(m, "same")
	limitation(m, "same")
	if !m.GetPartial() || len(m.GetLimitations()) != 1 {
		t.Fatal("partial status or deduplication lost")
	}
	for i := range maxLimitations + 10 {
		limitation(m, strings.Repeat("x", i+1))
	}
	if len(m.GetLimitations()) != maxLimitations ||
		m.GetLimitations()[maxLimitations-1] != "additional native collection limitations omitted" {
		t.Fatalf("limitations not capped: %v", m.GetLimitations())
	}
}

func TestLimitationMessagesHaveBoundedLength(t *testing.T) {
	t.Parallel()
	m := &v1.Metadata{}
	limitation(m, strings.Repeat("x", 100000))
	limitation(m, strings.Repeat("x", 100000))
	if len(m.GetLimitations()) != 1 || len(m.GetLimitations()[0]) > 1040 ||
		!strings.HasSuffix(m.GetLimitations()[0], " [truncated]") {
		t.Fatalf("unbounded or duplicate message: %d", len(m.GetLimitations()))
	}
}

func TestConstructorsAndDescriptorsAreIndependent(t *testing.T) {
	t.Parallel()
	probes := New()
	if len(probes) != probeKindCount {
		t.Fatalf("got %d probes", len(probes))
	}
	for i, id := range []string{"host.metrics", "host.filesystems", "host.disks"} {
		d := probes[i].Descriptor()
		if d.GetId() != id || !d.GetDefaultEnabled() || d.GetFallback() != "none" {
			t.Fatalf("descriptor: %v", d)
		}
		d.Platforms[0] = "mutated"
		d.Operations[0] = v1.Operation_EXECUTE
		next := probes[i].Descriptor()
		if next.GetPlatforms()[0] != osLinux || next.GetOperations()[0] != v1.Operation_LIST {
			t.Fatal("caller mutated retained descriptor")
		}
	}
}

func requireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != code {
		t.Fatalf("error %v; want code %v", err, code)
	}
}

func TestCancellationAndDeadlineDoNotStartNativeCollection(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != osLinux && runtime.GOOS != osDarwin && runtime.GOOS != osWindows {
		t.Skip("unsupported OS")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := New()[0].Collect(ctx, nil)
	requireCode(t, err, v1.Code_CANCELLED)
	ctx, cancel = context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	_, err = New()[0].Collect(ctx, nil)
	requireCode(t, err, v1.Code_DEADLINE_EXCEEDED)
}

//nolint:paralleltest // Mutates the process-wide native gate.
func TestNativeGateRejectsConcurrentCollectionAcrossConstructors(t *testing.T) {
	if runtime.GOOS != osLinux && runtime.GOOS != osDarwin && runtime.GOOS != osWindows {
		t.Skip("unsupported OS")
	}
	gate := nativeGates[filesystemsKind]
	gate <- struct{}{}
	defer func() { <-gate }()
	for range 2 {
		_, err := New()[filesystemsKind].Collect(context.Background(), nil)
		requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	}
}

func TestReadOnlyOperations(t *testing.T) {
	t.Parallel()
	for _, p := range New() {
		for _, operation := range []v1.Operation{v1.Operation_EXECUTE, v1.Operation_HISTORY} {
			_, err := p.Collect(context.Background(), &v1.Request{Operation: operation})
			requireCode(t, err, v1.Code_UNSUPPORTED)
		}
	}
}

// This test reads real native facilities and runs only by explicit opt-in.
// Zero disk records are valid on diskless, sandboxed, and restricted hosts.
//
//nolint:paralleltest // Native collection shares the gates exercised by the serial gate test.
func TestHostIntegration(t *testing.T) {
	if os.Getenv("SYSTEMS_BROKER_HOST_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_HOST_INTEGRATION=1 to read native host telemetry")
	}
	var machine, boot string
	for i, p := range New() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		b, err := p.Collect(ctx, nil)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", p.Descriptor().GetId(), err)
		}
		requireNativeBatch(t, b)
		if i == metricsKind {
			machine, boot = b.GetMetadata().GetHostId(), b.GetMetadata().GetBootId()
			requireNativeHost(t, b)
		} else if machine != b.GetMetadata().GetHostId() || boot != b.GetMetadata().GetBootId() {
			t.Fatal("host identity changed across probes")
		}
	}
}

func requireNativeBatch(t *testing.T, b *v1.Batch) {
	t.Helper()
	if b.GetMetadata() == nil || b.GetMetadata().GetSource() == "" ||
		b.GetCollectionEndUnixNano() < b.GetCollectionStartUnixNano() {
		t.Fatalf("invalid native metadata: %v", b)
	}
	if len(b.GetRecords()) > maxRecords {
		t.Fatal("record cap exceeded")
	}
	seen := make(map[string]bool, len(b.GetRecords()))
	for _, r := range b.GetRecords() {
		if r.GetId() == "" || seen[r.GetId()] {
			t.Fatalf("invalid or duplicate ID %q", r.GetId())
		}
		seen[r.GetId()] = true
	}
	if b.GetMetadata().GetPartial() &&
		(len(b.GetMetadata().GetLimitations()) == 0 || b.GetSyncState() != v1.SyncState_PARTIAL) {
		t.Fatal("partial result not explained")
	}
}

func requireNativeHost(t *testing.T, b *v1.Batch) {
	t.Helper()
	if len(b.GetRecords()) != 1 || b.GetRecords()[0].GetHost() == nil {
		t.Fatal("missing real host record")
	}
	h := b.GetRecords()[0].GetHost()
	if h.GetOs() != runtime.GOOS || h.GetArch() != runtime.GOARCH || h.GetHostname() == "" ||
		h.GetMonotonicNs() == 0 || h.GetMemoryTotalBytes() == 0 {
		t.Fatalf("missing real host fields: %v", h)
	}
}

func TestClockTimesToNSRejectsInvalidAndOverflowingValues(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		seconds, nanoseconds int64
		want                 uint64
		valid                bool
	}{
		{name: "zero", valid: true},
		{name: "fraction", seconds: 12, nanoseconds: 34, want: 12000000034, valid: true},
		{name: "negative seconds", seconds: -1},
		{name: "negative nanoseconds", nanoseconds: -1},
		{name: "invalid fraction", nanoseconds: int64(time.Second)},
		{
			name:        "maximum",
			seconds:     int64(math.MaxUint64 / uint64(time.Second)),
			nanoseconds: int64(math.MaxUint64 % uint64(time.Second)),
			want:        math.MaxUint64,
			valid:       true,
		},
		{
			name:        "fraction overflow",
			seconds:     int64(math.MaxUint64 / uint64(time.Second)),
			nanoseconds: int64(math.MaxUint64%uint64(time.Second)) + 1,
		},
		{name: "seconds overflow", seconds: math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, valid := clockTimesToNS(tc.seconds, tc.nanoseconds)
			if got != tc.want || valid != tc.valid {
				t.Fatalf("clockTimesToNS(%d,%d) = %d,%t; want %d,%t",
					tc.seconds, tc.nanoseconds, got, valid, tc.want, tc.valid)
			}
		})
	}
}

func BenchmarkConvertCPU(b *testing.B) {
	counter := cpu.TimesStat{User: 123456.5, System: 2345.125, Idle: 45678.75, Iowait: 15.5}
	b.ReportAllocs()
	for range b.N {
		got, ok := convertCPU(8, &counter)
		if !ok || got.GetUserNs() == 0 {
			b.Fatal("invalid conversion")
		}
	}
}

func FuzzCPUIndex(f *testing.F) {
	for _, seed := range []string{"cpu0", "cpu1", "cpu4294967295", "-1", "cpu-total", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		value, err := cpuIndex(name)
		if err == nil && value == AggregateCPUIndex {
			t.Fatal("aggregate index accepted as native CPU")
		}
	})
}

func TestFieldLimitationsDoNotHideCompleteEnumeration(t *testing.T) {
	t.Parallel()
	m := &v1.Metadata{EnumerationComplete: new(true)}
	limitation(m, "native field unavailable")
	if !m.GetPartial() || !m.GetEnumerationComplete() {
		t.Fatal("field caveat incorrectly blocks deletion of removed records")
	}
	enumerationGap(m, "native records omitted")
	if !m.GetPartial() || m.GetEnumerationComplete() {
		t.Fatal("omitted native records incorrectly permit deletion of unseen records")
	}
}
