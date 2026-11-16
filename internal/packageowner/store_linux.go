//go:build linux

package packageowner

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func storeSyncFile(file *os.File) error {
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync package owner private file: %w", err)
	}

	return nil
}

func storeSameFile(before, after *unix.Stat_t) bool {
	return before.Dev == after.Dev && before.Ino == after.Ino && before.Mode == after.Mode &&
		before.Uid == after.Uid && before.Gid == after.Gid && before.Nlink == after.Nlink &&
		before.Size == after.Size && before.Mtim == after.Mtim && before.Ctim == after.Ctim
}

func storeStampObject(stamp *unix.Stat_t) storeObject {
	return storeObject{Device: uint64(stamp.Dev), Inode: stamp.Ino, UID: stamp.Uid}
}

func storeNativeIdentityMatches(stamp *unix.Stat_t, identity homebrewexec.FileIdentity) bool {
	return identity.Known && identity.Device == uint64(stamp.Dev) && identity.Inode == stamp.Ino &&
		identity.UID == stamp.Uid && identity.GID == stamp.Gid && identity.Mode == uint32(stamp.Mode) &&
		identity.Generation == 0 && identity.Flags == 0 && identity.BirthSeconds == 0 && identity.BirthNanos == 0
}

func storeSwapAt(parent *os.File, source, destination string) error {
	if err := unix.Renameat2(
		int(parent.Fd()),
		source,
		int(parent.Fd()),
		destination,
		unix.RENAME_EXCHANGE,
	); err != nil {
		return fmt.Errorf("atomically exchange reserved package owner records: %w", err)
	}

	return nil
}
