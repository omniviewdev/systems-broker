//go:build linux

package linuxnetwork

import (
	"os"
	"path/filepath"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestLinuxLinkSpeedRequiresUsableDeviceEvidence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	backing := t.TempDir()
	for _, tc := range []struct {
		name, state, index, speed string
		physical                  bool
		want                      uint64
	}{
		{name: "eth0", state: "up", index: "2\n", speed: "2500\n", physical: true, want: 2_500_000_000},
		{name: "eth1", state: "up", index: "2", speed: "-1", physical: true},
		{name: "eth2", state: "up", index: "2", speed: "4294967295", physical: true},
		{name: "eth3", state: "up", index: "3", speed: "1000", physical: true},
		{name: "eth4", state: "down", index: "2", speed: "1000", physical: true},
		{name: "eth5", state: "up", index: "2", speed: "0", physical: true},
		{name: "lo", state: "", index: "2", speed: "1000"},
		{name: "veth", state: "up", index: "2", speed: "10000"},
	} {
		path := filepath.Join(root, tc.name)
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		if tc.physical {
			if err := os.Symlink(backing, filepath.Join(path, "device")); err != nil {
				t.Fatal(err)
			}
		}
		for attr, value := range map[string]string{"ifindex": tc.index, "speed": tc.speed} {
			if err := os.WriteFile(filepath.Join(path, attr), []byte(value), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got := linuxLinkSpeed(root, &v1.Interface{Name: tc.name, Index: 2, LinkState: new(tc.state)})
		if tc.want == 0 && got != nil || tc.want != 0 && (got == nil || *got != tc.want) {
			t.Fatalf("%s: speed %v, want %d or no value for zero", tc.name, got, tc.want)
		}
	}
}

// Duplex is negotiated with the link, so it can only change with a carrier change.
// Reading it again costs one more driver call (ethtool get_link_ksettings) per poll.
func TestDuplexIsReadAgainOnlyAfterCarrierChange(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "eno1")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(path, "device")); err != nil {
		t.Fatal(err)
	}
	write := func(attr, value string) {
		if err := os.WriteFile(filepath.Join(path, attr), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("ifindex", "2\n")
	write("speed", "1000\n")
	write("duplex", "full\n")
	cache := newDuplexCache()
	link := func(changes *uint32) *v1.Interface {
		return &v1.Interface{Name: "eno1", Index: 2, LinkState: new("up"), CarrierChanges: changes}
	}
	read := func(l *v1.Interface) v1.InterfaceDuplex {
		speed, duplex := linuxLinkProperties(root, l, cache)
		if speed == nil || *speed != 1_000_000_000 {
			t.Fatalf("speed %v", speed)
		}
		return duplex
	}
	if got := read(link(new(uint32(2)))); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_FULL {
		t.Fatalf("first read: %v", got)
	}
	write("duplex", "half\n")
	if got := read(link(new(uint32(2)))); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_FULL {
		t.Fatalf("duplex was read again without a carrier change: %v", got)
	}
	if got := read(link(new(uint32(4)))); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_HALF {
		t.Fatalf("carrier change must refresh duplex: %v", got)
	}
	write("duplex", "full\n")
	if got := read(link(nil)); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_FULL {
		t.Fatalf("without a carrier counter duplex is read each time: %v", got)
	}
}

// A duplex the driver does not know yet, or a failed read, must be read again on the
// next poll rather than kept until the next carrier change.
func TestUnknownDuplexIsNotCached(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "eno1")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(path, "device")); err != nil {
		t.Fatal(err)
	}
	for attr, value := range map[string]string{"ifindex": "2\n", "speed": "1000\n", "duplex": "unknown\n"} {
		if err := os.WriteFile(filepath.Join(path, attr), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache := newDuplexCache()
	link := &v1.Interface{Name: "eno1", Index: 2, LinkState: new("up"), CarrierChanges: new(uint32(2))}
	if _, got := linuxLinkProperties(root, link, cache); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_UNSPECIFIED {
		t.Fatalf("unknown duplex: %v", got)
	}
	if err := os.WriteFile(filepath.Join(path, "duplex"), []byte("full\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, got := linuxLinkProperties(root, link, cache); got != v1.InterfaceDuplex_INTERFACE_DUPLEX_FULL {
		t.Fatalf("an unknown duplex was cached: %v", got)
	}
}
