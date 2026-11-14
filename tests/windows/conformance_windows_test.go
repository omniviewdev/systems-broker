//go:build windows && windows_live

package windowslive

import (
	"bufio"
	"bytes"
	"context"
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
	StdioEcho     string `json:"stdio_echo"`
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

func loadConfiguration(t *testing.T) configuration {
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
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	for _, executable := range []string{cfg.Broker, cfg.Brokerctl, cfg.Workload, cfg.StdioEcho} {
		if !filepath.IsAbs(executable) || !strings.HasSuffix(strings.ToLower(executable), ".exe") {
			t.Fatalf("expected absolute native executable path, got %q", executable)
		}
	}
	return cfg
}

func TestWindowsLocalNative(t *testing.T) {
	cfg := loadConfiguration(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	broker, err := client.Local(ctx, cfg.Broker)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Errorf("local broker cleanup: %v", err)
		}
	})
	runNativeConformance(t, ctx, broker, cfg, func() *workload {
		return localWorkload(t, ctx, cfg)
	})
	t.Run("brokerctl_native_json", func(t *testing.T) {
		command := exec.CommandContext(
			ctx,
			cfg.Brokerctl,
			"host",
			"metrics",
			"--local",
			"--broker",
			cfg.Broker,
			"--json",
			"--duration",
			"20s",
		)
		data, err := command.Output()
		if err != nil {
			t.Fatalf("native brokerctl: %v", err)
		}
		batch := new(v1.Batch)
		if err := protojson.Unmarshal(bytes.TrimSpace(data), batch); err != nil {
			t.Fatalf("brokerctl did not return typed Protobuf JSON: %v", err)
		}
		assertHostBatch(t, batch)
	})
}

func runNativeConformance(
	t *testing.T,
	ctx context.Context,
	broker *client.Client,
	cfg configuration,
	start func() *workload,
) {
	t.Helper()
	host := call(t, ctx, broker, &v1.Request{Probe: "host.metrics"})
	assertHostBatch(t, host)
	assertInterfaces(t, ctx, broker)
	watch := startProcessWatch(t, ctx, broker)
	watch.awaitSnapshot(t, ctx)
	work := start()
	created := watch.awaitCreate(t, ctx, work.info)
	assertProcess(t, ctx, broker, cfg.Workload, work.info, created)
	assertCurrentSID(t, ctx, broker, work.info)
	assertSocketOwners(t, ctx, broker, work.info, created.GetProcess().Ref)
	if err := work.close(); err != nil {
		t.Fatalf("workload cleanup: %v", err)
	}
	watch.awaitDelete(t, ctx, created.Id)
	await(t, ctx, "advancing native monotonic host clock", func() (bool, error) {
		after := call(t, ctx, broker, &v1.Request{Probe: "host.metrics"})
		assertHostBatch(t, after)
		return after.Records[0].GetHost().MonotonicNs > host.Records[0].GetHost().MonotonicNs, nil
	})
}

func call(t *testing.T, ctx context.Context, broker *client.Client, request *v1.Request) *v1.Batch {
	t.Helper()
	batch, err := broker.Call(ctx, request)
	if err != nil {
		t.Fatalf("%s returned an error, not conformance evidence: %v", request.Probe, err)
	}
	assertEnvelope(t, batch, broker.InstanceID())
	return batch
}

func assertEnvelope(t *testing.T, batch *v1.Batch, instance string) {
	t.Helper()
	if batch == nil || batch.Metadata == nil || batch.Metadata.Source == "" || batch.Metadata.ObservedUnixNano <= 0 {
		t.Fatal("native batch omitted provenance or observation time")
	}
	if instance != "" && batch.InstanceId != instance {
		t.Fatal("native batch changed broker instance identity")
	}
	if batch.Metadata.Partial && len(batch.Metadata.Limitations) == 0 {
		t.Fatal("partial native result omitted limitations")
	}
	if batch.CollectionStartUnixNano <= 0 || batch.CollectionEndUnixNano < batch.CollectionStartUnixNano {
		t.Fatal("native batch omitted ordered collection timestamps")
	}
}

func assertHostBatch(t *testing.T, batch *v1.Batch) {
	t.Helper()
	assertEnvelope(t, batch, "")
	if len(batch.Records) != 1 || batch.Records[0].GetHost() == nil {
		t.Fatal("host.metrics did not return exactly one typed Host")
	}
	host := batch.Records[0].GetHost()
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(host.Hostname, hostname) || host.Os != "windows" || host.Arch != runtime.GOARCH ||
		host.Kernel == "" {
		t.Fatal("native host platform or hostname disagreed with the running Windows VM")
	}
	if host.LogicalCpus == 0 || len(host.Cpus) == 0 || host.MemoryTotalBytes == 0 ||
		host.MemoryAvailableBytes > host.MemoryTotalBytes {
		t.Fatal("native CPU or memory metrics were absent or invalid")
	}
	if host.BootUnixNano <= 0 || host.BootUnixNano >= time.Now().UnixNano() || host.MonotonicNs == 0 {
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
	if batch.Metadata.HostId != strings.ToLower(strings.TrimSpace(machine)) || batch.Metadata.BootId == "" {
		t.Fatal("native host or boot identity was absent or disagreed with MachineGuid")
	}
}

func assertInterfaces(t *testing.T, ctx context.Context, broker *client.Client) {
	t.Helper()
	native, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	request := &v1.Request{Probe: "network.interfaces", Limit: 4096}
	batch := call(t, ctx, broker, request)
	if batch.NextCursor != "" {
		t.Fatal("native Windows interface table unexpectedly exceeded one maximum-size page")
	}
	byIndex := make(map[int]*v1.Interface, len(batch.Records))
	for _, record := range batch.Records {
		iface := record.GetInterface()
		if iface == nil || iface.Index == 0 || iface.Namespace == "" {
			t.Fatal("network.interfaces returned an untyped or unidentified native record")
		}
		byIndex[int(iface.Index)] = iface
	}
	checked := 0
	for _, expected := range native {
		if expected.Flags&net.FlagUp == 0 {
			continue
		}
		iface := byIndex[expected.Index]
		wantMTU := max(expected.MTU, 0)
		if iface == nil || iface.Name != expected.Name || int(iface.Mtu) != wantMTU || !iface.Up {
			t.Fatalf(
				"native interface %d disagreed with Windows adapter: got=%v name=%q mtu=%d up=true",
				expected.Index,
				iface,
				expected.Name,
				wantMTU,
			)
		}
		if expected.MTU < 0 && !batch.GetMetadata().GetPartial() {
			t.Fatal("unreported native MTU lacked an explicit data-quality caveat")
		}
		addresses, err := expected.Addrs()
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range addresses {
			if !slices.Contains(iface.Addresses, address.String()) {
				t.Fatalf("native interface %d omitted a live adapter address", expected.Index)
			}
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("no live native Windows interface was validated")
	}
}

func assertProcess(
	t *testing.T,
	ctx context.Context,
	broker *client.Client,
	executable string,
	info workloadInfo,
	created *v1.Record,
) {
	t.Helper()
	request := &v1.Request{Probe: "processes", Filter: &v1.Filter{Pid: info.PID}}
	plain := call(t, ctx, broker, request)
	if len(plain.Records) != 1 || plain.Records[0].GetProcess() == nil {
		t.Fatal("PID-filtered native snapshot did not return the real workload")
	}
	if process := plain.Records[0].GetProcess(); process.Executable != nil || len(process.Arguments) != 0 {
		t.Fatal("default process snapshot exposed opt-in executable or argument fields")
	}
	request.Fields = []string{"executable", "arguments"}
	enriched := call(t, ctx, broker, request)
	if len(enriched.Records) != 1 || enriched.Records[0].GetProcess() == nil {
		t.Fatal("enriched native process snapshot lost the workload")
	}
	record := enriched.Records[0]
	process := record.GetProcess()
	if record.Id != created.Id || process.Ref == nil || process.Ref.StartToken != info.StartToken ||
		process.Ref.Pid != info.PID {
		t.Fatal("native process snapshot and watch disagreed on creation identity")
	}
	if process.Ref.HostId == "" || process.Ref.BootId == "" || process.Ref.Namespace == "" ||
		process.StartUnixNano <= 0 {
		t.Fatal("native process omitted scoped lifetime identity")
	}
	if process.UserId != info.SID || process.GroupId != info.GroupSID ||
		process.Threads == nil || *process.Threads == 0 || process.RssBytes == nil || *process.RssBytes == 0 {
		t.Fatal("native process token identity or live memory/thread metrics were missing")
	}
	if process.Executable == nil ||
		!strings.EqualFold(filepath.Clean(*process.Executable), filepath.Clean(executable)) {
		t.Fatal("native process executable did not match the actual workload .exe")
	}
	if !slices.Contains(process.Arguments, info.Marker) {
		t.Fatal("opt-in native command-line arguments omitted the fixture marker")
	}
	get := call(
		t,
		ctx,
		broker,
		&v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: record.Id, Fields: request.Fields},
	)
	if len(get.Records) != 1 || get.Records[0].GetProcess() == nil ||
		!proto.Equal(get.Records[0].GetProcess().Ref, process.Ref) {
		t.Fatal("typed process GET changed the workload lifetime identity")
	}
}

func assertCurrentSID(t *testing.T, ctx context.Context, broker *client.Client, info workloadInfo) {
	t.Helper()
	batch := call(t, ctx, broker, &v1.Request{Probe: "identity.current"})
	if len(batch.Records) != 2 {
		t.Fatal("identity.current omitted real or effective Windows credentials")
	}
	for _, record := range batch.Records {
		identity := record.GetIdentity()
		if identity == nil || !identity.Current || identity.UserId != info.SID ||
			identity.EffectiveUserId != info.SID ||
			identity.GroupId != info.GroupSID {
			t.Fatal("broker credentials disagreed with the fixture's real Windows token SIDs")
		}
		if !strings.HasPrefix(identity.Source, "windows:") {
			t.Fatal("Windows identity omitted native token provenance")
		}
	}
}

func assertSocketOwners(
	t *testing.T,
	ctx context.Context,
	broker *client.Client,
	info workloadInfo,
	process *v1.ProcessRef,
) {
	t.Helper()
	for protocol, port := range map[string]uint16{"tcp": info.TCPPort, "udp": info.UDPPort} {
		batch := call(
			t,
			ctx,
			broker,
			&v1.Request{
				Probe:  "network.sockets",
				Limit:  4096,
				Filter: &v1.Filter{Protocol: protocol, Port: uint32(port), Pid: info.PID},
			},
		)
		matched := false
		for _, record := range batch.Records {
			socket := record.GetSocket()
			if socket == nil {
				t.Fatal("network.sockets returned an untyped record")
			}
			if socket.LocalPort != uint32(port) || socket.LocalAddress != "127.0.0.1" || socket.Protocol != protocol {
				continue
			}
			for _, owner := range socket.Owners {
				if proto.Equal(owner, process) {
					matched = true
				}
			}
			if socket.OwnershipComplete || !batch.Metadata.Partial || len(batch.Metadata.Limitations) == 0 {
				t.Fatal("Windows IP Helper incorrectly claimed complete shared-handle ownership visibility")
			}
		}
		if !matched {
			t.Fatalf("native %s socket did not resolve the live workload's exact process lifetime", protocol)
		}
	}
}

func localWorkload(t *testing.T, ctx context.Context, cfg configuration) *workload {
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
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	work := &workload{stop: func() error {
		_, writeErr := io.WriteString(stdin, "stop\n")
		closeErr := stdin.Close()
		return errors.Join(writeErr, closeErr, command.Wait())
	}}
	t.Cleanup(func() {
		if err := work.close(); err != nil {
			t.Errorf("local fixture cleanup: %v", err)
		}
	})
	work.info = decodeWorkload(t, ctx, stdout, marker)
	if int(work.info.PID) != command.Process.Pid {
		t.Fatal("native fixture PID disagreed with the actual child process")
	}
	return work
}

func decodeWorkload(t *testing.T, ctx context.Context, stdout io.Reader, marker string) workloadInfo {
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

func startProcessWatch(t *testing.T, ctx context.Context, broker *client.Client) *processWatch {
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
			batch, err := subscription.Recv(watchCtx)
			if err != nil {
				if watchCtx.Err() == nil {
					watch.setError(err)
				}
				return
			}
			if err := watch.apply(batch, broker.InstanceID()); err != nil {
				watch.setError(err)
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
	if batch == nil || batch.InstanceId != instance || batch.Lost != 0 || batch.Kind == v1.EventKind_GAP ||
		batch.Kind == v1.EventKind_RESET {
		return errors.New("native watch changed instance or lost lifecycle events")
	}
	if err := watch.view.Apply(batch); err != nil {
		return err
	}
	if len(watch.created)+len(watch.deleted)+len(batch.Records) > 65536 {
		return errors.New("native lifecycle proof exceeded its bounded observation history")
	}
	for _, record := range batch.Records {
		switch batch.Kind {
		case v1.EventKind_CREATE:
			watch.created[record.Id] = record
		case v1.EventKind_DELETE:
			watch.deleted[record.Id] = true
		}
	}
	if batch.Kind == v1.EventKind_SNAPSHOT_END {
		select {
		case <-watch.ready:
			return errors.New("native watch repeated its initial snapshot")
		default:
			close(watch.ready)
		}
	}
	return nil
}

func (watch *processWatch) awaitSnapshot(t *testing.T, ctx context.Context) {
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

func (watch *processWatch) awaitCreate(t *testing.T, ctx context.Context, info workloadInfo) *v1.Record {
	t.Helper()
	var found *v1.Record
	await(t, ctx, "native process CREATE", func() (bool, error) {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		for _, record := range watch.created {
			process := record.GetProcess()
			if process != nil && process.Ref != nil && process.Ref.Pid == info.PID &&
				process.Ref.StartToken == info.StartToken {
				found = record
				return true, watch.err
			}
		}
		return false, watch.err
	})
	return found
}

func (watch *processWatch) awaitDelete(t *testing.T, ctx context.Context, id string) {
	t.Helper()
	await(t, ctx, "native process DELETE", func() (bool, error) {
		watch.mu.Lock()
		defer watch.mu.Unlock()
		if !watch.deleted[id] || watch.err != nil {
			return false, watch.err
		}
		records, _, _, _ := watch.view.Snapshot()
		for _, record := range records {
			if record.Id == id {
				return false, errors.New("deleted native process remained in the reconstructed watch view")
			}
		}
		return true, nil
	})
}

func await(t *testing.T, ctx context.Context, description string, predicate func() (bool, error)) {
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
