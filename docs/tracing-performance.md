# Real-kernel tracing overhead benchmarks

`internal/platform/tracing/overhead_linux_test.go` measures the optional native
tracing path using real Linux operations. It adds no broker command API and
produces no synthetic trace records. The external test package uses the same
`tracing.New(true)` and `extension.EventProbe.Run` API as a caller; existing
production ownership closes each activation's links, maps, programs, and ring
reader before the benchmark proceeds.

## Explicit authorization and execution

Use a deliberately authorized Linux amd64/arm64 host with the kernel, BTF, hooks,
capabilities, and policy described in [tracing.md](tracing.md). The benchmark must
run in the kernel's initial PID namespace. If the integration owner chooses a
separate Docker VM for this proof, `--privileged --pid=host` is an explicit
external test-host choice, never automatic broker remediation. Privileged mode
alone does not make container-local PIDs valid initial-namespace filters.

The process workload requires the actual regular executable `/usr/bin/true`.
There is no shell, PATH search, alternate executable, remote compilation,
privileged helper, or polling fallback. Child commands receive an empty
environment; no environment or command output is collected as telemetry.

Run all six cases with the patched toolchain and fixed iteration count:

```sh
BROKER_EBPF_LIVE=1 GOTOOLCHAIN=go1.27.4 GOWORK=off go test ./internal/platform/tracing \
  -run '^$' -bench '^BenchmarkM7(Activation|Process|TCP)$' \
  -benchtime=5x -count=1 -benchmem -cpu=2 -timeout=5m
```

Without `BROKER_EBPF_LIVE=1`, these benchmarks skip before starting native work.
With that exact opt-in, unavailable tracing, missing `/usr/bin/true`, namespace or
permission restrictions, reader/counter failure, workload failure, and cleanup
failure fail the benchmark rather than produce success-shaped skips. The process
and TCP comparisons perform an untimed native activation preflight before their
baseline, so unsupported tracing cannot leave only a misleading successful
baseline result.

Use the complete stdout, Go toolchain version, kernel/VM configuration, CPU
allocation, and tracing permissions as the measurement evidence. The command fixes
Go concurrency at two Ps, runs each case once, and uses the same workload count
for baseline and instrumentation. Run the whole command again for independent
paired observations; do not replace the fixed count with unconstrained automatic
calibration. A quiet, isolated VM reduces unrelated system-wide hook activity and
scheduler noise. No numeric overhead result is claimed by this document itself.

## Cases and measurement boundaries

### Activation and cleanup

`BenchmarkM7Activation/process.lifecycle` and
`BenchmarkM7Activation/network.lifecycle` activate the real source, wait for its
initial attached progress batch, cancel it, and join `Run` before the next
iteration. They generate no workload or artificial event.

Each case first measures and closes one untimed activation of a new probe
registration. `first-start-ns/source` is that registration's first start, not a
claim that process-wide cilium feature caches or the kernel were cold. The timed
iterations reuse the registration's BTF cache:

* `activation-ns/source`: average time from starting `Run` to observing its first
  attached progress batch, including passive capability checks and real loading
  and attachment.
* `cleanup-ns/source`: average cancellation-to-`Run`-return time, including reader
  interruption, hook detachment, and map/program closure.
* Standard `ns/op`, `B/op`, and `allocs/op`: one complete start/stop iteration,
  including the bounded benchmark capture/control wrapper. Custom phase timings
  do not include all wrapper setup, so their sum is not interchangeable with
  standard `ns/op`.
* Event and GAP metrics count only what these timed activations actually deliver.

### Process creation workload

`BenchmarkM7Process/baseline` and `/instrumented` each execute one untimed warmup,
then 100 sequential real `/usr/bin/true` fork/exec/wait operations per calibrated
unit. `-benchtime=5x` therefore measures 500 commands per case, excluding its one
warmup command.

The baseline has no active tracing source in its timed window. The instrumented
case activates one process source before timing with the benchmark parent's
initial-namespace TGID filter. Its three native hooks remain installed, but the
filter delivers only `process.fork` for the newly created child. The child's
subsequent exec and exit do not match the parent's TGID. Consequently this is a
parent-filtered creation workload, not a measurement of delivery of every
child's exec and exit. Child exec/exit hooks can still perform kernel-side work
before filtering; that cost is part of the instrumented workload.

Command preparation occurs with the timer stopped and reuses one bounded
100-pointer array. Each `exec.Cmd` is fresh because commands are single-use.
Execution, waiting for the real process to exit, and waiting for the selected
fork records to reach the native batch consumer are timed. The instrumented case
must observe the cumulative number of real fork records before finishing a unit;
it cannot silently benchmark an attached source that delivers no events.

### TCP connection workload

`BenchmarkM7TCP/baseline` and `/instrumented` use one pre-created IPv4 loopback
listener and one sequential accept/close goroutine. A pre-created dialer connects
to that listener and closes each client socket, with no payload or DNS lookup.
Each case has one untimed warmup and 100 real connect/close operations per timed
unit, again 500 measured connections with the documented fixed count.

The instrumented source filters on the benchmark's initial-namespace TGID and
the selected listener port. It traces outbound client sockets, not the inbound
accepted sockets. A unit finishes only after its real connections are accepted
and closed, and the instrumented consumer has received the corresponding
connect, established, and terminal (`close` or `time_wait`) counts. Other TCP
states are counted as actually delivered; their number is not predicted or
filled in. Unexpected native connection failures have their own observed count.

Listener creation, source activation, dialer/address construction, and warmup
are outside the timed loop. Both cases time the actual client workload and
server completion; instrumentation additionally times selected native-event
completion. A bounded coalescing notification channel, not a polling ticker or
per-event queue, coordinates each completion check.

## Reading the output

For process and TCP cases:

| Metric | Meaning |
| --- | --- |
| Standard `ns/op`, `B/op`, `allocs/op` | One 100-operation calibrated unit, not one child or connection |
| `workload-ops/op` | 100 real workload operations in each calibrated unit |
| `ns/workload-op` | Timed wall duration divided by actual completed workload operations |
| `collection-wait-ns/workload-op` | The instrumented unit's final native completion wait per operation; this is already included in wall time |
| `source-start-ns`, `source-stop-ns` | Untimed steady-case activation and deterministic cleanup, reported separately |
| `delivered-events` | Actual trace records delivered after warmup through source shutdown |
| `forks/workload-op` | Observed creation records per real process operation |
| `connects/workload-op`, `established/workload-op`, `terminals/workload-op` | Actual selected TCP lifecycle observations per real connection |
| `observed-failures` | Delivered immediate/asynchronous TCP failures, not guessed failure counts |
| `measured-loss` | Sum of the native source's reported, measured GAP `lost` values |
| `gap-batches` | Delivered GAP batches, including unknown-count gaps |
| `unknown-count-gaps` | GAP batches whose loss count is unknown (`lost=0`), not proof of zero loss |

The baseline has no capture metrics because it has no collector; absence of
those metrics is not a synthetic zero-event observation. A warmup GAP invalidates
the instrumented steady case rather than being hidden by resetting counters.
Steady-state GAPs remain visible in the metrics. Selected-event completion that
cannot be reached before the wall deadline fails with the actual observed
counters instead of replacing missing events with an estimate.

To compare overhead, subtract paired baseline from instrumented
`ns/workload-op`; divide by baseline only when reporting a workload-specific
percentage. Standard allocation counts are per 100-operation unit and exclude
untimed setup. They cover allocations in the Go benchmark process, including
native decoding, immutable batches, and the small counter capture while timing
is active. They do not include child-process heaps, kernel BPF map/ring memory,
or an assertion about broker RSS. No race detector is enabled in the performance
command.

The timed completion wait includes the configured 10 ms batching cadence. It is
reported separately so batching latency is not mislabeled as pure kernel hook
execution cost. These are end-to-end native collection workload comparisons,
not hardware-independent per-hook nanoseconds. They exclude broker history,
shared fanout, protocol encoding/transport, SSH deployment, and client work.

## Bounded resources, loss scope, and termination

Each case has a 45-second wall context, regardless of benchmark calibration.
At most 20 units are permitted: no more than 2,000 measured children or client
connections per workload case, plus one warmup. Larger calibration is rejected
with a request to use `-benchtime=5x`; work is never silently truncated.

Only one native source is active in a case at a time. Process execution is
sequential. TCP uses one listener and one acceptor, with no permanent service.
The capture retains scalar counters under a per-batch mutex and one coalescing
notification slot, never an unbounded list or copied event stream. The source's
512-record batch limit, native maps, and ring remain bounded by production code.

Cleanup cancels the source, waits for `Run` to finish, and reports typed cleanup
errors even if cancellation is also present. Reader interruption and owned
link/map/program closure remain the production implementation's responsibility,
not a benchmark substitute. Each cleanup join has a five-second bound, and the
listener is closed and its acceptor joined. Context cancellation also terminates
an outstanding child or dial. Failed cleanup is an invalid benchmark, not a
successful performance observation.

Capture metrics are actual delivered records and reported native loss, not a
private kernel-counter snapshot. The public API does not promise a final loss
counter sample or delivery of a canceled unread tail. Consequently
`measured-loss=0` means no measured loss was reported during that observation
window; it is not a claim of globally lossless tracing or uninterrupted history.
Tracing's initial partial visibility, filter domain, and unknown-count GAP rules
still apply. Nothing here synthesizes continuity from operation counts.

## Recorded execution

The authorized Linux arm64 run passed all six cases with Go 1.27.4,
LinuxKit 7.0.14, two Go Ps, and the fixed five-iteration command above.
See [raw measurement output](evidence/tracing-overhead-go1274.txt) and the
[performance report](performance.md) for results and comparison limits.
