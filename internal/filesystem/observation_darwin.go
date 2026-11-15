//go:build darwin

package filesystem

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	nativeObservationDirectoryFlags = unix.O_EVTONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	darwinObservationCancelIdent    = 1
	darwinObservationEventLimit     = observationPathLimit + 2
	darwinObservationTerminalNotes  = unix.NOTE_DELETE | unix.NOTE_REVOKE
	darwinObservationDirtyNotes     = unix.NOTE_WRITE | unix.NOTE_ATTRIB | unix.NOTE_LINK | unix.NOTE_EXTEND
	// The retained reader factory duplicates one descriptor and calls fdopendir.
	darwinReconciliationReaderCalls = 2
)

type darwinObservation struct {
	chain     *observationChain
	queue     *os.File
	evidence  observationEvidence
	closeOnce sync.Once
	closeErr  error
}

func (root *posixRoot) OpenObservation(components [][]byte) (nativeObservation, error) {
	chain, err := root.openObservationChain(components)
	if err != nil {
		return nil, err
	}
	queue, err := newDarwinObservationQueue()
	if err != nil {
		return nil, errors.Join(err, chain.close())
	}
	observation := &darwinObservation{
		chain: chain,
		queue: queue,
		evidence: observationEvidence{
			backend:           "darwin/kqueue-vnode",
			directoryIdentity: chain.identity,
			limitations: []string{
				"immediate-directory invalidation hints only; no child names, change counts, or content coverage",
				"explicit listing starts a new interval, not an atomic or permanently fresh snapshot",
				"no recursive observation, replay, or automatic reattachment",
			},
		},
	}
	if err = observation.arm(); err != nil {
		return nil, errors.Join(err, observation.Close())
	}
	if err = observation.Revalidate(); err != nil {
		return nil, errors.Join(err, observation.Close())
	}
	return observation, nil
}

func (observation *darwinObservation) Evidence() observationEvidence {
	return observation.evidence
}

func (observation *darwinObservation) Revalidate() error {
	return observation.chain.revalidate()
}

func (observation *darwinObservation) OpenReconciliationDirectory(
	ctx context.Context,
	work *observationWork,
) (nativeReconciliationDirectory, error) {
	return observation.chain.openReconciliationDirectory(ctx, work, darwinReconciliationReaderCalls)
}

func (observation *darwinObservation) RevalidateReconciliation(ctx context.Context, work *observationWork) error {
	return observation.chain.revalidateBounded(ctx, work)
}

func (observation *darwinObservation) Run(ctx context.Context, dirty func()) error {
	queueFD := int(observation.queue.Fd())
	wakeDone := make(chan struct{})
	var wakeErr error
	stopWake := context.AfterFunc(ctx, func() {
		defer close(wakeDone)
		wakeErr = triggerDarwinObservation(queueFD)
	})

	runErr := observation.run(ctx, queueFD, dirty)
	// A stopped callback never ran. Otherwise join it before the caller may close
	// the kqueue and reuse its descriptor for another source.
	if !stopWake() {
		<-wakeDone
	}
	if wakeErr != nil {
		return observationBindingLost()
	}
	return runErr
}

func (observation *darwinObservation) Close() error {
	observation.closeOnce.Do(func() {
		// Remove the registrations before releasing any watched descriptor.
		observation.closeErr = errors.Join(observation.queue.Close(), observation.chain.close())
	})
	return observation.closeErr
}

func (observation *darwinObservation) arm() error {
	queueFD := int(observation.queue.Fd())
	if err := registerDarwinObservation(queueFD, unix.Kevent_t{
		Ident:  darwinObservationCancelIdent,
		Filter: unix.EVFILT_USER,
	}); err != nil {
		return err
	}
	for index, directory := range observation.chain.directories {
		notes := uint32(darwinObservationTerminalNotes | unix.NOTE_RENAME)
		if index == len(observation.chain.directories)-1 {
			notes |= darwinObservationDirtyNotes
		}
		if err := registerDarwinObservation(queueFD, unix.Kevent_t{
			Ident:  uint64(directory.Fd()),
			Filter: unix.EVFILT_VNODE,
			Fflags: notes,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (observation *darwinObservation) run(ctx context.Context, queueFD int, dirty func()) error {
	var events [darwinObservationEventLimit]unix.Kevent_t
	rootFD := uint64(observation.chain.directories[0].Fd())
	leafFD := uint64(observation.chain.directories[len(observation.chain.directories)-1].Fd())
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := unix.Kevent(queueFD, nil, events[:], nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return observationBindingLost()
		}
		changed, err := classifyDarwinObservationEvents(events[:count], rootFD, leafFD)
		if err != nil {
			return err
		}
		if err = ctx.Err(); err != nil {
			return err
		}
		if changed {
			// The owner supplies a nonblocking, coalesced invalidation signal.
			dirty()
		}
	}
}

func newDarwinObservationQueue() (*os.File, error) {
	// Darwin has no close-on-exec flag on kqueue creation. Match the descriptor
	// creation lock used by the standard library before setting FD_CLOEXEC.
	syscall.ForkLock.RLock()
	fd, err := unix.Kqueue()
	if err != nil {
		syscall.ForkLock.RUnlock()
		return nil, err
	}
	_, err = unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC)
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), "filesystem-observation-kqueue"), nil
}

func registerDarwinObservation(queueFD int, change unix.Kevent_t) error {
	change.Flags = unix.EV_ADD | unix.EV_CLEAR | unix.EV_RECEIPT
	changes := [1]unix.Kevent_t{change}
	var receipts [1]unix.Kevent_t
	count, err := unix.Kevent(queueFD, changes[:], receipts[:], nil)
	if err != nil {
		return err
	}
	if count != 1 || receipts[0].Ident != change.Ident || receipts[0].Filter != change.Filter ||
		receipts[0].Flags&unix.EV_ERROR == 0 || receipts[0].Data != 0 {
		return extension.Status(v1.Code_UNSUPPORTED, "native filesystem observation registration was not accepted")
	}
	return nil
}

func triggerDarwinObservation(queueFD int) error {
	changes := [1]unix.Kevent_t{{
		Ident:  darwinObservationCancelIdent,
		Filter: unix.EVFILT_USER,
		Fflags: unix.NOTE_TRIGGER,
	}}
	for {
		_, err := unix.Kevent(queueFD, changes[:], nil, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func classifyDarwinObservationEvents(events []unix.Kevent_t, rootFD, leafFD uint64) (bool, error) {
	changed := false
	for index := range events {
		event := &events[index]
		if event.Flags&(unix.EV_ERROR|unix.EV_EOF) != 0 {
			return false, observationBindingLost()
		}
		switch event.Filter {
		case unix.EVFILT_USER:
			if event.Ident != darwinObservationCancelIdent {
				return false, observationBindingLost()
			}
		case unix.EVFILT_VNODE:
			if event.Fflags&darwinObservationTerminalNotes != 0 ||
				(event.Fflags&unix.NOTE_RENAME != 0 && event.Ident != rootFD) {
				return false, observationBindingLost()
			}
			if event.Ident == leafFD && event.Fflags&darwinObservationDirtyNotes != 0 {
				changed = true
			}
		default:
			return false, observationBindingLost()
		}
	}
	return changed, nil
}

func observationIdentityMatches(left, right *unix.Stat_t) bool {
	return left.Dev == right.Dev && left.Ino == right.Ino && left.Gen == right.Gen
}
