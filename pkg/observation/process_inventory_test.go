package observation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const threadInventoryRequest = `{"epoch":"instance","rowId":"opaque","section":"threads"}`

type inventoryClientFunc struct {
	detailClientFunc
	inventory func(context.Context, *v1.ProcessRef, v1.ProcessInventorySection) (*v1.Batch, error)
}

func (c inventoryClientFunc) ProcessInventory(ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection) (*v1.Batch, error) {
	return c.inventory(ctx, ref, section)
}

func testNativeThreadInventory(ref *v1.ProcessRef) *v1.Batch {
	b := testDetailBatch()
	b.ProcessDetail = nil
	b.ProcessInventory = &v1.ProcessInventory{
		Ref: ref, Section: v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS,
		Threads: []*v1.ProcessThread{{ThreadId: testSelectionBirth, CpuUserNs: new(uint64(0))}},
	}
	return b
}

func TestSelectedProcessInventoryRequiresOwnOptInAndAdmittedRow(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		monitor := New(t.Context(), nil, Options{ProcessDetail: true, ProcessInventory: allowed})
		calls := 0
		monitor.selection.accept(inventoryClientFunc{inventory: func(_ context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection) (*v1.Batch, error) {
			calls++
			if key, ok := testSelectionSource.key(ref); !ok || key.pid != 37 || key.birth != testSelectionBirth ||
				section != v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS {
				t.Fatal("wrong selected section or incomplete lifetime reached broker")
			}
			return testNativeThreadInventory(ref), nil
		}}, testSelectionSource, []row{{ID: "opaque", PID: 37, birth: testSelectionBirth}})
		data, err := monitor.ProcessInventory(t.Context(), []byte(threadInventoryRequest))
		if !allowed {
			if !errors.Is(err, ErrPermissionDenied) || len(data) != 0 || calls != 0 {
				t.Fatal("detail-only lease read inventory")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			State  string `json:"state"`
			Sample struct {
				Rows []processThreadRow `json:"rows"`
			} `json:"sample"`
		}
		if json.Unmarshal(data, &out) != nil || out.State != "available" || len(out.Sample.Rows) != 1 || calls != 1 {
			t.Fatal("complete selected lifetime did not yield its requested thread rows")
		}
		r := out.Sample.Rows[0]
		if r.ThreadID != "9007199254740993" || r.CPUUserNS == nil || *r.CPUUserNS != 0 || r.CPUSystemNS != nil {
			t.Fatal("thread projection lost ID precision or conflated zero and unavailable")
		}
		data, err = monitor.ProcessInventory(t.Context(), []byte(`{"epoch":"instance","rowId":"37","section":"threads"}`))
		if err != nil || calls != 1 {
			t.Fatal("a browser-provided PID escaped the cut authority")
		}
		var unavailable processInventoryReply
		if json.Unmarshal(data, &unavailable) != nil || unavailable.State != "unavailable" || unavailable.Sample != nil {
			t.Fatal("an unadmitted lifetime received cached inventory")
		}
	}
}

func TestSelectedProcessInventoryDropsCanceledAndReplacedSources(t *testing.T) {
	for _, transition := range []string{"lease cancellation", "replacement generation"} {
		t.Run(transition, func(t *testing.T) {
			life, retire := context.WithCancel(t.Context())
			defer retire()
			monitor := New(life, nil, Options{ProcessInventory: true})
			started, release := make(chan struct{}), make(chan struct{})
			broker := inventoryClientFunc{inventory: func(ctx context.Context, ref *v1.ProcessRef, _ v1.ProcessInventorySection) (*v1.Batch, error) {
				close(started)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return testNativeThreadInventory(ref), nil // Late success cannot revive a cut.
			}}
			rows := []row{{ID: "opaque", PID: 37, birth: testSelectionBirth}}
			monitor.selection.accept(broker, testSelectionSource, rows)
			type result struct {
				data []byte
				err  error
			}
			complete := make(chan result, 1)
			go func() {
				data, err := monitor.ProcessInventory(t.Context(), []byte(threadInventoryRequest))
				complete <- result{data, err}
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("broker inventory did not start")
			}
			if transition == "lease cancellation" {
				retire()
			} else {
				replacement := testSelectionSource
				replacement.generation = "successor"
				monitor.selection.accept(broker, replacement, rows)
				close(release)
			}
			select {
			case out := <-complete:
				if transition == "lease cancellation" {
					if !errors.Is(out.err, context.Canceled) || len(out.data) != 0 {
						t.Fatal("retired lease emitted inventory")
					}
					return
				}
				if out.err != nil {
					t.Fatal("source replacement did not answer unavailable", out.err)
				}
				var reply processInventoryReply
				if json.Unmarshal(out.data, &reply) != nil || reply.State != "unavailable" || reply.Sample != nil {
					t.Fatal("replaced source leaked its inventory")
				}
			case <-time.After(time.Second):
				t.Fatal("inventory read not retired")
			}
		})
	}
}

func BenchmarkProcessInventoryProjection(b *testing.B) {
	from := testSelectionSource
	key := lifetime{pid: 37, birth: testSelectionBirth}
	ref := &v1.ProcessRef{HostId: from.target.host, BootId: from.target.boot, Namespace: from.target.namespace,
		Pid: key.pid, StartToken: key.birth}
	batch := testNativeThreadInventory(ref)
	section := v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	batch.ProcessInventory.Section, batch.ProcessInventory.Threads = section, nil
	path := "/native/" + strings.Repeat("a", 240)
	for fd := range uint32(maxInventoryRows) {
		batch.ProcessInventory.Files = append(batch.ProcessInventory.Files, &v1.ProcessFile{
			Fd: fd, Kind: "file", Path: &path, AccessMode: v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE,
		})
	}
	selection := &processSelection{life: b.Context(), slot: make(chan struct{}, 1)}
	broker := inventoryClientFunc{inventory: func(context.Context, *v1.ProcessRef, v1.ProcessInventorySection) (*v1.Batch, error) {
		return batch, nil
	}}
	selection.accept(broker, from, []row{{ID: "opaque", PID: key.pid, birth: key.birth}})
	request := []byte(`{"epoch":"instance","rowId":"opaque","section":"files"}`)
	var size int
	b.ReportAllocs()
	for b.Loop() {
		wire, err := selection.reply(b.Context(), request, true)
		if err != nil || len(wire) < len(path)*maxInventoryRows {
			b.Fatal("bounded file projection omitted inventory", err)
		}
		size = len(wire)
	}
	b.ReportMetric(float64(size), "JSON-B/op")
}
