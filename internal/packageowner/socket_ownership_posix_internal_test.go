//go:build darwin || linux

package packageowner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkerRecoveryCleanupKeepsPinnedParent(t *testing.T) {
	t.Parallel()
	root := socketOwnershipTestDirectory(t)
	parent := filepath.Join(root, "worker")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	identity, err := nativeWorkerIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record := workerTestRecord()
	record.Worker = identity
	record.WorkerSocket = filepath.Join(parent, "w-0123456789abcdef01234567.sock")
	recovery, err := startWorkerRecovery(record)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recovery.Close() })
	moved := filepath.Join(root, "moved")
	if err = os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	replacementParent := filepath.Join(root, "replacement")
	if err = os.Mkdir(replacementParent, 0o700); err != nil {
		t.Fatal(err)
	}
	replacementPath := filepath.Join(replacementParent, filepath.Base(record.WorkerSocket))
	replacement, replacementIdentity, err := listenOwnerSocket(t.Context(), replacementPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replacement.Close() })
	if err = os.Symlink(replacementParent, parent); err != nil {
		t.Fatal(err)
	}
	if err = probeWorker(record); err == nil {
		t.Fatal("worker recovery trusted a substituted symlink parent")
	}
	if err = recovery.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Lstat(filepath.Join(moved, filepath.Base(record.WorkerSocket))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("worker cleanup lost its pinned socket: %v", err)
	}
	current, err := os.Lstat(replacementPath)
	if err != nil || !os.SameFile(replacementIdentity, current) {
		t.Fatalf("worker cleanup changed the replacement endpoint: %v", err)
	}
}

func TestOwnerSocketCleanupRejectsSymlinkParent(t *testing.T) {
	t.Parallel()
	root := socketOwnershipTestDirectory(t)
	parent := filepath.Join(root, "owner")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "owner.sock")
	listener, identity, err := listenOwnerSocket(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err = listener.Close(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(root, "moved")
	if err = os.Rename(parent, moved); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(moved, parent); err != nil {
		t.Fatal(err)
	}
	if err = removeOwnedSocket(path, identity); err == nil {
		t.Fatal("owner cleanup traversed a substituted symlink parent")
	}
	current, err := os.Lstat(filepath.Join(moved, filepath.Base(path)))
	if err != nil || !os.SameFile(identity, current) {
		t.Fatalf("owner cleanup unlinked through a substituted parent: %v", err)
	}
}

func socketOwnershipTestDirectory(t *testing.T) string {
	t.Helper()
	if _, err := currentNativeUID(); err != nil {
		t.Skip("same non-root real and effective native UID required")
	}
	root, err := makeSocketFixtureRoot()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if removeErr := os.RemoveAll(root); removeErr != nil {
			t.Error(removeErr)
		}
	})
	return root
}
