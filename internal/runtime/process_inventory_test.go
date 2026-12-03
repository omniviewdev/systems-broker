package runtime

import (
	"context"
	"errors"
	"os"
	goruntime "runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

func inventoryRequest(ref *v1.ProcessRef, section v1.ProcessInventorySection) *v1.Request {
	return &v1.Request{Probe: processinventory.Probe, Operation: v1.Operation_OPERATION_PROCESS_INVENTORY,
		ProcessInventory: &v1.ProcessInventoryRequest{Ref: ref, Section: section}}
}

func TestProcessInventoryRejectsSharedAuthorityAndTelemetrySelectors(t *testing.T) {
	t.Parallel()
	processes := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(t, &Options{AllowProcessDetail: true, AllowProcessControl: true}, processes)
	ref := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "host", Pid: 37, StartToken: 1}
	request := inventoryRequest(ref, v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES)
	emit := func(*v1.Batch) error {
		t.Error("denied or invalid process inventory emitted data")
		return nil
	}
	runtimeTestCode(t, engine.Handle(t.Context(), request, emit), v1.Code_POLICY_DENIED)
	for _, change := range []func(*v1.Request){
		func(q *v1.Request) { q.Operation = v1.Operation_WATCH },
		func(q *v1.Request) { q.Operation = v1.Operation_HISTORY },
		func(q *v1.Request) { q.ProcessInventory.Ref.BootId = "" },
		func(q *v1.Request) { q.ProcessInventory.Section = 0 },
		func(q *v1.Request) { q.ProcessDetail = &v1.ProcessDetailRequest{Ref: ref} },
		func(q *v1.Request) { q.Limit = 1 },
		func(q *v1.Request) { q.Filter = &v1.Filter{Pid: 37} },
	} {
		bad := proto.CloneOf(request)
		change(bad)
		runtimeTestCode(t, engine.Handle(t.Context(), bad, emit), v1.Code_INVALID_ARGUMENT)
	}
	if processes.collections.Load() != 0 {
		t.Fatal("blocked inventory triggered a process list")
	}
}

func TestProcessInventoryCannotEnterTelemetry(t *testing.T) {
	t.Parallel()
	engine := runtimeTestNew(t, nil)
	source := &group{request: &v1.Request{Probe: processesProbeID}}
	typed := &v1.Batch{ProcessInventory: &v1.ProcessInventory{Files: []*v1.ProcessFile{{Path: new("/private/open-file")}}}}
	raw, err := proto.Marshal(typed.GetProcessInventory())
	if err != nil {
		t.Fatal(err)
	}
	opaque := &v1.Batch{}
	tag := protowire.AppendTag(nil, processInventoryBatchField, protowire.BytesType)
	opaque.ProtoReflect().SetUnknown(protowire.AppendBytes(tag, raw))
	for _, batch := range []*v1.Batch{typed, opaque} {
		snapshot := engine.prepareSnapshot(source, batch, time.Now())
		runtimeTestCode(t, snapshot.err, v1.Code_INTERNAL)
		if snapshot.batch != nil || snapshot.state != nil {
			t.Fatal("private inventory reached retained snapshot state")
		}
		runtimeTestCode(t, engine.publishEvent(t.Context(), source, batch), v1.Code_INTERNAL)
	}
}

func TestProcessInventoryFrameLimitRetainsNativePrefix(t *testing.T) {
	t.Parallel()
	files := []*v1.ProcessFile{
		{Fd: 1, Path: new(strings.Repeat("a", 125))},
		{Fd: 2, Path: new(strings.Repeat("b", 10))},
		{Fd: 3, Path: new(strings.Repeat("c", 10))},
	}
	batch := &v1.Batch{Metadata: &v1.Metadata{Source: processinventory.Source},
		ProcessInventory: &v1.ProcessInventory{Section: v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES, Files: files}}
	want := proto.CloneOf(batch)
	want.Metadata.Partial, want.ProcessInventory.Truncated = true, true
	want.ProcessInventory.Files = want.ProcessInventory.Files[:1]
	budget := proto.Size(want)
	if !fitProcessInventory(batch, budget) || !proto.Equal(batch, want) || proto.Size(batch) != budget {
		t.Fatal("frame ceiling did not retain the largest valid native prefix")
	}
}

func TestNativeRuntimeProcessInventoryDoesNotScan(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "darwin" || os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual Darwin host")
	}
	listing, err := portable.Processes().Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: uint32(os.Getpid())}})
	if err != nil || len(listing.GetRecords()) != 1 {
		t.Fatalf("cannot select native test process: %v", err)
	}
	ref := listing.GetRecords()[0].GetProcess().GetRef()
	processes := newRuntimeTestProbe(processesProbeID)
	engine := runtimeTestNew(t, &Options{AllowProcessInventory: true}, processes)
	request := inventoryRequest(ref, v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES)
	var batch *v1.Batch
	if err := engine.Handle(t.Context(), request, func(out *v1.Batch) error { batch = out; return nil }); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(batch.GetProcessInventory().GetRef(), ref) || len(batch.GetProcessInventory().GetFiles()) == 0 ||
		batch.GetMetadata().GetObservedUnixNano() <= 0 || len(batch.GetRecords()) != 0 ||
		batch.GetSequence() != 0 || batch.GetSourceGeneration() != "" {
		t.Fatal("expected selected native files outside telemetry")
	}
	forbidden := func(*v1.Batch) error { t.Error("stale or canceled lifetime published inventory"); return nil }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := engine.Handle(ctx, request, forbidden); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stale := proto.CloneOf(request)
	stale.ProcessInventory.Ref.StartToken++
	runtimeTestCode(t, engine.Handle(t.Context(), stale, forbidden), v1.Code_STALE_IDENTITY)
	engine.mu.Lock()
	groups := len(engine.groups)
	engine.mu.Unlock()
	if processes.collections.Load() != 0 || groups != 0 {
		t.Fatal("inventory scheduled a process scan or created a history group")
	}
}
