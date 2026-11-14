//go:build linux

package linuxprocess

import (
	"context"
	"errors"
	"math"
	"os"
	"strconv"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const maxActionSignal = 64 // The typed action contract accepts Linux signals 1..64.

type pidfdOps struct {
	open   func(int, int) (int, error)
	signal func(int, unix.Signal, *unix.Siginfo, int) error
	close  func(int) error
}

// Execute accepts only typed POSIX signals. SIGTERM (15) requests termination;
// SIGKILL (9) requests force termination. Runtime authorization is independent.
func (p *probe) Execute(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	return p.execute(ctx, request, pidfdOps{open: unix.PidfdOpen, signal: unix.PidfdSendSignal, close: unix.Close})
}

func (p *probe) execute(ctx context.Context, request *v1.Request, ops pidfdOps) (*v1.Batch, error) {
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	reference, err := validateAction(request)
	if err != nil {
		return nil, err
	}
	if !p.live {
		return nil, extension.Status(v1.Code_POLICY_DENIED, "Fixture process probes cannot execute actions")
	}
	started := p.now()
	// Pin the target first. Never signal a numeric PID, including on old kernels.
	fd, err := ops.open(int(reference.GetPid()), 0)
	if err != nil {
		return nil, nativeError(ctx, err, "open pidfd")
	}
	identity, actionErr := p.signalPinned(ctx, request, reference, fd, ops)
	if closeErr := ops.close(fd); closeErr != nil {
		return nil, errors.Join(actionErr, nativeError(ctx, closeErr, "close pidfd"))
	}
	if actionErr != nil {
		return nil, actionErr
	}
	ended := p.now()
	return &v1.Batch{
		Metadata: &v1.Metadata{
			HostId:           identity.host,
			BootId:           identity.boot,
			Namespace:        reference.GetNamespace(),
			ObservedUnixNano: ended.UnixNano(),
			Source:           "linux/pidfd",
		},
		Kind:                    v1.EventKind_UPDATE,
		SourceType:              "native-action",
		CollectionStartUnixNano: started.UnixNano(),
		CollectionEndUnixNano:   ended.UnixNano(),
	}, nil
}

func (p *probe) signalPinned(
	ctx context.Context,
	request *v1.Request,
	reference *v1.ProcessRef,
	fd int,
	ops pidfdOps,
) (facts, error) {
	if ctx.Err() != nil {
		return facts{}, contextError(ctx)
	}
	root, proc, err := p.openRoots()
	if err != nil {
		return facts{}, nativeError(ctx, err, "verify procfs identity")
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	identity, err := s.verifyAction(root, proc, reference)
	if err != nil {
		return identity, err
	}
	if ctx.Err() != nil {
		return identity, contextError(ctx)
	}
	if err = ops.signal(fd, unix.Signal(request.GetAction().GetSignal()), nil, 0); err != nil {
		if errors.Is(err, unix.EINVAL) {
			return identity, extension.Status(v1.Code_UNSUPPORTED, "Kernel rejected the pidfd signal operation")
		}
		return identity, nativeError(ctx, err, "send pidfd signal")
	}
	return identity, nil
}

func validateAction(request *v1.Request) (*v1.ProcessRef, error) {
	if request.GetOperation() != v1.Operation_EXECUTE || request.GetAction().GetProcess() == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "EXECUTE requires a typed process reference and signal")
	}
	reference := request.GetAction().GetProcess()
	if !validIdentity(reference.GetHostId(), false) || !validIdentity(reference.GetBootId(), true) ||
		!validNamespace(reference.GetNamespace()) || reference.GetPid() == 0 ||
		uint64(reference.GetPid()) > math.MaxInt32 ||
		request.GetAction().GetSignal() < 1 || request.GetAction().GetSignal() > maxActionSignal {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"A complete process reference and signal in 1..64 are required",
		)
	}
	id := stableID(
		reference.GetHostId(),
		reference.GetBootId(),
		reference.GetNamespace(),
		reference.GetPid(),
		reference.GetStartToken(),
	)
	if request.GetId() != "" && request.GetId() != id {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "Request ID does not match the process reference")
	}
	return reference, nil
}

func (s *scan) verifyAction(root, proc *os.Root, reference *v1.ProcessRef) (facts, error) {
	identity, err := s.facts(root, proc)
	if err != nil {
		return identity, nativeError(s.ctx, err, "verify host, boot and PID namespace identity")
	}
	if identity.host != reference.GetHostId() || identity.boot != reference.GetBootId() {
		return identity, extension.Status(v1.Code_STALE_IDENTITY, "Host or boot identity no longer matches")
	}
	if err = s.verifyCallerPID(proc); err != nil {
		return identity, err
	}
	if err = s.verifyTarget(proc, reference); err != nil {
		return identity, err
	}
	return identity, nil
}

func (s *scan) verifyCallerPID(proc *os.Root) error {
	// Inherited proc mounts may expose PIDs from an ancestor PID namespace.
	self, err := proc.OpenRoot("self")
	if err != nil {
		return nativeError(s.ctx, err, "verify caller PID namespace")
	}
	defer self.Close()
	stat, err := s.stat(self)
	if err != nil {
		return nativeError(s.ctx, err, "verify caller PID namespace")
	}
	callerPID := os.Getpid()
	if callerPID <= 0 || callerPID > math.MaxInt32 || stat.pid != uint32(callerPID) {
		return extension.Status(v1.Code_UNSUPPORTED, "Procfs PID values do not match the caller PID namespace")
	}
	return nil
}

func (s *scan) verifyTarget(proc *os.Root, reference *v1.ProcessRef) error {
	target, err := proc.OpenRoot(strconv.FormatUint(uint64(reference.GetPid()), 10))
	if err != nil {
		return nativeError(s.ctx, err, "verify process lifetime")
	}
	defer target.Close()
	first, err := s.stat(target)
	if err != nil {
		return nativeError(s.ctx, err, "verify process lifetime")
	}
	namespace, err := s.namespace(target)
	if err != nil {
		return nativeError(s.ctx, err, "verify process namespace")
	}
	last, err := s.stat(target)
	if err != nil {
		return nativeError(s.ctx, err, "reverify process lifetime")
	}
	lastNamespace, err := s.namespace(target)
	if err != nil {
		return nativeError(s.ctx, err, "reverify process namespace")
	}
	if first.pid != reference.GetPid() || last.pid != reference.GetPid() ||
		first.start != reference.GetStartToken() || last.start != reference.GetStartToken() ||
		namespace != reference.GetNamespace() || lastNamespace != reference.GetNamespace() {
		return extension.Status(v1.Code_STALE_IDENTITY, "Process lifetime or PID namespace no longer matches")
	}
	return nil
}
