//go:build linux

package linuxprocess //nolint:testpackage // Pidfd ordering and lifetime-race fixtures require private action hooks.

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func actionRequest(reference *v1.ProcessRef, signal int32) *v1.Request {
	return &v1.Request{Operation: v1.Operation_EXECUTE, Action: &v1.Action{Process: reference, Signal: signal}}
}

type actionCalls struct {
	opened, sent, closed int
	pid                  int
	signal               unix.Signal
}

func testPIDFDOps(t *testing.T, calls *actionCalls) pidfdOps {
	t.Helper()
	return pidfdOps{
		open: func(pid, flags int) (int, error) {
			if flags != 0 {
				t.Fatalf("pidfd_open flags=%d", flags)
			}
			calls.opened++
			calls.pid = pid
			return 71, nil
		},
		signal: func(fd int, signal unix.Signal, info *unix.Siginfo, flags int) error {
			if fd != 71 || info != nil || flags != 0 || calls.opened != 1 {
				t.Fatal("signal did not use pinned pidfd")
			}
			calls.sent++
			calls.signal = signal
			return nil
		},
		close: func(fd int) error {
			if fd != 71 {
				t.Fatalf("closed wrong pidfd %d", fd)
			}
			calls.closed++
			return nil
		},
	}
}

func TestActionFixtureDefaultDeny(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, 42)
	reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
	var calls actionCalls
	_, err := p.execute(t.Context(), actionRequest(reference, 15), testPIDFDOps(t, &calls))
	requireCode(t, err, v1.Code_POLICY_DENIED)
	if calls.opened != 0 || calls.sent != 0 {
		t.Fatal("fixture root reached pidfd system calls")
	}
	if !strings.Contains(p.Descriptor().GetDescription(), "denied by server policy") {
		t.Fatal("descriptor must state action policy default")
	}
}

func TestActionSignalsAndCompleteReference(t *testing.T) {
	t.Parallel()
	for _, signal := range []int32{1, int32(unix.SIGKILL), int32(unix.SIGTERM), maxActionSignal} {
		t.Run(strconv.FormatInt(int64(signal), 10), func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, 42)
			reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
			p.live = true // Exercise the action verifier without sending native signals.
			var calls actionCalls
			ops := verifiedPIDFDOps(t, p, &calls)
			batch, err := p.execute(t.Context(), actionRequest(reference, signal), ops)
			if err != nil {
				t.Fatal(err)
			}
			if calls.opened != 1 || calls.sent != 1 || calls.closed != 1 || calls.pid != 42 ||
				calls.signal != unix.Signal(signal) {
				t.Fatalf("wrong action calls: %#v", calls)
			}
			if len(batch.GetRecords()) != 0 || batch.GetMetadata().GetSource() != "linux/pidfd" {
				t.Fatalf("action must acknowledge acceptance, not fabricate an exit: %v", batch)
			}
		})
	}
}

func verifiedPIDFDOps(t *testing.T, p *probe, calls *actionCalls) pidfdOps {
	t.Helper()
	ops := testPIDFDOps(t, calls)
	verifiedStats := 0
	p.readFile = func(ctx context.Context, root *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if calls.opened == 0 {
			t.Fatal("identity checked before acquiring pidfd")
		}
		if strings.HasSuffix(root.Name(), "/42") && name == "stat" {
			verifiedStats++
		}
		return readNative(ctx, root, name, limit, buffer)
	}
	originalSignal := ops.signal
	ops.signal = func(fd int, signal unix.Signal, info *unix.Siginfo, flags int) error {
		if verifiedStats != 2 {
			t.Fatal("signal preceded complete stable lifetime verification")
		}
		return originalSignal(fd, signal, info, flags)
	}
	return ops
}

func TestActionRejectsEveryStaleIdentityComponent(t *testing.T) {
	t.Parallel()
	for _, component := range []string{"host", "boot", "namespace", "start"} {
		t.Run(component, func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, 42)
			reference := proto.Clone(processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()).(*v1.ProcessRef)
			switch component {
			case "host":
				reference.HostId = strings.Repeat("a", 32)
			case "boot":
				reference.BootId = "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
			case "namespace":
				reference.Namespace = "pid:[2]"
			case "start":
				reference.StartToken++
			}
			p.live = true
			var calls actionCalls
			_, err := p.execute(t.Context(), actionRequest(reference, 15), testPIDFDOps(t, &calls))
			requireCode(t, err, v1.Code_STALE_IDENTITY)
			if calls.opened != 1 || calls.closed != 1 || calls.sent != 0 {
				t.Fatalf("stale target signalled: %#v", calls)
			}
		})
	}
}

func TestActionPIDReuseAfterOpenAndDuringVerification(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"after-open", "during-verification"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			p, root := fixtureProbe(t, 42)
			reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
			p.live = true
			var calls actionCalls
			ops := testPIDFDOps(t, &calls)
			if phase == "after-open" {
				original := ops.open
				ops.open = func(pid, flags int) (int, error) {
					fd, err := original(pid, flags)
					changeFixtureLifetime(t, root, true)
					return fd, err
				}
			} else {
				changeFixtureOnSecondStat(t, p, root, true)
			}
			_, err := p.execute(t.Context(), actionRequest(reference, int32(unix.SIGKILL)), ops)
			requireCode(t, err, v1.Code_STALE_IDENTITY)
			if calls.sent != 0 || calls.closed != 1 {
				t.Fatalf("reused PID signalled: %#v", calls)
			}
		})
	}
}

func TestActionNativeFailuresNoFallback(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		failure error
		code    v1.Code
	}{
		{"old-kernel", unix.ENOSYS, v1.Code_UNSUPPORTED}, {"permission", unix.EPERM, v1.Code_PERMISSION_DENIED},
		{"exit", unix.ESRCH, v1.Code_RESOURCE_GONE}, {"fd-limit", unix.EMFILE, v1.Code_RESOURCE_EXHAUSTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, 42)
			reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
			p.live = true
			var calls actionCalls
			ops := testPIDFDOps(t, &calls)
			ops.open = func(int, int) (int, error) { calls.opened++; return -1, test.failure }
			_, err := p.execute(t.Context(), actionRequest(reference, 15), ops)
			requireCode(t, err, test.code)
			if calls.sent != 0 || calls.closed != 0 {
				t.Fatalf("failed pidfd open continued: %#v", calls)
			}
		})
	}
	for _, failure := range []error{unix.ESRCH, unix.EPERM, unix.ENOSYS} {
		t.Run("send-"+failure.Error(), func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, 42)
			reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
			p.live = true
			var calls actionCalls
			ops := testPIDFDOps(t, &calls)
			ops.signal = func(int, unix.Signal, *unix.Siginfo, int) error { calls.sent++; return failure }
			_, err := p.execute(t.Context(), actionRequest(reference, 15), ops)
			if err == nil || calls.sent != 1 || calls.closed != 1 {
				t.Fatalf("native signal failure swallowed: %#v %v", calls, err)
			}
		})
	}
}

func TestActionCloseFailureIsReported(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, 42)
	reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
	p.live = true
	var calls actionCalls
	ops := testPIDFDOps(t, &calls)
	closePIDFD := ops.close
	ops.close = func(fd int) error {
		if err := closePIDFD(fd); err != nil {
			return err
		}
		return unix.EBADF
	}
	batch, err := p.execute(t.Context(), actionRequest(reference, int32(unix.SIGTERM)), ops)
	requireCode(t, err, v1.Code_INTERNAL)
	if batch != nil || calls.opened != 1 || calls.sent != 1 || calls.closed != 1 {
		t.Fatalf("close failure lost or action retried: %#v %v", calls, batch)
	}
}

func TestActionValidationAndCancellation(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	reference := processRecord(t, mustCollect(t, p), 42).GetProcess().GetRef()
	p.live = true
	for _, request := range []*v1.Request{nil, {}, {Operation: v1.Operation_EXECUTE}, actionRequest(&v1.ProcessRef{Pid: 42}, 15), actionRequest(reference, 0), actionRequest(reference, 65), {Operation: v1.Operation_EXECUTE, Id: "wrong-id", Action: &v1.Action{Process: reference, Signal: 15}}} {
		var calls actionCalls
		_, err := p.execute(t.Context(), request, testPIDFDOps(t, &calls))
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
		if calls.opened != 0 {
			t.Fatal("invalid request reached pidfd_open")
		}
	}
	var calls actionCalls
	ctx, cancel := context.WithCancel(t.Context())
	ops := testPIDFDOps(t, &calls)
	originalOpen := ops.open
	ops.open = func(pid, flags int) (int, error) { fd, err := originalOpen(pid, flags); cancel(); return fd, err }
	_, err := p.execute(ctx, actionRequest(reference, 15), ops)
	requireCode(t, err, v1.Code_CANCELLED)
	if calls.sent != 0 || calls.closed != 1 {
		t.Fatal("cancellation leaked pidfd or sent signal")
	}
	fixtureWrite(t, root, "proc/self/stat", statFixture(uint32(os.Getpid()+1), 0, "different proc view", 1, 0, 0, 0))
	calls = actionCalls{}
	_, err = p.execute(t.Context(), actionRequest(reference, 15), testPIDFDOps(t, &calls))
	requireCode(t, err, v1.Code_UNSUPPORTED)
	if calls.sent != 0 || calls.closed != 1 {
		t.Fatal("mismatched PID namespace reached signal")
	}
}

func TestPidfdSignalChild(t *testing.T) {
	t.Parallel()
	if !slices.Contains(os.Args, "linuxprocess-pidfd-child") {
		return
	}
	time.Sleep(time.Hour)
}

func TestNativePidfdSignal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPidfdSignalChild$", "--", "linuxprocess-pidfd-child")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()
	fd, err := unix.PidfdOpen(child.Process.Pid, 0)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		t.Skipf("pidfd unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	signalErr := unix.PidfdSendSignal(fd, 0, nil, 0)
	if closeErr := unix.Close(fd); closeErr != nil {
		t.Fatal(closeErr)
	}
	if errors.Is(signalErr, unix.ENOSYS) || errors.Is(signalErr, unix.EPERM) || errors.Is(signalErr, unix.EACCES) {
		t.Skipf("pidfd signalling unavailable: %v", signalErr)
	}
	if signalErr != nil {
		t.Fatal(signalErr)
	}
	p := New().(*probe)
	if p.clockErr != nil {
		t.Skipf("native clock units unavailable: %v", p.clockErr)
	}
	root, proc, err := p.openRoots()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	identity, err := s.facts(root, proc)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		t.Skipf("stable native identity unavailable: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := s.process(proc, identity, uint32(child.Process.Pid), fieldSet{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Execute(ctx, actionRequest(record.GetProcess().GetRef(), int32(unix.SIGTERM)))
	if err != nil {
		t.Fatal(err)
	}
	err = child.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("child did not terminate from signal: %v", err)
	}
	status, ok := exit.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("unexpected child exit: %v", exit)
	}
}
