package runtime

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

type declarationTestProvider struct {
	*runtimeTestProbe

	assessments atomic.Int32
	inventories atomic.Int32
}

func (p *declarationTestProvider) Descriptor() *v1.Descriptor {
	d := p.runtimeTestProbe.Descriptor()
	d.OperationCapabilities = []*v1.OperationCapabilityDeclaration{{
		Id: "future.sample", Operation: v1.Operation_LIST,
		Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
		Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_OWN_ONLY,
	}}
	return d
}

func (p *declarationTestProvider) Capability(ctx context.Context) *v1.Capability {
	p.inventories.Add(1)
	return p.runtimeTestProbe.Capability(ctx)
}

func (p *declarationTestProvider) AssessCapability(context.Context) (v1.CapabilityStatus, string) {
	p.assessments.Add(1)
	return v1.CapabilityStatus_CAP_API_MISSING, "Native facility absent"
}

func TestCapabilityDeclarationTargetsOnlyRequestedProvider(t *testing.T) {
	t.Parallel()
	requested := &declarationTestProvider{runtimeTestProbe: newRuntimeTestProbe("future.source")}
	unrelated := &declarationTestProvider{runtimeTestProbe: newRuntimeTestProbe("other.source")}
	r := runtimeTestNew(t, nil, requested, unrelated)
	declare := func(id string) *v1.Capability {
		t.Helper()
		batch := runtimeTestUnary(t, runtimeTestStart(t, r, &v1.Request{
			Probe: capabilitiesProbeID, Operation: v1.Operation_GET, Id: id, CapabilityDeclaration: true,
		}))
		if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetId() != id {
			t.Fatalf("unexpected declaration for %q: %v", id, batch)
		}
		return batch.GetRecords()[0].GetCapability()
	}
	got := declare(requested.id)
	if got.GetStatus() != v1.CapabilityStatus_CAP_API_MISSING ||
		!proto.Equal(got.GetDescriptor_(), requested.Descriptor()) ||
		requested.assessments.Load() != 1 ||
		requested.inventories.Load() != 0 ||
		requested.collections.Load() != 0 ||
		unrelated.assessments.Load() != 0 ||
		unrelated.inventories.Load() != 0 ||
		unrelated.collections.Load() != 0 {
		t.Fatalf("declaration lost typed evidence or evaluated unrelated probes: %v", got)
	}
	if innerGot := declare(processinventory.Probe); innerGot.GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED ||
		len(innerGot.GetDescriptor_().GetOperationCapabilities()) == 0 {
		t.Fatalf("declaration must expose server policy separately from native assessment: %v", innerGot)
	}
}

func TestCapabilityFreshReadBypassesCompletedSnapshot(t *testing.T) {
	t.Parallel()
	p := newRuntimeTestProbe("future.source")
	r := runtimeTestNew(t, &Options{MinInterval: time.Minute}, p)
	q := &v1.Request{Probe: p.id}
	first := runtimeTestStart(t, r, q)
	runtimeTestReply(runtimeTestAwait(t, p.calls, "initial native collection"), runtimeTestRecord("before", 1))
	a := runtimeTestUnary(t, first)
	cached := runtimeTestUnary(t, runtimeTestStart(t, r, q))
	if cached.GetRecords()[0].GetId() != "before" || p.collections.Load() != 1 {
		t.Fatal("ordinary read did not reuse completed snapshot")
	}
	q = &v1.Request{Probe: p.id, RequireFresh: true}
	fresh := runtimeTestStart(t, r, q)
	runtimeTestReply(runtimeTestAwait(t, p.calls, "explicit native recheck"), runtimeTestRecord("after", 2))
	b := runtimeTestUnary(t, fresh)
	if b.GetRecords()[0].GetId() != "after" || b.GetSourceGeneration() != a.GetSourceGeneration() {
		t.Fatal("fresh evidence reused stale rows or replaced source identity")
	}
}
