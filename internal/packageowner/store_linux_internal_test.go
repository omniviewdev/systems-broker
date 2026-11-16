//go:build linux

package packageowner

import (
	"testing"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func storeNativeObjectForTest(t *testing.T, path string) homebrewexec.FileIdentity {
	t.Helper()
	var stamp unix.Stat_t
	if err := unix.Lstat(path, &stamp); err != nil {
		t.Fatal(err)
	}

	return homebrewexec.FileIdentity{
		Known: true, Device: uint64(stamp.Dev), Inode: stamp.Ino, UID: stamp.Uid,
		GID: stamp.Gid, Mode: uint32(stamp.Mode),
	}
}
