//go:build linux

package filesystem

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"strconv"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeObservationDirectoryFlags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	linuxObservationChildMask       = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO
	linuxObservationDirtyMask       = linuxObservationChildMask | unix.IN_ATTRIB
	linuxObservationSentinelMask    = unix.IN_ATTRIB | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_UNMOUNT
	linuxObservationSelfMask        = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_UNMOUNT | unix.IN_IGNORED
	linuxObservationLossMask        = unix.IN_DELETE_SELF | unix.IN_UNMOUNT | unix.IN_IGNORED
	linuxObservationAllowedMask     = linuxObservationDirtyMask | linuxObservationSelfMask |
		unix.IN_Q_OVERFLOW | unix.IN_ISDIR
	linuxObservationHeaderBytes  = unix.SizeofInotifyEvent
	linuxObservationMaskOffset   = 4
	linuxObservationCookieOffset = 8
	linuxObservationLengthOffset = 12
	linuxObservationNameLimit    = 256
	linuxObservationEventFDBytes = 8
	linuxObservationPollSources  = 2
)

type linuxObservation struct {
	chain            *observationChain
	evidence         observationEvidence
	watchDirectories map[int]int
	notifyFD         int
	wakeFD           int
	lost             atomic.Bool
	closeOnce        sync.Once
	closeErr         error
}

// linuxObservationEvent deliberately retains no name or rename cookie.
type linuxObservationEvent struct {
	descriptor uint32
	mask       uint32
	size       int
}

func (root *posixRoot) OpenObservation(components [][]byte) (nativeObservation, error) {
	chain, err := root.openObservationChain(components)
	if err != nil {
		return nil, err
	}
	observation := &linuxObservation{
		chain: chain, notifyFD: -1, wakeFD: -1,
		watchDirectories: make(map[int]int, len(chain.directories)),
		evidence: observationEvidence{
			backend:           "linux/inotify",
			directoryIdentity: chain.identity,
			limitations: []string{
				"Immediate-directory invalidation only; notifications may coalesce " +
					"and do not identify or count changes.",
				"No recursive or content coverage, complete audit log, or atomic snapshot; " +
					"refresh explicitly after invalidation.",
				"Coverage depends on the filesystem; remote changes, mmap writes, outside hard links, " +
					"and mount overlays may be unreported.",
			},
		},
	}
	if err = observation.attach(); err != nil {
		return nil, errors.Join(err, observation.Close())
	}

	return observation, nil
}

func (observation *linuxObservation) Evidence() observationEvidence {
	return observation.evidence
}

func (observation *linuxObservation) Revalidate() error {
	if observation.lost.Load() {
		return linuxObservationLost()
	}
	if err := observation.chain.revalidate(); err != nil {
		observation.lost.Store(true)

		return err
	}
	if observation.lost.Load() {
		return linuxObservationLost()
	}

	return nil
}

func (observation *linuxObservation) OpenReconciliationDirectory(
	ctx context.Context,
	work *observationWork,
) (nativeReconciliationDirectory, error) {
	if observation.lost.Load() {
		return nil, linuxObservationLost()
	}
	directory, err := observation.chain.openReconciliationDirectory(ctx, work, 0)
	if err != nil {
		return nil, err
	}
	if observation.lost.Load() {
		return nil, errors.Join(linuxObservationLost(), directory.Close())
	}
	return directory, nil
}

func (observation *linuxObservation) RevalidateReconciliation(ctx context.Context, work *observationWork) error {
	if observation.lost.Load() {
		return linuxObservationLost()
	}
	if err := observation.chain.revalidateBounded(ctx, work); err != nil {
		if status, ok := errors.AsType[*extension.Error](err); ok && status.Code == v1.Code_RESYNC_REQUIRED {
			observation.lost.Store(true)
		}
		return err
	}
	if observation.lost.Load() {
		return linuxObservationLost()
	}
	return nil
}

func (observation *linuxObservation) Run(ctx context.Context, dirty func()) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	notifyFD, wakeFD := observation.notifyFD, observation.wakeFD
	if observation.lost.Load() || notifyFD < 0 || notifyFD > math.MaxInt32 ||
		wakeFD < 0 || wakeFD > math.MaxInt32 {
		return linuxObservationLost()
	}

	wakeDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(wakeDone)
		observation.wake()
	})
	defer func() {
		if !stop() {
			<-wakeDone
		}
	}()

	var buffer [observationBufferBytes]byte
	poll := [linuxObservationPollSources]unix.PollFd{
		{Fd: int32(notifyFD), Events: unix.POLLIN},
		{Fd: int32(wakeFD), Events: unix.POLLIN},
	}

	return observation.poll(ctx, dirty, poll[:], buffer[:])
}

func (observation *linuxObservation) Close() error {
	observation.closeOnce.Do(func() {
		observation.lost.Store(true)
		if observation.notifyFD >= 0 {
			observation.closeErr = errors.Join(observation.closeErr, unix.Close(observation.notifyFD))
			observation.notifyFD = -1
		}
		if observation.wakeFD >= 0 {
			observation.closeErr = errors.Join(observation.closeErr, unix.Close(observation.wakeFD))
			observation.wakeFD = -1
		}
		observation.closeErr = errors.Join(observation.closeErr, observation.chain.close())
		observation.evidence = observationEvidence{}
	})

	return observation.closeErr
}

func (observation *linuxObservation) attach() error {
	// Observation owns this verification independently of content capability and
	// the root's optional regular-file promotion descriptor.
	bridge, err := openLinuxProcDescriptors()
	if err != nil {
		return extension.Status(
			v1.Code_UNSUPPORTED,
			"filesystem observation requires a verified procfs descriptor bridge",
		)
	}
	attachErr := observation.openDescriptors()
	if attachErr == nil {
		attachErr = observation.armDirectories(bridge)
	}
	closeErr := bridge.Close()
	if attachErr != nil || closeErr != nil {
		return errors.Join(attachErr, closeErr)
	}

	return observation.Revalidate()
}

func (observation *linuxObservation) openDescriptors() error {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return err
	}
	observation.notifyFD = fd
	fd, err = unix.Eventfd(0, unix.EFD_NONBLOCK|unix.EFD_CLOEXEC)
	if err != nil {
		return err
	}
	observation.wakeFD = fd

	return nil
}

func (observation *linuxObservation) armDirectories(bridge *os.File) error {
	var bridgeStat unix.Stat_t
	if err := unix.Fstat(int(bridge.Fd()), &bridgeStat); err != nil {
		return err
	}
	// Only decimal held descriptor names cross this independently verified
	// procfs bridge. No configured path or directory-entry event name is used.
	prefix := "/proc/self/fd/" + strconv.Itoa(int(bridge.Fd()))
	fd, err := openLinuxObservationDescriptor(prefix, &bridgeStat)
	if err != nil {
		return err
	}
	if err = unix.Close(fd); err != nil {
		return err
	}

	for index, directory := range observation.chain.directories {
		mask := uint32(linuxObservationSentinelMask | unix.IN_ONLYDIR | unix.IN_MASK_CREATE)
		if index == len(observation.chain.directories)-1 {
			mask |= linuxObservationDirtyMask
		}
		path := prefix + "/" + strconv.Itoa(int(directory.Fd()))
		descriptor, attachErr := observation.armDirectory(path, &observation.chain.stats[index], mask)
		if attachErr != nil {
			return attachErr
		}
		if _, exists := observation.watchDirectories[descriptor]; exists {
			return observationBindingLost()
		}
		observation.watchDirectories[descriptor] = index
	}

	return nil
}

func (observation *linuxObservation) armDirectory(path string, expected *unix.Stat_t, mask uint32) (int, error) {
	// Keep one transient validation descriptor through attachment. Along with
	// the chain, procfs bridge, inotify and eventfd this uses at most 37 handles.
	fd, err := openLinuxObservationDescriptor(path, expected)
	if err != nil {
		return -1, err
	}
	descriptor, attachErr := unix.InotifyAddWatch(observation.notifyFD, path, mask)
	closeErr := unix.Close(fd)
	if attachErr != nil || closeErr != nil {
		return -1, errors.Join(attachErr, closeErr)
	}

	return descriptor, nil
}

func (observation *linuxObservation) poll(
	ctx context.Context,
	dirty func(),
	sources []unix.PollFd,
	buffer []byte,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if observation.lost.Load() {
			return linuxObservationLost()
		}
		_, err := unix.Poll(sources, -1)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if cancellation := ctx.Err(); cancellation != nil {
			return cancellation
		}
		if err != nil || sources[0].Revents&^unix.POLLIN != 0 || sources[1].Revents != 0 {
			return observation.lose()
		}
		if sources[0].Revents&unix.POLLIN == 0 {
			continue
		}
		changed, readErr := observation.readEvents(ctx, buffer)
		if readErr != nil {
			return readErr
		}
		if observation.lost.Load() {
			return linuxObservationLost()
		}
		if changed {
			// The controller provides a nonblocking, single-dirty-flag signal.
			dirty()
		}
	}
}

func (observation *linuxObservation) readEvents(ctx context.Context, buffer []byte) (bool, error) {
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		count, err := unix.Read(observation.notifyFD, buffer)
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case errors.Is(err, unix.EAGAIN):
			return false, nil
		case err != nil || count <= 0:
			return false, observation.lose()
		}
		dirty, parseErr := parseLinuxObservationEvents(buffer[:count], observation.watchDirectories,
			len(observation.chain.directories)-1)
		if parseErr != nil {
			observation.lost.Store(true)

			return false, parseErr
		}
		// Publish at most one hint per bounded read. Waiting for an empty
		// native queue could starve invalidation during sustained mutation.
		return dirty, nil
	}
}

func (observation *linuxObservation) wake() {
	var value [linuxObservationEventFDBytes]byte
	binary.NativeEndian.PutUint64(value[:], 1)
	for {
		_, err := unix.Write(observation.wakeFD, value[:])
		if !errors.Is(err, unix.EINTR) {
			// EAGAIN already means readable. Close cannot race this callback:
			// Run joins it before the owner may release either descriptor.
			return
		}
	}
}

func (observation *linuxObservation) lose() error {
	observation.lost.Store(true)

	return linuxObservationLost()
}

func observationIdentityMatches(actual, expected *unix.Stat_t) bool {
	return actual.Mode&unix.S_IFMT == unix.S_IFDIR && actual.Dev == expected.Dev && actual.Ino == expected.Ino
}

func openLinuxObservationDescriptor(path string, expected *unix.Stat_t) (int, error) {
	// Following the kernel's descriptor magic links is intentional here. All
	// ordinary rooted traversal remains directory-only and no-follow.
	fd, err := unix.Open(path, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	var actual unix.Stat_t
	statErr := unix.Fstat(fd, &actual)
	if statErr != nil {
		return -1, errors.Join(statErr, unix.Close(fd))
	}
	if !observationIdentityMatches(&actual, expected) {
		return -1, errors.Join(observationBindingLost(), unix.Close(fd))
	}

	return fd, nil
}

func parseLinuxObservationEvents(data []byte, directories map[int]int, leaf int) (bool, error) {
	if len(data) == 0 || len(data) > observationBufferBytes {
		return false, linuxObservationLost()
	}
	changed := false
	for len(data) != 0 {
		event, err := parseLinuxObservationEvent(data)
		if err != nil {
			return false, err
		}
		// IN_Q_OVERFLOW has wd=-1 and invalidates the entire source. It must
		// precede ordinary descriptor checks and suppress every buffered hint.
		if event.mask&unix.IN_Q_OVERFLOW != 0 || event.descriptor > math.MaxInt32 {
			return false, linuxObservationLost()
		}
		directory, exists := directories[int(event.descriptor)]
		if !exists {
			return false, linuxObservationLost()
		}
		allowed := uint32(linuxObservationSentinelMask | unix.IN_IGNORED | unix.IN_ISDIR)
		if directory == leaf {
			allowed |= linuxObservationDirtyMask
		}
		if event.mask&^allowed != 0 || event.mask&linuxObservationLossMask != 0 ||
			(directory != 0 && event.mask&unix.IN_MOVE_SELF != 0) {
			return false, linuxObservationLost()
		}
		if (directory == leaf && event.mask&linuxObservationDirtyMask != 0) || event.mask&unix.IN_ATTRIB != 0 {
			// Ancestor attributes also request controller revalidation. This
			// never interprets an event name as a path or authorizes a lookup.
			changed = true
		}
		data = data[event.size:]
	}

	return changed, nil
}

func parseLinuxObservationEvent(data []byte) (linuxObservationEvent, error) {
	if len(data) < linuxObservationHeaderBytes {
		return linuxObservationEvent{}, linuxObservationLost()
	}
	nameBytes := binary.NativeEndian.Uint32(data[linuxObservationLengthOffset:linuxObservationHeaderBytes])
	if nameBytes > linuxObservationNameLimit || nameBytes%linuxObservationHeaderBytes != 0 {
		return linuxObservationEvent{}, linuxObservationLost()
	}
	size := linuxObservationHeaderBytes + int(nameBytes)
	if size > len(data) {
		return linuxObservationEvent{}, linuxObservationLost()
	}
	mask := binary.NativeEndian.Uint32(data[linuxObservationMaskOffset:linuxObservationCookieOffset])
	cookie := binary.NativeEndian.Uint32(data[linuxObservationCookieOffset:linuxObservationLengthOffset])
	if !validLinuxObservationPayload(mask, cookie, data[linuxObservationHeaderBytes:size]) {
		return linuxObservationEvent{}, linuxObservationLost()
	}

	return linuxObservationEvent{
		descriptor: binary.NativeEndian.Uint32(data[:linuxObservationMaskOffset]), mask: mask, size: size,
	}, nil
}

func validLinuxObservationPayload(mask, cookie uint32, name []byte) bool {
	if mask&^linuxObservationAllowedMask != 0 || mask&^uint32(unix.IN_ISDIR) == 0 {
		return false
	}
	if cookie != 0 && mask&(unix.IN_MOVED_FROM|unix.IN_MOVED_TO) == 0 {
		return false
	}
	if len(name) == 0 {
		return mask&linuxObservationChildMask == 0
	}
	if mask&linuxObservationDirtyMask == 0 || mask&(linuxObservationSelfMask|unix.IN_Q_OVERFLOW) != 0 {
		return false
	}
	terminator := bytes.IndexByte(name, 0)
	if terminator <= 0 || bytes.IndexByte(name[:terminator], '/') >= 0 ||
		bytes.Equal(name[:terminator], []byte(".")) || bytes.Equal(name[:terminator], []byte("..")) {
		return false
	}
	for _, value := range name[terminator:] {
		if value != 0 {
			return false
		}
	}

	return true
}

func linuxObservationLost() error {
	return extension.Status(v1.Code_RESYNC_REQUIRED, "filesystem observation native notifications lost continuity")
}
