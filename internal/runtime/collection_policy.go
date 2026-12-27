package runtime

import (
	"context"
	"regexp"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/policyengine"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

const (
	collectionPolicyID                                = "collection.policy"
	collectionPolicyRequestField     protowire.Number = 26
	collectionPolicyBatchField       protowire.Number = 28
	maxCollectionPolicyResponseBytes                  = 512 << 10
)

var policyHandlePattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// validateCollectionPolicyDomain accepts one dedicated unary policy request
// with exactly one action and no telemetry selectors or unknown fields.
func validateCollectionPolicyDomain(request *v1.Request) error {
	payload := request.GetCollectionPolicy()
	if request.GetProbe() != collectionPolicyID || payload == nil || request.GetFilesystem() != nil ||
		request.GetServiceControl() != nil || request.GetFilesystemObserve() != nil ||
		request.GetPackageManagement() != nil || request.GetProcessDetail() != nil ||
		request.GetProcessInventory() != nil || request.GetProcessIcons() != nil ||
		request.GetServiceProcesses() != nil || hasTelemetrySelectors(request) || request.GetRequireFresh() ||
		request.GetCapabilityDeclaration() || len(request.ProtoReflect().GetUnknown()) != 0 ||
		len(payload.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "collection policies require a dedicated unary request")
	}
	switch action := payload.GetAction().(type) {
	case *pb.CollectionPolicyRequest_Validate, *pb.CollectionPolicyRequest_Load:
		return nil
	case *pb.CollectionPolicyRequest_Unload:
		if !policyHandlePattern.MatchString(action.Unload) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "unload requires a policy handle")
		}
		return nil
	case *pb.CollectionPolicyRequest_List:
		if !action.List {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "list must be true")
		}
		return nil
	default:
		return extension.Status(v1.Code_INVALID_ARGUMENT, "collection policy request requires one action")
	}
}

func collectionPolicyDomain() requestDomain {
	return requestDomain{
		v1.Operation_OPERATION_COLLECTION_POLICY,
		validateCollectionPolicyDomain,
		func(q *v1.Request) bool {
			return q.GetCollectionPolicy() != nil || q.GetProbe() == collectionPolicyID ||
				opaqueDomainField(q.ProtoReflect().GetUnknown(), collectionPolicyRequestField)
		},
		"collection policy payload requires its dedicated operation",
		nil,
	}
}

func hasCollectionPolicyBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetCollectionPolicy() != nil ||
		opaqueDomainField(batch.ProtoReflect().GetUnknown(), collectionPolicyBatchField))
}

// handleCollectionPolicy runs a policy action. The result never enters a
// snapshot or journal; load and list carry the probes' capabilities.
func (r *Runtime) handleCollectionPolicy(ctx context.Context, request *pb.CollectionPolicyRequest,
	emit func(*v1.Batch) error,
) error {
	reply, err := r.policies.Handle(ctx, request)
	if err != nil {
		return err
	}
	batch := &v1.Batch{InstanceId: r.instance, CollectionPolicy: reply.Result, Records: reply.Records}
	if proto.Size(batch) > maxCollectionPolicyResponseBytes {
		err = extension.Status(v1.Code_RESOURCE_EXHAUSTED, "collection policy result exceeds byte limit")
	} else {
		err = emit(batch)
	}
	if err != nil && reply.Undo != nil {
		// The client never learns the handle, so it could not unload it.
		reply.Undo()
	}
	return err
}

// AddProbes registers the probes of a loaded policy. Every ID must use the
// policy prefix and be new; either all probes register or none.
func (r *Runtime) AddProbes(probes []extension.Probe) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	ids := make(map[string]bool, len(probes))
	for _, probe := range probes {
		id := probe.Descriptor().GetId()
		if !strings.HasPrefix(id, policy.ProbePrefix) || !validText(id, maxProbeIDBytes) || ids[id] ||
			r.probes[id] != nil {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid or duplicate policy probe")
		}
		ids[id] = true
	}
	for _, probe := range probes {
		r.probes[probe.Descriptor().GetId()] = probe
	}
	return nil
}

// RemoveProbes unregisters the probes of an unloaded policy. Their groups
// leave the runtime at once: waiting callers and watchers end with
// RESYNC_REQUIRED, running collections are abandoned, and their history and
// source generations are discarded.
func (r *Runtime) RemoveProbes(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	removed := make(map[string]bool, len(ids))
	for _, id := range ids {
		if strings.HasPrefix(id, policy.ProbePrefix) {
			delete(r.probes, id)
			delete(r.health, id)
			removed[id] = true
		}
	}
	for _, g := range r.groups {
		if !removed[g.probe.Descriptor().GetId()] {
			continue
		}
		g.removed = true
		g.stopping = true
		if g.cancel != nil {
			g.cancel()
		}
		g.latest = &snapshot{err: extension.Status(v1.Code_RESYNC_REQUIRED, "collection policy was unloaded")}
		g.readyOnce.Do(func() { close(g.ready) })
		for sub := range g.subscribers {
			sub.once.Do(func() { close(sub.failed) })
		}
		r.removeLocked(g)
	}
}

// policyDeadlineShare keeps a policy collection inside the runtime's
// collection deadline: it gets nine tenths of it at most.
const (
	policyDeadlineNumerator   = 9
	policyDeadlineDenominator = 10
)

// startPolicies creates the session's policy engine. Policy probes register
// through the runtime, which is their registry.
func (r *Runtime) startPolicies(ctx context.Context, owned *Options) error {
	policies, err := policyengine.New(ctx, &policyengine.Options{
		Grants: owned.CollectionGrants, Registry: r,
		CollectionTimeout: min(policyengine.DefaultCollectionTimeout,
			owned.CollectionTimeout*policyDeadlineNumerator/policyDeadlineDenominator),
	})
	if err != nil {
		return err
	}
	r.policies = policies
	return nil
}

func (r *Runtime) collectionPolicyCapability() *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: collectionPolicyID, Version: builtinProbeVersion, Domain: "policy", Mode: modeUnary,
			Description: "Session-scoped collection policies that read granted local sources into typed records",
			Platforms:   []string{osLinux},
			Operations:  []v1.Operation{v1.Operation_OPERATION_COLLECTION_POLICY},
		},
		Status:       v1.CapabilityStatus_CAP_POLICY_DENIED,
		Reason:       "No collection grant: policies validate but cannot read any source",
		Remediation:  "Start the broker with --collection-grants after the user approves the sources",
		Requirements: []string{"apiVersion " + policy.APIVersion, "catalog ceph_admin_socket checked at Ceph v21.2.2"},
	}
	if r.policies.Granted() {
		capability.Status = v1.CapabilityStatus_AVAILABLE
		capability.Reason = "Policies load when the launch grant covers every source"
		capability.Remediation = ""
	}
	if !policyengine.SupportedHost() {
		capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
		capability.Reason = "Policy sources are proven only on Linux; policies still validate"
	}
	return capability
}
