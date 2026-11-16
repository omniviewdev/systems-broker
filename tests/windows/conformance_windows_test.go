//go:build windows && windows_live

package windowslive_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"debug/pe"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type configuration struct {
	Broker        string `json:"broker"`
	Brokerctl     string `json:"brokerctl"`
	Workload      string `json:"workload"`
	NativeFixture string `json:"native_fixture"`
	ArtifactDir   string `json:"artifact_dir"`
	Manifest      string `json:"manifest"`
	Address       string `json:"address"`
	User          string `json:"user"`
	ExpectedSID   string `json:"expected_sid"`
	ClientKey     string `json:"client_key"`
	HostPublicKey string `json:"host_public_key"`
	DeployDir     string `json:"deploy_dir"`
	Owner         string `json:"owner"`
}

type workloadInfo struct {
	PID        uint32 `json:"pid"`
	StartToken uint64 `json:"start_token"`
	SID        string `json:"sid"`
	GroupSID   string `json:"group_sid"`
	TCPPort    uint16 `json:"tcp_port"`
	UDPPort    uint16 `json:"udp_port"`
	Marker     string `json:"marker"`
}

type workload struct {
	info workloadInfo
	stop func() error
	once sync.Once
	err  error
}

func (work *workload) close() error {
	work.once.Do(func() { work.err = work.stop() })
	return work.err
}

func loadConfiguration(t *testing.T) *configuration {
	t.Helper()
	if runtime.GOOS != "windows" || (runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64") {
		t.Fatal("this proof requires native Windows amd64 or arm64 execution")
	}
	var processMachine, nativeMachine uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &processMachine, &nativeMachine); err != nil {
		t.Fatalf("query native Windows process architecture: %v", err)
	}
	expectedMachine := uint16(pe.IMAGE_FILE_MACHINE_AMD64)
	if runtime.GOARCH == "arm64" {
		expectedMachine = pe.IMAGE_FILE_MACHINE_ARM64
	}
	if processMachine != pe.IMAGE_FILE_MACHINE_UNKNOWN || nativeMachine != expectedMachine {
		t.Fatalf(
			"proof process must match native Windows %s without emulation: process=0x%x native=0x%x",
			runtime.GOARCH,
			processMachine,
			nativeMachine,
		)
	}
	path := os.Getenv("SB_WINDOWS_LIVE_CONFIG")
	if path == "" {
		t.Fatal("SB_WINDOWS_LIVE_CONFIG is required; run tests/windows/run.ps1 on an ephemeral Windows VM")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var cfg configuration
	if decodeErr := json.Unmarshal(data, &cfg); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	for _, executable := range []string{cfg.Broker, cfg.Brokerctl, cfg.Workload, cfg.NativeFixture} {
		if !filepath.IsAbs(executable) || !strings.HasSuffix(strings.ToLower(executable), ".exe") {
			t.Fatalf("expected absolute native executable path, got %q", executable)
		}
	}
	return &cfg
}

func isolatedConfiguration(t *testing.T, cfg *configuration) *configuration {
	t.Helper()
	if !filepath.IsAbs(cfg.DeployDir) {
		t.Fatal("native proof requires an absolute harness deployment directory")
	}
	token := rand.Text()
	isolated := *cfg
	isolated.DeployDir = filepath.Join(cfg.DeployDir, "proof-"+token)
	isolated.Owner = "windows_live_" + token
	// Create beneath the harness root so the nonadministrator broker inherits
	// its explicit access grant, unlike directories beneath t.TempDir().
	if err := os.Mkdir(isolated.DeployDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(isolated.DeployDir); err != nil {
			t.Errorf("remove owned Windows deployment root: %v", err)
		}
	})
	return &isolated
}

func TestWindowsLocalNative(t *testing.T) {
	t.Parallel()
	harness := loadConfiguration(t)
	cfg := isolatedConfiguration(t, harness)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	broker, err := client.Local(ctx, cfg.Broker, &client.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := broker.Close(); closeErr != nil {
			t.Errorf("local broker cleanup: %v", closeErr)
		}
	})
	runNativeConformance(ctx, t, broker, cfg, func() *workload {
		return localWorkload(ctx, t, cfg)
	})
	t.Run("brokerctl_native_json", func(t *testing.T) {
		t.Parallel()
		scoped := isolatedConfiguration(t, harness)
		commandCtx, commandCancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer commandCancel()
		command := exec.CommandContext(
			commandCtx,
			scoped.Brokerctl,
			"host",
			"metrics",
			"--local",
			"--broker",
			scoped.Broker,
			"--json",
			"--duration",
			"20s",
		)
		data, outputErr := command.Output()
		if outputErr != nil {
			t.Fatalf("native brokerctl: %v", outputErr)
		}
		batch := new(v1.Batch)
		if decodeErr := protojson.Unmarshal(bytes.TrimSpace(data), batch); decodeErr != nil {
			t.Fatalf("brokerctl did not return typed Protobuf JSON: %v", decodeErr)
		}
		assertHostBatch(t, batch)
	})
}

func runNativeConformance(
	ctx context.Context,
	t *testing.T,
	broker *client.Client,
	cfg *configuration,
	start func() *workload,
) {
	t.Helper()
	host := call(ctx, t, broker, &v1.Request{Probe: "host.metrics"})
	assertHostBatch(t, host)
	assertInterfaces(ctx, t, broker)
	watch := startProcessWatch(ctx, t, broker)
	watch.awaitSnapshot(ctx, t)
	work := start()
	created := watch.awaitCreate(ctx, t, work.info)
	assertProcess(ctx, t, broker, cfg.Workload, work.info, created)
	assertCurrentSID(ctx, t, broker, work.info)
	assertSocketOwners(ctx, t, broker, work.info, created.GetProcess().GetRef())
	if err := work.close(); err != nil {
		t.Fatalf("workload cleanup: %v", err)
	}
	watch.awaitDelete(ctx, t, created.GetId())
	await(ctx, t, "advancing native monotonic host clock", func() (bool, error) {
		after := call(ctx, t, broker, &v1.Request{Probe: "host.metrics"})
		assertHostBatch(t, after)
		return after.GetRecords()[0].GetHost().GetMonotonicNs() > host.GetRecords()[0].GetHost().GetMonotonicNs(), nil
	})
}

func call(ctx context.Context, t *testing.T, broker *client.Client, request *v1.Request) *v1.Batch {
	t.Helper()
	batch, err := broker.Call(ctx, request)
	if err != nil {
		t.Fatalf("%s returned an error, not conformance evidence: %v", request.GetProbe(), err)
	}
	assertEnvelope(t, batch, broker.InstanceID())
	return batch
}

func assertEnvelope(t *testing.T, batch *v1.Batch, instance string) {
	t.Helper()
	if batch == nil || batch.GetMetadata() == nil || batch.GetMetadata().GetSource() == "" ||
		batch.GetMetadata().GetObservedUnixNano() <= 0 {
		t.Fatal("native batch omitted provenance or observation time")
	}
	if instance != "" && batch.GetInstanceId() != instance {
		t.Fatal("native batch changed broker instance identity")
	}
	if batch.GetMetadata().GetPartial() && len(batch.GetMetadata().GetLimitations()) == 0 {
		t.Fatal("partial native result omitted limitations")
	}
	if batch.GetCollectionStartUnixNano() <= 0 ||
		batch.GetCollectionEndUnixNano() < batch.GetCollectionStartUnixNano() {
		t.Fatal("native batch omitted ordered collection timestamps")
	}
}

func assertHostBatch(t *testing.T, batch *v1.Batch) {
	t.Helper()
	assertEnvelope(t, batch, "")
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetHost() == nil {
		t.Fatal("host.metrics did not return exactly one typed Host")
	}
	host := batch.GetRecords()[0].GetHost()
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(host.GetHostname(), hostname) || host.GetOs() != "windows" ||
		host.GetArch() != runtime.GOARCH || host.GetKernel() == "" {
		t.Fatal("native host platform or hostname disagreed with the running Windows VM")
	}
	if host.GetLogicalCpus() == 0 || len(host.GetCpus()) == 0 || host.GetMemoryTotalBytes() == 0 ||
		host.GetMemoryAvailableBytes() > host.GetMemoryTotalBytes() {
		t.Fatal("native CPU or memory metrics were absent or invalid")
	}
	if host.GetBootUnixNano() <= 0 || host.GetBootUnixNano() >= time.Now().UnixNano() || host.GetMonotonicNs() == 0 {
		t.Fatal("native boot time or monotonic time was absent or invalid")
	}
	if host.Load1 != nil || host.Load5 != nil || host.Load15 != nil {
		t.Fatal("Windows reported unsupported Unix load averages")
	}
	key, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY,
	)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, readErr := key.GetStringValue("MachineGuid")
	_ = key.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if batch.GetMetadata().GetHostId() != strings.ToLower(strings.TrimSpace(machine)) ||
		batch.GetMetadata().GetBootId() == "" {
		t.Fatal("native host or boot identity was absent or disagreed with MachineGuid")
	}
}

func assertInterfaces(ctx context.Context, t *testing.T, broker *client.Client) {
	t.Helper()
	native, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	request := &v1.Request{Probe: "network.interfaces", Limit: 4096}
	batch := call(ctx, t, broker, request)
	if batch.GetNextCursor() != "" {
		t.Fatal("native Windows interface table unexpectedly exceeded one maximum-size page")
	}
	byIndex := make(map[int]*v1.Interface, len(batch.GetRecords()))
	for _, record := range batch.GetRecords() {
		iface := record.GetInterface()
		if iface == nil || iface.GetIndex() == 0 || iface.GetNamespace() == "" {
			t.Fatal("network.interfaces returned an untyped or unidentified native record")
		}
		byIndex[int(iface.GetIndex())] = iface
	}
	checked := 0
	for _, expected := range native {
		if expected.Flags&net.FlagUp == 0 {
			continue
		}
		assertNativeInterface(t, &expected, byIndex[expected.Index], batch.GetMetadata().GetPartial())
		checked++
	}
	if checked == 0 {
		t.Fatal("no live native Windows interface was validated")
	}
}

func assertNativeInterface(t *testing.T, expected *net.Interface, iface *v1.Interface, partial bool) {
	t.Helper()
	wantMTU := max(expected.MTU, 0)
	if iface == nil || iface.GetName() != expected.Name || int(iface.GetMtu()) != wantMTU || !iface.GetUp() {
		t.Fatalf(
			"native interface %d disagreed with Windows adapter: got=%v name=%q mtu=%d up=true",
			expected.Index,
			iface,
			expected.Name,
			wantMTU,
		)
	}
	if expected.MTU < 0 && !partial {
		t.Fatal("unreported native MTU lacked an explicit data-quality caveat")
	}
	addresses, err := expected.Addrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if !slices.Contains(iface.GetAddresses(), address.String()) {
			t.Fatalf("native interface %d omitted a live adapter address", expected.Index)
		}
	}
}

func assertProcess(
	ctx context.Context,
	t *testing.T,
	broker *client.Client,
	executable string,
	info workloadInfo,
	created *v1.Record,
) {
	t.Helper()
	request := &v1.Request{Probe: "processes", Filter: &v1.Filter{Pid: info.PID}}
	plain := call(ctx, t, broker, request)
	if len(plain.GetRecords()) != 1 || plain.GetRecords()[0].GetProcess() == nil {
		t.Fatal("PID-filtered native snapshot did not return the real workload")
	}
	if process := plain.GetRecords()[0].GetProcess(); process.Executable != nil || len(process.GetArguments()) != 0 {
		t.Fatal("default process snapshot exposed opt-in executable or argument fields")
	}
	request.Fields = []string{"executable", "arguments"}
	enriched := call(ctx, t, broker, request)
	if len(enriched.GetRecords()) != 1 || enriched.GetRecords()[0].GetProcess() == nil {
		t.Fatal("enriched native process snapshot lost the workload")
	}
	record := enriched.GetRecords()[0]
	process := record.GetProcess()
	if record.GetId() != created.GetId() || process.GetRef() == nil ||
		process.GetRef().GetStartToken() != info.StartToken || process.GetRef().GetPid() != info.PID {
		t.Fatal("native process snapshot and watch disagreed on creation identity")
	}
	if process.GetRef().GetHostId() == "" || process.GetRef().GetBootId() == "" ||
		process.GetRef().GetNamespace() == "" || process.GetStartUnixNano() <= 0 {
		t.Fatal("native process omitted scoped lifetime identity")
	}
	if process.GetUserId() != info.SID || process.GetGroupId() != info.GroupSID ||
		process.Threads == nil || process.GetThreads() == 0 || process.RssBytes == nil || process.GetRssBytes() == 0 {
		t.Fatal("native process token identity or live memory/thread metrics were missing")
	}
	if process.Executable == nil ||
		!strings.EqualFold(filepath.Clean(process.GetExecutable()), filepath.Clean(executable)) {
		t.Fatal("native process executable did not match the actual workload .exe")
	}
	if !slices.Contains(process.GetArguments(), info.Marker) {
		t.Fatal("opt-in native command-line arguments omitted the fixture marker")
	}
	get := call(
		ctx,
		t,
		broker,
		&v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: record.GetId(), Fields: request.GetFields()},
	)
	if len(get.GetRecords()) != 1 || get.GetRecords()[0].GetProcess() == nil ||
		!proto.Equal(get.GetRecords()[0].GetProcess().GetRef(), process.GetRef()) {
		t.Fatal("typed process GET changed the workload lifetime identity")
	}
}

func assertCurrentSID(ctx context.Context, t *testing.T, broker *client.Client, info workloadInfo) {
	t.Helper()
	batch := call(ctx, t, broker, &v1.Request{Probe: "identity.current"})
	if len(batch.GetRecords()) != 2 {
		t.Fatal("identity.current omitted real or effective Windows credentials")
	}
	for _, record := range batch.GetRecords() {
		identity := record.GetIdentity()
		if identity == nil || !identity.GetCurrent() || identity.GetUserId() != info.SID ||
			identity.GetEffectiveUserId() != info.SID ||
			identity.GetGroupId() != info.GroupSID {
			t.Fatal("broker credentials disagreed with the fixture's real Windows token SIDs")
		}
		if !strings.HasPrefix(identity.GetSource(), "windows:") {
			t.Fatal("Windows identity omitted native token provenance")
		}
	}
}

func assertSocketOwners(
	ctx context.Context,
	t *testing.T,
	broker *client.Client,
	info workloadInfo,
	process *v1.ProcessRef,
) {
	t.Helper()
	for protocol, port := range map[string]uint16{"tcp": info.TCPPort, "udp": info.UDPPort} {
		batch := call(
			ctx,
			t,
			broker,
			&v1.Request{
				Probe:  "network.sockets",
				Limit:  4096,
				Filter: &v1.Filter{Protocol: protocol, Port: uint32(port), Pid: info.PID},
			},
		)
		assertSocketOwnerBatch(t, batch, protocol, port, process)
	}
}

func assertSocketOwnerBatch(t *testing.T, batch *v1.Batch, protocol string, port uint16, process *v1.ProcessRef) {
	t.Helper()
	matched := false
	for _, record := range batch.GetRecords() {
		socket := record.GetSocket()
		if socket == nil {
			t.Fatal("network.sockets returned an untyped record")
		}
		if socket.GetLocalPort() != uint32(port) || socket.GetLocalAddress() != "127.0.0.1" ||
			socket.GetProtocol() != protocol {
			continue
		}
		matched = matched || slices.ContainsFunc(socket.GetOwners(), func(owner *v1.ProcessRef) bool {
			return proto.Equal(owner, process)
		})
		if socket.GetOwnershipComplete() || !batch.GetMetadata().GetPartial() ||
			len(batch.GetMetadata().GetLimitations()) == 0 {
			t.Fatal("Windows IP Helper incorrectly claimed complete shared-handle ownership visibility")
		}
	}
	if !matched {
		t.Fatalf("native %s socket did not resolve the live workload's exact process lifetime", protocol)
	}
}

func localWorkload(ctx context.Context, t *testing.T, cfg *configuration) *workload {
	t.Helper()
	marker := cfg.Owner + "-local"
	command := exec.CommandContext(ctx, cfg.Workload, "-marker", marker)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if startErr := command.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	work := &workload{stop: func() error {
		closeErr := stdin.Close()
		return errors.Join(closeErr, command.Wait())
	}}
	t.Cleanup(func() {
		if closeErr := work.close(); closeErr != nil {
			t.Errorf("local fixture cleanup: %v", closeErr)
		}
	})
	work.info = decodeWorkload(ctx, t, stdout, marker)
	if int(work.info.PID) != command.Process.Pid {
		t.Fatal("native fixture PID disagreed with the actual child process")
	}
	return work
}

func decodeWorkload(ctx context.Context, t *testing.T, stdout io.Reader, marker string) workloadInfo {
	t.Helper()
	type result struct {
		info workloadInfo
		err  error
	}
	done := make(chan result, 1)
	go func() {
		line, err := bufio.NewReaderSize(stdout, 4096).ReadSlice('\n')
		var info workloadInfo
		if err == nil {
			err = json.Unmarshal(line, &info)
		}
		done <- result{info: info, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("real workload readiness: %v", got.err)
		}
		info := got.info
		if info.PID == 0 || info.StartToken == 0 || info.TCPPort == 0 || info.UDPPort == 0 || info.Marker != marker ||
			!strings.HasPrefix(info.SID, "S-1-") ||
			!strings.HasPrefix(info.GroupSID, "S-1-") {
			t.Fatal("real workload returned incomplete native readiness")
		}
		return info
	case <-ctx.Done():
		t.Fatalf("real workload readiness: %v", ctx.Err())
		return workloadInfo{}
	}
}

type processWatch struct {
	mu      sync.Mutex
	view    client.View
	created map[string]*v1.Record
	deleted map[string]bool
	err     error
	ready   chan struct{}
	done    chan struct{}
}

func startProcessWatch(ctx context.Context, t *testing.T, broker *client.Client) *processWatch {
	t.Helper()
	watchCtx, cancel := context.WithCancel(ctx)
	subscription, err := broker.Watch(
		watchCtx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: 250},
	)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	watch := &processWatch{
		created: make(map[string]*v1.Record),
		deleted: make(map[string]bool),
		ready:   make(chan struct{}),
		done:    make(chan struct{}),
	}
	go func() {
		defer close(watch.done)
		for {
			batch, receiveErr := subscription.Recv(watchCtx)
			if receiveErr != nil {
				if watchCtx.Err() == nil {
					watch.setError(receiveErr)
				}
				return
			}
			if applyErr := watch.apply(batch, broker.InstanceID()); applyErr != nil {
				watch.setError(applyErr)
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = subscription.Close()
		select {
		case <-watch.done:
		case <-time.After(5 * time.Second):
			t.Error("native process watch did not release its receiver")
		}
	})
	return watch
}

func (watch *processWatch) setError(err error) {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	watch.err = err
}

func (watch *processWatch) apply(batch *v1.Batch, instance string) error {
	watch.mu.Lock()
	defer watch.mu.Unlock()
	if batch == nil || batch.GetInstanceId() != instance || batch.GetLost() != 0 ||
		batch.GetKind() == v1.EventKind_GAP || batch.GetKind() == v1.EventKind_RESET {
		return errors.New("native watch changed instance or lost lifecycle events")
	}
	if err := watch.view.Apply(batch); err != nil {
		return err
	}
	if len(watch.created)+len(watch.deleted)+len(batch.GetRecords()) > 65536 {
		return errors.New("native lifecycle proof exceeded its bounded observation history")
	}
	for _, record := range batch.GetRecords() {
		switch batch.GetKind() {
		case v1.EventKind_CREATE:
			watch.created[record.GetId()] = record
		case v1.EventKind_DELETE:
			watch.deleted[record.GetId()] = true
		case v1.EventKind_SNAPSHOT_START, v1.EventKind_SNAPSHOT, v1.EventKind_SNAPSHOT_END,
			v1.EventKind_UPDATE, v1.EventKind_RESET, v1.EventKind_GAP, v1.EventKind_PROGRESS:
			continue
		}
	}
	if batch.GetKind() == v1.EventKind_SNAPSHOT_END {
		select {
		case <-watch.ready:
			return errors.New("native watch repeated its initial snapshot")
		default:
			close(watch.ready)
		}
	}
	return nil
}

func (watch *processWatch) awaitSnapshot(ctx context.Context, t *testing.T) {
	t.Helper()
	select {
	case <-watch.ready:
		watch.mu.Lock()
		records, _, _, _ := watch.view.Snapshot()
		watch.mu.Unlock()
		if len(records) == 0 {
			t.Fatal("native process watch returned an empty initial snapshot")
		}
	case <-watch.done:
		watch.mu.Lock()
		err := watch.err
		watch.mu.Unlock()
		t.Fatalf("native watch ended before SNAPSHOT_END: %v", err)
	case <-ctx.Done():
		t.Fatalf("native watch initial snapshot: %v", ctx.Err())
	}
}

func (watch *processWatch) awaitCreate(ctx context.Context, t *testing.T, info workloadInfo) *v1.Record {
	t.Helper()
	var found *v1.Record
	await(ctx, t, "native process CREATE", func() (bool, error) {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		for _, record := range watch.created {
			process := record.GetProcess()
			if process != nil && process.GetRef() != nil && process.GetRef().GetPid() == info.PID &&
				process.GetRef().GetStartToken() == info.StartToken {
				found = record
				return true, watch.err
			}
		}
		return false, watch.err
	})
	return found
}

func (watch *processWatch) awaitDelete(ctx context.Context, t *testing.T, id string) {
	t.Helper()
	await(ctx, t, "native process DELETE", func() (bool, error) {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		if !watch.deleted[id] || watch.err != nil {
			return false, watch.err
		}
		records, _, _, _ := watch.view.Snapshot()
		for _, record := range records {
			if record.GetId() == id {
				return false, errors.New("deleted native process remained in the reconstructed watch view")
			}
		}
		return true, nil
	})
}

func await(ctx context.Context, t *testing.T, description string, predicate func() (bool, error)) {
	t.Helper()
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		ok, err := predicate()
		if err != nil {
			t.Fatalf("%s: %v", description, err)
		}
		if ok {
			return
		}
		select {
		case <-waitCtx.Done():
			t.Fatal(fmt.Errorf("%s: %w", description, waitCtx.Err()))
		case <-ticker.C:
		}
	}
}
