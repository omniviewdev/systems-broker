//go:build unix

package sshconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// TestVendorSystemConfigurationReplacesAnAbsentOne follows openSUSE's
// OpenSSH, which reads /usr/etc/ssh/ssh_config when /etc/ssh/ssh_config is
// absent, as "ssh -G -v" shows on Tumbleweed.
func TestVendorSystemConfigurationReplacesAnAbsentOne(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	primary, vendor := filepath.Join(directory, "etc"), filepath.Join(directory, "usr-etc")
	if got := systemConfigPathIn(primary, vendor); got != primary {
		t.Fatalf("with neither file: %s", got)
	}
	if err := os.WriteFile(vendor, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := systemConfigPathIn(primary, vendor); got != vendor {
		t.Fatalf("an absent system file did not fall back to the vendor file: %s", got)
	}
	if err := os.WriteFile(primary, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := systemConfigPathIn(primary, vendor); got != primary {
		t.Fatalf("the vendor file replaced an existing system file: %s", got)
	}
}
