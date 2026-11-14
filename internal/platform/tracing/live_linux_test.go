//go:build linux && (amd64 || arm64)

package tracing //nolint:testpackage // Opt-in tests inspect private loader, handles, and kernel PID filters.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const helperModeKey = "SYSTEMS_BROKER_EBPF_HELPER"

type liveSource struct {
	ctx       context.Context
	cancel    context.CancelFunc
	probe     *probe
	events    chan *v1.Trace
	done      chan error
	ready     chan struct{}
	native    *nativeSession
	readyOnce sync.Once
	stopOnce  sync.Once
}

func startLiveSource(t *testing.T, id string, filter *v1.Filter) *liveSource {
	t.Helper()
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		t.Skip("set BROKER_EBPF_LIVE=1 only on an explicitly authorized Linux tracing host")
	}
	p := &probe{id: id, enabled: true, native: &nativeState{}}
	config, err := validateRequest(
		id,
		&v1.Request{Probe: id, Operation: v1.Operation_WATCH, Limit: 16, IntervalMs: 10, Filter: filter},
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	source := &liveSource{
		ctx: ctx, cancel: cancel, probe: p,
		events: make(chan *v1.Trace, 256), done: make(chan error, 1), ready: make(chan struct{}),
	}
	go func() { source.done <- p.run(ctx, config, source.emit, source.open) }()
	t.Cleanup(func() { source.stop(t) })
	select {
	case <-source.ready:
	case activationErr := <-source.done:
		source.done <- activationErr
		cancel()
		t.Fatalf("explicit live activation failed (not a skip): %v", activationErr)
	case <-ctx.Done():
		cancel()
		t.Fatal("live activation timed out")
	}
	return source
}

func (s *liveSource) emit(batch *v1.Batch) error {
	if batch.GetKind() == v1.EventKind_GAP {
		return fmt.Errorf(
			"live source reported a data gap: lost=%d limitations=%v",
			batch.GetLost(), batch.GetMetadata().GetLimitations(),
		)
	}
	if batch.GetKind() == v1.EventKind_PROGRESS {
		s.readyOnce.Do(func() { close(s.ready) })
	}
	for _, record := range batch.GetRecords() {
		select {
		case s.events <- record.GetTrace():
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
	}
	return nil
}

func (s *liveSource) open(ctx context.Context, id string, filter kernelFilter) (eventSession, error) {
	native, err := s.probe.openNative(ctx, id, filter)
	if err != nil {
		return nil, err
	}
	var ok bool
	s.native, ok = native.(*nativeSession)
	if !ok {
		return nil, errors.Join(errors.New("native loader returned an unexpected session type"), native.Close())
	}
	return native, nil
}

func (s *liveSource) stop(t *testing.T) {
	t.Helper()
	s.stopOnce.Do(func() {
		s.cancel()
		select {
		case err := <-s.done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("native stream shutdown: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("native cancellation did not finish cleanup")
			return
		}
		if s.native == nil {
			return
		}
		if _, err := s.native.statMap.Info(); err == nil {
			t.Error("native counter map remained open after Run")
		}
		if _, err := s.native.Read(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("native ring reader remained usable: %v", err)
		}
	})
}

func (s *liveSource) next(t *testing.T) *v1.Trace {
	t.Helper()
	select {
	case trace := <-s.events:
		return trace
	case err := <-s.done:
		// Preserve the result for the cleanup owner.
		s.done <- err
		t.Fatalf("native stream stopped before expected events: %v", err)
	case <-s.ctx.Done():
		t.Fatal("expected live event not observed before deadline")
	}
	return nil
}

func helperEnvironment(mode string) []string {
	environment := os.Environ()
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		if !strings.HasPrefix(entry, helperModeKey+"=") {
			result = append(result, entry)
		}
	}
	return append(result, helperModeKey+"="+mode)
}

// This child handshake gives the test a PID before the observed exec. The broker
// never invokes this helper, and no command-execution API is added to tracing.
func TestLifecycleExecHelper(t *testing.T) {
	t.Parallel()
	switch os.Getenv(helperModeKey) {
	case "":
		return
	case "exit":
		os.Exit(23)
	case "wait":
		gate := os.NewFile(3, "activation-gate")
		ready := os.NewFile(4, "child-ready")
		if _, err := ready.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		closeLiveResource(t, ready)
		var token [1]byte
		if _, err := io.ReadFull(gate, token[:]); err != nil {
			t.Fatal(err)
		}
		closeLiveResource(t, gate)
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		if execErr := unix.Exec(
			executable,
			[]string{executable, "-test.run=^TestLifecycleExecHelper$"},
			helperEnvironment("exit"),
		); execErr != nil {
			t.Fatal(execErr)
		}
	default:
		t.Fatal("invalid lifecycle test helper mode")
	}
}

func TestPrivilegedLiveProcessExecExit(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		t.Skip("requires explicit BROKER_EBPF_LIVE=1")
	}
	child := startLifecycleChild(t)
	pid := livePID(t, child.command.Process.Pid)
	source := startLiveSource(t, processID, &v1.Filter{Pid: pid})
	if _, writeErr := child.gate.Write([]byte{1}); writeErr != nil {
		t.Fatal(writeErr)
	}
	waitErr := child.command.Wait()
	child.waited = true
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("helper exit: %v", waitErr)
	}
	execSeen, exitSeen := false, false
	for !execSeen || !exitSeen {
		trace := source.next(t)
		if trace.GetPid() != pid {
			t.Fatalf("kernel PID filter leaked PID %d", trace.GetPid())
		}
		switch trace.GetKind() {
		case "process.exec":
			execSeen = true
		case "process.exit":
			exitSeen = true
			if trace.GetResult() != 23<<8 {
				t.Fatalf("raw exit wait status: %d", trace.GetResult())
			}
		}
	}
	source.stop(t)
}

func TestPrivilegedLiveProcessForkParentFilter(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		t.Skip("requires explicit BROKER_EBPF_LIVE=1")
	}
	parentPID := livePID(t, os.Getpid())
	source := startLiveSource(t, processID, &v1.Filter{Pid: parentPID})
	child := startLifecycleChild(t)
	childPID := livePID(t, child.command.Process.Pid)
	for {
		trace := source.next(t)
		if trace.GetKind() != "process.fork" {
			if trace.GetPid() != parentPID {
				t.Fatalf("parent PID filter leaked non-fork PID %d", trace.GetPid())
			}
			continue
		}
		if trace.GetPid() != parentPID && trace.GetParentPid() != parentPID {
			t.Fatalf("fork PID filter leaked uninvolved process: %+v", trace)
		}
		if trace.GetPid() != childPID {
			continue
		}
		if trace.GetParentPid() != parentPID || trace.GetName() == "" ||
			trace.GetMonotonicNs() == 0 || trace.GetResult() != 0 {
			t.Fatalf("invalid native child creation: %+v", trace)
		}
		break
	}
	if _, writeErr := child.gate.Write([]byte{1}); writeErr != nil {
		t.Fatal(writeErr)
	}
	waitErr := child.command.Wait()
	child.waited = true
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("fork helper exit: %v", waitErr)
	}
	source.stop(t)
}

func TestPrivilegedLiveTCPConnectFailureAndCleanup(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		t.Skip("requires explicit BROKER_EBPF_LIVE=1")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer closeLiveResource(t, listener)
	_, portText, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	pid, nativePort := livePID(t, os.Getpid()), uint32(port)
	source := startLiveSource(
		t,
		networkID,
		&v1.Filter{Pid: pid, Port: nativePort, Address: "127.0.0.1", Protocol: "tcp"},
	)
	type accepted struct {
		connection net.Conn
		err        error
	}
	serverResult := make(chan accepted, 1)
	go func() {
		connection, acceptErr := listener.Accept()
		serverResult <- accepted{connection, acceptErr}
	}()
	client, err := net.DialTimeout("tcp4", listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer closeLiveResource(t, client)
	var server net.Conn
	select {
	case result := <-serverResult:
		if result.err != nil {
			t.Fatal(result.err)
		}
		server = result.connection
	case <-source.ctx.Done():
		t.Fatal("loopback accept timed out")
	}
	defer closeLiveResource(t, server)
	closeLiveResource(t, client)
	closeLiveResource(t, server)
	closeLiveResource(t, listener)
	refused, dialErr := net.DialTimeout("tcp4", listener.Addr().String(), 2*time.Second)
	if dialErr == nil {
		closeLiveResource(t, refused)
		t.Fatal("closed loopback endpoint unexpectedly accepted connect")
	}
	connectSeen, establishedSeen, terminalSeen, failureSeen := false, false, false, false
	for !connectSeen || !establishedSeen || !terminalSeen || !failureSeen {
		trace := source.next(t)
		if trace.GetPid() != pid || trace.GetLocalPort() != nativePort && trace.GetRemotePort() != nativePort {
			t.Fatalf("kernel endpoint/PID filter leaked event: %+v", trace)
		}
		switch trace.GetKind() {
		case "tcp.connect":
			connectSeen = true
		case "tcp.established":
			establishedSeen = true
		case "tcp.close", "tcp.time_wait":
			terminalSeen = true
		case "tcp.connect.failure", "tcp.connection.failure":
			failureSeen = true
			if trace.GetResult() >= 0 {
				t.Fatalf("failure lacks native negative errno: %+v", trace)
			}
		}
	}
	source.stop(t)
}

func closeLiveResource(t testing.TB, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, os.ErrClosed) {
		t.Error(err)
	}
}

func livePID(t testing.TB, pid int) uint32 {
	t.Helper()
	if pid <= 0 || pid > math.MaxUint32 {
		t.Fatalf("native PID does not fit the kernel filter ABI: %d", pid)
	}
	return uint32(pid)
}

type lifecycleChild struct {
	command *exec.Cmd
	gate    *os.File
	waited  bool
}

func startLifecycleChild(t *testing.T) *lifecycleChild {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	gateRead, gateWrite := livePipe(t)
	readyRead, readyWrite := livePipe(t)
	childCtx, childCancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(childCancel)
	child := &lifecycleChild{
		command: exec.CommandContext(childCtx, executable, "-test.run=^TestLifecycleExecHelper$"),
		gate:    gateWrite,
	}
	child.command.Env = helperEnvironment("wait")
	child.command.ExtraFiles = []*os.File{gateRead, readyWrite}
	if startErr := child.command.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() { child.stop(t) })
	closeLiveResource(t, gateRead)
	closeLiveResource(t, readyWrite)
	if deadlineErr := readyRead.SetReadDeadline(time.Now().Add(5 * time.Second)); deadlineErr != nil {
		t.Fatal(deadlineErr)
	}
	var ready [1]byte
	if _, readyErr := io.ReadFull(readyRead, ready[:]); readyErr != nil {
		t.Fatal(readyErr)
	}
	return child
}

func livePipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeLiveResource(t, reader); closeLiveResource(t, writer) })
	return reader, writer
}

func (c *lifecycleChild) stop(t *testing.T) {
	t.Helper()
	if c.waited {
		return
	}
	if err := c.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
	if err := c.command.Wait(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); !ok {
			t.Error(err)
		}
	}
	c.waited = true
}
