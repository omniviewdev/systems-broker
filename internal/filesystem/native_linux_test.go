//go:build linux

//nolint:testpackage // Native procfs and held-descriptor safety require private backend access.
package filesystem

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestLinuxNonUTF8NativeNames(t *testing.T) {
	t.Parallel()
	assertPOSIXRawNamesAndHeldFileMetadata(t, []byte{'f', 0xff, 0xfe, '\n'})
}

func TestLinuxProcfsRootDisablesContent(t *testing.T) {
	t.Parallel()

	root := openPOSIXFixture(t, "/proc")
	if capability := root.Capabilities(); capability.readSupported || capability.readReason == "" {
		t.Fatalf("procfs content capability is not explicit: %+v", capability)
	}

	entry, err := root.Stat([][]byte{[]byte("version")})
	if err != nil || entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE {
		t.Fatalf("pseudo-file metadata should remain available: entry=%v err=%v", entry, err)
	}

	file, _, err := root.OpenRegular([][]byte{[]byte("version")})
	if file != nil {
		file.Close()
	}
	requireLinuxNativeStatus(t, err, v1.Code_UNSUPPORTED)
}

func TestLinuxContentChecksHeldFinalFilesystem(t *testing.T) {
	t.Parallel()

	root := openPOSIXFixture(t, "/")
	if capability := root.Capabilities(); !capability.readSupported {
		t.Fatalf("ordinary Linux root lacks verified promotion: %s", capability.readReason)
	}

	file, _, err := root.OpenRegular([][]byte{[]byte("proc"), []byte("version")})
	if file != nil {
		file.Close()
	}
	requireLinuxNativeStatus(t, err, v1.Code_UNSUPPORTED)
}

func TestLinuxPromotionUsesHeldObjectAfterFIFOReplacement(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	contents := []byte("held original")
	writePOSIXFixture(t, filepath.Join(path, "file"), contents)
	root := openPOSIXFixture(t, path)
	native, ok := root.(*posixRoot)
	if !ok {
		t.Fatalf("unexpected native backend: %T", root)
	}
	if !native.Capabilities().readSupported {
		t.Fatalf("ordinary fixture lacks verified promotion: %s", native.Capabilities().readReason)
	}

	heldFD, heldStat, err := acquireLinuxRegular(int(native.file.Fd()), "file")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := unix.Close(heldFD); closeErr != nil {
			t.Errorf("close held object: %v", closeErr)
		}
	})

	if err = os.Rename(filepath.Join(path, "file"), filepath.Join(path, "moved")); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(path, "moved")); err != nil {
		t.Fatal(err)
	}
	if err = unix.Mkfifo(filepath.Join(path, "file"), 0o600); err != nil {
		t.Fatal(err)
	}

	fd, stat, err := promoteLinuxRegular(heldFD, heldStat, native.promotion)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(fd), "promoted-test-file")
	t.Cleanup(func() { closePOSIXFixture(t, file) })

	if stat.Dev != heldStat.Dev || stat.Ino != heldStat.Ino || stat.Mode&unix.S_IFMT != unix.S_IFREG {
		t.Fatalf("promotion retargeted object: held=%+v promoted=%+v", heldStat, stat)
	}
	data := make([]byte, len(contents))
	count, err := file.ReadAt(data, 0)
	if err != nil || count != len(contents) || !bytes.Equal(data, contents) {
		t.Fatalf("promotion read substituted pathname: data=%q count=%d err=%v", data, count, err)
	}
}

func TestLinuxPromotionRejectsNonProcFilesystem(t *testing.T) {
	t.Parallel()

	file, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, file) })

	requireLinuxNativeStatus(t, verifyLinuxProcFilesystem(int(file.Fd())), v1.Code_UNSUPPORTED)
}

func TestLinuxUnknownAndPseudoFilesystemsDenyContent(t *testing.T) {
	t.Parallel()

	for _, kind := range []uint32{
		0, unix.PROC_SUPER_MAGIC, unix.SYSFS_MAGIC, unix.DEBUGFS_MAGIC,
		unix.TRACEFS_MAGIC, unix.CGROUP_SUPER_MAGIC, unix.CGROUP2_SUPER_MAGIC,
		unix.BPF_FS_MAGIC, unix.SECURITYFS_MAGIC, unix.DEVPTS_SUPER_MAGIC,
		unix.EFIVARFS_MAGIC, unix.NSFS_MAGIC, unix.ANON_INODE_FS_MAGIC,
	} {
		if linuxDataFilesystem(kind) {
			t.Fatalf("content accepted pseudo or unknown filesystem magic %#x", kind)
		}
	}
}

func requireLinuxNativeStatus(t *testing.T, err error, code v1.Code) {
	t.Helper()

	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("wrong native status: got=%v want=%v", err, code)
	}
}
