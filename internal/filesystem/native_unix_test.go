//go:build linux || darwin

//nolint:testpackage // Native containment and handle lifetime require private backend access.
package filesystem

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestPOSIXRawNamesAndHeldFileMetadata(t *testing.T) {
	t.Parallel()
	assertPOSIXRawNamesAndHeldFileMetadata(t, []byte("fλ\n"))
}

func assertPOSIXRawNamesAndHeldFileMetadata(t *testing.T, name []byte) {
	t.Helper()

	path := t.TempDir()
	contents := []byte{'a', 0, 'b', '\n'}
	writePOSIXFixture(t, filepath.Join(path, string(name)), contents)
	root := openPOSIXFixture(t, path)

	entry, err := root.Stat([][]byte{name})
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(entry.GetName(), name) {
		t.Fatalf("raw name changed: %v", entry)
	}

	if entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE {
		t.Fatalf("wrong file type: %v", entry.GetType())
	}

	metadata := entry.GetMetadata()
	if metadata == nil || metadata.Size == nil || metadata.GetSize() != uint64(len(contents)) {
		t.Fatalf("missing file size: %v", metadata)
	}

	if len(metadata.GetIdentity()) == 0 || metadata.GetModified() == nil {
		t.Fatalf("missing native metadata evidence: %v", metadata)
	}

	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	entries, _, err := directory.Next(1)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 1 || !bytes.Equal(entries[0].GetName(), name) || entries[0].GetMetadata() != nil {
		t.Fatalf("enumeration lost raw name or eagerly fetched metadata: %v", entries)
	}

	readPOSIXFixture(t, root, [][]byte{name}, contents)
}

func TestPOSIXNeverTraversesRequestSymlinks(t *testing.T) {
	t.Parallel()

	path, outside := t.TempDir(), t.TempDir()
	writePOSIXFixture(t, filepath.Join(outside, "secret"), []byte("outside"))
	if err := os.Symlink(outside, filepath.Join(path, "directory-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(path, "file-link")); err != nil {
		t.Fatal(err)
	}
	root := openPOSIXFixture(t, path)

	entry, err := root.Stat([][]byte{[]byte("file-link")})
	if err != nil || entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK {
		t.Fatalf("link object metadata unavailable: entry=%v err=%v", entry, err)
	}

	if _, err = root.Stat([][]byte{[]byte("directory-link"), []byte("secret")}); err == nil {
		t.Fatal("stat traversed intermediate symlink")
	}

	if directory, openErr := root.OpenDirectory([][]byte{[]byte("directory-link")}); openErr == nil {
		directory.Close()
		t.Fatal("directory open traversed symlink")
	}

	for _, components := range [][][]byte{
		{[]byte("file-link")},
		{[]byte("directory-link"), []byte("secret")},
	} {
		file, _, openErr := root.OpenRegular(components)
		if file != nil {
			file.Close()
		}
		if openErr == nil {
			t.Fatalf("content open traversed symlink: %q", components)
		}
	}
}

func TestPOSIXDirectoryMetadataStaysWithHeldParent(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	original := filepath.Join(path, "directory")
	if err := os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(original, "child"), []byte("old"))
	root := openPOSIXFixture(t, path)
	directory, err := root.OpenDirectory([][]byte{[]byte("directory")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	if err = os.Rename(original, filepath.Join(path, "moved")); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(original, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(original, "child"), []byte("replacement"))

	entries, _, err := directory.Next(1)
	if err != nil || len(entries) != 1 || string(entries[0].GetName()) != "child" {
		t.Fatalf("held directory changed: entries=%v err=%v", entries, err)
	}
	entry, err := directory.StatChild(entries[0].GetName())
	if err != nil || entry.GetMetadata().GetSize() != uint64(len("old")) {
		t.Fatalf("metadata followed replaced pathname: entry=%v err=%v", entry, err)
	}

	moved, err := root.Stat([][]byte{[]byte("moved"), []byte("child")})
	if err != nil || !bytes.Equal(entry.GetMetadata().GetIdentity(), moved.GetMetadata().GetIdentity()) {
		t.Fatalf("held directory identity changed: entry=%v moved=%v err=%v", entry, moved, err)
	}
}

func TestPOSIXRootSurvivesPathReplacement(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "root")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(path, "child"), []byte("held"))
	root := openPOSIXFixture(t, path)
	if err := os.Rename(path, filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(path, "child"), []byte("replacement"))

	readPOSIXFixture(t, root, [][]byte{[]byte("child")}, []byte("held"))
}

func TestPOSIXIndependentLazyCursors(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	for _, name := range []string{"first", "second", "third"} {
		writePOSIXFixture(t, filepath.Join(path, name), nil)
	}
	root := openPOSIXFixture(t, path)
	for range 2 {
		directory, err := root.OpenDirectory(nil)
		if err != nil {
			t.Fatal(err)
		}
		seen := readPOSIXLazyCursorFixture(t, directory)
		closePOSIXFixture(t, directory)
		if len(seen) != 3 || !seen["first"] || !seen["second"] || !seen["third"] {
			t.Fatalf("cursor skipped directory members: names=%v", seen)
		}
	}
}

func readPOSIXLazyCursorFixture(t *testing.T, directory nativeDirectory) map[string]bool {
	t.Helper()
	seen := make(map[string]bool)
	for range 4 {
		entries, end, err := directory.Next(1)
		if err != nil || len(entries) > 1 {
			t.Fatalf("invalid bounded page: entries=%v err=%v", entries, err)
		}
		for _, entry := range entries {
			name := string(entry.GetName())
			if seen[name] || entry.GetMetadata() != nil {
				t.Fatalf("duplicate or eagerly statted entry: %v", entry)
			}
			seen[name] = true
		}
		if end {
			return seen
		}
	}
	t.Fatal("cursor did not reach native EOF")
	return nil
}

func TestPOSIXNativeMethodsRejectInvalidComponents(t *testing.T) {
	t.Parallel()

	root := openPOSIXFixture(t, t.TempDir())
	directory, err := root.OpenDirectory(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })

	for _, name := range [][]byte{nil, []byte("."), []byte(".."), []byte("a/b"), {'a', 0, 'b'}} {
		components := [][]byte{name}
		if _, statErr := root.Stat(components); statErr == nil {
			t.Fatalf("stat accepted invalid component %q", name)
		}
		if opened, openErr := root.OpenDirectory(components); openErr == nil {
			opened.Close()
			t.Fatalf("directory accepted invalid component %q", name)
		}
		if file, _, openErr := root.OpenRegular(components); openErr == nil {
			file.Close()
			t.Fatalf("content accepted invalid component %q", name)
		}
		if _, statErr := directory.StatChild(name); statErr == nil {
			t.Fatalf("child stat accepted invalid component %q", name)
		}
	}
}

func TestPOSIXConfiguredFIFORootDoesNotWaitForPeer(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "fifo")
	if err := unix.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		root, err := openNativeRoot(path)
		if root != nil {
			err = errors.Join(err, root.Close())
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("configured FIFO accepted as directory")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("configured FIFO open waited for a peer")
	}
}

func TestPOSIXFIFOContentDoesNotWaitForPeer(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	if err := unix.Mkfifo(filepath.Join(path, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := openNativeRoot(path)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		file, _, openErr := root.OpenRegular([][]byte{[]byte("fifo")})
		if file != nil {
			openErr = errors.Join(openErr, file.Close())
		}
		done <- openErr
	}()

	// Do not synchronously close root on timeout: a regressed blocking open can
	// still own its read lock. The failure must not hang the test's cleanup.
	select {
	case openErr := <-done:
		closePOSIXFixture(t, root)
		if openErr == nil {
			t.Fatal("FIFO accepted as regular content")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("FIFO content open waited for a peer")
	}
}

func openPOSIXFixture(t *testing.T, path string) nativeRoot {
	t.Helper()

	root, err := openNativeRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, root) })

	return root
}

func closePOSIXFixture(t *testing.T, closer io.Closer) {
	t.Helper()

	if err := closer.Close(); err != nil {
		t.Errorf("close native fixture: %v", err)
	}
}

func writePOSIXFixture(t *testing.T, path string, contents []byte) {
	t.Helper()

	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readPOSIXFixture(t *testing.T, root nativeRoot, components [][]byte, contents []byte) {
	t.Helper()

	if capability := root.Capabilities(); !capability.readSupported {
		t.Fatalf("ordinary fixture lacks content support: %s", capability.readReason)
	}

	file, before, err := root.OpenRegular(components)
	if err != nil {
		t.Fatal(err)
	}
	defer closePOSIXFixture(t, file)

	data := make([]byte, len(contents))
	count, readErr := file.ReadAt(data, 0)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		t.Fatal(readErr)
	}
	if count != len(contents) || !bytes.Equal(data, contents) {
		t.Fatalf("wrong held content: count=%d data=%q", count, data)
	}

	after, err := nativeFileMetadata(file)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.GetIdentity(), after.GetIdentity()) {
		t.Fatalf("held metadata identity changed: before=%v after=%v", before, after)
	}
}
