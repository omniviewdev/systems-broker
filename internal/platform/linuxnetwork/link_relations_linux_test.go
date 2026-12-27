//go:build linux

//nolint:testpackage // The child process asserts the probe's decoded records directly.
package linuxnetwork

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const linkRelationsChild = "SYSTEMS_BROKER_LINK_RELATIONS_CHILD"

// TestLinkRelationsInNetworkNamespace builds a bond with a failed member, a VLAN-aware
// bridge and a VLAN in a throwaway user and network namespace, then reads them back
// through the probe. Fixture links are created with ip(8); the probe reads netlink only.
func TestLinkRelationsInNetworkNamespace(t *testing.T) {
	t.Parallel()
	if os.Getenv(linkRelationsChild) == "1" {
		assertLinkRelations(t)
		return
	}
	unshare, unshareErr := exec.LookPath("unshare")
	_, ipErr := exec.LookPath("ip")
	if unshareErr != nil || ipErr != nil {
		t.Skip("unshare and ip are needed to build namespace fixtures")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	const script = `set -e
ip link add d0 type dummy
ip link add d1 type dummy
ip link add bond0 type bond mode active-backup miimon 50
ip link set d0 master bond0
ip link set d1 master bond0
ip link add br0 type bridge vlan_filtering 1 vlan_default_pvid 7
ip link set bond0 master br0
ip link add link bond0 name bond0.42 type vlan id 42
for l in d0 d1 bond0 br0 bond0.42; do ip link set "$l" up; done
sleep 0.3
ip link set d1 carrier off
sleep 0.3
exec "$0" -test.run '^TestLinkRelationsInNetworkNamespace$'`
	cmd := exec.CommandContext(ctx, unshare, "--user", "--map-root-user", "--net", "sh", "-c", script, os.Args[0])
	cmd.Env = append(os.Environ(), linkRelationsChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "unshare failed") || strings.Contains(string(out), "Operation not permitted") {
			t.Skipf("unprivileged user and network namespaces are unavailable: %s", out)
		}
		t.Fatalf("namespace child failed: %v\n%s", err, out)
	}
}

func assertLinkRelations(t *testing.T) {
	t.Helper()
	batch, err := New()[0].Collect(t.Context(), &v1.Request{Probe: "network.interfaces"})
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]*v1.Interface{}
	for _, record := range batch.GetRecords() {
		links[record.GetInterface().GetName()] = record.GetInterface()
	}
	d0, d1, bond, bridge, vlan := links["d0"], links["d1"], links["bond0"], links["br0"], links["bond0.42"]
	if d0 == nil || d1 == nil || bond == nil || bridge == nil || vlan == nil {
		t.Fatalf("fixture links missing: %v", links)
	}
	for name, ok := range map[string]bool{
		"bond master": bond.GetLinkKind() == "bond" && bond.GetBond().GetMode() == v1.BondMode_BOND_MODE_ACTIVE_BACKUP &&
			bond.GetBond().GetActiveMemberIndex() == d0.GetIndex() && bond.GetBond().GetMiiMonitorMs() == 50,
		"active member": d0.GetMasterIndex() == bond.GetIndex() && d0.GetMemberKind() == "bond" &&
			d0.GetBondMember().GetState() == v1.BondMemberState_BOND_MEMBER_STATE_ACTIVE &&
			d0.GetBondMember().GetLink() == v1.BondMemberLink_BOND_MEMBER_LINK_UP && d0.GetCarrier(),
		"failed member": d1.GetBondMember().GetLink() == v1.BondMemberLink_BOND_MEMBER_LINK_DOWN &&
			d1.GetBondMember().GetLinkFailures() != 0 && !d1.GetCarrier() && d1.GetCarrierChanges() != 0 &&
			d1.GetCarrierDownCount() != 0,
		"bridge port": bond.GetMasterIndex() == bridge.GetIndex() && bond.GetMemberKind() == "bridge" &&
			bond.GetBridgePort().GetState() != v1.BridgePortState_BRIDGE_PORT_STATE_UNSPECIFIED,
		"bridge": bridge.GetLinkKind() == "bridge" && bridge.GetBridge().GetVlanFiltering() &&
			bridge.GetBridge().GetDefaultPvid() == 7 && !bridge.GetBridge().GetStpEnabled(),
		"vlan": vlan.GetVlan().GetId() == 42 && vlan.GetVlan().GetProtocol() == "802.1Q" &&
			vlan.GetParentIndex() == bond.GetIndex(),
		"dummy counters": d0.GetErrors() != nil && d0.ParentIndex == nil && d0.GetLinkKind() == "dummy",
	} {
		if !ok {
			t.Errorf("%s: %v", name, links)
		}
	}
}
