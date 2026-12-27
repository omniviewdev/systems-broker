//go:build linux

package procfs

import (
	"bytes"
	"io"
	"os"
	"strings"
)

const maxIdentityBytes = 128

// HostIdentity scopes host-wide records. Each value is empty when unreadable;
// callers report that as a limitation.
type HostIdentity struct {
	// Host is the lower-case machine ID.
	Host string
	// Boot is the kernel boot ID.
	Boot string
	// Namespace is the broker's mount namespace link, such as "mnt:[4026531841]".
	Namespace string
}

// Identity reads the machine ID, boot ID and mount namespace.
func Identity() HostIdentity {
	var out HostIdentity
	for _, path := range [...]string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if out.Host = strings.ToLower(readIdentity(path)); out.Host != "" {
			break
		}
	}
	out.Boot = readIdentity("/proc/sys/kernel/random/boot_id")
	out.Namespace, _ = os.Readlink("/proc/self/ns/mnt")
	return out
}

func readIdentity(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxIdentityBytes+1))
	if err != nil || len(raw) > maxIdentityBytes {
		return ""
	}
	return string(bytes.TrimSpace(raw))
}
