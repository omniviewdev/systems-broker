//go:build linux && (amd64 || arm64)

package tracing_test

import (
	"context"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/tracing"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	m7ProcessProbe          = "process.lifecycle"
	m7NetworkProbe          = "network.lifecycle"
	m7ProcessExecutable     = "/usr/bin/true"
	m7ExecutablePermissions = 0o111
	m7OperationsPerUnit     = 100
	m7WarmupOperations      = 1
	m7MaxUnits              = 20
	m7NativeBatchRecords    = 512
	m7NativeIntervalMS      = 10
	m7NotificationCapacity  = 1
	m7WallTimeout           = 45 * time.Second
	m7CleanupTimeout        = 5 * time.Second
	m7DialTimeout           = 2 * time.Second
)

type m7Counters struct {
	records     uint64
	forks       uint64
	connects    uint64
	established uint64
	terminals   uint64
	failures    uint64
	knownLoss   uint64
	gaps        uint64
	unknownGaps uint64
}

type m7Source struct {
	ctx        context.Context
	cancel     context.CancelFunc
	probeID    string
	pid        uint32
	port       uint32
	ready      chan struct{}
	done       chan struct{}
	changed    chan struct{}
	readyOnce  sync.Once
	stopOnce   sync.Once
	statsMutex sync.Mutex
	stats      m7Counters
	runErr     error
	activation time.Duration
	cleanup    time.Duration
}

type m7TCPServer struct {
	listener *net.TCPListener
	address  *net.TCPAddr
	done     chan struct{}
	changed  chan struct{}
	accepted atomic.Uint64
	serveErr error
}

func startM7Source(
	ctx context.Context,
	b *testing.B,
	probe extension.EventProbe,
	request *v1.Request,
) *m7Source {
	b.Helper()
	sourceCtx, cancel := context.WithCancel(ctx)
	source := &m7Source{
		ctx: sourceCtx, cancel: cancel, probeID: request.GetProbe(),
		pid: request.GetFilter().GetPid(), port: request.GetFilter().GetPort(),
		ready: make(chan struct{}), done: make(chan struct{}),
		changed: make(chan struct{}, m7NotificationCapacity),
	}
	started := time.Now()
	go func() {
		source.runErr = probe.Run(sourceCtx, request, source.emit)
		close(source.done)
	}()
	b.Cleanup(func() { source.stop(b) })
	select {
	case <-source.ready:
		source.activation = time.Since(started)
	case <-source.done:
		b.Fatalf("explicit native activation failed: %v", source.runErr)
	case <-ctx.Done():
		b.Fatalf("native activation exceeded the bounded benchmark context: %v", ctx.Err())
	}
	return source
}

func (s *m7Source) emit(batch *v1.Batch) error {
	if err := s.observe(batch); err != nil {
		return err
	}
	if batch.GetKind() == v1.EventKind_PROGRESS {
		s.readyOnce.Do(func() { close(s.ready) })
	}
	select {
	case s.changed <- struct{}{}:
	default:
	}
	return nil
}

func (s *m7Source) observe(batch *v1.Batch) error {
	s.statsMutex.Lock()
	defer s.statsMutex.Unlock()
	if batch.GetKind() == v1.EventKind_GAP {
		s.stats.gaps++
		s.stats.knownLoss += batch.GetLost()
		if batch.GetLost() == 0 {
			s.stats.unknownGaps++
		}
	}
	for _, record := range batch.GetRecords() {
		trace := record.GetTrace()
		if trace == nil {
			return errors.New("native benchmark source emitted a non-trace record")
		}
		if s.probeID == m7ProcessProbe {
			if err := s.observeProcess(trace); err != nil {
				return err
			}
		} else if err := s.observeTCP(trace); err != nil {
			return err
		}
		s.stats.records++
	}
	return nil
}

func (s *m7Source) observeProcess(trace *v1.Trace) error {
	if trace.GetKind() == "process.fork" {
		if trace.GetPid() != s.pid && trace.GetParentPid() != s.pid {
			return errors.New("native fork source violated its parent-or-child PID filter")
		}
		s.stats.forks++
		return nil
	}
	if trace.GetPid() != s.pid {
		return errors.New("native process source violated its exec/exit TGID filter")
	}
	return nil
}

func (s *m7Source) observeTCP(trace *v1.Trace) error {
	if trace.GetPid() != s.pid ||
		s.port != 0 && trace.GetLocalPort() != s.port && trace.GetRemotePort() != s.port {
		return errors.New("native TCP source violated its PID/port filter")
	}
	switch trace.GetKind() {
	case "tcp.connect":
		s.stats.connects++
	case "tcp.established":
		s.stats.established++
	case "tcp.close", "tcp.time_wait":
		s.stats.terminals++
	case "tcp.connect.failure", "tcp.connection.failure":
		s.stats.failures++
	}
	return nil
}

func (s *m7Source) snapshot() m7Counters {
	s.statsMutex.Lock()
	defer s.statsMutex.Unlock()
	return s.stats
}

func (s *m7Source) wait(b *testing.B, operations uint64) {
	b.Helper()
	for {
		select {
		case <-s.done:
			b.Fatalf("native source stopped during its workload: %v", s.runErr)
		default:
		}
		counters := s.snapshot()
		if s.probeID == m7ProcessProbe && counters.forks >= operations {
			return
		}
		if s.probeID == m7NetworkProbe && counters.connects >= operations &&
			counters.established >= operations && counters.terminals >= operations {
			return
		}
		select {
		case <-s.changed:
		case <-s.done:
			b.Fatalf("native source stopped before its workload drained: %v", s.runErr)
		case <-s.ctx.Done():
			b.Fatalf("native workload did not drain before its deadline: %+v; %v", counters, s.ctx.Err())
		}
	}
}

func (s *m7Source) stop(b *testing.B) {
	b.Helper()
	s.stopOnce.Do(func() {
		started := time.Now()
		s.cancel()
		select {
		case <-s.done:
			s.cleanup = time.Since(started)
			if s.runErr != nil && !errors.Is(s.runErr, context.Canceled) {
				b.Errorf("native source shutdown failed: %v", s.runErr)
			}
			if _, ok := errors.AsType[*extension.Error](s.runErr); ok {
				b.Errorf("native source reported a typed failure, including cleanup: %v", s.runErr)
			}
		case <-time.After(m7CleanupTimeout):
			b.Error("native source did not detach and close within the cleanup deadline")
		}
	})
}

func (s *m7Source) report(b *testing.B, before m7Counters, operations uint64) {
	b.Helper()
	after := s.snapshot()
	denominator := float64(operations)
	b.ReportMetric(float64(after.records-before.records), "delivered-events")
	b.ReportMetric(float64(after.forks-before.forks)/denominator, "forks/workload-op")
	b.ReportMetric(float64(after.connects-before.connects)/denominator, "connects/workload-op")
	b.ReportMetric(float64(after.established-before.established)/denominator, "established/workload-op")
	b.ReportMetric(float64(after.terminals-before.terminals)/denominator, "terminals/workload-op")
	b.ReportMetric(float64(after.failures-before.failures), "observed-failures")
	b.ReportMetric(float64(after.knownLoss-before.knownLoss), "measured-loss")
	b.ReportMetric(float64(after.gaps-before.gaps), "gap-batches")
	b.ReportMetric(float64(after.unknownGaps-before.unknownGaps), "unknown-count-gaps")
	b.ReportMetric(float64(s.activation.Nanoseconds()), "source-start-ns")
	b.ReportMetric(float64(s.cleanup.Nanoseconds()), "source-stop-ns")
}

func startM7TCPServer(b *testing.B) *m7TCPServer {
	b.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		b.Fatal(err)
	}
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		closeM7Resource(b, listener)
		b.Fatal("loopback listener returned a non-TCP address")
	}
	server := &m7TCPServer{
		listener: listener, address: address, done: make(chan struct{}),
		changed: make(chan struct{}, m7NotificationCapacity),
	}
	go server.serve()
	b.Cleanup(func() { server.stop(b) })
	return server
}

func (s *m7TCPServer) serve() {
	defer close(s.done)
	for {
		connection, err := s.listener.AcceptTCP()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				s.serveErr = err
			}
			return
		}
		if closeErr := connection.Close(); closeErr != nil {
			s.serveErr = closeErr
			return
		}
		s.accepted.Add(1)
		select {
		case s.changed <- struct{}{}:
		default:
		}
	}
}

func (s *m7TCPServer) wait(ctx context.Context, b *testing.B, operations uint64) {
	b.Helper()
	for s.accepted.Load() < operations {
		select {
		case <-s.changed:
		case <-s.done:
			b.Fatalf("loopback server stopped before accepting its workload: %v", s.serveErr)
		case <-ctx.Done():
			b.Fatalf("loopback server did not finish before its deadline: %v", ctx.Err())
		}
	}
}

func (s *m7TCPServer) stop(b *testing.B) {
	b.Helper()
	closeM7Resource(b, s.listener)
	select {
	case <-s.done:
		if s.serveErr != nil {
			b.Errorf("loopback server failed: %v", s.serveErr)
		}
	case <-time.After(m7CleanupTimeout):
		b.Error("loopback listener did not unblock during cleanup")
	}
}

// BenchmarkM7Activation measures real warm-cache native activation and cleanup separately from workload collection.
func BenchmarkM7Activation(b *testing.B) {
	requireM7Live(b)
	for _, id := range []string{m7ProcessProbe, m7NetworkProbe} {
		b.Run(id, func(b *testing.B) {
			ctx := m7Context(b)
			probe := m7Probe(b, id)
			request := m7Request(id, m7PID(b), 0)
			first := startM7Source(ctx, b, probe, request)
			first.stop(b)
			var activation, cleanup time.Duration
			var observed m7Counters
			var units uint64
			b.ReportAllocs()
			for b.Loop() {
				checkM7Unit(b, units)
				source := startM7Source(ctx, b, probe, request)
				source.stop(b)
				activation += source.activation
				cleanup += source.cleanup
				counters := source.snapshot()
				observed.records += counters.records
				observed.knownLoss += counters.knownLoss
				observed.gaps += counters.gaps
				observed.unknownGaps += counters.unknownGaps
				units++
			}
			if units == 0 || b.Failed() {
				b.Fatal("native activation benchmark did not complete valid bounded units")
			}
			b.ReportMetric(float64(observed.records), "delivered-events")
			b.ReportMetric(float64(observed.knownLoss), "measured-loss")
			b.ReportMetric(float64(observed.gaps), "gap-batches")
			b.ReportMetric(float64(observed.unknownGaps), "unknown-count-gaps")
			b.ReportMetric(float64(first.activation.Nanoseconds()), "first-start-ns/source")
			b.ReportMetric(float64(activation.Nanoseconds())/float64(units), "activation-ns/source")
			b.ReportMetric(float64(cleanup.Nanoseconds())/float64(units), "cleanup-ns/source")
		})
	}
}

// BenchmarkM7Process measures real fixed-path fork/exec units, with only parent-filtered fork records in scope.
func BenchmarkM7Process(b *testing.B) {
	requireM7Live(b)
	checkM7Executable(b)
	probe := m7Probe(b, m7ProcessProbe)
	request := m7Request(m7ProcessProbe, m7PID(b), 0)
	preflightM7Source(b, probe, request)
	b.Run("baseline", func(b *testing.B) { benchmarkM7Process(b, nil, request) })
	b.Run("instrumented", func(b *testing.B) { benchmarkM7Process(b, probe, request) })
}

// BenchmarkM7TCP measures successful loopback connect/close units with baseline and native lifecycle collection.
func BenchmarkM7TCP(b *testing.B) {
	requireM7Live(b)
	probe := m7Probe(b, m7NetworkProbe)
	preflightM7Source(b, probe, m7Request(m7NetworkProbe, m7PID(b), 0))
	b.Run("baseline", func(b *testing.B) { benchmarkM7TCP(b, nil) })
	b.Run("instrumented", func(b *testing.B) { benchmarkM7TCP(b, probe) })
}

func benchmarkM7Process(b *testing.B, probe extension.EventProbe, request *v1.Request) {
	ctx := m7Context(b)
	var source *m7Source
	if probe != nil {
		source = startM7Source(ctx, b, probe, request)
	}
	warmup := exec.CommandContext(ctx, m7ProcessExecutable)
	warmup.Env = []string{}
	if err := warmup.Run(); err != nil {
		b.Fatalf("real process warmup failed: %v", err)
	}
	before := warmM7Capture(b, source)
	var commands [m7OperationsPerUnit]*exec.Cmd
	var units uint64
	var collectionWait time.Duration
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		checkM7Unit(b, units)
		prepareM7ProcessUnit(ctx, commands[:])
		b.StartTimer()
		for _, command := range &commands {
			if err := command.Run(); err != nil {
				b.Fatalf("real process workload failed: %v", err)
			}
		}
		units++
		if source != nil {
			started := time.Now()
			source.wait(b, m7WarmupOperations+units*m7OperationsPerUnit)
			collectionWait += time.Since(started)
		}
	}
	reportM7Workload(b, source, before, units, collectionWait)
}

func benchmarkM7TCP(b *testing.B, probe extension.EventProbe) {
	ctx := m7Context(b)
	server := startM7TCPServer(b)
	var source *m7Source
	if probe != nil {
		if server.address.Port < 1 || server.address.Port > math.MaxUint16 {
			b.Fatal("loopback listener returned an invalid native port")
		}
		source = startM7Source(ctx, b, probe, m7Request(m7NetworkProbe, m7PID(b), uint32(server.address.Port)))
	}
	dialer := &net.Dialer{Timeout: m7DialTimeout}
	address := server.address.String()
	runM7TCPUnit(ctx, b, dialer, address, m7WarmupOperations)
	server.wait(ctx, b, m7WarmupOperations)
	before := warmM7Capture(b, source)
	var units uint64
	var collectionWait time.Duration
	b.ReportAllocs()
	for b.Loop() {
		checkM7Unit(b, units)
		runM7TCPUnit(ctx, b, dialer, address, m7OperationsPerUnit)
		units++
		operations := m7WarmupOperations + units*m7OperationsPerUnit
		server.wait(ctx, b, operations)
		if source != nil {
			started := time.Now()
			source.wait(b, operations)
			collectionWait += time.Since(started)
		}
	}
	reportM7Workload(b, source, before, units, collectionWait)
}

func requireM7Live(b *testing.B) {
	b.Helper()
	if os.Getenv("BROKER_EBPF_LIVE") != "1" {
		b.Skip("set BROKER_EBPF_LIVE=1 on an explicitly authorized initial-PID-namespace tracing host")
	}
}

func m7Context(b *testing.B) context.Context {
	b.Helper()
	ctx, cancel := context.WithTimeout(b.Context(), m7WallTimeout)
	b.Cleanup(cancel)
	return ctx
}

func m7Probe(b *testing.B, id string) extension.EventProbe {
	b.Helper()
	for _, candidate := range tracing.New(true) {
		if candidate.Descriptor().GetId() == id {
			probe, ok := candidate.(extension.EventProbe)
			if !ok {
				b.Fatalf("registered probe %s does not implement native streaming", id)
			}
			return probe
		}
	}
	b.Fatalf("native probe %s was not registered", id)
	return nil
}

func m7PID(b *testing.B) uint32 {
	b.Helper()
	pid := os.Getpid()
	if pid < 1 || uint64(pid) > math.MaxUint32 {
		b.Fatal("benchmark PID is outside the native TGID range")
	}
	return uint32(pid)
}

func m7Request(id string, pid, port uint32) *v1.Request {
	return &v1.Request{
		Probe: id, Operation: v1.Operation_WATCH, Limit: m7NativeBatchRecords,
		IntervalMs: m7NativeIntervalMS, Filter: &v1.Filter{Pid: pid, Port: port},
	}
}

func preflightM7Source(b *testing.B, probe extension.EventProbe, request *v1.Request) {
	b.Helper()
	source := startM7Source(m7Context(b), b, probe, request)
	source.stop(b)
	if b.Failed() {
		b.FailNow()
	}
}

func checkM7Executable(b *testing.B) {
	b.Helper()
	info, err := os.Stat(m7ProcessExecutable)
	if err != nil {
		b.Fatalf("fixed process workload executable is unavailable: %v", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&m7ExecutablePermissions == 0 {
		b.Fatal("/usr/bin/true must be a regular executable; no workload fallback is used")
	}
}

func checkM7Unit(b *testing.B, units uint64) {
	b.Helper()
	if b.Failed() {
		b.FailNow()
	}
	if units >= m7MaxUnits {
		b.Fatal("bounded benchmark exceeded 20 units; use the documented -benchtime=5x")
	}
}

func prepareM7ProcessUnit(ctx context.Context, commands []*exec.Cmd) {
	for index := range commands {
		commands[index] = exec.CommandContext(ctx, m7ProcessExecutable)
		commands[index].Env = []string{}
	}
}

func runM7TCPUnit(ctx context.Context, b *testing.B, dialer *net.Dialer, address string, operations int) {
	b.Helper()
	for range operations {
		connection, err := dialer.DialContext(ctx, "tcp4", address)
		if err != nil {
			b.Fatalf("real TCP workload failed: %v", err)
		}
		closeM7Resource(b, connection)
	}
}

func warmM7Capture(b *testing.B, source *m7Source) m7Counters {
	b.Helper()
	if source == nil {
		return m7Counters{}
	}
	source.wait(b, m7WarmupOperations)
	counters := source.snapshot()
	if counters.gaps != 0 {
		b.Fatalf("native warmup reported a gap before steady measurement: %+v", counters)
	}
	return counters
}

func reportM7Workload(
	b *testing.B,
	source *m7Source,
	before m7Counters,
	units uint64,
	collectionWait time.Duration,
) {
	b.Helper()
	operations := units * m7OperationsPerUnit
	if operations == 0 {
		b.Fatal("native overhead benchmark requires positive fixed iteration units")
	}
	b.ReportMetric(m7OperationsPerUnit, "workload-ops/op")
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(operations), "ns/workload-op")
	b.ReportMetric(float64(collectionWait.Nanoseconds())/float64(operations), "collection-wait-ns/workload-op")
	if source != nil {
		source.stop(b)
		source.report(b, before, operations)
	}
}

func closeM7Resource(b *testing.B, resource io.Closer) {
	b.Helper()
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		b.Errorf("benchmark resource close failed: %v", err)
	}
}
