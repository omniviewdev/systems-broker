package client_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const localPolicyTestPath = "/tmp/fs root '\";$(exit 88);${HOME};\n`exit 89`"

const localLogCleanupFileEnv = "BROKER_TEST_LOCAL_LOG_CLEANUP"

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--stdio" {
		os.Exit(serveLocalPolicyTestProcess())
	}
	os.Exit(m.Run())
}

type localPolicyTestStdio struct{}

func (localPolicyTestStdio) Read(data []byte) (int, error)  { return os.Stdin.Read(data) }
func (localPolicyTestStdio) Write(data []byte) (int, error) { return os.Stdout.Write(data) }
func (localPolicyTestStdio) Close() error {
	return errors.Join(os.Stdin.Close(), os.Stdout.Close())
}

type localPolicyTestAuthority struct {
	roots            []filesystem.RootGrant
	grants           []servicecontrol.Grant
	packagePolicy    packagecontrol.Policy
	processControl   bool
	processDetail    bool
	processInventory bool
	logs             bool
	deviceDetails    bool
	driveTopology    bool
	enclosureQueries bool
}

func serveLocalPolicyTestProcess() int {
	authority, err := parseLocalPolicyTestAuthority(os.Args[2:])
	if err != nil {
		return 1
	}
	_ = protocol.Serve(
		context.Background(),
		localPolicyTestStdio{},
		protocol.Options{InstanceID: testInstance},
		authority.handle,
	)
	if path := os.Getenv(localLogCleanupFileEnv); authority.logs && path != "" {
		// Native readers can still be reaping when the transport finishes.
		time.Sleep(20 * time.Millisecond)
		if writeFileErr := os.WriteFile(path, []byte("reaped"), 0o600); writeFileErr != nil {
			return 1
		}
	}
	return 0
}

func parseLocalPolicyTestAuthority(args []string) (localPolicyTestAuthority, error) {
	var authority localPolicyTestAuthority
	args, err := authority.parsePolicies(args)
	if err != nil {
		return authority, err
	}
	// The switches follow the policies, each at most once and in this order.
	for _, option := range []struct {
		name  string
		field *bool
	}{
		{"--allow-process-control", &authority.processControl},
		{"--allow-process-detail", &authority.processDetail},
		{"--allow-process-inventory", &authority.processInventory},
		{"--allow-logs", &authority.logs},
		{"--allow-device-details", &authority.deviceDetails},
		{"--allow-drive-topology", &authority.driveTopology},
		{"--allow-enclosure-queries", &authority.enclosureQueries},
	} {
		if len(args) > 0 && args[0] == option.name {
			*option.field = true
			args = args[1:]
		}
	}
	if len(args) != 0 {
		return authority, os.ErrInvalid
	}
	return authority, nil
}

// parsePolicies consumes the optional encoded policy flags, each at most once and in this order.
func (a *localPolicyTestAuthority) parsePolicies(args []string) ([]string, error) {
	var err error
	if len(args) >= 2 && args[0] == "--filesystem-policy" {
		a.roots, err = filesystem.DecodePolicy(args[1])
		if err != nil || len(a.roots) != 1 || a.roots[0] != (filesystem.RootGrant{
			ID: "selected", Path: localPolicyTestPath, ReadContent: true,
		}) {
			return args, os.ErrInvalid
		}
		args = args[2:]
	}
	if len(args) >= 2 && args[0] == "--service-control-policy" {
		a.grants, err = servicecontrol.DecodePolicy(args[1])
		if err != nil || len(a.grants) == 0 {
			return args, os.ErrInvalid
		}
		args = args[2:]
	}
	if len(args) >= 2 && args[0] == "--package-policy" {
		a.packagePolicy, err = packagecontrol.DecodePolicy(args[1])
		if err != nil || a.packagePolicy == (packagecontrol.Policy{}) {
			return args, os.ErrInvalid
		}
		args = args[2:]
	}
	return args, nil
}

func (a *localPolicyTestAuthority) handle(
	_ context.Context,
	request *v1.Request,
	emit func(*v1.Batch) error,
) error {
	switch {
	case request.GetOperation() == v1.Operation_OPERATION_FILESYSTEM && request.GetFilesystem().GetRoots() != nil:
		result := filesystemTestRoots()
		if len(a.roots) == 0 {
			result.Roots = nil
		}
		return emit(&v1.Batch{Filesystem: &v1.FilesystemResult{Result: &v1.FilesystemResult_Roots{Roots: result}}})
	case request.GetOperation() == v1.Operation_OPERATION_SERVICE_CONTROL && request.GetServiceControl().GetInspect() != nil:
		result := a.inspect(request.GetServiceControl().GetInspect())
		return emit(
			&v1.Batch{
				ServiceControl: &v1.ServiceControlResult{Result: &v1.ServiceControlResult_Inspect{Inspect: result}},
			},
		)
	case request.GetProbe() == "launch.authority":
		result := &v1.Batch{Metadata: &v1.Metadata{}}
		if a.processControl {
			result.Metadata.Limitations = []string{"process-control-enabled"}
		}
		return emit(result)
	case request.GetProbe() == "launch.device-authority":
		result := &v1.Batch{Metadata: &v1.Metadata{}}
		if a.deviceDetails {
			result.Metadata.Limitations = append(result.Metadata.Limitations, "device-details")
		}
		if a.driveTopology {
			result.Metadata.Limitations = append(result.Metadata.Limitations, "drive-topology")
		}
		if a.enclosureQueries {
			result.Metadata.Limitations = append(result.Metadata.Limitations, "enclosure-queries")
		}
		return emit(result)
	case request.GetProbe() == "launch.package-authority":
		encoded, err := packagecontrol.EncodePolicy(a.packagePolicy)
		if err != nil {
			return err
		}
		return emit(&v1.Batch{Metadata: &v1.Metadata{Limitations: []string{encoded}}})
	case request.GetOperation() == v1.Operation_OPERATION_PROCESS_DETAIL:
		if !a.processDetail {
			return &protocol.Error{Code: v1.Code_POLICY_DENIED, Message: "process detail disabled"}
		}
		return emit(detailFixtureBatch(request.GetProcessDetail().GetRef()))
	case request.GetOperation() == v1.Operation_OPERATION_PROCESS_INVENTORY:
		if !a.processInventory {
			return &protocol.Error{Code: v1.Code_POLICY_DENIED, Message: "process inventory disabled"}
		}
		inventory := request.GetProcessInventory()
		return emit(inventoryFixtureBatch(inventory.GetRef(), inventory.GetSection()))
	default:
		return &protocol.Error{Code: v1.Code_INVALID_ARGUMENT, Message: "unexpected launch fixture request"}
	}
}

func (a *localPolicyTestAuthority) inspect(request *v1.ServiceControlInspectRequest) *v1.ServiceControlInspectResult {
	result := &v1.ServiceControlInspectResult{Reference: serviceControlTestRef()}
	result.Reference.Unit = request.GetUnit()
	for _, grant := range a.grants {
		if grant.Manager != request.GetManager() || grant.Scope != request.GetScope() ||
			!slices.Contains(grant.Units, request.GetUnit()) {
			continue
		}
		result.AllowedActions = append(result.AllowedActions, grant.Actions...)
	}
	return result
}

func TestLocalFilesystemPolicyUsesOwnedNativeArguments(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options := client.LocalOptions{FilesystemRoots: []filesystem.RootGrant{{
		ID: "selected", Path: localPolicyTestPath, ReadContent: true,
	}}}
	sdk, err := client.Local(t.Context(), executable, &options)
	if err != nil {
		t.Fatalf("local broker policy argv handshake: %v", err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	options.FilesystemRoots[0] = filesystem.RootGrant{ID: "changed", Path: "/changed"}
	roots, err := sdk.FilesystemRoots(t.Context())
	if err != nil || len(roots.GetRoots()) != 1 || roots.GetRoots()[0].GetReference().GetId() != "selected" ||
		!roots.GetRoots()[0].GetContentReadAllowed() {
		t.Fatalf("launch policy changed after caller mutation: %v, %v", roots, err)
	}
}

func TestLocalFilesystemPolicyEmptyMeansNoRoots(t *testing.T) {
	t.Parallel()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	sdk, err := client.Local(t.Context(), executable, &client.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdk.Close() })
	roots, err := sdk.FilesystemRoots(t.Context())
	if err != nil || len(roots.GetRoots()) != 0 {
		t.Fatalf("empty launch policy granted roots: %v, %v", roots, err)
	}
}

func TestNativeLogLocalCloseWaitsForBrokerCleanup(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix native log subprocesses")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"close", "cancel"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cleanup")
			t.Setenv(localLogCleanupFileEnv, path)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sdk, localErr := client.Local(ctx, executable, &client.LocalOptions{AllowLogs: true})
			if localErr != nil {
				t.Fatal(localErr)
			}
			if name == "cancel" {
				cancel()
			}
			if closeErr := sdk.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if data, readFileErr := os.ReadFile(path); readFileErr != nil || string(data) != "reaped" {
				t.Fatalf("client returned before local broker cleanup: %q, %v", data, readFileErr)
			}
		})
	}
}

func TestLocalRejectsInvalidPolicyBeforeProcessStart(t *testing.T) {
	t.Parallel()
	_, err := client.Local(t.Context(), "/nonexistent-broker", &client.LocalOptions{
		FilesystemRoots: []filesystem.RootGrant{{ID: "../invalid", Path: "/selected"}},
	})
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid root policy reached subprocess launch: %v", err)
	}
}

func TestLocalServiceAndProcessAuthorityStayIndependent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		granted bool
		process bool
	}{
		{"empty", false, false},
		{"services-only", true, false},
		{"process-only", false, true},
		{"services-and-process", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			options := localManagementTestOptions(test.granted, test.process)
			sdk, err := client.Local(t.Context(), executable, &options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sdk.Close() })
			options.AllowProcessControl = !test.process
			if test.granted {
				options.ServiceGrants[0].Units[0] = "changed.service"
				options.ServiceGrants[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
				options.ServiceGrants[0].Actions = append(
					options.ServiceGrants[0].Actions,
					v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START,
				)
			}
			requireLocalManagementAuthority(t, sdk, test.granted, test.process)
		})
	}
}

func localManagementTestOptions(granted, process bool) client.LocalOptions {
	options := client.LocalOptions{AllowProcessControl: process}
	if granted {
		options.FilesystemRoots = []filesystem.RootGrant{{ID: "selected", Path: localPolicyTestPath, ReadContent: true}}
		options.ServiceGrants = []servicecontrol.Grant{{
			Manager: "systemd", Scope: "system", Units: []string{"example.service"},
			Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART},
		}}
	}
	return options
}

func requireLocalManagementAuthority(t *testing.T, sdk *client.Client, granted, process bool) {
	t.Helper()
	inspection, err := sdk.ServiceInspect(t.Context(), serviceControlTestInspectRequest())
	if err != nil {
		t.Fatal(err)
	}
	var want []v1.ServiceControlAction
	if granted {
		want = []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART}
	}
	if !slices.Equal(inspection.GetAllowedActions(), want) {
		t.Fatalf("caller mutation changed launched service authority: %v", inspection.GetAllowedActions())
	}
	batch, err := sdk.Call(t.Context(), &v1.Request{Probe: "launch.authority"})
	if err != nil || (len(batch.GetMetadata().GetLimitations()) != 0) != process {
		t.Fatalf("process authority did not follow explicit launch option: %v, %v", batch, err)
	}
}

func TestLocalDeviceAuthorityIsExplicitAndIndependent(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		options client.LocalOptions
		want    []string
	}{
		{"default-off", client.LocalOptions{}, nil},
		{"device-details", client.LocalOptions{AllowDeviceDetails: true}, []string{"device-details"}},
		{"drive-topology", client.LocalOptions{AllowDriveTopology: true}, []string{"drive-topology"}},
		{"both", client.LocalOptions{AllowDeviceDetails: true, AllowDriveTopology: true},
			[]string{"device-details", "drive-topology"}},
		{"enclosure-queries", client.LocalOptions{AllowDriveTopology: true, AllowEnclosureQueries: true},
			[]string{"drive-topology", "enclosure-queries"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			sdk, err := client.Local(t.Context(), executable, &test.options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = sdk.Close() })
			batch, err := sdk.Call(t.Context(), &v1.Request{Probe: "launch.device-authority"})
			if err != nil || !slices.Equal(batch.GetMetadata().GetLimitations(), test.want) {
				t.Fatalf("device authority did not follow explicit launch options: %v, %v", batch, err)
			}
		})
	}
}

func TestLocalEnclosureQueriesRequireDriveTopology(t *testing.T) {
	t.Parallel()
	_, err := client.Local(t.Context(), "/nonexistent-broker", &client.LocalOptions{AllowEnclosureQueries: true})
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("enclosure queries without drive topology reached subprocess launch: %v", err)
	}
}

func TestLocalRejectsInvalidServicePolicyBeforeProcessStart(t *testing.T) {
	t.Parallel()
	_, err := client.Local(t.Context(), "/nonexistent-broker", &client.LocalOptions{
		ServiceGrants: []servicecontrol.Grant{{Manager: "systemd", Scope: "system", Units: []string{"*.service"}}},
	})
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("invalid service policy reached subprocess launch: %v", err)
	}
}
