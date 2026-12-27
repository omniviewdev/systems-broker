package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	packagepolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func packageManagementDiscoveryRequest() *v1.Request {
	return &v1.Request{
		Probe: packageManagementID, Operation: v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		PackageManagement: &v1.PackageManagementRequest{
			ContractVersion: 1,
			Action:          &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
		},
	}
}

func packageManagementStatus(t *testing.T, err error, code v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != code {
		t.Fatalf("status=%v; want %s", err, code)
	}
}

func TestPackageManagementDispatchDoesNotCreateTelemetryHistory(t *testing.T) {
	t.Parallel()
	engine, err := New(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	var result *v1.Batch
	err = engine.Handle(t.Context(), packageManagementDiscoveryRequest(), func(batch *v1.Batch) error {
		result = batch
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.GetPackageManagement().GetDiscover() == nil || result.GetInstanceId() != "" ||
		len(result.GetRecords()) != 0 || result.GetMetadata() != nil {
		t.Fatalf("management entered a telemetry envelope: %v", result)
	}
	discovery := result.GetPackageManagement().GetDiscover()
	if discovery.GetOwner() != nil || len(discovery.GetProviders()) != 0 ||
		discovery.GetPublicCataloguePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED {
		t.Fatalf("zero launch policy invented authority: %v", discovery)
	}
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if len(engine.groups) != 0 || engine.snapshotBytes != 0 || engine.publicationBytes != 0 ||
		engine.collections.Load() != 0 {
		t.Fatal("management observation allocated telemetry or history state")
	}
}

func TestPackageManagementPolicySnapshotAndCatalogueIndependence(t *testing.T) {
	t.Parallel()
	options := &Options{AllowProcessControl: true, PackageManagement: packagepolicy.Policy{AllowCatalogue: true}}
	engine, err := New(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	options.PackageManagement.AllowCatalogue = false
	options.PackageManagement.AllowQueries = true
	var discovery *v1.PackageManagementDiscoverResult
	err = engine.Handle(t.Context(), packageManagementDiscoveryRequest(), func(batch *v1.Batch) error {
		discovery = batch.GetPackageManagement().GetDiscover()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if discovery.GetPublicCataloguePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED ||
		discovery.GetOwner() != nil || len(discovery.GetProviders()) != 0 || len(discovery.GetCatalogues()) != 2 {
		t.Fatalf("catalogue authority depended on an owner or caller mutation: %v", discovery)
	}
	for _, snapshot := range discovery.GetCatalogues() {
		if snapshot.GetComplete() || snapshot.GetSnapshotId() != "" || snapshot.GetLastAttemptUnixNano() != 0 {
			t.Fatalf("discovery implicitly refreshed a public source: %v", snapshot)
		}
	}
	request := packageManagementDiscoveryRequest()
	request.PackageManagement.Action = &v1.PackageManagementRequest_RefreshUpdates{
		RefreshUpdates: &v1.PackageUpdatesRefreshRequest{ProviderInstanceId: "exact-provider"},
	}
	err = engine.Handle(t.Context(), request, func(*v1.Batch) error {
		t.Fatal("catalogue or process grant admitted native package queries")
		return nil
	})
	packageManagementStatus(t, err, v1.Code_POLICY_DENIED)
}

func TestPackageManagementRejectsInvalidLaunchAuthority(t *testing.T) {
	t.Parallel()
	for name, policy := range map[string]packagepolicy.Policy{
		"queries without endpoint": {AllowQueries: true},
		"upgrades without queries": {OwnerSocket: "/explicit/owner.sock", AllowUpgrades: true},
		"relative endpoint":        {OwnerSocket: "owner.sock"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			engine, err := New(t.Context(), &Options{PackageManagement: policy})
			if engine != nil {
				_ = engine.Close()
				t.Fatal("invalid package policy constructed a runtime")
			}
			packageManagementStatus(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestPackageManagementStrictRuntimeRequestBoundary(t *testing.T) {
	t.Parallel()
	mutations := map[string]func(*v1.Request){
		"legacy id":          func(q *v1.Request) { q.Id = "legacy" },
		"legacy limit":       func(q *v1.Request) { q.Limit = 1 },
		"legacy cursor":      func(q *v1.Request) { q.Cursor = "legacy" },
		"legacy interval":    func(q *v1.Request) { q.IntervalMs = 1 },
		"legacy fields":      func(q *v1.Request) { q.Fields = []string{"description"} },
		"empty filter":       func(q *v1.Request) { q.Filter = &v1.Filter{} },
		"legacy action":      func(q *v1.Request) { q.Action = &v1.Action{} },
		"history sequence":   func(q *v1.Request) { q.AfterSequence = 1 },
		"history instance":   func(q *v1.Request) { q.InstanceId = "transient" },
		"history generation": func(q *v1.Request) { q.SourceGeneration = "transient" },
		"telemetry probe":    func(q *v1.Request) { q.Probe = "diagnostics" },
		"missing domain":     func(q *v1.Request) { q.PackageManagement = nil },
		"missing action":     func(q *v1.Request) { q.PackageManagement.Action = nil },
		"nil action": func(q *v1.Request) {
			q.PackageManagement.Action = &v1.PackageManagementRequest_Discover{}
		},
		"missing version": func(q *v1.Request) { q.PackageManagement.ContractVersion = 0 },
		"unknown version": func(q *v1.Request) { q.PackageManagement.ContractVersion = 2 },
		"unknown envelope": func(q *v1.Request) {
			q.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown domain": func(q *v1.Request) {
			q.GetPackageManagement().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"unknown action": func(q *v1.Request) {
			q.GetPackageManagement().GetDiscover().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
		},
		"filesystem domain": func(q *v1.Request) { q.Filesystem = &v1.FilesystemRequest{} },
		"service domain":    func(q *v1.Request) { q.ServiceControl = &v1.ServiceControlRequest{} },
		"observation domain": func(q *v1.Request) {
			q.FilesystemObserve = &v1.FilesystemObserveRequest{}
		},
	}
	valid := packageManagementDiscoveryRequest()
	valid.TimeoutMs = 1000
	if err := validate(valid); err != nil {
		t.Fatalf("management deadline rejected: %v", err)
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			request := proto.CloneOf(valid)
			mutate(request)
			packageManagementStatus(t, validate(request), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestPackageManagementCannotEnterOtherRuntimeDomains(t *testing.T) {
	t.Parallel()
	for _, operation := range []v1.Operation{
		v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_EXECUTE,
		v1.Operation_HISTORY, v1.Operation_OPERATION_FILESYSTEM,
		v1.Operation_OPERATION_SERVICE_CONTROL, v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
		v1.Operation_OPERATION_PROCESS_DETAIL,
	} {
		t.Run(operation.String(), func(t *testing.T) {
			t.Parallel()
			request := packageManagementDiscoveryRequest()
			request.Operation, request.Probe = operation, "diagnostics"
			packageManagementStatus(t, validate(request), v1.Code_INVALID_ARGUMENT)
			request.PackageManagement = nil
			request.Probe = packageManagementID
			packageManagementStatus(t, validate(request), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestPackageManagementNeverEntersNativeSnapshotOrJournal(t *testing.T) {
	t.Parallel()
	engine, err := New(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	batch := &v1.Batch{PackageManagement: &v1.PackageManagementResult{
		ContractVersion: 1,
		Result:          &v1.PackageManagementResult_Discover{Discover: &v1.PackageManagementDiscoverResult{}},
	}}
	g := &group{request: &v1.Request{Probe: "malformed-probe"}}
	current := engine.prepareSnapshot(g, batch, time.Now())
	packageManagementStatus(t, current.err, v1.Code_INTERNAL)
	if current.batch != nil || current.state != nil {
		t.Fatal("management payload was copied into retained snapshot state")
	}
	packageManagementStatus(t, engine.publishEvent(t.Context(), g, batch), v1.Code_INTERNAL)
}

func TestPackageManagementReservesEnvelopeBeforeSourceWork(t *testing.T) {
	t.Parallel()
	engine, err := New(t.Context(), &Options{PackageManagement: packagepolicy.Policy{AllowCatalogue: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	request := packageManagementDiscoveryRequest()
	request.PackageManagement.Action = &v1.PackageManagementRequest_RefreshCatalogue{
		RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{
			Source: v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
		},
	}
	ctx := extension.WithResponseBudget(t.Context(), packageManagementEnvelopeBytes)
	err = engine.Handle(ctx, request, func(*v1.Batch) error {
		t.Fatal("insufficient response capacity reached public source work")
		return nil
	})
	packageManagementStatus(t, err, v1.Code_RESOURCE_EXHAUSTED)
}

func TestPackageManagementCloseRevokesObservation(t *testing.T) {
	t.Parallel()
	engine, err := New(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = engine.Close(); err != nil {
		t.Fatal(err)
	}
	err = engine.Handle(context.Background(), packageManagementDiscoveryRequest(), func(*v1.Batch) error {
		t.Fatal("closed runtime admitted package management")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("closed runtime error=%v", err)
	}
}

func TestPackageManagementCannotHideInOpaqueTelemetryFields(t *testing.T) {
	t.Parallel()
	request := &v1.Request{Probe: "diagnostics"}
	request.ProtoReflect().SetUnknown([]byte{0x92, 0x01, 0x00})
	packageManagementStatus(t, validate(request), v1.Code_INVALID_ARGUMENT)

	engine, err := New(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer engine.Close()
	batch := &v1.Batch{}
	batch.ProtoReflect().SetUnknown([]byte{0x8a, 0x01, 0x00})
	g := &group{request: &v1.Request{Probe: "malformed-probe"}}
	current := engine.prepareSnapshot(g, batch, time.Now())
	packageManagementStatus(t, current.err, v1.Code_INTERNAL)
	packageManagementStatus(t, engine.publishEvent(t.Context(), g, batch), v1.Code_INTERNAL)

	request.ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
	if err = validate(request); err != nil {
		t.Fatalf("genuine future telemetry field was rejected: %v", err)
	}
}
