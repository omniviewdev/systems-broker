// Command live measures a real broker through its public SDK and native probes.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

const (
	toolchain          = "go1.27.4"
	maxProcesses       = 1000
	maxSocketPairs     = 1024
	maxRecords         = 65536
	pageRecords        = 256
	requestTimeout     = 5 * time.Second
	freshDiagnosticGap = 300 * time.Millisecond
	ordinaryIntervalMS = 1000
	slowIntervalMS     = 250
	socketEndpoints    = 2
	fixtureExpiryGrace = 5 * time.Second
	dockerCPUCores     = 2
	dockerMemoryBytes  = 1 << 30
	dockerTaskLimit    = 1152
	dockerOpenFiles    = 8192
	maxErrorBytes      = 512
	transportLocal     = "local"
	transportSSH       = "ssh"
	environmentDocker  = "docker"
	statusError        = "error"
	enumerationKey     = "enumeration"
	scopeKey           = "scope"
)

// These bounds describe cmd/broker's defaults, not negotiated guarantees.
// Keep them tied to internal/runtime/limits.go and internal/protocol/frame.go.
const (
	defaultRuntimeGroups        = 16
	defaultRuntimeSubscriptions = 32
	runtimeCollectionWorkers    = 4
	defaultRuntimeIntervalMS    = 250
	defaultCollectionTimeoutMS  = 5000
	defaultRuntimePageRecords   = 256
	maxRuntimePageRecords       = 4096
	maxRuntimeSnapshotRecords   = 65536
	maxRuntimeSnapshotBytes     = 8 << 20
	maxRuntimeBatchBytes        = 512 << 10
	runtimePollingQueueBatches  = 1
	maxTransportStreams         = 32
	maxTransportQueueFrames     = 8
)

func benchmarkProbeIDs() [5]string {
	return [...]string{"processes", "host.metrics", "network.sockets", "capabilities", "diagnostics"}
}

func runtimeDefaultLimitsReference() map[string]int {
	return map[string]int{
		"groups": defaultRuntimeGroups, "subscriptions": defaultRuntimeSubscriptions,
		"collection_workers":  runtimeCollectionWorkers,
		"minimum_interval_ms": defaultRuntimeIntervalMS, "collection_timeout_ms": defaultCollectionTimeoutMS,
		"default_page_records": defaultRuntimePageRecords, "maximum_page_records": maxRuntimePageRecords,
		"native_snapshot_records": maxRuntimeSnapshotRecords, "native_snapshot_bytes": maxRuntimeSnapshotBytes,
		"batch_bytes": maxRuntimeBatchBytes, "polling_queue_batches": runtimePollingQueueBatches,
		"transport_streams": maxTransportStreams, "transport_queue_frames": maxTransportQueueFrames,
	}
}

type config struct {
	Broker         string        `json:"broker_path,omitempty"`
	Transport      string        `json:"transport"`
	Environment    string        `json:"execution_environment"`
	Hardware       string        `json:"hardware_label_declared"`
	Virtualization string        `json:"virtualization_label_declared"`
	Image          string        `json:"container_image_id,omitempty"`
	Samples        int           `json:"samples"`
	Processes      int           `json:"fixture_processes_requested"`
	SocketPairs    int           `json:"fixture_socket_pairs_requested"`
	Subscribers    int           `json:"compatible_subscribers"`
	Idle           time.Duration `json:"idle_requested_ns"`
	Observe        time.Duration `json:"observation_requested_ns"`
	Timeout        time.Duration `json:"total_timeout_ns"`
}

type evidence struct {
	encoder *json.Encoder
	id      string
	start   time.Time
}

func (e *evidence) emit(kind string, sample int, data any) error {
	return e.encoder.Encode(struct {
		SchemaVersion int    `json:"schema_version"`
		Kind          string `json:"kind"`
		RunID         string `json:"run_id"`
		Sample        int    `json:"sample"`
		UTC           string `json:"utc"`
		SinceStartNS  int64  `json:"since_run_start_ns"`
		Data          any    `json:"data"`
	}{1, kind, e.id, sample, time.Now().UTC().Format(time.RFC3339Nano), time.Since(e.start).Nanoseconds(), data})
}

func parseConfig() (*config, error) {
	c := &config{}
	flag.StringVar(&c.Broker, "broker", "", "prebuilt local broker executable")
	flag.StringVar(&c.Transport, "transport", transportLocal, "local or ssh (existing pinned-key harness)")
	flag.StringVar(
		&c.Environment,
		"execution-environment",
		"native",
		"declared execution environment: native, docker, or ssh",
	)
	flag.StringVar(
		&c.Hardware,
		"hardware-label",
		"unknown",
		"operator-declared physical hardware; never inferred from a container",
	)
	flag.StringVar(
		&c.Virtualization,
		"virtualization-label",
		"unknown",
		"operator-declared physical/VM/container conditions",
	)
	flag.StringVar(&c.Image, "container-image-id", "", "Docker image ID supplied by live.sh")
	flag.IntVar(&c.Samples, "samples", 1, "full repeated broker sessions (1..3)")
	flag.IntVar(&c.Processes, "processes", 0, "controlled Docker sleep children (0, 100, or 1000)")
	flag.IntVar(&c.SocketPairs, "socket-pairs", 0, "controlled Docker connected TCP pairs (0..1024)")
	flag.IntVar(&c.Subscribers, "subscribers", 4, "identical process subscribers (2..8)")
	flag.DurationVar(&c.Idle, "idle", 15*time.Second, "request-free idle interval (15s..30s)")
	flag.DurationVar(
		&c.Observe,
		"observe",
		10*time.Second,
		"each monitoring, sharing, and slow-consumer interval (5s..30s)",
	)
	flag.DurationVar(&c.Timeout, "timeout", 150*time.Second, "whole runner lifetime, including fixtures (up to 5m)")
	flag.Parse()
	if err := validateConfig(c); err != nil {
		return nil, err
	}
	return c, nil
}

func validateConfig(c *config) error {
	if flag.NArg() != 0 || c.Samples < 1 || c.Samples > 3 || c.Subscribers < 2 || c.Subscribers > 8 {
		return errors.New("invalid arguments, samples, or subscriber count")
	}
	if c.Idle < 15*time.Second || c.Idle > 30*time.Second || c.Observe < 5*time.Second || c.Observe > 30*time.Second ||
		c.Timeout > 5*time.Minute || c.Timeout < time.Duration(c.Samples)*(c.Idle+3*c.Observe)+20*time.Second {
		return errors.New("durations exceed bounds or leave less than 20s for startup and instrumentation")
	}
	if c.Transport != transportLocal && c.Transport != transportSSH {
		return errors.New("transport must be local or ssh")
	}
	if c.Transport == transportLocal && c.Broker == "" {
		return errors.New("local measurements require --broker")
	}
	if c.Environment != "native" && c.Environment != environmentDocker && c.Environment != transportSSH {
		return errors.New("execution environment must be native, docker, or ssh")
	}
	if len(c.Hardware) == 0 || len(c.Hardware) > 256 || len(c.Virtualization) == 0 || len(c.Virtualization) > 256 {
		return errors.New("hardware and virtualization labels must contain 1..256 bytes")
	}
	return validateFixtures(c)
}

func validateFixtures(c *config) error {
	if (c.Processes != 0 && c.Processes != 100 && c.Processes != maxProcesses) || c.SocketPairs < 0 ||
		c.SocketPairs > maxSocketPairs {
		return errors.New("fixture counts exceed bounds")
	}
	if c.Processes == 0 && c.SocketPairs == 0 {
		return nil
	}
	if runtime.GOOS != "linux" || c.Environment != environmentDocker || c.Transport != transportLocal ||
		os.Getenv("BROKER_LIVE_FIXTURE") != "1" {
		return errors.New("process and socket fixtures require live.sh --docker isolation")
	}
	return nil
}

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "live benchmark:", err)
		os.Exit(1)
	}
}

func run(output io.Writer) error {
	c, err := parseConfig()
	if err != nil {
		return err
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return err
	}
	e := &evidence{encoder: json.NewEncoder(output), id: hex.EncodeToString(random[:]), start: time.Now()}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	if err = e.emit("run_start", 0, map[string]any{
		"config":                             c,
		"runner_go_version_actual":           runtime.Version(),
		"runner_os":                          runtime.GOOS,
		"runner_arch":                        runtime.GOARCH,
		"runner_logical_cpus":                runtime.NumCPU(),
		"runner_gomaxprocs":                  runtime.GOMAXPROCS(0),
		"probe_ids":                          benchmarkProbeIDs(),
		"runtime_default_limits_reference":   runtimeDefaultLimitsReference(),
		"limits_source":                      "internal/runtime/limits.go; internal/protocol/frame.go; cmd/broker uses defaults",
		"measurement_contract":               "SDK diagnostics/native probes; cumulative CPU ns / monotonic elapsed ns is one-core fraction; no performance pass thresholds",
		"instrumentation":                    "diagnostics only before/after each interval; ReadMemStats and native self-process collection perturb endpoints; counters include endpoint overhead and watch setup; RSS/heap/goroutines are endpoint gauges, not peaks",
		"pagination":                         "live pages are not an atomic process/socket snapshot; record identities are deduplicated within each bounded enumeration",
		"container_caps_declared_by_live_sh": containerCaps(c),
	}); err != nil {
		return err
	}
	if runtime.Version() != toolchain {
		err = fmt.Errorf("runner requires %s; actual %s", toolchain, runtime.Version())
	} else {
		err = measureAll(ctx, c, e)
	}
	status := "complete"
	if err != nil {
		status = statusError
	}
	endErr := e.emit(
		"run_end",
		0,
		map[string]any{"status": status, "error": errorText(err), "elapsed_ns": time.Since(e.start).Nanoseconds()},
	)
	return errors.Join(err, endErr)
}

func containerCaps(c *config) any {
	if c.Environment != environmentDocker {
		return nil
	}
	return map[string]any{
		"cpu_cores":       dockerCPUCores,
		"memory_bytes":    dockerMemoryBytes,
		"pids":            dockerTaskLimit,
		"open_files":      dockerOpenFiles,
		"network":         "none (loopback only)",
		"user":            "65534:65534",
		"root_filesystem": "read-only",
		"capabilities":    "all dropped",
	}
}

func measureAll(ctx context.Context, c *config, e *evidence) error {
	var options *bootstrap.Options
	var err error
	if c.Transport == transportSSH {
		options, err = existingSSHOptions(c)
		if err != nil {
			return err
		}
	}
	f := &fixture{}
	func() {
		defer func() {
			cleanup, cleanupErr := f.close()
			err = errors.Join(err, cleanupErr, e.emit("fixture_cleanup", 0, cleanup))
		}()
		err = measureFixtureSessions(ctx, c, e, f, options)
	}()
	return err
}

func measureFixtureSessions(
	ctx context.Context,
	c *config,
	e *evidence,
	f *fixture,
	options *bootstrap.Options,
) error {
	started := time.Now()
	if err := f.start(ctx, c); err != nil {
		return err
	}
	if err := e.emit("fixture_ready", 0, map[string]any{
		"startup_elapsed_ns":                time.Since(started).Nanoseconds(),
		"sleep_children_started":            len(f.children),
		"child_pids":                        f.pids(),
		"socket_pairs_opened":               len(f.sockets) / socketEndpoints,
		"native_socket_descriptors_created": f.socketCount(),
		"tcp_loopback_port":                 f.port,
		"controller_pid":                    os.Getpid(),
		"child_implementation":              "/bin/sleep; one native process per child, no per-child Go runtime or waiter goroutine",
	}); err != nil {
		return err
	}
	for sample := 1; sample <= c.Samples; sample++ {
		if err := measureSample(ctx, c, e, f, options, sample); err != nil {
			return err
		}
	}
	return nil
}

func measureSample(
	ctx context.Context,
	c *config,
	e *evidence,
	f *fixture,
	options *bootstrap.Options,
	sample int,
) error {
	s, err := startSession(ctx, c, options)
	if err != nil {
		return err
	}
	func() {
		defer func() {
			closeErr := s.client.Close()
			err = errors.Join(err, closeErr, e.emit("session_cleanup", sample, map[string]any{
				"status": statusOf(closeErr), statusError: errorText(closeErr), "instance_id": s.client.InstanceID(),
			}))
		}()
		err = measureSession(ctx, c, e, f, sample, s)
	}()
	return err
}

func measureSession(ctx context.Context, c *config, e *evidence, f *fixture, sample int, s *session) error {
	if err := e.emit("startup", sample, s.startup); err != nil {
		return err
	}
	m := &measurement{client: s.client, e: e, sample: sample}
	if err := m.phase(ctx, "idle", c.Idle, nil, false); err != nil {
		return err
	}
	if err := inventory(ctx, c, e, sample, s, f); err != nil {
		return err
	}
	ordinary := []*v1.Request{
		watchRequest("processes", ordinaryIntervalMS),
		watchRequest("host.metrics", ordinaryIntervalMS),
		watchRequest("network.sockets", ordinaryIntervalMS),
	}
	if err := m.phase(ctx, "ordinary_monitoring", c.Observe, ordinary, false); err != nil {
		return err
	}
	compatible := make([]*v1.Request, c.Subscribers)
	for i := range compatible {
		compatible[i] = watchRequest("processes", ordinaryIntervalMS)
	}
	if err := m.phase(ctx, "compatible_subscribers", c.Observe, compatible, false); err != nil {
		return err
	}
	return m.phase(
		ctx,
		"slow_consumer",
		c.Observe,
		[]*v1.Request{watchRequest("host.metrics", slowIntervalMS), watchRequest("host.metrics", slowIntervalMS)},
		true,
	)
}

func watchRequest(probe string, interval uint32) *v1.Request {
	return &v1.Request{Probe: probe, Operation: v1.Operation_WATCH, IntervalMs: interval}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if len(text) > maxErrorBytes {
		text = text[:maxErrorBytes]
	}
	return text
}
