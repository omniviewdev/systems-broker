package observation

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const threadInventoryRequest = `{"epoch":"instance","rowId":"opaque","section":"threads"}`

type inventoryClientFunc struct {
	detailClientFunc

	inventory func(context.Context, *v1.ProcessRef, v1.ProcessInventorySection) (*v1.Batch, error)
}

func (c inventoryClientFunc) ProcessInventory(
	ctx context.Context,
	ref *v1.ProcessRef,
	section v1.ProcessInventorySection,
) (*v1.Batch, error) {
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
	t.Parallel()
	for _, allowed := range []bool{false, true} {
		monitor := New(t.Context(), nil, Options{ProcessDetail: true, ProcessInventory: allowed})
		calls := 0
		monitor.selection.accept(
			inventoryClientFunc{
				inventory: func(_ context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection) (*v1.Batch, error) {
					calls++
					if key, ok := testSelectionSource().key(
						ref,
					); !ok || key.pid != 37 ||
						key.birth != testSelectionBirth ||
						section != v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS {
						t.Fatal("wrong selected section or incomplete lifetime reached broker")
					}
					return testNativeThreadInventory(ref), nil
				},
			},
			testSelectionSource(),
			[]row{{ID: "opaque", PID: 37, birth: testSelectionBirth}},
		)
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
		requireThreadInventoryRow(t, data, calls)
		data, err = monitor.ProcessInventory(
			t.Context(),
			[]byte(`{"epoch":"instance","rowId":"37","section":"threads"}`),
		)
		if err != nil || calls != 1 {
			t.Fatal("a browser-provided PID escaped the cut authority")
		}
		var unavailable processInventoryReply
		if json.Unmarshal(data, &unavailable) != nil || unavailable.State != "unavailable" ||
			unavailable.Sample != nil {
			t.Fatal("an unadmitted lifetime received cached inventory")
		}
	}
}

// requireThreadInventoryRow checks the one thread row that the native fixture carries, after one broker call.
func requireThreadInventoryRow(t *testing.T, data []byte, calls int) {
	t.Helper()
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
}

type inventoryEvidenceStep struct {
	code    v1.Code
	skipped uint32
	state   string
	want    CapabilityAvailability
	reason  CapabilityReason
}

// requireInventoryEvidence reads the section once and checks that its outcome is exactly the step's.
func requireInventoryEvidence(t *testing.T, monitor *Sampler, req []byte, name string, step inventoryEvidenceStep) {
	t.Helper()
	data, err := monitor.ProcessInventory(t.Context(), req)
	var out processInventoryReply
	if err != nil || json.Unmarshal(data, &out) != nil || out.State != step.state ||
		out.Capability == nil ||
		*out.Capability != capability(CapabilityID("process."+name), step.want, step.reason) ||
		(out.Sample != nil) != (step.state == "available") {
		t.Fatalf("selected outcome conflated with another state or operation: %s (%v)", data, err)
	}
	if out.Sample != nil {
		rows, ok := out.Sample.Rows.([]any)
		if !ok || len(rows) != 0 {
			t.Fatalf("empty selection has no explicit empty array: %s", data)
		}
	}
}

func TestSelectedInventoryEvidenceSeparatesDenialIncompleteEmptyAndEnded(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"files", "connections", "threads"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			section := inventorySection(name)
			monitor := New(t.Context(), nil, Options{ProcessInventory: true})
			var code v1.Code
			var skipped uint32
			monitor.selection.accept(
				inventoryClientFunc{
					inventory: func(_ context.Context, ref *v1.ProcessRef, got v1.ProcessInventorySection) (*v1.Batch, error) {
						if got != section {
							t.Fatal("read a different selected section")
						}
						if code != v1.Code_OK {
							return nil, &client.Error{Code: code}
						}
						batch := testNativeThreadInventory(ref)
						batch.ProcessInventory = &v1.ProcessInventory{Ref: ref, Section: section, Skipped: skipped}
						return batch, nil
					},
				},
				testSelectionSource(),
				[]row{{ID: "opaque", PID: 37, birth: testSelectionBirth}},
			)
			req, err := json.Marshal(
				processInventoryRequest{processSelectionRequest: testSelectionRequest(), Section: name},
			)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range []inventoryEvidenceStep{
				{v1.Code_PERMISSION_DENIED, 0, "denied", CapabilityUnavailable, CapabilityPermissionDenied},
				{v1.Code_OK, 1, "available", CapabilityDegraded, CapabilityPartial},
				{v1.Code_OK, 0, "available", CapabilityAvailable, CapabilityNone},
				{v1.Code_RESOURCE_GONE, 0, "ended", CapabilityUnavailable, CapabilityStaleSelection},
			} {
				code, skipped = step.code, step.skipped
				requireInventoryEvidence(t, monitor, req, name, step)
			}
		})
	}
}

type inventoryRead struct {
	data []byte
	err  error
}

// requireTransitionRetiresRead checks the answer of a read that was in flight across a source transition.
func requireTransitionRetiresRead(t *testing.T, transition string, out inventoryRead) {
	t.Helper()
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
}

func TestSelectedProcessInventoryDropsCanceledAndReplacedSources(t *testing.T) {
	t.Parallel()
	for _, transition := range []string{"lease cancellation", "replacement generation"} {
		t.Run(transition, func(t *testing.T) {
			t.Parallel()
			life, retire := context.WithCancel(t.Context())
			defer retire()
			monitor := New(life, nil, Options{ProcessInventory: true})
			started, release := make(chan struct{}), make(chan struct{})
			broker := inventoryClientFunc{
				inventory: func(ctx context.Context, ref *v1.ProcessRef, _ v1.ProcessInventorySection) (*v1.Batch, error) {
					close(started)
					select {
					case <-release:
					case <-ctx.Done():
					}
					return testNativeThreadInventory(ref), nil // Late success cannot revive a cut.
				},
			}
			rows := []row{{ID: "opaque", PID: 37, birth: testSelectionBirth}}
			monitor.selection.accept(broker, testSelectionSource(), rows)
			complete := make(chan inventoryRead, 1)
			go func() {
				data, err := monitor.ProcessInventory(t.Context(), []byte(threadInventoryRequest))
				complete <- inventoryRead{data, err}
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("broker inventory did not start")
			}
			if transition == "lease cancellation" {
				retire()
			} else {
				replacement := testSelectionSource()
				replacement.generation = "successor"
				monitor.selection.accept(broker, replacement, rows)
				close(release)
			}
			select {
			case out := <-complete:
				requireTransitionRetiresRead(t, transition, out)
			case <-time.After(time.Second):
				t.Fatal("inventory read not retired")
			}
		})
	}
}

func BenchmarkProcessInventoryProjection(b *testing.B) {
	from := testSelectionSource()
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
	broker := inventoryClientFunc{
		inventory: func(context.Context, *v1.ProcessRef, v1.ProcessInventorySection) (*v1.Batch, error) {
			return batch, nil
		},
	}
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
