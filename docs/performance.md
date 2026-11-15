# Performance evidence

Measurements below describe recorded workloads, not hardware-independent guarantees.
Raw output preserves artifact hashes, toolchains, timings, counters, errors, and
cleanup results. Correctness tests use the race detector; performance runs do not.

## Controlled native workload

The development host is an Apple M5 Max. The Linux arm64 workload runs in Docker
Desktop's LinuxKit 7.0.14 VM, with Go 1.27.4, a two-CPU/1 GiB container limit,
read-only root, UID 65534, no capabilities, and no network access. The harness
creates 100 or 1,000 real `/bin/sleep` children and 1,024 connected TCP pairs plus
their listener. Both runs build the same frozen Git archive at
`0f60c835307004cecef854c57531901280909ef0`; see the
[source record](evidence/publication-fixed-source.txt).

One sample records 15 seconds of idle time and 10 seconds per monitored phase.
CPU uses one logical core as 100%; RSS is the interval's ending process sample,
not peak RSS. Diagnostic collection is outside each measured interval.

| Native children | Phase | Broker CPU | Ending RSS | Unexpected stream errors |
| ---: | --- | ---: | ---: | ---: |
| 100 | Idle | 0.266% | 11.81 MiB | 0 |
| 100 | Process, host, and socket monitoring | 6.182% | 17.69 MiB | 0 |
| 100 | Four compatible process subscribers | 0.798% | 18.25 MiB | 0 |
| 100 | Slow SDK receiver plus healthy control stream | 0.698% | 18.24 MiB | 0 |
| 1,000 | Idle | 0.266% | 9.91 MiB | 0 |
| 1,000 | Process, host, and socket monitoring | 12.067% | 19.80 MiB | 0 |
| 1,000 | Four compatible process subscribers | 4.091% | 22.31 MiB | 0 |
| 1,000 | Slow SDK receiver plus healthy control stream | 0.598% | 19.78 MiB | 0 |

The deliberately undrained SDK receiver exhausted its bounded receive queue,
returned `RESOURCE_EXHAUSTED`, and canceled that subscription. Its separate
control stream remained healthy. Broker `backpressure_delta` stayed zero;
that does not mean the slow receiver preserved its stream or that every
backpressure boundary remained unexhausted. The phase includes this expected
cancellation, not ten seconds of uninterrupted delivery to the held reader.

This is retained evidence for frozen source `0f60c835307004cecef854c57531901280909ef0`,
not expected behavior of the current local stream fix. Current transport keeps a
FIFO of at most eight unacknowledged payload frames per stream and reserves each
client operation's full receive window before admission. A slow reader stalls
that stream instead of overflowing its inbox through many small frames.
Admission can still return explicit `RESOURCE_EXHAUSTED`; no larger queues,
event drops, silent restarts, or retries hide pressure. See [flow control](protocol.md#receiver-driven-flow-control).

Both runs completed every monitored phase with zero unexpected stream or
collection errors and reaped every fixture child. Raw
[100-child](evidence/live-linux-100-publication-fixed.ndjson) and
[1,000-child](evidence/live-linux-1000-publication-fixed.ndjson) output retain
all counters and timings; [workload instructions](benchmarking-live.md) describe
the unchanged limits.

| Fixture children | Inventory | Visible records | Native collection | Complete paged SDK call |
| ---: | --- | ---: | ---: | ---: |
| 100 | Processes | 103 | 4.40 ms | 29.28 ms |
| 100 | Sockets | 2,049 | 61.70 ms | 90.82 ms |
| 1,000 | Processes | 1,003 | 36.38 ms | 64.88 ms |
| 1,000 | Sockets | 2,049 | 90.34 ms | 120.09 ms |

Visible processes include the broker, controller, and container init. Native
collection uses source timestamps; the paged SDK duration also includes runtime,
encoding, transport, and client work.

The recorded samples meet the directive's idle CPU target below 0.5%, ending
idle RSS below 20 MiB, ending ordinary RSS below 40 MiB, and 1,000-process native
scan below 100 ms. They do not establish peak-memory bounds or performance on
other hardware.

A prior [1,000-process run](evidence/live-linux-1000-presence-final.ndjson)
exposed active delivery depending on the smaller resume-history ring. Its
ordinary-monitoring stream terminated early and remains excluded. The fix keeps
active delivery separately bounded, without enlarging the history ring or
silently restarting watches; the unchanged replacement workload above passed.

## Actual SSH deployment and delayed egress

These runs use the same actual 10,168,769-byte Linux arm64 development executable,
a non-root OpenSSH account in an owned Docker fixture, and an exactly pinned host
key. The manifest and executable SHA-256 agree. Upload verification checks remote
size/hash, removes the private file, acknowledges cleanup, and waits for exit.
The isolated upload does not execute its uploaded file.

| Configured server-egress delay | Client `io.CopyN` | Copy through verified cleanup/exit | SDK bootstrap | Protocol handshake | SDK startup plus handshake |
| --- | ---: | ---: | ---: | ---: | ---: |
| 0 ms | 25.94 ms | 50.56 ms | 138.96 ms | 1.27 ms | 140.24 ms |
| 50 ms | 579.41 ms | 654.87 ms | 1,318.57 ms | 60.52 ms | 1,379.09 ms |

This config delays the container's `eth0` egress only; it is not measured RTT or
a claim about both directions. `io.CopyN` can finish before remote receipt.
The isolated transfer and public SDK bootstrap are separate authenticated
sessions, not invented internal bootstrap phase instrumentation.

Both SDK runs completed idle, ordinary monitoring, compatible-subscriber, and
slow-consumer phases with zero unexpected stream errors or collection errors.
They inspect the fixture's real inventory; they are not the controlled
100/1,000-process workload. Development artifacts report `vcs.modified=true`;
these measurements do not authenticate a final release binary.

See [SSH methodology](benchmarking-ssh.md), raw
[0 ms](evidence/ssh-egress-0ms.ndjson) /
[50 ms](evidence/ssh-egress-50ms.ndjson) SDK results, and corresponding
[0 ms](evidence/ssh-egress-0ms.ndjson.upload.ndjson) /
[50 ms](evidence/ssh-egress-50ms.ndjson.upload.ndjson) transfer results.

## Real-kernel optional tracing

The authorized Linux arm64 run uses Go 1.27.4, LinuxKit 7.0.14, two Go Ps,
`--privileged --pid=host`, and five fixed units of 100 native operations.
Baseline and instrumented cases perform the same real commands or TCP
connect/close operations. Source activation and cleanup are outside steady-state
workload timing.

| Workload | Baseline per operation | Instrumented per operation | Added wall time | Relative increase |
| --- | ---: | ---: | ---: | ---: |
| Parent-filtered `/usr/bin/true` creation | 171.801 µs | 187.515 µs | 15.714 µs | 9.1% |
| Selected loopback TCP connection | 21.575 µs | 101.595 µs | 80.020 µs | 370.9% |

This measures end-to-end native collection, including completion waits and the
10 ms batching cadence, not pure kernel-hook execution. Instrumented final
collection wait contributes 27.642 µs per process operation and 73.357 µs per
TCP operation. A single paired observation does not establish statistical
significance or generalize to every kernel and workload.

All cases passed. The process case delivered 500 selected fork records; the TCP
case delivered 3,006 actual records. No measured loss or GAP was reported in
these observation windows. That does not prove a canceled unread tail or every
host event was lossless. Activation and cleanup timings, allocation counts,
actual lifecycle multiplicities, and filter limits remain in the
[raw output](evidence/tracing-overhead-go1274.txt) and
[measurement contract](tracing-performance.md).

## Protobuf and SDK-state fixtures

These deterministic process tables measure serialization and algorithms, not
native enumeration. Go 1.27.4 ran on Darwin 27 arm64 / Apple M5 Max with 18 Go Ps.
The table reports medians of five observations; it is not a confidence interval.

| Records | Shape | Reused-buffer encoding | Decoding | Decode allocations |
| --- | --- | ---: | ---: | ---: |
| 100 | Minimal | 22.49 µs | 33.73 µs | 1,616 |
| 100 | Enriched | 25.47 µs | 43.39 µs | 2,306 |
| 1,000 | Minimal | 226.37 µs | 532.51 µs | 16,019 |
| 1,000 | Enriched | 261.99 µs | 450.49 µs | 23,009 |
| 10,000 | Minimal | 2,225.05 µs | 3,503.87 µs | 160,026 |
| 10,000 | Enriched | 2,542.41 µs | 4,516.73 µs | 230,016 |

Reused-buffer encoding recorded zero allocated bytes and zero allocations in
all six cases. Decoding owns strings, records, repeated fields, and optional
metric-presence pointers; those allocations are not hidden by substituting
unknown metrics with zero. Timing variability does not establish that enrichment
makes decoding faster.

[Complete fixture output](evidence/microbench-presence-final.txt) also covers
typed CPU tables of 8/64/256 entries, snapshot reconstruction, full-record delta
application at 1%/10%/100% changed rows, and immutable view snapshots.

## Full-record versus changed-field representation

The same frozen source also ran bounded core microbenchmarks on Darwin arm64 /
Apple M5 Max, with Go 1.27.4, 18 Go Ps, one observation, and a 100 ms benchmark
target. These representation fixtures measure construction/encoding, not remote
collection or production field-mask application.

| Changed records | Representation | Encoded bytes | Time per operation | Allocations |
| ---: | --- | ---: | ---: | ---: |
| 1 | Full records | 499 | 1.330 µs | 12 |
| 1 | Changed fields | 130 | 1.361 µs | 21 |
| 128 | Full records | 55,998 | 131.921 µs | 1,035 |
| 128 | Changed fields | 8,766 | 138.175 µs | 1,933 |
| 1,024 | Full records | 447,984 | 1,168.473 µs | 8,224 |
| 1,024 | Changed fields | 70,128 | 1,221.805 µs | 15,408 |

Changed fields save wire bytes in this fixture but add construction/encoding
work and allocations. Full-record updates retain simpler client semantics.
Bytes alone do not justify expanding the public contract; profile actual
transport and reconstruction workloads before making that tradeoff.

[Core benchmark output](evidence/core-bench-publication-fixed.txt) also records
frame encode/decode, protocol round trips, and bounded history append/replay.

## Current local profiling method

Current-source measurements must remain separate from the frozen workloads
above. Record source revision and dirty state, executable hash, Go version,
native OS/architecture, hardware, privileges, selected probes, interval,
record count, phase duration, errors, and cleanup. Compare identical workloads;
race-instrumented correctness runs are not performance measurements.

The opt-in SDK fixture
[`TestLocalProcessWatchProfile`](../pkg/client/local_profile_test.go)
requires `BROKER_PROFILE_BINARY` to name an existing native broker executable.
It launches the real local broker, records diagnostics before collection,
reconstructs an initial process snapshot, and drains ten seconds of subsequent
one-second process polling. `Subscription.RecvBatch` waits only for its first
batch and drains at most eight queued batches; the consumer applies every
batch in order. Drains are scheduling units, not merged semantic events.

The fixture logs batch/record counts, sequence and source generation, sync
state, missing lifetime counts, view-apply time, immutable-view snapshot time,
receiver allocations/heap/goroutines, and native broker CPU/RSS/heap/allocation
counters. CPU and heap profiles collected from that Go test describe the SDK
consumer process, not the child broker. Broker diagnostic endpoint counters
are separate evidence; endpoint RSS is not peak RSS, and heap is not RSS.
Diagnostic reads occur outside timed watch phases, after the diagnostic reuse
interval. Do not attribute process lifetime CPU or cumulative allocations to
one phase without taking the corresponding counter delta and elapsed time.

Console work must be measured separately on the real local session. Apply all
ordered batches before rebuilding the process forest once per drain. Separate
native collection, encoding/transport, SDK reconstruction, tree rebuild, and
rendering costs rather than treating one end-to-end delay as a native scan.
Retain snapshot boundaries, errors, and gaps; a canceled unread tail is not
lossless delivery. An SDK-only run does not establish interactive TUI latency.

The Darwin arm64 native smoke observations returned 1,033 launchd jobs in about
10 ms and 439 Homebrew records in about 171 ms on one local fixture. These are
single collection observations, not benchmarks, confidence intervals,
end-to-end UI timings, or guarantees for other hosts. They establish neither
an improvement ratio nor a new CPU, memory, or latency target. No current-source
transport or console speedup number is inferred from the historical tables.

### Measured local watch and ordered-drain comparison

The [current local Darwin evidence](evidence/local-darwin-performance.json)
records an unprofiled native watch of **1,226 processes**: the initial snapshot
committed in **57.104709 ms**, with zero unknown lifetime references. Ten seconds
of subsequent observation completed without receive-queue exhaustion. The
reported pre-fix failure had no committed snapshot; it is not a numeric latency
baseline.

The following medians compare drain sizes in the **same current-code synthetic
publication benchmark**, with three two-second repetitions per case. They are
not historical-source comparisons, native collector timings, or Console FPS.

| Records | Drain bound | Median ms/op | Bytes/op | Allocs/op |
| ---: | ---: | ---: | ---: | ---: |
| 1,000 | 1 | 3.034553 | 4,507,469 | 45,048 |
| 1,000 | 8 | 0.636839 | 1,033,724 | 10,027 |
| 10,000 | 1 | 289.435146 | 397,389,498 | 4,000,475 |
| 10,000 | 8 | 40.401440 | 55,013,033 | 550,267 |

Those fixture medians differ by approximately **4.77×** and **7.16×**.
Complete-view protobuf cloning under `View.Snapshot` accounted for **63.33%**
of cumulative SDK allocations in the separately instrumented local run.
Allocation profiling itself consumed substantial sampled CPU, so its timings
must not replace the unprofiled baseline. The profile covers the SDK process,
not the Broker child's stacks or the Console renderer.

The unprofiled Broker diagnostic endpoints show about **3.72% of one core**
over their measured steady interval and **20,381,696 bytes** ending RSS.
These are sampled endpoint/delta observations, not peak memory or a whole-program
resource guarantee. Raw profiles remain private; the aggregate evidence records
commands, exact binary hashes, dirty-build provenance, measurement limits, and
the distinction between active-watch memory and post-cleanup retained heap.

## Interpretation and limits

Full-record updates remain the public delta contract. Changed-field strategies
are benchmark comparisons, not a supported field-mask API. Memory accounting
must include shared snapshots, active delivery, history, native buffers,
subscriber state, and transport windows—not only encoded payload bytes.

Golden golangci-lint performance rules catch avoidable copies, allocations, and
conversions. They do not replace measurements, profiles, or workload-specific
correctness proof. Polling still misses events between samples; bounded history
still requires explicit resynchronization after expiry.
