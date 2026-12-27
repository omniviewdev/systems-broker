package client_test

import (
	"context"
	"errors"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy/yamlload"
)

// policySession serves a real runtime over the wire protocol to a client.
func policySession(t *testing.T, options *brokerruntime.Options) *client.Client {
	t.Helper()
	ctx := t.Context()
	engine, err := brokerruntime.New(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = engine.Close() })
	streamCtx, cancel := context.WithCancel(ctx)
	local, remote := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- protocol.Serve(streamCtx, remote, protocol.Options{InstanceID: engine.InstanceID()}, engine.Handle)
	}()
	sdk, err := client.Dial(streamCtx, local, client.Options{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sdk.Close()
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("policy session did not stop")
		}
	})
	return sdk
}

func filePolicy(t *testing.T) (*pb.CollectionPolicy, *pb.CollectionGrants) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("file sources are Linux-only")
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "alpha.json"), []byte(`{"count":3,"at":1766844000}`), 0o600); err != nil {
		t.Fatal(err)
	}
	glob := dir + "/{item:name}.json"
	document, _, err := yamlload.Policy("e2e.yaml", []byte(`apiVersion: broker.omniview.dev/v1alpha1
kind: CollectionPolicy
metadata: {name: e2e, version: 1.0.0}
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
        - {name: at, id: 3, type: timestamp, from: {path: .at, transform: decimal_seconds_to_ns}}
`))
	if err != nil {
		t.Fatal(err)
	}
	return document, &pb.CollectionGrants{Sources: []*pb.SourceGrant{{
		Kind: pb.SourceKind_SOURCE_KIND_FILE, PathGlobs: []string{glob}, Owners: []string{current.Username},
		DataClasses: []pb.DataClass{pb.DataClass_DATA_CLASS_READ},
	}}}
}

func TestPolicyLoadReadDecodeUnload(t *testing.T) {
	t.Parallel()
	document, grants := filePolicy(t)
	sdk := policySession(t, &brokerruntime.Options{CollectionGrants: grants})
	loaded, err := sdk.LoadPolicy(t.Context(), document)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Probes) != 1 {
		t.Fatalf("probes = %v", loaded.Probes)
	}
	probe := loaded.Probes[0].GetDescriptor_().GetId()
	batch, err := sdk.Call(t.Context(), &v1.Request{Probe: probe, Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 {
		t.Fatalf("records = %v", batch.GetRecords())
	}
	message, err := loaded.Decode(probe, batch.GetRecords()[0])
	if err != nil {
		t.Fatal(err)
	}
	fields := message.Descriptor().Fields()
	if got := message.Get(fields.ByName("count")).Uint(); got != 3 {
		t.Fatalf("count = %d", got)
	}
	if got := message.Get(fields.ByName("at")).Int(); got != 1766844000_000000000 {
		t.Fatalf("at = %d", got)
	}
	listed, err := sdk.ListPolicies(t.Context())
	if err != nil || len(listed) != 1 || listed[0].Handle != loaded.Handle {
		t.Fatalf("list = %v, %v", listed, err)
	}
	if err = sdk.UnloadPolicy(t.Context(), loaded.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err = sdk.Call(t.Context(), &v1.Request{Probe: probe, Operation: v1.Operation_LIST}); err == nil {
		t.Fatal("the probe outlived its policy")
	}
}

func TestPolicyWithoutGrantIsRefusedWithDiagnostics(t *testing.T) {
	t.Parallel()
	document, _ := filePolicy(t)
	sdk := policySession(t, nil)
	_, err := sdk.LoadPolicy(t.Context(), document)
	refused, ok := errors.AsType[*client.PolicyError](err)
	if !ok || refused.Diagnostics[0].GetCode() != pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_GRANTED ||
		refused.Diagnostics[0].GetPointer() != "/spec/sources/0" {
		t.Fatalf("error = %v", err)
	}
	if _, err = sdk.Watch(t.Context(), &v1.Request{
		Probe: "collection.policy", Operation: v1.Operation_OPERATION_COLLECTION_POLICY,
	}); err == nil {
		t.Fatal("Watch accepted the policy operation")
	}
}

// TestPolicyCallsToOldBrokerAreUnsupported answers like a broker that
// predates collection policies.
func TestPolicyCallsToOldBrokerAreUnsupported(t *testing.T) {
	t.Parallel()
	document, _ := filePolicy(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	local, remote := net.Pipe()
	go func() {
		_ = protocol.Serve(ctx, remote, protocol.Options{InstanceID: testInstance},
			func(context.Context, *v1.Request, func(*v1.Batch) error) error {
				return extension.Status(v1.Code_INVALID_ARGUMENT, "unknown operation")
			})
	}()
	sdk, err := client.Dial(ctx, local, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	_, err = sdk.LoadPolicy(t.Context(), document)
	status, ok := errors.AsType[*client.Error](err)
	if !ok || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("error = %v", err)
	}
}
