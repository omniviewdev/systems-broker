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
