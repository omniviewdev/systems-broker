# Architecture

## Status and repository inventory

This is a new, private `omniviewdev/systems-broker` repository and a standalone Go module, `github.com/omniviewdev/systems-broker`. Private repository visibility is not a security boundary for deployed binaries. Publication is a separate repository-owner decision.

Initial inventory contained `AGENTS.md`, `.gitignore`, `go.mod`, `api/proto/broker/v1/broker.proto`, and `pkg/extension/probe.go`. There was no pre-existing broker implementation, test suite, CI, release process, or reusable package to migrate. Workspace discovery in `omniview` and `plugin-sdk` found no reusable systems collector, SSH deployment layer, or broker protocol. Existing application UI and plugin architecture are not dependencies.

The initial module used Go 1.26; development and CI now pin Go 1.27.4 and set `GOWORK=off`. The current build minimum includes rooted-filesystem security fixes; see the [toolchain rationale](development.md#environment). Available development infrastructure includes macOS arm64 and a Docker Linux arm64 runtime. Availability is not evidence that any milestone has passed. The host `protoc` cannot start because its Homebrew Abseil dynamic library is missing; generation uses a pinned Linux container instead.

This document records baseline decisions, not acceptance results. [The implementation plan](implementation-plan.md) owns milestone acceptance. [Protocol](protocol.md), [probes](probes.md), [platform support](platform-support.md), and [performance](performance.md) document their respective implementation details.

## Boundaries and data path

The data path is native OS interfaces → compiled-in typed probe → bounded runtime snapshot/history → generated Protobuf → framed byte stream → public SDK → application state. SSH supplies the first transport without becoming a dependency of the protocol engine.

- `api/proto/broker/v1` owns the versioned wire schema. Generated Go contracts live in `api/v1`.
- `pkg/extension` owns compiled-in probe contracts. `Collect(context.Context, *Request)` returns an immutable `Batch` containing typed `Record` values. Callers must not mutate returned data. Actions and native event producers have separate interfaces.
- The protocol engine owns framing, negotiation, stream state, credit, cancellation, deadlines, and transport failures. It does not know collector implementations.
- The runtime owns registration, capability reporting, compatible collector sharing, bounded pagination, watch differencing, retention, and fanout. Default page size is 256 records; the maximum page size is 4096. Native enumeration caps at 65536 records and must report partial visibility when truncated.
- Platform collectors own native handle lifetimes, native parsing, stable identities, and precise permission/coverage reporting. Expensive enrichment is opt-in. No telemetry collector parses human-facing shell command output.
- The SSH deployment SDK owns authenticated connection setup, artifact verification, private temporary placement, no-PTY execution, disconnect handling, and best-effort cleanup.
- The SSH client packages (`pkg/sshtarget`, `pkg/sshconfig`, `pkg/sshauth`, `pkg/sshroute`, `pkg/sshshell`, `pkg/sshsection`, `pkg/sshaccess`) own client-side authentication, host-key trust and enrollment, OpenSSH configuration import, jump routes, and interactive terminal sessions on a shared client. They are not part of the broker protocol, which has no shell or command API. `pkg/sshsection` and `pkg/sshaccess` give plugins one cluster-file section and one shared connection per node with host-key approval; see [ssh-access.md](ssh-access.md).
- `cmd/broker` is a stdio process, not a service or default network listener. `cmd/brokerctl` exercises the same public SDK available to other applications.

Collectors must honor cancellation and bound native work, including enumeration, decoding, lookup concurrency, and native message sizes. Compatible subscriptions may share collection, but authorization, sensitivity, namespace, fields, and filter differences must not leak data across subscribers. A slow subscriber must not block control traffic or retain unbounded data. A source or delivery gap requires explicit loss and synchronization metadata.

## Protocol decision and alternatives

Use generated Protobuf with minimal multiplexed framing over an arbitrary reliable bidirectional byte stream. Initial wire version is 1. Implementation version, wire version, API package version, and probe version remain distinct. See [protocol details](protocol.md) for exact ordering and accounting rules; the implementation and its tests remain the authority for accepted traffic.

The framing design uses network byte order: a four-byte length followed by a four-byte stream ID, one-byte type, one-byte flags, and payload. Length counts bytes after the length field. Length validation must precede payload allocation. A dedicated control stream and bounded control capacity keep cancellation, heartbeat, and credit updates from deadlocking behind data. Credit measures transmitted bytes under one documented accounting rule, with checked arithmetic.

| Option | Benefits | Costs and decision |
| --- | --- | --- |
| Custom framing over SSH stdio | Direct byte-stream fit; no listener, TLS endpoint, HTTP routing, or second authentication layer; explicit resource budgets | Project owns multiplexing correctness, fairness, flow control, fuzzing, and compatibility. Selected because this is the directive's preferred transport, not because of an unmeasured speed claim. |
| HTTP/2 with gRPC | Mature RPC ecosystem, generated stubs, standardized multiplexing and cancellation | Adds HTTP/2 semantics and dependency surface around an already authenticated SSH stream. A valid future alternative if measured maintenance or correctness costs justify a public architecture change. |
| JSON or shell automation | Easy inspection and ubiquitous tooling | Weaker typed contracts and larger textual parsing surface. Shell output has unstable semantics and is not an acceptable telemetry protocol. JSON remains a CLI presentation option only. |

The initial schema groups typed domains in `broker.v1` rather than multiplying packages before consumers exist. Protobuf field numbers must never be reused. Changes require compatibility fixtures and explicit presence semantics; unavailable measurements must not masquerade as measured zero. Full-record watch updates are an acceptable initial choice. Smaller field deltas require evidence that saved bytes justify comparison and reconstruction costs.

## Identity, snapshots, and history

A process reference includes host, boot, namespace, PID, and start token. A PID alone cannot authorize actions or distinguish reuse. Socket ownership is many-to-many and may be unknown. Inode or endpoint reuse must not imply identity continuity. Namespace visibility is limited to what the broker's OS identity can actually observe.

Polling watches produce an initial snapshot and subsequent observed differences. Processes or sockets that appear and disappear between scans can be missed. Such watches are not complete kernel event capture. Native event streams require a documented snapshot/event reconciliation boundary. Sequences are scoped to a broker instance and collection stream, not global ordering across unrelated kernel sources. History is bounded, in-memory, and limited to actual observation coverage. Resume outside retained history or across a new broker instance requires explicit resynchronization.

## Dependency assessment

Versions below are the initial direct dependency set, not a completed vulnerability or maintenance audit. The integration owner must retain only dependencies exercised by real code and review the final transitive graph and license notices before release. Build-only generators do not belong in the deployed broker.

| Dependency | Initial version | Intended role and review constraints |
| --- | --- | --- |
| `google.golang.org/protobuf` | `v1.36.11` | Generated typed encoding. Pin `protoc-gen-go` to the same version. Review generated changes and schema compatibility. |
| `golang.org/x/crypto` | `v0.48.0` | SSH authentication and channel transport. Require verified host keys; authentication does not replace broker authorization. |
| `golang.org/x/sys` | `v0.41.0` | Native syscall bindings. Audit build tags, ABI widths, cancellation, and handle closure. |
| `github.com/godbus/dbus/v5` | `v5.2.2` | Structured systemd D-Bus access. Bound replies and deadlines; absent systemd is unsupported, not an empty service list. |
| `github.com/shirou/gopsutil/v4` | `v4.26.1` | Candidate native host/process helpers. Audit selected functions individually: helpers that execute external commands are not permitted for telemetry. Pure-Go/static behavior and per-platform fidelity require runtime proof. |
| `github.com/vishvananda/netlink` | `v1.3.1` | Linux route/link/neighbor access. Review socket lifetimes, namespace scope, decode bounds, and cancellation behavior. |
| `github.com/cilium/ebpf` | `v0.21.0` | Optional Linux tracing. Not required for standard observation. Embedded real objects, feature detection, permissions, loss accounting, and detach tests gate availability. |

Upstream references: [Protobuf Go](https://protobuf.dev/reference/go/go-generated/), [x/crypto SSH](https://pkg.go.dev/golang.org/x/crypto/ssh), [x/sys](https://pkg.go.dev/golang.org/x/sys), [godbus](https://github.com/godbus/dbus), [gopsutil](https://github.com/shirou/gopsutil), [netlink](https://github.com/vishvananda/netlink), and [cilium/ebpf](https://github.com/cilium/ebpf).

## Portability and build tradeoffs

Linux amd64 and arm64 are reference targets. Release tooling attempts six `CGO_ENABLED=0` binaries: Linux, macOS, and Windows on amd64 and arm64. A successful build does not prove collector support, libc/NSS parity, macOS entitlements, Windows token access, SSH launch compatibility, or native ABI correctness. A missing static implementation must fail the build or advertise the precise unsupported capability; it must not substitute fabricated data.

Linux structured `/proc`, `/sys`, netlink, socket diagnostics, and D-Bus are preferred. Local account files do not represent enterprise NSS/LDAP. macOS native process, Mach/sysctl, and route APIs require platform-specific verification; Endpoint Security is not available merely because a transient executable runs. Windows native process, IP Helper, SCM, and token APIs require SID-based identities and explicit handle ownership. ETW and eBPF remain optional enhanced facilities.

## Baseline risks

The highest-risk areas are custom flow-control deadlocks, partial writes, close/cancel races, PID and socket reuse, inaccessible namespaces, incomplete scans becoming false deletions, snapshot/event races, unbounded native responses, enterprise identity lookups, unsafe bootstrap quoting, temporary-file ownership, and cleanup after transport loss. Runtime platform tests, negative-permission tests, failure injection, fuzzing, race tests, compatibility fixtures, and real benchmark reports are release gates. No performance improvement or cross-platform support is claimed here.

## Investigation and remediation extensions

Filesystem navigation, streamed directory changes, conditional file edits, agent commands, and package management are accepted future product directions. Their research and phased acceptance criteria are recorded in the [investigation roadmap](investigation-roadmap.md).

Do not overload mounted-filesystem metrics, process actions, telemetry filters, or history with paths, commands, package transactions, or file contents. Future root-scoped file access and mutations require independent authorization. General command execution remains outside the telemetry broker; applications may use a separately authorized SSH connection. Package inventory, repository refresh, and transactions have separate coverage, network, privilege, and lifetime boundaries.

The current probe contract remains a typed bounded telemetry contract. Large file transfers, bidirectional uploads, and supervised transactions need explicit domain and protocol capabilities rather than arbitrary untyped probe payloads. These features are deliberately deferred until current core hardening is accepted; no unimplemented capability is advertised.
