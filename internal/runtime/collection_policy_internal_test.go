package runtime

import (
	"os"
	"os/user"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

const policyTestProbe = "policy.live.item"

// policyFixture writes one JSON file per item into a private directory and
// returns a policy over them and a grant for exactly that glob.
func policyFixture(t *testing.T) (*pb.CollectionPolicy, *pb.CollectionGrants) {
	t.Helper()
	if goruntime.GOOS != osLinux {
		t.Skip("file sources are Linux-only")
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, count := range map[string]string{"alpha": "3", "beta": "5"} {
		if writeErr := os.WriteFile(
			filepath.Join(dir, name+".json"),
			[]byte(`{"count":`+count+`}`),
			0o600,
		); writeErr != nil {
			t.Fatal(writeErr)
		}
	}
	glob := dir + "/{item:name}.json"
	document, _, err := yamlload.Policy("live.yaml", []byte(`apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: live, version: 1.0.0}
spec:
  platforms: [linux]
  interval: {default: 15s}
  sources:
    - {name: state, kind: file, instances: [{glob: '`+glob+`'}], owners: [`+current.Username+`], data_class: [read]}
  requests:
    - {name: doc, source: state}
  records:
    - type: Item
      foreach: {request: doc, path: .}
      identity: [item]
      fields:
        - {name: item, id: 1, type: string, max_length: 64, from: {label: item}}
        - {name: count, id: 2, type: uint64, from: {path: .count}}
`))
	if err != nil {
		t.Fatal(err)
	}
	grants := &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
		Kind: pb.SourceKind_SOURCE_KIND_FILE, PathGlobs: []string{glob}, Owners: []string{current.Username},
		DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ},
	}}}
	return document, grants
}

func policyRequest(request *pb.CollectionPolicyRequest) *v1.Request {
	return &v1.Request{
		Probe: collectionPolicyID, Operation: v1.Operation_OPERATION_COLLECTION_POLICY, CollectionPolicy: request,
	}
}

func loadRequest(document *pb.CollectionPolicy) *v1.Request {
	return policyRequest(&pb.CollectionPolicyRequest{Action: &pb.CollectionPolicyRequest_Load{Load: document}})
}

func TestCollectionPolicyWithoutGrantReadsNothing(t *testing.T) {
	t.Parallel()
	document, _ := policyFixture(t)
	engine := runtimeTestNew(t, nil)
	batch := runtimeTestUnary(t, runtimeTestStart(t, engine, loadRequest(document)))
	result := batch.GetCollectionPolicy()
	if result.GetHandle() != "" || len(result.GetDiagnostics()) == 0 ||
		result.GetDiagnostics()[0].GetCode() != pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_GRANTED {
		t.Fatalf("load without a grant = %v", result)
	}
	runtimeTestCode(t, engine.Handle(t.Context(), &v1.Request{Probe: policyTestProbe, Operation: v1.Operation_LIST},
		func(*v1.Batch) error { return nil }), v1.Code_NOT_FOUND)
	capability := runtimeTestUnary(t, runtimeTestStart(t, engine, &v1.Request{
		Probe: capabilitiesProbeID, Operation: v1.Operation_GET, Id: collectionPolicyID,
	})).GetRecords()[0].GetCapability()
	if capability.GetStatus() != v1.CapabilityStatus_CAP_POLICY_DENIED {
		t.Fatalf("capability without a grant = %v", capability.GetStatus())
	}
}

func TestCollectionPolicyGlobOutsideGrantIsRefused(t *testing.T) {
	t.Parallel()
	document, grants := policyFixture(t)
	grants.GetSources()[0].PathGlobs = []string{"/var/lib/other/{item:name}.json"}
	engine := runtimeTestNew(t, &Options{CollectionGrants: grants})
	result := runtimeTestUnary(t, runtimeTestStart(t, engine, loadRequest(document))).GetCollectionPolicy()
	if result.GetHandle() != "" || len(result.GetDiagnostics()) == 0 ||
		result.GetDiagnostics()[0].GetCode() != pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_GRANTED {
		t.Fatalf("load outside the grant = %v", result)
	}
}

// TestCollectionPolicyLoadListUnload loads a granted policy, reads its
// records, watches them, and unloads it: the watch ends with
// RESYNC_REQUIRED and the probe is gone.
func TestCollectionPolicyLoadListUnload(t *testing.T) {
	t.Parallel()
	document, grants := policyFixture(t)
	engine := runtimeTestNew(t, &Options{CollectionGrants: grants})
	loaded := runtimeTestUnary(t, runtimeTestStart(t, engine, loadRequest(document)))
	handle := loaded.GetCollectionPolicy().GetHandle()
	if handle == "" || len(loaded.GetRecords()) != 1 ||
		loaded.GetRecords()[0].GetCapability().GetDescriptor_().GetRecordType() == "" {
		t.Fatalf("load = %v", loaded)
	}
	again := runtimeTestUnary(t, runtimeTestStart(t, engine, loadRequest(document)))
	if again.GetCollectionPolicy().GetHandle() != handle {
		t.Fatal("loading the same policy twice gave a second handle")
	}
	list := runtimeTestUnary(t, runtimeTestStart(t, engine, &v1.Request{
		Probe: policyTestProbe, Operation: v1.Operation_LIST,
	}))
	if len(list.GetRecords()) != 2 || list.GetRecords()[0].GetId() != "alpha" ||
		len(list.GetRecords()[0].GetPayload()) == 0 || !list.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("list = %v", list)
	}
	watch := runtimeTestStart(t, engine, &v1.Request{Probe: policyTestProbe, Operation: v1.Operation_WATCH})
	runtimeTestAwait(t, watch.batches, "first watch batch")
	runtimeTestUnary(t, runtimeTestStart(t, engine, policyRequest(&pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Unload{Unload: handle},
	})))
	err := runtimeTestAwait(t, watch.done, "watch end after unload")
	runtimeTestCode(t, err, v1.Code_RESYNC_REQUIRED)
	if !strings.Contains(err.Error(), "unloaded") {
		t.Fatalf("watch ended with %v", err)
	}
	runtimeTestCode(t, engine.Handle(t.Context(), &v1.Request{Probe: policyTestProbe, Operation: v1.Operation_LIST},
		func(*v1.Batch) error { return nil }), v1.Code_NOT_FOUND)
	runtimeTestCode(t, engine.Handle(t.Context(), policyRequest(&pb.CollectionPolicyRequest{
		Action: &pb.CollectionPolicyRequest_Unload{Unload: handle},
	}), func(*v1.Batch) error { return nil }), v1.Code_NOT_FOUND)
}

func TestCollectionPolicyRequestScope(t *testing.T) {
	t.Parallel()
	document, grants := policyFixture(t)
	engine := runtimeTestNew(t, &Options{CollectionGrants: grants})
	for name, request := range map[string]*v1.Request{
		"other operation": {Probe: collectionPolicyID, Operation: v1.Operation_LIST,
			CollectionPolicy: &pb.CollectionPolicyRequest{Action: &pb.CollectionPolicyRequest_List{List: true}}},
		"other probe": {Probe: "processes", Operation: v1.Operation_OPERATION_COLLECTION_POLICY,
			CollectionPolicy: &pb.CollectionPolicyRequest{Action: &pb.CollectionPolicyRequest_List{List: true}}},
		"no action":  policyRequest(&pb.CollectionPolicyRequest{}),
		"bad handle": policyRequest(&pb.CollectionPolicyRequest{Action: &pb.CollectionPolicyRequest_Unload{Unload: "../x"}}),
		"telemetry selector": func() *v1.Request {
			request := loadRequest(document)
			request.Limit = 1
			return request
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtimeTestCode(t, engine.Handle(t.Context(), request, func(*v1.Batch) error {
				t.Error("invalid policy request emitted data")
				return nil
			}), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestPolicyProbeIDsAreReserved(t *testing.T) {
	t.Parallel()
	if _, err := New(t.Context(), &Options{}, newRuntimeTestProbe("policy.fake.item")); err == nil {
		t.Fatal("a built-in probe registered a policy probe ID")
	}
	engine := runtimeTestNew(t, nil)
	if err := engine.AddProbes([]extension.Probe{newRuntimeTestProbe("processes2")}); err == nil {
		t.Fatal("AddProbes accepted an ID without the policy prefix")
	}
}
