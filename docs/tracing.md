# Optional Linux lifecycle tracing

## Activation and integration

Tracing is compiled in but disabled by default. Register both probes with:

```go
probes := tracing.New(explicitTracingEnabled) // internal/platform/tracing
```

The result is `[]extension.Probe`. IDs are `process.lifecycle` and
`network.lifecycle`. Both implement `extension.EventProbe`, advertise mode
`event`, and accept `WATCH` only. `Collect` does not synthesize snapshots.
Fallback IDs are `processes` and `network.sockets`; callers must select those
probes explicitly rather than mistake polling differences for native events.
Registration and disabled capability discovery do not load objects or attach
hooks. `enabled` must come from explicit, independently authorized broker
configuration, not an untrusted watch request.

`Run(ctx, request, emit)` owns every program, map, link, and ring reader until it
returns. Concurrent calls are safe but attach independent sources. The runtime
should share a source only among compatible filters and fan out through its
bounded queues. The runtime supplies broker instance IDs, history, sequencing,
and resume policy. Native tracing does not claim replay or derive continuity
from timestamps. The emitter must honor cancellation when applying backpressure.

Dependencies are `github.com/cilium/ebpf v0.21.0` and the module's pinned
`golang.org/x/sys`. No compiler, kernel headers, package manager, external
tracing executable, dynamically supplied BPF object, or remotely downloaded
artifact is needed on a deployed host.

## Actual probes

| ID | Hooks | Event kinds |
| --- | --- | --- |
| `process.lifecycle` | Raw `sched_process_fork`, `sched_process_exec`, and `sched_process_exit` | `process.fork`, `process.exec`, `process.exit` |
| `network.lifecycle` | BTF fentry/fexit on `tcp_v4_connect` and `tcp_v6_connect`; raw `inet_sock_set_state` | `tcp.connect`, `tcp.connect.failure`, `tcp.<state>`, `tcp.connection.failure` |

Process creation uses the actual `sched_process_fork` parent and child tasks.
`process.fork` reports the child TGID, the creating task's parent-side TGID, the
child's inherited bounded `comm`, and the kernel monotonic timestamp. Thread-only
clones (`child->pid != child->tgid`) are excluded; creation of a new thread group
is a process event even if it shares other resources. The parent field identifies
the creating participant, not necessarily `child->real_parent` when clone flags
such as `CLONE_PARENT` change that relationship. No task pointer is exposed.

Process execution means a successful exec. Failed fork and exec attempts are not
collected. Exit waits for `signal->live` to reach zero, rather than
mistaking a thread-group leader's earlier exit for the process's end. Its result
is the final exiting task's raw Linux wait status, not a normalized shell code.
Names are the bounded kernel `comm` field. No executable arguments, environment,
filenames, payloads, or credentials are captured. Non-UTF-8 names are replaced
with valid UTF-8 before protobuf serialization.

Network tracing covers outbound connections admitted after activation. Inbound
and preexisting sockets are excluded, so unknown socket ownership is never
inferred from a softirq's current PID. Fentry records the connecting process and
requested peer. Fexit records the actual negative return code on an immediate
TCP connect failure. State events retain the original process identity even if
another task later uses the socket. A nonzero `sk_err` at TCP close emits a
separate `tcp.connection.failure` with negative errno. Errors rejected before
these TCP hooks are outside this source. A failed bounded kernel read produces
measured loss, not a made-up endpoint or result. A state filter selects only
state events, not separate attempt/error events.

States are `established`, `syn_sent`, `syn_recv`, `fin_wait1`, `fin_wait2`,
`time_wait`, `close`, `close_wait`, `last_ack`, `listen`, `closing`,
`new_syn_recv`, and `bound_inactive`. Tracking ends at `time_wait` or `close`;
the original socket can be destroyed before a TIME_WAIT object's later expiry.
IPv4-mapped delegation through `tcp_v6_connect` and `tcp_v4_connect` is admitted
once. Close during the connect function is coordinated with its fexit, so the
return error remains observable. State and connect-return events can race;
observation order is not reconstructed causal order.

Process identifiers and PID filters use the kernel's initial PID namespace, not a
container's `/proc` PID numbering. Passive discovery and activation reject a
non-initial or unverifiable PID namespace as unsupported. The Linux-reserved
initial PID namespace identifier is checked before any BPF feature probe or load;
unknown identifiers fail closed. No container PID is silently treated as a host PID.
Hooks can observe all network namespaces on that kernel. The protocol does not
encode a per-trace socket namespace, so namespace filters are rejected. Trace
metadata declares these limits. The opaque
`connection/<activation-local-id>/<event-serial>` record ID groups one admitted
socket's records within a source activation; it is not a kernel pointer, socket
inode, global identity, or resume token. Monotonic timestamps remain monotonic
kernel timestamps; no guessed wall-clock conversion occurs.

## Capability and permissions

The current object targets little-endian Linux amd64 and arm64, with a
conservative minimum kernel version of 5.12. Ring buffers, extended atomic
instructions, usable kernel BTF, raw tracepoints, and (for networking) BTF
trampolines are required. This is a target compatibility statement, not runtime
support evidence for an untested kernel or architecture.

Enabled capability discovery is passive: it bounds and checks native kernel
metadata, effective capabilities, seccomp mode, lockdown state, tracefs hook
visibility, and required TCP BTF function names. It does not call BPF,
`perf_event_open`, or attach. Missing tracefs visibility is inconclusive because
raw hooks can work without a mounted tracefs. Passive discovery reports
`DEGRADED`; only a successful explicit watch proves compatibility for that
activation. Disabled discovery
returns `DISABLED` without doing these checks.

Required effective privilege is `CAP_BPF` plus `CAP_PERFMON`, or the legacy
`CAP_SYS_ADMIN` route. UID zero alone is not sufficient. `CAP_NET_ADMIN` is not
required by these hooks. Strict seccomp mode is denied; filter mode 2 is reported
as inconclusive rather than guessed to allow or deny BPF. Confidentiality
lockdown is denied because these probes read kernel memory. Integrity lockdown,
LSM policy, containers, BPF program restrictions, and resource limits can still
reject actual loading or attachment. Missing required BTF functions or kernel
facilities produce an unsupported status. Permission and memory/FD/map limits
retain distinct protocol error codes.

Only explicitly activated `Run` performs cilium feature probes, which create
short-lived map/program objects without attaching test hooks. It then loads the
embedded object, installs the validated kernel filter, creates the reader, and
attaches the real hooks. Partial attachment rolls back all earlier resources.
No memlock limit, sysctl, security policy, mount, or privilege is changed.

### No privileged helper is shipped

An existing, explicitly authorized process with sufficient effective capability
can own these fixed hooks directly. A helper would add an authentication and
policy boundary without enabling use on a host whose kernel policy forbids
tracing. The normal broker stays unprivileged and uses native polling. No code
invokes sudo, setuid, a privileged container, or another escalation mechanism.

If deployment policy later requires an isolated privileged collector, its
interface must allow only the fixed probe IDs and the validated filter ABI. Use
an inherited authenticated local channel, independent allowlists and resource
limits, no listener, no shell, no arbitrary BPF bytes or commands, no host writes,
and session-bound death/cleanup. That is a narrow future deployment design, not
an implemented or automatically launched fallback.

## Filters and bounded work

* Both probes implement PID filtering in the kernel.
  Exec/exit match the affected process TGID. Fork matches either the child TGID
  or the involved creating parent's TGID, allowing a parent filter to observe
  child creation without knowing the child PID in advance. That does not enroll
  descendants: later exec/exit events still require their own TGID to match.
* Network filters additionally support one port (either endpoint), one literal
  IPv4/IPv6 address (either endpoint, literal native family), TCP protocol, and
  one state. Scoped IPv6 addresses, namespaces, other protocols, and network
  filters on the process probe are rejected rather than silently ignored.
* A zero filter value means no filter for that field. IPv6 mapped addresses are
  not silently converted into a different native address family.
* `limit` controls batch size: default 128, maximum 512 records. Batch intervals
  default to 100 ms and accept 10–1000 ms. Native streams reject resource IDs,
  cursors, and actions. Projection, journal resume, and subscription policy belong
  to the shared runtime.
* Each activation has one 1 MiB ring, a fixed config map, and 48 bytes of kernel
  counters per possible CPU. More than 4096 possible CPUs is rejected.
* The network source has at most 16384 non-evicting socket ownership entries,
  each with a 64-byte value and 8-byte key, plus normal kernel map overhead.
  Full maps count failed admissions. No LRU eviction silently discards a lifecycle.
  PID filtering happens before admission; address, port, and state filters happen
  before ring output because local endpoints may not exist at connect entry.
* Event ABI version 1 is exactly 96 bytes. The decoder rejects every other size,
  version, unknown kind/state, invalid family, invalid failure result, or reserved
  value. It retains no ring mmap memory. Each protobuf record and emitted batch
  is immutable from the producer's perspective.
  Fork adds kind 7 without renumbering kinds 1–6 or changing the 96-byte layout;
  it requires a zero result, like exec.
* Kernel BTF input is limited to a regular file of at most 64 MiB. Each tracing
  registration shares one immutable cached raw spec across both probes; private
  lazy copies keep concurrent source loads separate. The cache has no package-global
  mutable state. BTF parsing and individual kernel syscalls cannot be interrupted
  internally; cancellation is checked around those bounded setup steps and before
  each attach.
* The reader reuses its raw sample buffer. Userspace holds at most one bounded
  batch, with no unbounded event channel. Busy rings still sample counters at
  bounded record intervals. Normal idle operation uses one blocking reader and
  the configured loss-sampling deadline, not polling per socket or process.

## Loss, completeness, and shutdown

Per-CPU atomic counters measure ring reservations that fail, ownership admissions
that fail or replace an orphaned lifecycle, and events skipped after kernel-read
failure. They also track successful output, intentional filter rejection, and a
sampled ring high-water mark. Intentional filtering is not loss. Pressure at or
above three quarters of the ring is reported once through progress metadata.

Each measured loss delta emits `GAP`, `lost`, and categorized limitations.
`lost` sums known missing records/admissions, not an estimate of unobserved later
states. A failed admission or admission-time kernel read can hide an unknown
number of later lifecycle events. That uncertainty is stated explicitly. Every
malformed ring record adds exactly one decoder loss. Counter regression,
counter-read failure, and unexpected reader termination report an unknown-count
GAP with `lost=0`; zero does not mean continuity. No sequence is inferred from
kernel timing. Once a gap occurs, later batches retain `GAP_DETECTED`.

Even without measured loss, event-only metadata is partial: there is no baseline,
historical replay, atomic multi-hook activation, or proof about events before
attachment. Loss timestamps cannot be placed exactly between delivered records.
The runtime's fanout/history/transport must additionally report its own loss.

Cancellation closes the ring reader to unblock `ReadInto`, detaches owned links,
and closes reader/maps/programs. Partial opens and emitter failures take the
same reverse-order cleanup path. Resources close once even if cancellation races
normal unwinding; all closers run even after one fails. The source never pins
maps or programs, and source closure reports cleanup errors. Cancellation or
consumer failure terminates the stream: its unconsumed tail cannot be counted or
promised delivered, and a later activation is a new observation window.

## BPF source licenses and retained notices

The original project source in `ebpf/lifecycle.bpf.c` is offered under
`MIT OR GPL-2.0-only`. The original portions of `ebpf/minimal.h` have the same
choice; recognizable libbpf-style macro idioms retain conservative BSD-2-Clause
attribution, so that header declares
`((MIT OR GPL-2.0-only) AND BSD-2-Clause)`.

[`ebpf/NOTICE`](../ebpf/NOTICE) records the source provenance, primary references,
and the full retained 2015 Libbpf Authors BSD notice, conditions, and disclaimer.
Keep that notice with source distributions and the materials accompanying the
generated object in binary distributions.

The object's ELF license section is `Dual MIT/GPL`, an exact tag accepted by
[Linux's compatibility check](https://raw.githubusercontent.com/torvalds/linux/master/include/linux/license.h).
It is not a replacement for the source SPDX expressions or distribution notices.
The object is generated only from these checked-in sources; no kernel or libbpf
header is downloaded or vendored by generation.

## Generation and verification

Regenerate the checked-in object from the self-contained CO-RE C source:

```sh
./scripts/generate-bpf.sh
```

The script runs unprivileged Docker, installs LLVM in an isolated Debian compiler
container when needed, emits `bpfel` ISA v3, strips DWARF but retains `.BTF` and
`.BTF.ext`, and copies the result to
`internal/platform/tracing/lifecycle_bpfel.o`. `BPF_BUILD_IMAGE` can name a
preprovisioned compiler image. Source paths are remapped for stable debug data.
Target hosts do not run this script. Regeneration requires no target kernel
headers and no elevated Docker container permission.

Integration-owner checks, not run during the implementation handoff:

```sh
GOTOOLCHAIN=go1.27.4 GOWORK=off go test ./internal/platform/tracing
GOTOOLCHAIN=go1.27.4 GOWORK=off go test -race ./internal/platform/tracing
GOTOOLCHAIN=go1.27.4 GOWORK=off go test ./internal/platform/tracing -run '^$' -bench BenchmarkNativeDecode -benchmem
# Only on a deliberately authorized Linux kernel with the required rights:
BROKER_EBPF_LIVE=1 GOTOOLCHAIN=go1.27.4 GOWORK=off go test ./internal/platform/tracing -run '^TestPrivilegedLive' -count=1 -v
BROKER_EBPF_LIVE=1 GOTOOLCHAIN=go1.27.4 GOWORK=off go test ./internal/platform/tracing -run '^$' -bench BenchmarkPrivilegedTCPLifecycle -benchmem
```

Unit tests cover both endpoint families, signed errno/wait-status boundaries,
malformed ABI rejection, UTF-8 normalization, all supported TCP states,
accepted/rejected kernel filters, disabled activation, measured and unknown-count
gaps, immutable bounded batches, reader cancellation, typed native failures,
counter regression, initial PID namespace restrictions, and complete reverse-order
rollback. Linux-only tests parse the actual embedded ELF and map ABI without
attaching. Fuzz and allocation benchmark targets cover the decoder. Test files
retain internal package access only for private ABI, loader, rollback, and injected
session fixtures; production cleanliness and performance checks remain enabled.
Opt-in live tests execute an exact-PID-filtered child exec/exit handshake, an
own-parent-PID-filtered native child creation test, and self-PID-filtered loopback
TCP success/refusal, then assert closed map and reader handles. The creation test
starts the source before spawning its child and checks child/parent TGIDs, name,
timestamp, and zero result. An opted-in permission or namespace failure is a test
failure, not a success-shaped skip.

An integration owner may run that proof in a deliberately isolated Docker VM with
explicit `--privileged --pid=host` authorization. `--pid=host` makes the test's self
and child PID filters match the VM kernel's initial namespace. Privileged mode
alone does not satisfy the PID namespace contract. These are external test-host
choices, never broker behavior or automatic production remediation.

The opt-in TCP benchmark compares loopback connect/close workloads with and
without the complete native reader/decoder/batch pipeline. It reports delivered
events and measured loss as observed counters, not a completeness guarantee for
the canceled tail. Its differential is workload-specific, not universal per-hook
cost. It requires the same explicit rights as the live tests.

The checked-in object is regenerated with Docker LLVM 19.1.7, retaining
`Dual MIT/GPL` and the source notices. The process object now contains all three
creation/exec/exit programs; regression tests require the actual fork ELF section
and additive kind 7, while preserving map bounds and the existing TCP programs.
This worker ran no Go build, tests, lint, formatting, runtime attachment, or
overhead benchmark. Integration-owner native checks must be rerun against these
sources and the regenerated object. Explicit privileged live proof, including
creation and its parent-filter domain, and native overhead measurements remain
integration-owner checks, not implied by object generation or static analysis.
