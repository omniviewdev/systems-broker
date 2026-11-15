//go:build darwin

package filesystem

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const darwinObservationTestTimeout = 5 * time.Second

type darwinObservationFixtureRun struct {
	dirty  chan struct{}
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

func TestDarwinObservationHintsInvalidateHeldDirectory(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	observation := openDarwinObservationFixture(t, path, nil)
	evidence := observation.Evidence()
	if evidence.backend != "darwin/kqueue-vnode" || len(evidence.directoryIdentity) != darwinIdentityBytes ||
		len(evidence.limitations) == 0 {
		t.Fatalf("missing native observation evidence: %+v", evidence)
	}
	identity := bytes.Clone(evidence.directoryIdentity)

	// Queue the hint before starting Run; attachment must not depend on a scan.
	writePOSIXFixture(t, filepath.Join(path, "child"), []byte("owned content"))
	run := startDarwinObservationFixture(t, observation)
	run.awaitDirty(t)
	if err := observation.Revalidate(); err != nil {
		t.Fatalf("ordinary directory hint invalidated the binding: %v", err)
	}
	if !bytes.Equal(identity, observation.Evidence().directoryIdentity) {
		t.Fatal("directory revision changed the attached identity")
	}
}

func TestDarwinObservationAncestorMoveOutEndsBeforeDirty(t *testing.T) {
	t.Parallel()

	path, outside := t.TempDir(), t.TempDir()
	leaf := filepath.Join(path, "ancestor", "leaf")
	if err := os.MkdirAll(leaf, 0o700); err != nil {
		t.Fatal(err)
	}
	observation := openDarwinObservationFixture(t, path, [][]byte{[]byte("ancestor"), []byte("leaf")})
	writePOSIXFixture(t, filepath.Join(leaf, "queued-child"), nil)
	if err := os.Rename(filepath.Join(path, "ancestor"), filepath.Join(outside, "moved")); err != nil {
		t.Fatal(err)
	}
	requireDarwinObservationResync(t, observation.Revalidate())
	run := startDarwinObservationFixture(t, observation)
	run.awaitDone(t)
	requireDarwinObservationResync(t, run.err)
	select {
	case <-run.dirty:
		t.Fatal("published a dirty hint after a queued ancestor move-out")
	default:
	}
}

func TestDarwinObservationReplacementDoesNotReattach(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	selected := filepath.Join(path, "selected")
	if err := os.Mkdir(selected, 0o700); err != nil {
		t.Fatal(err)
	}
	observation := openDarwinObservationFixture(t, path, [][]byte{[]byte("selected")})
	if err := os.Rename(selected, filepath.Join(path, "previous")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(selected, 0o700); err != nil {
		t.Fatal(err)
	}
	requireDarwinObservationResync(t, observation.Revalidate())
	writePOSIXFixture(t, filepath.Join(selected, "replacement-child"), nil)
	run := startDarwinObservationFixture(t, observation)
	run.awaitDone(t)
	requireDarwinObservationResync(t, run.err)
	select {
	case <-run.dirty:
		t.Fatal("followed a replacement directory")
	default:
	}
}

func TestDarwinObservationGrantedRootRenameKeepsBinding(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"root", "descendant"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			observation, moved := renamedDarwinObservationFixture(t, name == "descendant")
			if err := observation.Revalidate(); err != nil {
				t.Fatalf("granted-root rename lost the held binding: %v", err)
			}
			writePOSIXFixture(t, filepath.Join(moved, "child"), nil)
			run := startDarwinObservationFixture(t, observation)
			run.awaitDirty(t)
			if err := observation.Revalidate(); err != nil {
				t.Fatalf("renamed granted root no longer validates: %v", err)
			}
		})
	}
}

func renamedDarwinObservationFixture(t *testing.T, descendant bool) (*darwinObservation, string) {
	t.Helper()
	base := t.TempDir()
	path := filepath.Join(base, "granted")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	var components [][]byte
	if descendant {
		components = [][]byte{[]byte("selected")}
		if err := os.Mkdir(filepath.Join(path, "selected"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	observation := openDarwinObservationFixture(t, path, components)
	moved := filepath.Join(base, "renamed")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if descendant {
		moved = filepath.Join(moved, "selected")
	}
	return observation, moved
}

func TestDarwinObservationGrantedRootDeletionIsTerminal(t *testing.T) {
	t.Parallel()

	for _, active := range []bool{false, true} {
		t.Run(fmt.Sprintf("running=%t", active), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "granted")
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
			observation := openDarwinObservationFixture(t, path, nil)
			var run *darwinObservationFixtureRun
			if active {
				run = startDarwinObservationFixture(t, observation)
			}
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if !active {
				run = startDarwinObservationFixture(t, observation)
			}
			// APFS need not change the held directory's link count immediately.
			// Native deletion notification, not a stat-derived guess, ends the source.
			run.awaitDone(t)
			requireDarwinObservationResync(t, run.err)
		})
	}
}

func TestDarwinObservationCancellationRetainsDescriptorsUntilClose(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	observation := openDarwinObservationFixture(t, path, nil)
	files := append([]*os.File{observation.queue}, observation.chain.directories...)
	for _, file := range files {
		flags, err := unix.FcntlInt(file.Fd(), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("observation descriptor lacks close-on-exec: flags=%d err=%v", flags, err)
		}
	}
	flags, err := unix.FcntlInt(observation.chain.directories[0].Fd(), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_EVTONLY == 0 {
		t.Fatalf("directory was not opened event-only: flags=%d err=%v", flags, err)
	}

	writePOSIXFixture(t, filepath.Join(path, "child"), nil)
	run := startDarwinObservationFixture(t, observation)
	run.awaitDirty(t)
	run.cancel()
	run.awaitDone(t)
	if !errors.Is(run.err, context.Canceled) {
		t.Fatalf("cancellation did not wake native wait: %v", run.err)
	}
	for _, file := range files {
		if _, err = unix.FcntlInt(file.Fd(), unix.F_GETFD, 0); err != nil {
			t.Fatalf("Run released a descriptor before Close: %v", err)
		}
	}
	closePOSIXFixture(t, observation)
	closePOSIXFixture(t, observation)
	for _, file := range files {
		if file.Fd() != ^uintptr(0) {
			t.Fatalf("Close retained a native descriptor: %v", file.Name())
		}
	}
}

func TestDarwinObservationAlreadyCanceledJoinsWake(t *testing.T) {
	t.Parallel()

	observation := openDarwinObservationFixture(t, t.TempDir(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	runErr := observation.Run(ctx, func() { t.Error("published after cancellation") })
	if !errors.Is(runErr, context.Canceled) {
		t.Fatalf("pre-canceled source did not finish: %v", runErr)
	}
	// Immediate close is safe only if Run has stopped or joined the wake callback.
	closePOSIXFixture(t, observation)
}

func TestDarwinObservationRejectsFailedRegistration(t *testing.T) {
	t.Parallel()

	queue, err := newDarwinObservationQueue()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closePOSIXFixture(t, queue) })
	err = registerDarwinObservation(int(queue.Fd()), unix.Kevent_t{
		Ident:  ^uint64(0),
		Filter: unix.EVFILT_VNODE,
		Fflags: unix.NOTE_WRITE,
	})
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_UNSUPPORTED {
		t.Fatalf("failed vnode registration was accepted: %v", err)
	}
}

func TestDarwinObservationClassifiesDirectoryHints(t *testing.T) {
	t.Parallel()

	const rootFD, leafFD = 10, 12
	for _, notes := range []uint32{unix.NOTE_WRITE, unix.NOTE_ATTRIB, unix.NOTE_LINK, unix.NOTE_EXTEND} {
		changed, err := classifyDarwinObservationEvents([]unix.Kevent_t{{
			Ident: leafFD, Filter: unix.EVFILT_VNODE, Fflags: notes,
		}}, rootFD, leafFD)
		if err != nil || !changed {
			t.Fatalf("directory hint was not invalidation: notes=%d changed=%t err=%v", notes, changed, err)
		}
	}
	changed, err := classifyDarwinObservationEvents([]unix.Kevent_t{{
		Ident: rootFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_RENAME,
	}}, rootFD, leafFD)
	if err != nil || changed {
		t.Fatalf("granted-root rename became loss or a descendant hint: changed=%t err=%v", changed, err)
	}
	changed, err = classifyDarwinObservationEvents([]unix.Kevent_t{{
		Ident: rootFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_RENAME | unix.NOTE_WRITE,
	}}, rootFD, rootFD)
	if err != nil || !changed {
		t.Fatalf("root rename hid a coalesced root hint: changed=%t err=%v", changed, err)
	}
}

func TestDarwinObservationTerminalEventsWinOverDirty(t *testing.T) {
	t.Parallel()

	const rootFD, ancestorFD, leafFD = 10, 11, 12
	for _, test := range []struct {
		name  string
		event unix.Kevent_t
	}{
		{"root-delete", unix.Kevent_t{Ident: rootFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_DELETE}},
		{"root-revoke", unix.Kevent_t{Ident: rootFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_REVOKE}},
		{"ancestor-rename", unix.Kevent_t{Ident: ancestorFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_RENAME}},
		{"leaf-rename", unix.Kevent_t{Ident: leafFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_RENAME}},
		{"ancestor-delete", unix.Kevent_t{Ident: ancestorFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_DELETE}},
		{"ancestor-revoke", unix.Kevent_t{Ident: ancestorFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_REVOKE}},
		{"leaf-revoke", unix.Kevent_t{Ident: leafFD, Filter: unix.EVFILT_VNODE,
			Fflags: unix.NOTE_REVOKE | unix.NOTE_WRITE}},
		{"native-error", unix.Kevent_t{Ident: leafFD, Filter: unix.EVFILT_VNODE, Flags: unix.EV_ERROR}},
		{"native-eof", unix.Kevent_t{Ident: leafFD, Filter: unix.EVFILT_VNODE, Flags: unix.EV_EOF}},
		{"unexpected-filter", unix.Kevent_t{Filter: unix.EVFILT_READ}},
		{"unexpected-user", unix.Kevent_t{Ident: leafFD, Filter: unix.EVFILT_USER}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			changed, err := classifyDarwinObservationEvents([]unix.Kevent_t{
				{Ident: leafFD, Filter: unix.EVFILT_VNODE, Fflags: unix.NOTE_WRITE},
				test.event,
			}, rootFD, leafFD)
			requireDarwinObservationResync(t, err)
			if changed {
				t.Fatal("terminal native event retained an earlier dirty hint")
			}
		})
	}
}

func TestDarwinObservationIdentityUsesDeviceInodeAndGeneration(t *testing.T) {
	t.Parallel()

	original := unix.Stat_t{Dev: 7, Ino: 11, Gen: 13}
	for _, replacement := range []unix.Stat_t{
		{Dev: 8, Ino: original.Ino, Gen: original.Gen},
		{Dev: original.Dev, Ino: 12, Gen: original.Gen},
		{Dev: original.Dev, Ino: original.Ino, Gen: 14},
	} {
		if observationIdentityMatches(&original, &replacement) {
			t.Fatalf("distinct native identity matched: original=%+v replacement=%+v", original, replacement)
		}
	}
	revision := original
	revision.Size = 99
	revision.Mode = unix.S_IFDIR | 0o700
	revision.Mtim.Sec = 1
	if !observationIdentityMatches(&original, &revision) {
		t.Fatal("metadata revision changed native directory identity")
	}
}

func openDarwinObservationFixture(t *testing.T, path string, components [][]byte) *darwinObservation {
	t.Helper()

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	root := &posixRoot{file: file}
	t.Cleanup(func() { closePOSIXFixture(t, root) })
	source, err := root.OpenObservation(components)
	if err != nil {
		t.Fatal(err)
	}
	observation, ok := source.(*darwinObservation)
	if !ok {
		t.Fatalf("unexpected observation source: %T", source)
	}
	t.Cleanup(func() { closePOSIXFixture(t, observation) })
	return observation
}

func startDarwinObservationFixture(t *testing.T, observation *darwinObservation) *darwinObservationFixtureRun {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	run := &darwinObservationFixtureRun{
		dirty:  make(chan struct{}, 1),
		done:   make(chan struct{}),
		cancel: cancel,
	}
	go func() {
		run.err = observation.Run(ctx, func() {
			select {
			case run.dirty <- struct{}{}:
			default:
			}
		})
		close(run.done)
	}()
	t.Cleanup(func() {
		cancel()
		run.awaitDone(t)
	})
	return run
}

func (run *darwinObservationFixtureRun) awaitDirty(t *testing.T) {
	t.Helper()

	select {
	case <-run.dirty:
	case <-run.done:
		t.Fatalf("native observation ended before a dirty hint: %v", run.err)
	case <-time.After(darwinObservationTestTimeout):
		t.Fatal("native observation did not publish a directory hint")
	}
}

func (run *darwinObservationFixtureRun) awaitDone(t *testing.T) {
	t.Helper()

	select {
	case <-run.done:
	case <-time.After(darwinObservationTestTimeout):
		t.Fatal("native observation did not terminate")
	}
}

func requireDarwinObservationResync(t *testing.T, err error) {
	t.Helper()

	var status *extension.Error
	if !errors.As(err, &status) || status.Code != v1.Code_RESYNC_REQUIRED {
		t.Fatalf("error %v; want RESYNC_REQUIRED", err)
	}
}
