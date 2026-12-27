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
	if got := systemSourceIn(primary, vendor).path; got != primary {
		t.Fatalf("with neither file: %s", got)
	}
	if err := os.WriteFile(vendor, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := systemSourceIn(primary, vendor).path; got != vendor {
		t.Fatalf("an absent system file did not fall back to the vendor file: %s", got)
	}
	// "ssh -G -v" on Tumbleweed reads the vendor file when /etc/ssh/ssh_config
	// is a dangling symlink: the check follows links, as stat does.
	if err := os.Symlink(filepath.Join(directory, "missing"), primary); err != nil {
		t.Fatal(err)
	}
	if got := systemSourceIn(primary, vendor).path; got != vendor {
		t.Fatalf("a dangling symlink hid the vendor file: %s", got)
	}
	if err := os.Remove(primary); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(primary, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := systemSourceIn(primary, vendor).path; got != primary {
		t.Fatalf("the vendor file replaced an existing system file: %s", got)
	}
}

// TestVendorSystemConfigurationIncludesRelativeToTheSystemDirectory follows
// "ssh -G -v" on Tumbleweed: a relative Include in /usr/etc/ssh/ssh_config
// reads /etc/ssh/<name>, not /usr/etc/ssh/<name>.
func TestVendorSystemConfigurationIncludesRelativeToTheSystemDirectory(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	systemDirectory, vendorDirectory := filepath.Join(directory, "etc"), filepath.Join(directory, "usr-etc")
	userPath := filepath.Join(directory, "config")
	files := map[string]string{
		userPath: "Host prod\n HostName db.example.com\n",
		filepath.Join(vendorDirectory, "ssh_config"): "Include rel.conf\n",
		filepath.Join(vendorDirectory, "rel.conf"):   "Port 2302\n",
		filepath.Join(systemDirectory, "rel.conf"):   "Port 2301\n",
	}
	for _, folder := range []string{systemDirectory, vendorDirectory} {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	system := systemSourceIn(filepath.Join(systemDirectory, "ssh_config"), filepath.Join(vendorDirectory, "ssh_config"))
	target, err := resolveAlias(t.Context(), []configSource{{path: userPath}, system}, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if target.Port != 2301 {
		t.Fatalf("relative Include of the vendor file gave port %d; ssh -G gives 2301", target.Port)
	}
}
