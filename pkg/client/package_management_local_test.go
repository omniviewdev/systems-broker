package client_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

func TestLocalPackageAuthorityUsesOwnedBoundedArguments(t *testing.T) {
	t.Parallel()
	const owner = "/tmp/package owner '\";$(exit 88);${HOME};`exit 89`.sock"
	for _, test := range []struct {
		name   string
		policy packagecontrol.Policy
	}{
		{"zero", packagecontrol.Policy{}},
		{"catalogue only", packagecontrol.Policy{AllowCatalogue: true}},
		{"owner only", packagecontrol.Policy{OwnerSocket: owner}},
		{"owner and catalogue", packagecontrol.Policy{OwnerSocket: owner, AllowCatalogue: true}},
		{"native queries", packagecontrol.Policy{OwnerSocket: owner, AllowQueries: true}},
		{"queries and catalogue", packagecontrol.Policy{OwnerSocket: owner, AllowCatalogue: true, AllowQueries: true}},
		{"native upgrades", packagecontrol.Policy{OwnerSocket: owner, AllowQueries: true, AllowUpgrades: true}},
		{"all explicit grants", packagecontrol.Policy{OwnerSocket: owner, AllowCatalogue: true, AllowQueries: true, AllowUpgrades: true}},
		{"owner path byte ceiling", packagecontrol.Policy{OwnerSocket: "/" + strings.Repeat("s", 102)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			options := localManagementTestOptions(true, true)
			options.PackageManagement = test.policy
			sdk, err := client.Local(t.Context(), executable, &options)
			if err != nil {
				t.Fatalf("local package policy argv handshake: %v", err)
			}
			t.Cleanup(func() { _ = sdk.Close() })
			if options.PackageManagement != test.policy {
				t.Fatal("Local mutated caller package authority")
			}
			options.PackageManagement = packagecontrol.Policy{OwnerSocket: "/caller-mutated", AllowCatalogue: true}
			requireLocalPackagePolicySnapshot(t, sdk, test.policy)
			requireLocalManagementAuthority(t, sdk, true, true)
		})
	}
}

func requireLocalPackagePolicySnapshot(t *testing.T, sdk *client.Client, policy packagecontrol.Policy) {
	t.Helper()
	batch, err := sdk.Call(t.Context(), &v1.Request{Probe: "launch.package-authority"})
	if err != nil || len(batch.GetMetadata().GetLimitations()) != 1 {
		t.Fatalf("local package authority snapshot = %v, %v", batch, err)
	}
	encoded := batch.GetMetadata().GetLimitations()[0]
	got, err := packagecontrol.DecodePolicy(encoded)
	if err != nil || got != policy {
		t.Fatalf("launched package authority changed: %v, %v; want %v", got, err, policy)
	}
	want, err := packagecontrol.EncodePolicy(policy)
	if err != nil || encoded != want || len(encoded) > 4096 {
		t.Fatal("local argv did not contain exact bounded policy snapshot")
	}
}

func TestLocalRejectsInvalidPackagePolicyBeforeProcessStart(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		policy packagecontrol.Policy
	}{
		{"relative owner", packagecontrol.Policy{OwnerSocket: "relative-owner.sock"}},
		{"overlong owner", packagecontrol.Policy{OwnerSocket: "/" + strings.Repeat("s", 103)}},
		{"control owner", packagecontrol.Policy{OwnerSocket: "/tmp/owner\n.sock"}},
		{"nul owner", packagecontrol.Policy{OwnerSocket: "/tmp/owner\x00.sock"}},
		{"invalid UTF8 owner", packagecontrol.Policy{OwnerSocket: "/tmp/owner\xff.sock"}},
		{"queries without owner", packagecontrol.Policy{AllowQueries: true}},
		{"upgrades without owner", packagecontrol.Policy{AllowQueries: true, AllowUpgrades: true}},
		{"upgrades without queries", packagecontrol.Policy{OwnerSocket: "/tmp/owner.sock", AllowUpgrades: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := client.LocalOptions{PackageManagement: test.policy}
			_, err := client.Local(t.Context(), "/nonexistent-broker", &options)
			if !errors.Is(err, os.ErrInvalid) || options.PackageManagement != test.policy {
				t.Fatalf("invalid package policy reached process start or mutated caller: %v", err)
			}
		})
	}
}

func TestLocalRejectsMissingOptionsBeforeProcessStart(t *testing.T) {
	t.Parallel()
	_, err := client.Local(t.Context(), "/nonexistent-broker", nil)
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("missing local authority options reached process start: %v", err)
	}
}
