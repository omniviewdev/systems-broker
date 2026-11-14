// Command ssh measures an isolated, verified artifact upload over the real SSH fixture.
// It does not measure a stage inside bootstrap.Connect.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

const (
	toolchain        = "go1.27.4"
	runTimeout       = 90 * time.Second
	sshTimeout       = 15 * time.Second
	maxKeyBytes      = 64 << 10
	maxHostsBytes    = 64 << 10
	maxManifestBytes = 1 << 20
	maxArtifactBytes = 128 << 20
	maxStatusBytes   = 256
)

// These match tests/integration/run.sh fixture limits, not broker limits.
const (
	fixtureCPUCores    = 2
	fixtureMemoryBytes = 768 << 20
	fixturePIDs        = 2048
	fixtureOpenFiles   = 8192
)

type evidence struct {
	encoder *json.Encoder
	id      string
	start   time.Time
}

func (e *evidence) emit(kind string, data any) error {
	return e.encoder.Encode(map[string]any{
		"schema_version":     1,
		"kind":               kind,
		"run_id":             e.id,
		"at_utc":             time.Now().UTC().Format(time.RFC3339Nano),
		"since_run_start_ns": time.Since(e.start).Nanoseconds(),
		"data":               data,
	})
}

type uploadResult struct {
	Stage                  string              `json:"last_stage"`
	Artifact               *bootstrap.Artifact `json:"artifact_manifest,omitempty"`
	LocalSHA256            string              `json:"local_sha256_actual,omitempty"`
	SSHServerVersion       string              `json:"ssh_server_version,omitempty"`
	BytesCopied            int64               `json:"artifact_bytes_copied"`
	Timings                map[string]int64    `json:"timings_ns"`
	RemoteStderrBytes      int64               `json:"remote_stderr_bytes_discarded"`
	VerifiedCleanupAndExit bool                `json:"remote_integrity_cleanup_and_exit_confirmed"`
}

func main() {
	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "SSH upload benchmark:", err)
		os.Exit(1)
	}
}

func run(output io.Writer) error {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	e := &evidence{encoder: json.NewEncoder(output), id: hex.EncodeToString(random[:]), start: time.Now()}
	delay, configErr := parseDelay(envOr("BROKER_TEST_SSH_DELAY_MS", "0"))
	if err := e.emit("run_start", map[string]any{
		"runner_go_version_actual":  runtime.Version(),
		"runner_os":                 runtime.GOOS,
		"runner_arch":               runtime.GOARCH,
		"runner_logical_cpus":       runtime.NumCPU(),
		"runner_gomaxprocs":         runtime.GOMAXPROCS(0),
		"total_timeout_ns":          runTimeout.Nanoseconds(),
		"ssh_connection_timeout_ns": sshTimeout.Nanoseconds(),
		"hardware_label_declared":   envOr("BROKER_TEST_BENCH_HARDWARE_LABEL", "unknown"),
		"virtualization_label_declared": envOr(
			"BROKER_TEST_BENCH_VIRTUALIZATION_LABEL",
			"Docker SSH fixture; underlying hardware/VM unknown",
		),
		"server_container_image_id_from_harness": os.Getenv("BROKER_TEST_SSH_IMAGE_ID"),
		"server_egress_delay_ms_from_harness":    delay,
		"delay_interface":                        "owned Docker container eth0; server egress only",
		"round_trip_delay_ms":                    nil,
		"systemd_fixture_declared":               os.Getenv("BROKER_TEST_SYSTEMD") == "1",
		"server_container_limits_from_harness": map[string]int{
			"cpu_cores":    fixtureCPUCores,
			"memory_bytes": fixtureMemoryBytes,
			"pids":         fixturePIDs,
			"open_files":   fixtureOpenFiles,
		},
		"host_key_policy":                           "exact single harness known_hosts address and pinned key; no TOFU",
		"measurement_scope":                         "isolated authenticated SSH io.CopyN of actual manifest artifact bytes; not an internal bootstrap.Connect stage",
		"copy_timing_scope":                         "client io.CopyN return, which may precede remote receipt; excludes SSH authentication and remote preparation",
		"verified_timing_scope":                     "copy start through remote size/SHA-256 verification, owned destination removal, and successful SSH session exit",
		"local_artifact_size_cap_bytes":             maxArtifactBytes,
		"remote_commands":                           "fixed private temporary-file transfer/checksum/cleanup only; no broker telemetry shell commands; uploaded executable not run",
		"bootstrap_and_handshake_evidence_location": "separate live.sh --ssh result from public SDK",
	}); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, runTimeout)
	defer cancel()
	result := &uploadResult{Stage: "configuration", Timings: make(map[string]int64)}
	err := configErr
	if err == nil && runtime.Version() != toolchain {
		err = fmt.Errorf("runner requires %s; actual %s", toolchain, runtime.Version())
	}
	if err == nil {
		err = measure(ctx, result)
	}
	emitErr := e.emit("upload", result)
	status := "complete"
	if err != nil || emitErr != nil {
		status = "error"
	}
	message := ""
	if err != nil {
		message = err.Error()
	}
	endErr := e.emit("run_end", map[string]any{
		"status": status, "error": message, "elapsed_ns": time.Since(e.start).Nanoseconds(),
	})
	return errors.Join(err, emitErr, endErr)
}

func measure(ctx context.Context, result *uploadResult) error {
	result.Stage = "bounded_inputs_and_local_integrity"
	started := time.Now()
	input, err := readInputs()
	result.Timings["bounded_inputs_and_local_integrity"] = time.Since(started).Nanoseconds()
	if err != nil {
		return err
	}
	defer input.file.Close()
	result.Artifact = &input.artifact
	result.LocalSHA256 = input.artifact.SHA256
	if err = transfer(ctx, input, result); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("%s: %w", result.Stage, ctx.Err())
		}
		return fmt.Errorf("%s: %w", result.Stage, err)
	}
	return nil
}

func parseDelay(text string) (int, error) {
	delay, err := strconv.Atoi(text)
	if err != nil || delay < 0 || delay > 250 || strconv.Itoa(delay) != text {
		return 0, errors.New("BROKER_TEST_SSH_DELAY_MS must be an integer from 0 to 250")
	}
	return delay, nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
