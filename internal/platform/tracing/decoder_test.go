package tracing //nolint:testpackage // Private ABI fixtures and kernel-filter validation need internal access.

import (
	"context"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func eventFixture(kind uint16) []byte {
	b := make([]byte, eventSize)
	binary.LittleEndian.PutUint16(b[0:2], 1)
	binary.LittleEndian.PutUint16(b[2:4], eventSize)
	binary.LittleEndian.PutUint16(b[4:6], kind)
	binary.LittleEndian.PutUint64(b[8:16], 123456789)
	binary.LittleEndian.PutUint32(b[16:20], 42)
	binary.LittleEndian.PutUint32(b[20:24], 7)
	copy(b[68:84], "worker")
	if kind >= tcpConnectKind && kind <= tcpConnectionErrorKind {
		binary.LittleEndian.PutUint16(b[6:8], 2)
		binary.LittleEndian.PutUint16(b[32:34], 40000)
		binary.LittleEndian.PutUint16(b[34:36], 443)
		copy(b[36:40], []byte{127, 0, 0, 1})
		copy(b[52:56], []byte{192, 0, 2, 1})
		binary.LittleEndian.PutUint64(b[88:96], 19)
	}
	return b
}

func putResult(b []byte, result int32) { binary.LittleEndian.PutUint32(b[24:28], uint32(result)) }

func TestDecodeLifecycleEvents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		kind   uint16
		id     string
		result int32
		state  uint32
		want   string
	}{
		{1, processID, 0, 0, "process.exec"},
		{2, processID, 23 << 8, 0, "process.exit"},
		{3, networkID, 0, 0, "tcp.connect"},
		{4, networkID, -111, 0, "tcp.connect.failure"},
		{5, networkID, 0, 1, "tcp.established"},
		{5, networkID, 0, 7, "tcp.close"},
		{6, networkID, -104, 7, "tcp.connection.failure"},
		{7, processID, 0, 0, "process.fork"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()
			raw := eventFixture(tc.kind)
			putResult(raw, tc.result)
			binary.LittleEndian.PutUint32(raw[28:32], tc.state)
			record, err := decodeEvent(raw, tc.id, 8)
			if err != nil {
				t.Fatal(err)
			}
			trace := record.GetTrace()
			if trace.GetKind() != tc.want || trace.GetPid() != 42 || trace.GetParentPid() != 7 ||
				trace.GetResult() != tc.result || trace.GetMonotonicNs() != 123456789 ||
				trace.GetName() != "worker" {
				t.Fatalf("decoded event: %+v", trace)
			}
			if tc.id == networkID {
				if trace.GetLocalAddress() != "127.0.0.1" || trace.GetRemoteAddress() != "192.0.2.1" ||
					trace.GetLocalPort() != 40000 || trace.GetRemotePort() != 443 ||
					record.GetId() != "connection/19/8" {
					t.Fatalf("decoded endpoints: %+v / %s", trace, record.GetId())
				}
			}
			raw[68] = 'X'
			if trace.GetName() != "worker" {
				t.Fatal("decoder retained ring memory")
			}
		})
	}
}

func TestDecodeIPv6AndInvalidUTF8(t *testing.T) {
	t.Parallel()
	raw := eventFixture(3)
	binary.LittleEndian.PutUint16(raw[6:8], 10)
	clear(raw[36:68])
	raw[51], raw[67] = 1, 2
	raw[68], raw[69] = 0xff, 0
	record, err := decodeEvent(raw, networkID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := record.GetTrace(); got.GetLocalAddress() != "::1" ||
		got.GetRemoteAddress() != "::2" || got.GetName() != "\ufffd" {
		t.Fatalf("IPv6/UTF-8: %+v", got)
	}
}

func TestDecodeRejectsMalformedRecords(t *testing.T) {
	t.Parallel()
	cases := map[string]func([]byte) []byte{
		"short":               func(b []byte) []byte { return b[:eventSize-1] },
		"long":                func(b []byte) []byte { return append(b, 0) },
		"version":             func(b []byte) []byte { b[0] = 2; return b },
		"size":                func(b []byte) []byte { b[2] = 1; return b },
		"reserved":            func(b []byte) []byte { b[84] = 1; return b },
		"kind":                func(b []byte) []byte { b[4] = 99; return b },
		"family":              func(b []byte) []byte { b[6] = 99; return b },
		"pid":                 func(b []byte) []byte { clear(b[16:20]); return b },
		"clock":               func(b []byte) []byte { clear(b[8:16]); return b },
		"connection":          func(b []byte) []byte { clear(b[88:96]); return b },
		"positive-failure":    func(b []byte) []byte { b[4] = 4; putResult(b, 111); return b },
		"unknown-state":       func(b []byte) []byte { b[4] = 5; binary.LittleEndian.PutUint32(b[28:32], 1000); return b },
		"error-without-close": func(b []byte) []byte { b[4] = 6; putResult(b, -111); return b },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := decodeEvent(change(eventFixture(3)), networkID, 1); !errors.Is(err, errEvent) {
				t.Fatalf("got %v, want bounded ABI error", err)
			}
		})
	}
	if _, err := decodeEvent(eventFixture(3), processID, 1); err == nil {
		t.Fatal("cross-source event accepted")
	}
}

func TestDecodeForkRejectsNonzeroResults(t *testing.T) {
	t.Parallel()
	for _, result := range []int32{-1, 1} {
		raw := eventFixture(processForkKind)
		putResult(raw, result)
		if _, err := decodeEvent(raw, processID, 1); !errors.Is(err, errEvent) {
			t.Fatalf("fork result %d accepted: %v", result, err)
		}
	}
	if _, err := decodeEvent(eventFixture(processForkKind), networkID, 1); !errors.Is(err, errEvent) {
		t.Fatal("network decoder accepted a process fork")
	}
}

func TestKernelFilterContract(t *testing.T) {
	t.Parallel()
	req := &v1.Request{Probe: networkID, Operation: v1.Operation_WATCH, Limit: 16, IntervalMs: 20,
		Filter: &v1.Filter{Pid: 123, Port: 443, Protocol: "tcp", Address: "192.0.2.1", State: "ESTABLISHED"}}
	config, err := validateRequest(networkID, req)
	if err != nil {
		t.Fatal(err)
	}
	if config.filter.PID != 123 || config.filter.Port != 443 || config.filter.Family != 2 || config.filter.State != 1 ||
		config.filter.Address != [16]byte{192, 0, 2, 1} ||
		config.batchSize != 16 ||
		config.interval != 20*time.Millisecond {
		t.Fatalf("kernel filter: %+v", config)
	}
	req.Filter = &v1.Filter{Address: "2001:db8::1"}
	config, err = validateRequest(networkID, req)
	if err != nil || config.filter.Family != 10 || config.filter.Address[0] != 0x20 || config.filter.Address[15] != 1 {
		t.Fatalf("IPv6 filter: %+v %v", config, err)
	}
	cases := []*v1.Request{
		nil, {Operation: v1.Operation_LIST},
		{Operation: v1.Operation_WATCH, Limit: 513},
		{Operation: v1.Operation_WATCH, IntervalMs: 1},
		{Operation: v1.Operation_WATCH, IntervalMs: 1001},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Port: 65536}},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Protocol: "udp"}},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{State: "invented"}},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Namespace: "net:[1]"}},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Address: "fe80::1%eth0"}},
		{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Address: "not-an-address"}},
	}
	for i, req := range cases {
		_, validationErr := validateRequest(networkID, req)
		var status *extension.Error
		if !errors.As(validationErr, &status) || status.Code != v1.Code_INVALID_ARGUMENT {
			t.Fatalf("case %d: %v", i, validationErr)
		}
	}
	if _, processErr := validateRequest(
		processID,
		&v1.Request{Operation: v1.Operation_WATCH, Filter: &v1.Filter{Port: 80}},
	); processErr == nil {
		t.Fatal("process probe silently ignored a network filter")
	}
}

func TestDisabledTracingNeverStartsNativeWork(t *testing.T) {
	t.Parallel()
	for _, registered := range New(false) {
		d := registered.Descriptor()
		if d.GetMode() != "event" || d.GetDefaultEnabled() || !strings.Contains(d.GetId(), ".lifecycle") {
			t.Fatalf("descriptor: %+v", d)
		}
		if got := registered.Capability(context.Background()); got.GetStatus() != v1.CapabilityStatus_DISABLED {
			t.Fatalf("disabled capability: %+v", got)
		}
		eventProbe, ok := registered.(extension.EventProbe)
		if !ok {
			t.Fatal("native lifecycle probe does not implement event streaming")
		}
		err := eventProbe.Run(
			context.Background(),
			&v1.Request{Operation: v1.Operation_WATCH},
			func(*v1.Batch) error {
				t.Fatal("disabled tracing emitted data")
				return nil
			},
		)
		var status *extension.Error
		if !errors.As(err, &status) || status.Code != v1.Code_POLICY_DENIED {
			t.Fatalf("disabled Run: %v", err)
		}
	}
}

func BenchmarkNativeDecode(b *testing.B) {
	raw := eventFixture(5)
	binary.LittleEndian.PutUint32(raw[28:32], 1)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := decodeEvent(raw, networkID, 1); err != nil {
			b.Fatal(err)
		}
	}
}

func FuzzDecodeEvent(f *testing.F) {
	f.Add(eventFixture(1), false)
	f.Add(eventFixture(3), true)
	f.Add(eventFixture(processForkKind), false)
	f.Fuzz(func(_ *testing.T, raw []byte, network bool) {
		id := processID
		if network {
			id = networkID
		}
		_, _ = decodeEvent(raw, id, 1)
	})
}

func TestDecodeSignedResults(t *testing.T) {
	t.Parallel()
	for _, result := range []int32{-1 << 31, -1, 0, 1<<31 - 1} {
		raw := eventFixture(processExitKind)
		putResult(raw, result)
		record, err := decodeEvent(raw, processID, ^uint64(0))
		if err != nil || record.GetTrace().GetResult() != result {
			t.Fatalf("signed result %d: record=%v err=%v", result, record, err)
		}
	}
}

func TestTCPStateFilterAndDecoderAgree(t *testing.T) {
	t.Parallel()
	for state := tcpEstablished; state <= tcpBoundInactive; state++ {
		name := tcpStateName(state)
		config, err := validateRequest(networkID, &v1.Request{
			Operation: v1.Operation_WATCH,
			Filter:    &v1.Filter{State: name},
		})
		if err != nil || config.filter.State != state {
			t.Fatalf("state filter %q: %+v %v", name, config, err)
		}
		raw := eventFixture(tcpStateKind)
		binary.LittleEndian.PutUint32(raw[28:32], state)
		record, decodeErr := decodeEvent(raw, networkID, 1)
		if decodeErr != nil || record.GetTrace().GetKind() != "tcp."+name {
			t.Fatalf("state event %q: %v %v", name, record, decodeErr)
		}
	}
}
