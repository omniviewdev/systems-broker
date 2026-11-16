//go:build darwin || linux

package packagecontrol

import (
	"context"
	"crypto/rand"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicpolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func facadeOwnerSocket(
	t *testing.T,
	handler func(context.Context, *v1.Request, func(*v1.Batch) error) error,
) (string, *atomic.Int64) {
	t.Helper()
	if os.Getuid() <= 0 || os.Getuid() != os.Geteuid() {
		t.Skip("package owner transport requires the same non-root real and effective UID")
	}
	// Keep the native Unix path short and canonical, including worker path reserve.
	directory := filepath.Join("/tmp", "broker-pm-"+rand.Text())
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	directory, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(directory, "o")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	accepted := new(atomic.Int64)
	var connections sync.WaitGroup
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			connection, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			accepted.Add(1)
			connections.Go(func() {
				_ = protocol.Serve(ctx, connection, protocol.Options{InstanceID: "owner-listener"}, handler)
			})
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		<-finished
		connections.Wait()
	})
	return socket, accepted
}

func facadeDiscoveryBatch(discovery *v1.PackageManagementDiscoverResult) *v1.Batch {
	return &v1.Batch{PackageManagement: &v1.PackageManagementResult{
		ContractVersion: 1,
		Result:          &v1.PackageManagementResult_Discover{Discover: proto.CloneOf(discovery)},
	}}
}

func facadeJobsRequest() *v1.PackageManagementRequest {
	return &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_ListJobs{ListJobs: &v1.PackageJobsListRequest{
			OwnerId: "owner", StoreEpoch: "epoch", PageSize: 10,
		}},
	}
}

func TestFacadeOwnerProxyReadOnlyJobsNeedOnlyExplicitEndpoint(t *testing.T) {
	t.Parallel()
	discovery := facadeDiscovery()
	var discoverCalls, listCalls, forbiddenCalls atomic.Int64
	socket, accepted := facadeOwnerSocket(t, func(
		_ context.Context, request *v1.Request, emit func(*v1.Batch) error,
	) error {
		switch {
		case request.GetPackageManagement().GetDiscover() != nil:
			discoverCalls.Add(1)
			return emit(facadeDiscoveryBatch(discovery))
		case request.GetPackageManagement().GetListJobs() != nil:
			listCalls.Add(1)
			return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result: &v1.PackageManagementResult_ListJobs{
					ListJobs: &v1.PackageJobsPage{Owner: facadeOwner()},
				},
			}})
		default:
			forbiddenCalls.Add(1)
			return extension.Status(v1.Code_INTERNAL, "unexpected owner operation")
		}
	})
	service, err := New(t.Context(), publicpolicy.Policy{OwnerSocket: socket}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if accepted.Load() != 0 {
		t.Fatal("facade constructor contacted the owner")
	}
	result, err := service.Handle(t.Context(), ownerDiscoveryRequest(), maxResultBytes)
	if err != nil {
		t.Fatal(err)
	}
	provider := result.GetDiscover().GetProviders()[0]
	if result.GetDiscover().GetOwner().GetOwnerId() != "owner" || policyAllowed(provider.GetQueryPolicy()) ||
		policyAllowed(provider.GetFormulaUpgradePolicy()) || len(provider.GetRoles()) != 2 {
		t.Fatalf("discovery did not independently intersect broker policy: %v", result)
	}
	result, err = service.Handle(t.Context(), facadeJobsRequest(), maxResultBytes)
	if err != nil {
		t.Fatalf("read-only durable job lookup inherited execution grants: %v", err)
	}
	if result.GetListJobs() == nil || discoverCalls.Load() != 2 || listCalls.Load() != 1 ||
		forbiddenCalls.Load() != 0 || accepted.Load() != 2 {
		t.Fatalf("proxy did not use bounded normal SDK requests: discoveries=%d lists=%d connections=%d",
			discoverCalls.Load(), listCalls.Load(), accepted.Load())
	}
	if !policyAllowed(discovery.GetProviders()[0].GetQueryPolicy()) {
		t.Fatal("proxy intersection mutated the owner's immutable result")
	}
}

func TestFacadeBrokerDenialNeverConnectsToOwner(t *testing.T) {
	t.Parallel()
	socket, accepted := facadeOwnerSocket(t, func(context.Context, *v1.Request, func(*v1.Batch) error) error {
		return extension.Status(v1.Code_INTERNAL, "denied request reached owner")
	})
	service, err := New(t.Context(), publicpolicy.Policy{OwnerSocket: socket}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	_, err = service.Handle(t.Context(), facadeRefreshRequest(), maxResultBytes)
	facadeStatus(t, err, v1.Code_POLICY_DENIED)
	if accepted.Load() != 0 {
		t.Fatal("broker-denied native query established an owner connection")
	}
}

func TestFacadeOwnerDenialAndUnknownProviderNeverForwardQuery(t *testing.T) {
	t.Parallel()
	var forwarded atomic.Int64
	discovery := facadeDiscovery()
	discovery.Providers[0].QueryPolicy = &v1.PackagePolicy{
		Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED, Reason: "Owner query grant is absent",
	}
	socket, _ := facadeOwnerSocket(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetPackageManagement().GetDiscover() != nil {
			return emit(facadeDiscoveryBatch(discovery))
		}
		forwarded.Add(1)
		return extension.Status(v1.Code_INTERNAL, "query bypassed owner policy")
	})
	service, err := New(t.Context(), publicpolicy.Policy{OwnerSocket: socket, AllowQueries: true}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	_, err = service.Handle(t.Context(), facadeRefreshRequest(), maxResultBytes)
	facadeStatus(t, err, v1.Code_POLICY_DENIED)
	unknown := facadeRefreshRequest()
	unknown.GetRefreshUpdates().ProviderInstanceId = "not-enrolled"
	_, err = service.Handle(t.Context(), unknown, maxResultBytes)
	facadeStatus(t, err, v1.Code_NOT_FOUND)
	if forwarded.Load() != 0 {
		t.Fatal("non-intersected native query reached the owner")
	}
}

func TestFacadeReplacementStoreFailsBeforeReadOnlyForwarding(t *testing.T) {
	t.Parallel()
	var replaced atomic.Bool
	var forwarded atomic.Int64
	socket, _ := facadeOwnerSocket(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetPackageManagement().GetDiscover() != nil {
			discovery := facadeDiscovery()
			if replaced.Load() {
				discovery.Owner.StoreEpoch = "replacement-epoch"
				discovery.Providers[0].Identity.Owner.StoreEpoch = "replacement-epoch"
			}
			return emit(facadeDiscoveryBatch(discovery))
		}
		forwarded.Add(1)
		return extension.Status(v1.Code_INTERNAL, "replacement store received a bound request")
	})
	service, err := New(t.Context(), publicpolicy.Policy{OwnerSocket: socket}, "broker-session")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if _, err = service.Handle(t.Context(), ownerDiscoveryRequest(), maxResultBytes); err != nil {
		t.Fatal(err)
	}
	replaced.Store(true)
	_, err = service.Handle(t.Context(), facadeJobsRequest(), maxResultBytes)
	facadeStatus(t, err, v1.Code_STALE_IDENTITY)
	if forwarded.Load() != 0 {
		t.Fatal("pinned owner/store identity was replaced")
	}
}
