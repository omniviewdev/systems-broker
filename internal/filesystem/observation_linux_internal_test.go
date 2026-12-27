//go:build linux

package filesystem

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	linuxObservationTestTimeout    = 5 * time.Second
	linuxObservationTestRootWD     = 3
	linuxObservationTestAncestorWD = 7
	linuxObservationTestLeafWD     = 11
	linuxObservationTestLeafIndex  = 2
	linuxObservationTestCookie     = 19
)

type linuxObservationTestPump struct {
	dirty  chan struct{}
	done   chan error
	cancel context.CancelFunc
	joined bool
	result error
}

func TestLinuxObservationAttachWithoutEnumeration(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	writePOSIXFixture(t, filepath.Join(path, "existing-entry"), []byte("unread content"))
	root, observation := openLinuxObservationFixture(t, path, nil)
	if root.promotion != nil || root.capabilities.readSupported {
		t.Fatal("observation fixture unexpectedly acquired content capability")
	}
	evidence := observation.Evidence()
	if evidence.backend != "linux/inotify" || len(evidence.directoryIdentity) != linuxIdentityBytes ||
		len(evidence.limitations) == 0 {
		t.Fatalf("missing native identity or limited source evidence: %+v", evidence)
	}
	if !bytes.Equal(evidence.directoryIdentity, nativeMetadataFromStat(&observation.chain.stats[0]).GetIdentity()) {
		t.Fatal("observation evidence does not describe the held directory")
	}
	if len(observation.watchDirectories) != len(observation.chain.directories) {
		t.Fatal("observation did not arm every held directory")
	}
	for _, fd := range []int{observation.notifyFD, observation.wakeFD} {
		flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
		if err != nil || flags&unix.O_NONBLOCK == 0 {
			t.Fatalf("observation descriptor is not nonblocking: flags=%x err=%v", flags, err)
		}
		flags, err = unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
		if err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("observation descriptor survives exec: flags=%x err=%v", flags, err)
		}
	}
	var buffer [observationBufferBytes]byte
	if _, err := unix.Read(observation.notifyFD, buffer[:]); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("attachment generated an initial native hint: %v", err)
	}
	closePOSIXFixture(t, root)
	if err := observation.Revalidate(); err != nil {
		t.Fatalf("observation depends on the original root or content-helper lifetime: %v", err)
	}
}

func TestLinuxObservationMutationCancellationAndClose(t *testing.T) {
	t.Parallel()

	path := t.TempDir()
	_, observation := openLinuxObservationFixture(t, path, nil)
	pump := startLinuxObservationFixture(t, observation)
	name := string([]byte{'c', 'h', 'i', 'l', 'd', 0xff})
	writePOSIXFixture(t, filepath.Join(path, name), []byte("not observed"))
	pump.waitDirty(t)
	if err := observation.Revalidate(); err != nil {
		t.Fatalf("ordinary mutation changed directory identity: %v", err)
	}

	pump.cancel()
	if err := pump.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation did not wake and finish the native pump: %v", err)
	}
	closePOSIXFixture(t, observation)
	closePOSIXFixture(t, observation)
	if observation.notifyFD != -1 || observation.wakeFD != -1 || len(observation.chain.directories) != 0 {
		t.Fatal("close retained native descriptors or directory bindings")
	}
	requireLinuxNativeStatus(t, observation.Revalidate(), v1.Code_RESYNC_REQUIRED)
}

func TestLinuxObservationAncestorMoveOutAndReplacement(t *testing.T) {
	t.Parallel()

	for _, selected := range []bool{false, true} {
		name := "ancestor"
		if selected {
			name = "selected-directory"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			base := t.TempDir()
			rootPath := filepath.Join(base, "root")
			leafPath := filepath.Join(rootPath, "ancestor", "leaf")
			if err := os.MkdirAll(leafPath, 0o700); err != nil {
				t.Fatal(err)
			}
			_, observation := openLinuxObservationFixture(t, rootPath, [][]byte{[]byte("ancestor"), []byte("leaf")})
			if len(observation.watchDirectories) != len(observation.chain.directories) {
				t.Fatal("observation omitted ancestry sentinels")
			}
			pump := startLinuxObservationFixture(t, observation)
			movedPath := filepath.Join(rootPath, "ancestor")
			if selected {
				movedPath = leafPath
			}
			if err := os.Rename(movedPath, filepath.Join(base, "moved-out")); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(leafPath, 0o700); err != nil {
				t.Fatal(err)
			}

			requireLinuxNativeStatus(t, pump.wait(t), v1.Code_RESYNC_REQUIRED)
			requireLinuxNativeStatus(t, observation.Revalidate(), v1.Code_RESYNC_REQUIRED)
		})
	}
}

func TestLinuxObservationRevalidateRejectsReplacement(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	rootPath := filepath.Join(base, "root")
	leafPath := filepath.Join(rootPath, "ancestor", "leaf")
	if err := os.MkdirAll(leafPath, 0o700); err != nil {
		t.Fatal(err)
	}
	_, observation := openLinuxObservationFixture(t, rootPath, [][]byte{[]byte("ancestor"), []byte("leaf")})
	if err := os.Rename(filepath.Join(rootPath, "ancestor"), filepath.Join(base, "old-ancestor")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(leafPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// No native pump has consumed events. Revalidation must prove the rooted
	// binding itself, rather than trust a retained leaf descriptor or event.
	requireLinuxNativeStatus(t, observation.Revalidate(), v1.Code_RESYNC_REQUIRED)
}

func TestLinuxObservationAllowsHeldRootRename(t *testing.T) {
	t.Parallel()

	for _, nested := range []bool{false, true} {
		name := "root"
		if nested {
			name = "nested-selection"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireHeldRootRenameKeepsSelection(t, nested)
		})
	}
}

func requireHeldRootRenameKeepsSelection(t *testing.T, nested bool) {
	t.Helper()
	base := t.TempDir()
	rootPath := filepath.Join(base, "root")
	relative := ""
	var components [][]byte
	if nested {
		relative = filepath.Join("ancestor", "leaf")
		components = [][]byte{[]byte("ancestor"), []byte("leaf")}
	}
	if err := os.MkdirAll(filepath.Join(rootPath, relative), 0o700); err != nil {
		t.Fatal(err)
	}
	_, observation := openLinuxObservationFixture(t, rootPath, components)
	pump := startLinuxObservationFixture(t, observation)
	renamed := filepath.Join(base, "renamed-root")
	if err := os.Rename(rootPath, renamed); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rootPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := observation.Revalidate(); err != nil {
		t.Fatalf("held configured root rename lost the selection: %v", err)
	}
	writePOSIXFixture(t, filepath.Join(renamed, relative, "new-entry"), nil)
	pump.waitDirty(t)
	if err := observation.Revalidate(); err != nil {
		t.Fatalf("renamed root did not retain its original selected directory: %v", err)
	}
	pump.cancel()
	if err := pump.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("renamed root observation ended unexpectedly: %v", err)
	}
}

func TestLinuxObservationParserAcceptsOnlyInvalidationPayloads(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		descriptor uint32
		mask       uint32
		cookie     uint32
		payload    []byte
		leaf       int
		changed    bool
	}{
		{name: "root-rename", descriptor: linuxObservationTestRootWD, mask: unix.IN_MOVE_SELF,
			leaf: linuxObservationTestLeafIndex},
		{name: "root-selection-rename", descriptor: linuxObservationTestRootWD, mask: unix.IN_MOVE_SELF},
		{name: "raw-child-name", descriptor: linuxObservationTestLeafWD, mask: unix.IN_CREATE,
			payload: []byte{'x', 0xff, '\n'}, leaf: linuxObservationTestLeafIndex, changed: true},
		{
			name:       "child-rename",
			descriptor: linuxObservationTestLeafWD,
			mask:       unix.IN_MOVED_FROM | unix.IN_ISDIR,
			cookie:     linuxObservationTestCookie,
			payload:    []byte("child"),
			leaf:       linuxObservationTestLeafIndex,
			changed:    true,
		},
		{name: "leaf-attributes", descriptor: linuxObservationTestLeafWD, mask: unix.IN_ATTRIB,
			leaf: linuxObservationTestLeafIndex, changed: true},
		{name: "ancestor-attributes-revalidate", descriptor: linuxObservationTestAncestorWD, mask: unix.IN_ATTRIB,
			leaf: linuxObservationTestLeafIndex, changed: true},
		{name: "ancestor-child-attributes-revalidate", descriptor: linuxObservationTestAncestorWD, mask: unix.IN_ATTRIB,
			payload: []byte("child"), leaf: linuxObservationTestLeafIndex, changed: true},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			data := linuxObservationFixtureEvent(test.descriptor, test.mask, test.cookie, test.payload)
			changed, err := parseLinuxObservationEvents(data, linuxObservationFixtureWatches(), test.leaf)
			if err != nil || changed != test.changed {
				t.Fatalf("wrong native invalidation: changed=%v want=%v err=%v", changed, test.changed, err)
			}
		})
	}
}

func TestLinuxObservationParserLossOutranksBufferedDirtiness(t *testing.T) {
	t.Parallel()

	hint := linuxObservationFixtureEvent(linuxObservationTestLeafWD, unix.IN_CREATE, 0, []byte("entry"))
	cases := []struct {
		name       string
		descriptor uint32
		mask       uint32
	}{
		{name: "global-overflow-wd-minus-one", descriptor: math.MaxUint32, mask: unix.IN_Q_OVERFLOW},
		{name: "ancestor-move", descriptor: linuxObservationTestAncestorWD, mask: unix.IN_MOVE_SELF},
		{name: "leaf-move", descriptor: linuxObservationTestLeafWD, mask: unix.IN_MOVE_SELF},
		{name: "root-deletion", descriptor: linuxObservationTestRootWD, mask: unix.IN_DELETE_SELF},
		{name: "below-root-deletion", descriptor: linuxObservationTestAncestorWD, mask: unix.IN_DELETE_SELF},
		{name: "ignored", descriptor: linuxObservationTestLeafWD, mask: unix.IN_IGNORED},
		{name: "unmounted", descriptor: linuxObservationTestRootWD, mask: unix.IN_UNMOUNT},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			loss := linuxObservationFixtureEvent(test.descriptor, test.mask, 0, nil)
			for _, data := range [][]byte{append(bytes.Clone(hint), loss...), append(bytes.Clone(loss), hint...)} {
				changed, err := parseLinuxObservationEvents(data, linuxObservationFixtureWatches(),
					linuxObservationTestLeafIndex)
				if changed {
					t.Fatal("native loss retained a buffered dirty hint")
				}
				requireLinuxNativeStatus(t, err, v1.Code_RESYNC_REQUIRED)
			}
		})
	}
}

func TestLinuxObservationParserRejectsMalformedInput(t *testing.T) {
	t.Parallel()

	named := linuxObservationFixtureEvent(linuxObservationTestLeafWD, unix.IN_CREATE, 0, []byte("entry"))
	badPadding := bytes.Clone(named)
	badPadding[len(badPadding)-1] = 'x'
	noTerminator := linuxObservationFixtureEvent(linuxObservationTestLeafWD, unix.IN_CREATE, 0,
		bytes.Repeat([]byte{'x'}, linuxObservationHeaderBytes-1))
	noTerminator[len(noTerminator)-1] = 'x'
	unaligned := bytes.Clone(named)
	binary.NativeEndian.PutUint32(unaligned[linuxObservationLengthOffset:], linuxObservationHeaderBytes-1)
	oversized := bytes.Clone(named)
	binary.NativeEndian.PutUint32(oversized[linuxObservationLengthOffset:],
		linuxObservationNameLimit+linuxObservationHeaderBytes)
	overflowLength := bytes.Clone(named)
	binary.NativeEndian.PutUint32(overflowLength[linuxObservationLengthOffset:], math.MaxUint32)
	cases := []struct {
		name string
		data []byte
	}{
		{name: "empty"},
		{name: "short-header", data: make([]byte, linuxObservationHeaderBytes-1)},
		{name: "short-name", data: named[:len(named)-1]},
		{name: "short-trailing-record", data: append(bytes.Clone(named), 0)},
		{name: "unaligned-name", data: unaligned},
		{name: "oversized-name", data: oversized},
		{name: "overflowing-length", data: overflowLength},
		{name: "over-buffer-limit", data: make([]byte, observationBufferBytes+1)},
		{name: "nonzero-padding", data: badPadding},
		{name: "missing-name-terminator", data: noTerminator},
		{name: "empty-child-name", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_CREATE, 0, []byte{})},
		{name: "slash-in-name", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_CREATE, 0, []byte("a/b"))},
		{name: "dot-name", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_CREATE, 0, []byte("."))},
		{name: "dot-dot-name", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_CREATE, 0, []byte(".."))},
		{name: "missing-child-name", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_CREATE, 0, nil)},
		{name: "named-self-event", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_MOVE_SELF, 0, []byte("entry"))},
		{name: "cookie-without-rename", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD, unix.IN_ATTRIB,
			linuxObservationTestCookie, nil)},
		{name: "unknown-mask", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD, unix.IN_OPEN, 0, nil)},
		{name: "modifier-without-event", data: linuxObservationFixtureEvent(linuxObservationTestLeafWD,
			unix.IN_ISDIR, 0, nil)},
		{name: "unknown-watch", data: linuxObservationFixtureEvent(math.MaxInt32, unix.IN_ATTRIB, 0, nil)},
		{name: "negative-watch", data: linuxObservationFixtureEvent(math.MaxUint32-1, unix.IN_ATTRIB, 0, nil)},
		{name: "minus-one-without-overflow", data: linuxObservationFixtureEvent(math.MaxUint32,
			unix.IN_ATTRIB, 0, nil)},
		{name: "unrequested-ancestor-event", data: linuxObservationFixtureEvent(linuxObservationTestAncestorWD,
			unix.IN_CREATE, 0, []byte("entry"))},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			changed, err := parseLinuxObservationEvents(test.data, linuxObservationFixtureWatches(),
				linuxObservationTestLeafIndex)
			if changed {
				t.Fatal("malformed native data produced a dirty hint")
			}
			requireLinuxNativeStatus(t, err, v1.Code_RESYNC_REQUIRED)
		})
	}
}

func openLinuxObservationFixture(t *testing.T, path string, components [][]byte) (*posixRoot, *linuxObservation) {
	t.Helper()

	file, err := openPOSIXRootDirectory(path)
	if err != nil {
		t.Fatal(err)
	}
	root := &posixRoot{
		file: file,
		directoryReader: func(*os.File) (posixDirectoryReader, error) {
			t.Error("observation attempted directory enumeration")

			return nil, os.ErrInvalid
		},
	}
	t.Cleanup(func() { closePOSIXFixture(t, root) })
	native, err := root.OpenObservation(components)
	if err != nil {
		t.Fatal(err)
	}
	observation, ok := native.(*linuxObservation)
	if !ok {
		t.Fatalf("unexpected Linux observation implementation: %T", native)
	}
	t.Cleanup(func() { closePOSIXFixture(t, observation) })

	return root, observation
}

func startLinuxObservationFixture(t *testing.T, observation *linuxObservation) *linuxObservationTestPump {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	pump := &linuxObservationTestPump{dirty: make(chan struct{}, 1), done: make(chan error, 1), cancel: cancel}
	go func() {
		pump.done <- observation.Run(ctx, func() {
			select {
			case pump.dirty <- struct{}{}:
			default:
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		_ = pump.wait(t)
	})

	return pump
}

func (pump *linuxObservationTestPump) waitDirty(t *testing.T) {
	t.Helper()

	select {
	case <-pump.dirty:
	case err := <-pump.done:
		pump.joined, pump.result = true, err
		t.Fatalf("observation ended before mutation hint: %v", err)
	case <-time.After(linuxObservationTestTimeout):
		t.Fatal("native observation did not invalidate after a directory mutation")
	}
}

func (pump *linuxObservationTestPump) wait(t *testing.T) error {
	t.Helper()

	if !pump.joined {
		select {
		case pump.result = <-pump.done:
			pump.joined = true
		case <-time.After(linuxObservationTestTimeout):
			t.Fatal("native observation did not finish or join cancellation")
		}
	}

	return pump.result
}

func linuxObservationFixtureEvent(descriptor, mask, cookie uint32, name []byte) []byte {
	nameBytes := 0
	if name != nil {
		nameBytes = (len(name) + linuxObservationHeaderBytes) / linuxObservationHeaderBytes * linuxObservationHeaderBytes
	}
	data := make([]byte, linuxObservationHeaderBytes+nameBytes)
	binary.NativeEndian.PutUint32(data, descriptor)
	binary.NativeEndian.PutUint32(data[linuxObservationMaskOffset:], mask)
	binary.NativeEndian.PutUint32(data[linuxObservationCookieOffset:], cookie)
	binary.NativeEndian.PutUint32(data[linuxObservationLengthOffset:], uint32(nameBytes))
	copy(data[linuxObservationHeaderBytes:], name)

	return data
}

func linuxObservationFixtureWatches() map[int]int {
	return map[int]int{
		linuxObservationTestRootWD:     0,
		linuxObservationTestAncestorWD: 1,
		linuxObservationTestLeafWD:     linuxObservationTestLeafIndex,
	}
}
