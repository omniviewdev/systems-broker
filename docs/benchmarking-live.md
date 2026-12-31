# Live broker measurements

`tests/benchmarks/live.sh` measures real broker processes over the public Go SDK. Process, host, socket, and broker self-usage observations come from native broker probes. It does not run mocks, parse `ps`/`top` output, create synthetic process records, or add broker features. Existing `tests/benchmarks/run.sh` remains the separate deterministic encoding/state benchmark at 100/1000/10000 records. Native probe microbenchmarks remain separate too.

This page documents methodology. Dated raw runs in [evidence](evidence/) record results, including failed setup attempts. No performance target or physical-hardware claim follows from the tooling alone.

## Bounded runs

Run from the module root. Each output path must be new; the script refuses overwrites and creates private files. Standard output contains NDJSON only; compiler, Docker, and failure diagnostics stay on standard error. Failed builds can leave an empty evidence file. A missing `run_end` means incomplete evidence, never success.

Native broker, no added process/socket fixture:

```sh
bash tests/benchmarks/live.sh /tmp/broker-native-live.ndjson --local \
  --samples 1 --idle 15s --observe 10s --timeout 150s \
  --hardware-label unknown --virtualization-label unknown
```

Controlled Linux Docker runs with **100 or 1000 actual native sleep children**, not 100/1000 Go runtimes:

```sh
bash tests/benchmarks/live.sh /tmp/broker-linux-live-100.ndjson --docker \
  --processes 100 --socket-pairs 512 --subscribers 4 \
  --samples 1 --idle 15s --observe 10s --timeout 150s \
  --hardware-label unknown --virtualization-label unknown

bash tests/benchmarks/live.sh /tmp/broker-linux-live-1000.ndjson --docker \
  --processes 1000 --socket-pairs 1024 --subscribers 4 \
  --samples 1 --idle 15s --observe 10s --timeout 150s \
  --hardware-label unknown --virtualization-label unknown
```

Replace `unknown` with truthful operator declarations when available, for example a physical machine model and `Docker Desktop Linux VM on macOS`. Docker on a physical Linux host is a different condition. Labels remain declarations, separate from SDK-observed kernel, architecture, visible CPU count, boot time, memory capacity, and process count. The tool never treats a container's Linux kernel or CPU count as proof of physical hardware or cgroup capacity.

Docker builds native to its selected engine platform with Go **1.27.4**, then runs two Go runtimes: controller and broker. Each fixture child executes `/bin/sleep`, has a bounded lifetime, and gets no Go waiter goroutine or pipe-copy goroutine. Commands use the controller context with per-child cancellation disabled; the controller cancels and reaps the whole fixture together. The SDK must observe every expected child PID with its expected parent before the run proceeds. Native creation tokens, creation timestamps when available, and observed thread counts are retained for those children. The total SDK-visible process count includes broker, controller, init, and background processes; it is not forced to equal the requested child count.

The socket fixture retains actual connected TCP pairs on container loopback: 512 pairs create 1025 socket descriptors including the listener; 1024 pairs create 2049. SDK socket records are counted separately because native records, ownership, namespace visibility, and descriptors are not interchangeable. No port is published, and no traffic generator or external service runs. Opening/closing fixtures occurs outside measured intervals.

Container limits are 2 CPU cores, 1 GiB memory with no added swap, 1152 tasks, and 8192 open files. It uses a private PID namespace, `--network none` with loopback, a read-only root, 32 MiB temporary filesystem, UID/GID 65534, no capabilities, and no-new-privileges. Host/VM capacity must accommodate the 1000-process case. A native resource refusal is a failed run, not a smaller silently substituted fixture. Docker image tags pin versions, not immutable base-image digests; the resulting actual image ID is recorded.

The launcher assigns each ephemeral container a unique, read-only `/etc/machine-id`, generated from the Linux kernel UUID facility. Minimal Debian images omit that standard OS identity. The broker intentionally refuses to invent a substitute. This configured container identity is not a claim about the physical host's machine identity.

The controller caps processes at 1000, socket pairs at 1024, compatible subscribers at 8, full sessions at 3, process/socket enumeration at 65536 record observations, and each SDK unary at 5 seconds. Idle is 15–30 seconds; each other phase is 5–30 seconds. Whole-controller timeout is at most 5 minutes and must leave at least 20 seconds beyond requested intervals. The default is one session and 150 seconds. Timeout is not a performance threshold. Fixture startup, inventories, instrumentation, and cleanup also consume time; resource-limited environments can fail before all phases complete.

On normal completion, error, or handled signal, the controller closes sockets, kills only its own child handles, and reaps them. The shell removes only its container, unique image tag, and temporary build directory. Forced container removal contains all remaining workload processes. A killed controller's sleep children also expire within the configured runner timeout plus 5 seconds. Docker/build/download time is outside the controller timeout; use an external CI job timeout if a wall-clock cap must also cover prerequisites and image construction.

## Existing real SSH environment

If `BROKER_TEST_SSH_ADDR` is set, the launcher selects SSH by default. `--local`, `--docker`, or `--ssh` makes the choice explicit. It reuses the existing real integration harness's non-root account, private key, pinned host key, manifest, and artifacts:

- `BROKER_TEST_SSH_ADDR`
- `BROKER_TEST_SSH_USER` (must not be `root`)
- `BROKER_TEST_SSH_KEY`
- `BROKER_TEST_KNOWN_HOSTS`
- `BROKER_TEST_MANIFEST`
- `BROKER_TEST_ARTIFACTS`

```sh
bash tests/benchmarks/live.sh /tmp/broker-ssh-live.ndjson --ssh \
  --samples 1 --idle 15s --observe 10s --timeout 150s \
  --hardware-label unknown --virtualization-label unknown
```

Run while that supplied environment is alive. The benchmark does not start an SSH daemon, change host-key policy, request a PTY, run remote telemetry commands, or create remote load. The existing harness source is `tests/integration/run.sh`; its ordinary command owns and tears down its own environment, so a completed harness invocation does not leave a reusable SSH endpoint. No SSH environment means no SSH measurement, not a simulated result.

`bootstrap.Connect` measures authentication, native discovery, verified artifact deployment, and launch separately from `client.Dial` protocol negotiation. The kept broker (`Keep`) is off and stale-session reconciliation is disabled to avoid touching other sessions. The SDK cleans up each ephemeral deployment. Existing manifest hashes protect integrity; this benchmark does not add publisher authentication or pretend an unsigned harness manifest is signed. The selected artifact's build information, size, and SHA-256 come from the actual local artifact that bootstrap verifies. Both runner and broker must report Go 1.27.4. Credentials and key bytes are not emitted.

The benchmark reads private-key and manifest files through `os.Root` rooted at each supplied file's containing directory. Symlinks cannot escape that directory. File reads remain capped at 64 KiB for keys and 1 MiB for manifests.

The public bootstrap connection does not expose remote broker PID. Remote broker PID and native creation timestamp therefore remain unknown; the tool never guesses by process name. Remote boot time and process enumeration still come from SDK/native data. Controlled process/socket fixtures are restricted to the Docker-local mode, never a supplied remote machine.

## What each session measures

1. **Startup:** monotonic `exec.Start` duration and SDK handshake duration for a local broker. `exec.Start` is not readiness; child initialization remains inside handshake. SSH reports bootstrap plus handshake instead. Wall-clock request/handshake completion times and artifact provenance accompany durations.
2. **Idle:** a 15-second default interval with no application requests or subscriptions. Default protocol heartbeat remains enabled, so a heartbeat can occur. Fixture processes and sockets remain stable. No inventories run until after idle.
3. **Native inventories:** bounded paginated process/socket lists, native host data, actual relevant capabilities, and available native process start times. Paged inventories are live views, not globally atomic snapshots. Repeated cursors or harness bounds fail rather than masquerading as complete enumeration.
4. **Ordinary monitoring:** simultaneous `processes`, `host.metrics`, and `network.sockets` SDK watches, each at one second. Consumers reconstruct real state with `client.View`, including atomic snapshot boundaries, and report snapshot latency, payload size, record deliveries, apply time, receive gaps, sequence/source identity, partial visibility, and known loss. No arguments, executable enrichment, or environment collection is requested.
5. **Compatible subscribers:** four default, otherwise 2–8, identical process watches with the same interval, fields, and absent filter. Source generations and cumulative collection deltas are observations; total collection counters also include diagnostics and are not presented as per-probe counters or guaranteed deduplication ratios.
6. **Slow consumer:** one healthy and one deliberately unread `host.metrics` watch at the runtime's 250 ms minimum. Native host monotonic/CPU metrics provide real updates without artificial load. After the interval and diagnostic endpoint, the harness stops the healthy receiver, drains at most 64 delayed batches for at most one second, then measures a peer host unary on the same connection. SDK receive-queue exhaustion, broker backpressure, loss, and continued peer delivery are separate observations. If no terminal condition appears within the drain bound, the result is **unknown**, not an assumed overflow or zero loss. No broker or SDK limits are changed to force a desired result.

`benchmarkProbeIDs` and `runtimeDefaultLimitsReference` in `tests/benchmarks/live/main.go` return source references without mutable telemetry globals. Named constants explicitly reference `internal/runtime/limits.go` and `internal/protocol/frame.go`; `cmd/broker` uses runtime defaults. Relevant current defaults are 16 groups, 32 subscriptions/transport streams, four collection workers, 250 ms minimum polling interval, 256-record default pages, 4096-record maximum pages, 65536 native records, 8 MiB native snapshots, 512 KiB batches, one queued polling update, and eight queued transport frames. These are configured source references, not observed measurements, negotiated limits, or limits independently attested by the SDK. Actual capabilities, source identities, errors, and counts remain authoritative evidence.

## Counter and timing semantics

Every `phase` includes two raw diagnostic samples plus derived deltas:

- `cpu_ns` is a cumulative native broker CPU counter in nanoseconds. `cpu_delta_ns / counter_elapsed_ns` yields `cpu_one_core_fraction`: 1 means one fully occupied logical CPU. Multiply by 100 for one-core percent. Do **not** divide by machine CPU count.
- `counter_elapsed_ns` uses Go's monotonic time between the midpoint of each client request/response bracket. Server wall-clock collection timestamps are retained for provenance, never used as elapsed time. Request latency quantifies endpoint timing uncertainty, particularly over SSH.
- Optional `CpuNs` and `RssBytes` retain presence. An absent value emits JSON `null` and an `unknown_*` status, never fabricated zero. A decreasing cumulative counter, absent collection timestamp, or repeated cached diagnostic timestamp prevents a CPU fraction. A measured zero delta with present counters is a real zero.
- `heap_bytes`, RSS, goroutines, active streams/probes, queue depth, and history bytes are **endpoint gauges**, not interval peaks. GC cycles, allocated bytes, collection time/count/errors, backpressure, known dropped events, and encoded response payload bytes are cumulative counters. Counter underflow emits `null`, not an unsigned wraparound.
- Diagnostic requests run **outside** the advertised idle/observation interval. They call `ReadMemStats` and native self-process collection, so endpoints perturb CPU, allocation, and runtime state. The cumulative-counter bracket includes that overhead and watch setup. It is not an instrumentation-free idle claim. Diagnostics are spaced by at least 300 ms to avoid the runtime's 250 ms snapshot reuse window.
- Healthy watchers remain active through the end diagnostic so endpoint gauges describe active monitoring. Consumers then stop; their `receive_elapsed_ns` includes this short tail. Slow drain and peer unary are outside the resource-counter bracket. No diagnostic polling occurs inside idle.
- `protobuf_payload_bytes` uses `proto.Size` of actual received SDK batches, not invented payloads. It excludes framing, requests, heartbeats, SSH, and network overhead. Diagnostic `encoded_bytes` is the broker's cumulative encoded response payload counter. Neither is labeled total wire bandwidth.

`process_inventory` records observed child/native broker identities, not invented creation times. `null` creation time means absent/unavailable. All raw metadata retains native source, partial visibility, limitations, namespace, and optional enumeration proof. Missing enumeration proof is unknown, not complete. Process names, command arguments, environment, and SSH credentials are not written to result records; protect evidence anyway because native identities and capability limitations can contain host context.

## Evidence format and interpretation

Each line is one JSON object with `schema_version`, `kind`, `run_id`, `sample`, UTC timestamp, monotonic `since_run_start_ns`, and `data`. Kinds are `run_start`, `fixture_ready`, `startup`, `phase`, `process_inventory`, `host_inventory`, `socket_inventory`, `capabilities`, cleanup records, and `run_end`.

Keep complete raw NDJSON. A `run_end` status of `complete` means measurement execution completed; it does not mean stream errors, native partial visibility, data gaps, or a performance target passed. Inspect each stream status, capability, metadata limitation, optional counter status, and actual fixture count. `stream_errors_observed` and per-stream batch kinds make loss/resync visible. `observation_stopped` is the harness's expected cancellation after sampling; it is not a native collection success code. Multiple samples remain individual observations; the tool does not manufacture percentile confidence from one session.

For comparisons, retain toolchain, actual artifact digest, native kernel/architecture, physical/VM declarations, container image/caps, actual visible process/socket counts, fixture child start identities, sample count, all phase durations, and endpoint request costs. Compare like conditions; Docker Desktop VM results do not prove native Linux hardware, and cross-compilation does not prove runtime platform support. The script records no benchmark numbers until it actually runs.
