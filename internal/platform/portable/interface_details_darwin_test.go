//go:build darwin

package portable //nolint:testpackage // Private link-kind classification needs native fixtures.

import (
	"net"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDarwinNativeLinkKind(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		link       uint8
		flags      int32
		configured string
		want       v1.InterfaceKind
	}{
		{"wifi with generic link type", unix.IFT_ETHER, unix.IFF_UP, "IEEE80211", v1.InterfaceKind_INTERFACE_KIND_WIFI},
		{"verified ethernet", unix.IFT_ETHER, 0, "Ethernet", v1.InterfaceKind_INTERFACE_KIND_ETHERNET},
		{"generic ethernet link alone", unix.IFT_ETHER, 0, "", v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED},
		{"untypeable link", unix.IFT_L2VLAN, 0, "Ethernet", v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED},
		{"loopback flag", unix.IFT_OTHER, unix.IFF_LOOPBACK, "", v1.InterfaceKind_INTERFACE_KIND_LOOPBACK},
		{"bridge link", unix.IFT_BRIDGE, 0, "", v1.InterfaceKind_INTERFACE_KIND_BRIDGE},
		{"native tunnel type", unix.IFT_GIF, 0, "", v1.InterfaceKind_INTERFACE_KIND_TUNNEL},
		{"native virtual point to point", unix.IFT_OTHER, unix.IFF_POINTOPOINT, "", v1.InterfaceKind_INTERFACE_KIND_TUNNEL},
		{"unknown point to point transport", unix.IFT_PTPSERIAL, unix.IFF_POINTOPOINT, "", v1.InterfaceKind_INTERFACE_KIND_UNSPECIFIED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got := nativeLinkKind(test.link, test.flags, configurationLinkKind(test.configured)); got != test.want {
				t.Errorf("classified as %v, want %v", got, test.want)
			}
		})
	}
}

// nativeLoopback returns the host's loopback interface.
func nativeLoopback(t *testing.T) net.Interface {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range interfaces {
		if i.Flags&net.FlagLoopback != 0 {
			return i
		}
	}
	t.Fatal("macOS did not expose a native loopback interface")
	return net.Interface{}
}

// classifiedInterfaces collects the native interface details and maps each
// interface name to its kind, checking the loopback identity on the way.
func classifiedInterfaces(t *testing.T, loopback net.Interface) map[string]v1.InterfaceKind {
	t.Helper()
	b, err := InterfaceDetails().Collect(t.Context(), &v1.Request{})
	if err != nil {
		t.Fatal("native classification failed", err)
	}
	if b.GetMetadata().GetNamespace() != "host" || b.GetMetadata().GetBootId() == "" {
		t.Fatal("native classification did not name its host namespace and boot")
	}
	classified := make(map[string]v1.InterfaceKind, len(b.GetRecords()))
	for _, row := range b.GetRecords() {
		d := row.GetInterfaceDetails()
		if d == nil || d.GetIndex() == 0 || d.GetName() == "" {
			t.Fatal("native classification emitted data outside the projected link contract")
		}
		classified[d.GetName()] = d.GetKind()
		if d.GetIndex() == uint32(loopback.Index) &&
			(d.GetName() != loopback.Name || d.GetKind() != v1.InterfaceKind_INTERFACE_KIND_LOOPBACK) {
			t.Fatal("native loopback did not match the routing interface identity")
		}
	}
	return classified
}

func TestDarwinNativeInterfaceDetails(t *testing.T) {
	t.Parallel()
	loopback := nativeLoopback(t)
	classified := classifiedInterfaces(t, loopback)
	if classified[loopback.Name] != v1.InterfaceKind_INTERFACE_KIND_LOOPBACK {
		t.Fatal("native loopback classification is missing")
	}
	m := &v1.Metadata{}
	for name, kind := range darwinConfigurationKinds(t.Context(), m) {
		if kind == v1.InterfaceKind_INTERFACE_KIND_WIFI && classified[name] != kind {
			t.Fatal("native Wi-Fi was missing or misclassified as Ethernet")
		}
	}
}
