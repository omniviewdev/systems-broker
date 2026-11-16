//go:build darwin

package packageowner

import (
	"fmt"
	"math"
	"os"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func storeSyncFile(file *os.File) error {
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync package owner private file: %w", err)
	}

	if _, err := unix.FcntlInt(file.Fd(), unix.F_FULLFSYNC, 0); err != nil {
		return fmt.Errorf("fully sync package owner private file: %w", err)
	}

	return nil
}

func storeSameFile(before, after *unix.Stat_t) bool {
	return before.Dev == after.Dev && before.Ino == after.Ino && before.Gen == after.Gen &&
		before.Mode == after.Mode && before.Uid == after.Uid && before.Gid == after.Gid &&
		before.Nlink == after.Nlink && before.Size == after.Size && before.Mtim == after.Mtim &&
		before.Ctim == after.Ctim && before.Btim == after.Btim && before.Flags == after.Flags
}

func storeDeviceBits(stamp *unix.Stat_t) uint64 {
	// Darwin dev_t is signed int32, but native identity uses its unsigned bit pattern.
	device := int64(stamp.Dev) & math.MaxUint32
	return uint64(device)
}

func storeStampObject(stamp *unix.Stat_t) storeObject {
	device := storeDeviceBits(stamp)
	if stamp.Dev < 0 {
		// Preserve the sign extension already used by durable store object identities.
		device |= math.MaxUint64 ^ uint64(math.MaxUint32)
	}

	return storeObject{Device: device, Inode: stamp.Ino, UID: stamp.Uid}
}

func storeNativeIdentityMatches(stamp *unix.Stat_t, identity homebrewexec.FileIdentity) bool {
	return identity.Known && identity.Device == storeDeviceBits(stamp) && identity.Inode == stamp.Ino &&
		identity.Generation == stamp.Gen && identity.UID == stamp.Uid && identity.GID == stamp.Gid &&
		identity.Mode == uint32(stamp.Mode) && identity.Flags == stamp.Flags &&
		identity.BirthSeconds == stamp.Btim.Sec && identity.BirthNanos == stamp.Btim.Nsec
}

func storeSwapAt(parent *os.File, source, destination string) error {
	if err := unix.RenameatxNp(int(parent.Fd()), source, int(parent.Fd()), destination, unix.RENAME_SWAP); err != nil {
		return fmt.Errorf("atomically exchange reserved package owner records: %w", err)
	}

	return nil
}
