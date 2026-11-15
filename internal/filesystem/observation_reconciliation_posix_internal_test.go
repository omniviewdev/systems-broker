//go:build darwin || linux

package filesystem

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestPOSIXReconciliationRetainsHeldLeafAndReaderFactory(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "root")
	leaf := filepath.Join(path, "leaf")
	if err := os.MkdirAll(filepath.Join(leaf, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	rawName := "raw-雪\n"
	if runtime.GOOS == "linux" {
		rawName = string([]byte{'r', 'a', 'w', 0xff})
	}
	writePOSIXFixture(t, filepath.Join(leaf, rawName), []byte("not read"))
	writePOSIXFixture(t, filepath.Join(leaf, "nested", "not-immediate"), nil)
	if err := os.Symlink(filepath.Join(base, "missing-target"), filepath.Join(leaf, "link")); err != nil {
		t.Fatal(err)
	}
	root, native := openPOSIXReconciliationFixture(t, path, [][]byte{[]byte("leaf")})
	root.directoryReader = nil
	closePOSIXFixture(t, root)
	if err := os.Rename(path, filepath.Join(base, "held-root")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(leaf, "replacement-only"), nil)

	expected := map[string]v1.FilesystemEntryType{
		rawName:  v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_REGULAR_FILE,
		"link":   v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK,
		"nested": v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_DIRECTORY,
	}
	work := reconciliationNativeWork()
	for range 2 {
		seen := readPOSIXReconciliationPass(t, native, work)
		if len(seen) != len(expected) {
			t.Fatalf("held-leaf pass followed a replacement or recursed: %v", seen)
		}
		for name, kind := range expected {
			if seen[name] != kind {
				t.Fatalf("held-leaf binding %q has type %v, want %v", name, seen[name], kind)
			}
		}
	}
	if work.records < 2*uint32(len(expected)) || work.inspections != 0 || work.nativeCalls == 0 {
		t.Fatalf("shared pass budget missed native work: records=%d inspections=%d calls=%d",
			work.records, work.inspections, work.nativeCalls)
	}
}

func readPOSIXReconciliationPass(
	t *testing.T,
	native nativeReconciliationObservation,
	work *observationWork,
) map[string]v1.FilesystemEntryType {
	t.Helper()
	directory := openPOSIXReconciliationDirectory(t, native, work)
	defer closePOSIXFixture(t, directory)
	seen := make(map[string]v1.FilesystemEntryType)
	for {
		entries, end, err := directory.NextBounded(t.Context(), 2, work)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			name := string(entry.GetName())
			if _, duplicate := seen[name]; duplicate {
				t.Fatalf("fresh pass repeated an exact native name: %q", name)
			}
			if entry.GetMetadata() != nil {
				t.Fatal("names-and-types enumeration inspected metadata")
			}
			seen[name] = entry.GetType()
		}
		if end {
			return seen
		}
	}
}

func TestPOSIXReconciliationStatChildPreservesNoFollowENOENT(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	if err := os.Symlink(filepath.Join(path, "missing-target"), filepath.Join(path, "link")); err != nil {
		t.Fatal(err)
	}
	_, native := openPOSIXReconciliationFixture(t, path, nil)
	directory := openPOSIXReconciliationDirectory(t, native, reconciliationNativeWork())
	work := reconciliationNativeWork()
	work.limits.MaxInspections = 2

	entry, err := directory.StatChildBounded(t.Context(), []byte("link"), work)
	if err != nil || entry.GetType() != v1.FilesystemEntryType_FILESYSTEM_ENTRY_TYPE_SYMLINK {
		t.Fatalf("nofollow inspection followed a broken symlink: entry=%v err=%v", entry, err)
	}
	if _, lookupErr := directory.StatChildBounded(
		t.Context(),
		[]byte("missing"),
		work,
	); !errors.Is(
		lookupErr,
		unix.ENOENT,
	) {
		t.Fatalf("native absence lost exact ENOENT classification: %v", lookupErr)
	}
	if work.inspections != 2 || work.nativeCalls != 2 || work.records != 0 {
		t.Fatalf("child inspection charged incorrectly: records=%d inspections=%d calls=%d",
			work.records, work.inspections, work.nativeCalls)
	}
	_, err = directory.StatChildBounded(t.Context(), []byte("link"), work)
	requireObservationWorkLimit(t, err)
	if work.inspections != 2 || work.nativeCalls != 2 {
		t.Fatal("exhausted inspection attempted native lookup")
	}

	blocked := reconciliationNativeWork()
	blocked.limits.MaxNativeCalls = 0
	_, err = directory.StatChildBounded(t.Context(), []byte("link"), blocked)
	requireObservationWorkLimit(t, err)
	if blocked.inspections != 1 || blocked.nativeCalls != 0 {
		t.Fatal("native-call exhaustion crossed its bound")
	}
	work.deadline = time.Unix(0, 0)
	closePOSIXFixture(t, directory)
	closePOSIXFixture(t, directory)
}

func TestPOSIXReconciliationCancellationPreventsNativeWork(t *testing.T) {
	t.Parallel()

	_, native := openPOSIXReconciliationFixture(t, t.TempDir(), nil)
	directory := openPOSIXReconciliationDirectory(t, native, reconciliationNativeWork())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	work := reconciliationNativeWork()
	if _, _, err := directory.NextBounded(ctx, 1, work); !errors.Is(err, context.Canceled) {
		t.Fatalf("enumeration ignored cancellation: %v", err)
	}
	if _, err := directory.StatChildBounded(ctx, []byte("child"), work); !errors.Is(err, context.Canceled) {
		t.Fatalf("inspection ignored cancellation: %v", err)
	}
	if err := native.RevalidateReconciliation(ctx, work); !errors.Is(err, context.Canceled) {
		t.Fatalf("chain revalidation ignored cancellation: %v", err)
	}
	if _, err := native.OpenReconciliationDirectory(ctx, work); !errors.Is(err, context.Canceled) {
		t.Fatalf("directory opening ignored cancellation: %v", err)
	}
	if work.records != 0 || work.inspections != 0 || work.nativeCalls != 0 {
		t.Fatal("canceled reconciliation performed native work")
	}
}

func TestPOSIXReconciliationBudgetsChainAndHeldLeafOpening(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	if err := os.MkdirAll(filepath.Join(path, "ancestor", "leaf"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, native := openPOSIXReconciliationFixture(t, path, [][]byte{[]byte("ancestor"), []byte("leaf")})
	work := reconciliationNativeWork()
	work.limits.MaxNativeCalls = 2
	requireObservationWorkLimit(t, native.RevalidateReconciliation(t.Context(), work))
	if work.nativeCalls != 2 {
		t.Fatalf("chain lookup crossed native attempt budget: %d", work.nativeCalls)
	}

	work = reconciliationNativeWork()
	if err := native.RevalidateReconciliation(t.Context(), work); err != nil {
		t.Fatalf("work exhaustion incorrectly destroyed native identity: %v", err)
	}
	if work.nativeCalls != 5 || work.records != 0 || work.inspections != 0 {
		t.Fatalf("chain did not charge root stat and two open/stat pairs: calls=%d", work.nativeCalls)
	}
	work = reconciliationNativeWork()
	work.limits.MaxNativeCalls = 6
	directory, err := native.OpenReconciliationDirectory(t.Context(), work)
	requireObservationWorkLimit(t, err)
	if directory != nil || work.nativeCalls != 6 {
		t.Fatalf("held-leaf opening escaped native budget: directory=%v calls=%d", directory, work.nativeCalls)
	}
	if validationErr := native.RevalidateReconciliation(t.Context(), reconciliationNativeWork()); validationErr != nil {
		t.Fatalf("failed iterator setup invalidated held chain: %v", validationErr)
	}
}

func TestPOSIXReconciliationRejectsReplacedAncestor(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "root")
	leaf := filepath.Join(path, "ancestor", "leaf")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	_, native := openPOSIXReconciliationFixture(t, path, [][]byte{[]byte("ancestor"), []byte("leaf")})
	if err := os.Rename(filepath.Join(path, "ancestor"), filepath.Join(base, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	writePOSIXFixture(t, filepath.Join(leaf, "replacement-only"), nil)
	requirePOSIXReconciliationResync(t, native.RevalidateReconciliation(t.Context(), reconciliationNativeWork()))
	directory, err := native.OpenReconciliationDirectory(t.Context(), reconciliationNativeWork())
	requirePOSIXReconciliationResync(t, err)
	if directory != nil {
		t.Fatal("reconciliation attached to replacement directory")
	}
}

func TestPOSIXReconciliationRevalidatesAfterReaderSetup(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	path := filepath.Join(base, "root")
	leaf := filepath.Join(path, "ancestor", "leaf")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	root := openPOSIXFixture(t, path).(*posixRoot)
	factory := root.directoryReader
	var opened *os.File
	var reader posixDirectoryReader
	root.directoryReader = func(file *os.File) (posixDirectoryReader, error) {
		var err error
		reader, err = factory(file)
		if err != nil {
			return nil, err
		}
		opened = file
		if renameErr := os.Rename(filepath.Join(path, "ancestor"), filepath.Join(base, "moved")); renameErr != nil {
			t.Fatal(renameErr)
		}
		if mkdirErr := os.MkdirAll(leaf, 0o700); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
		return reader, nil
	}
	source, err := root.OpenObservation([][]byte{[]byte("ancestor"), []byte("leaf")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, source) })
	if opened != nil {
		t.Fatal("observation attachment enumerated before explicit reconciliation")
	}
	native := source.(nativeReconciliationObservation)
	directory, err := native.OpenReconciliationDirectory(t.Context(), reconciliationNativeWork())
	requirePOSIXReconciliationResync(t, err)
	if directory != nil || opened == nil || reader == nil {
		t.Fatal("setup race did not discard completed iterator")
	}
	if _, statErr := opened.Stat(); !errors.Is(statErr, os.ErrClosed) {
		t.Fatalf("failed post-setup validation retained iterator descriptor: %v", statErr)
	}
	if _, _, readerErr := reader.Next(1); !errors.Is(readerErr, os.ErrClosed) {
		t.Fatalf("failed post-setup validation retained native reader: %v", readerErr)
	}
}

func openPOSIXReconciliationFixture(
	t *testing.T,
	path string,
	components [][]byte,
) (*posixRoot, nativeReconciliationObservation) {
	t.Helper()
	root := openPOSIXFixture(t, path).(*posixRoot)
	if !root.SupportsReconciliation() {
		t.Fatal("POSIX backend omitted reconciliation capability")
	}
	source, err := root.OpenObservation(components)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, source) })
	native, ok := source.(nativeReconciliationObservation)
	if !ok {
		t.Fatalf("POSIX source omitted bounded reconciliation interface: %T", source)
	}
	return root, native
}

func openPOSIXReconciliationDirectory(
	t *testing.T,
	native nativeReconciliationObservation,
	work *observationWork,
) nativeReconciliationDirectory {
	t.Helper()
	directory, err := native.OpenReconciliationDirectory(t.Context(), work)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, directory) })
	return directory
}

func reconciliationNativeWork() *observationWork {
	work := newObservationWork(nil)
	work.deadline = time.Now().Add(time.Hour)
	return work
}

func requirePOSIXReconciliationResync(t *testing.T, err error) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_RESYNC_REQUIRED {
		t.Fatalf("expected identity failure requiring resync, got %v", err)
	}
}
