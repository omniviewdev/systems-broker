//go:build darwin

//nolint:testpackage // Native Darwin identity and open profiles require private backend access.
package filesystem

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDarwinOrdinaryAPFSReadDoesNotRequireNodev(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, file) })
	var filesystem unix.Statfs_t
	if err = unix.Fstatfs(int(file.Fd()), &filesystem); err != nil {
		t.Fatal(err)
	}
	if string(bytes.TrimRight(filesystem.Fstypename[:], "\x00")) != "apfs" {
		t.Skip("requires a native APFS fixture")
	}
	if filesystem.Flags&unix.MNT_NODEV != 0 {
		t.Skip("requires ordinary APFS without nodev")
	}

	contents := []byte("ordinary APFS content")
	writePOSIXFixture(t, filepath.Join(path, "file"), contents)
	root := openPOSIXFixture(t, path)
	if !root.Capabilities().readSupported {
		t.Fatalf("ordinary APFS content was disabled: %s", root.Capabilities().readReason)
	}
	readPOSIXFixture(t, root, [][]byte{[]byte("file")}, contents)
}

func TestDarwinMetadataKeepsFullIdentityAndNativeTimes(t *testing.T) {
	t.Parallel()

	stat := unix.Stat_t{
		Dev: -1,
		Ino: math.MaxUint64,
		Gen: math.MaxUint32,
		Mtim: unix.Timespec{
			Sec:  math.MaxInt64,
			Nsec: unixNanosPerSecond - 1,
		},
		Ctim: unix.Timespec{Sec: -1, Nsec: unixNanosPerSecond - 1},
		Btim: unix.Timespec{Sec: -1, Nsec: 1},
	}
	metadata := nativeMetadataFromStat(&stat)
	identity := metadata.GetIdentity()
	if len(identity) != darwinIdentityBytes || binary.BigEndian.Uint32(identity) != math.MaxUint32 ||
		binary.BigEndian.Uint64(identity[darwinIdentityInode:]) != math.MaxUint64 ||
		binary.BigEndian.Uint32(identity[darwinIdentityGen:]) != math.MaxUint32 {
		t.Fatalf("native identity was truncated: %x", identity)
	}
	if metadata.GetModified().GetSeconds() != math.MaxInt64 ||
		metadata.GetModified().GetNanos() != unixNanosPerSecond-1 ||
		metadata.GetChanged().GetSeconds() != -1 || metadata.GetCreated().GetSeconds() != -1 {
		t.Fatalf("native timestamp was collapsed through UnixNano: %v", metadata)
	}
}

func TestDarwinMetadataOmitsUnavailableBirthTime(t *testing.T) {
	t.Parallel()

	metadata := nativeMetadataFromStat(&unix.Stat_t{})
	if metadata.GetCreated() != nil {
		t.Fatalf("unavailable birth time became Unix epoch: %v", metadata.GetCreated())
	}
}
