# Implementation plan and acceptance ledger

## Status rules

This is the authoritative milestone ledger. Milestones 0 and 1 are accepted for their recorded baseline environments. Milestones 2–10 remain under integration and hardening. Parallel implementation adds real code and tests but does not by itself establish correctness. The integration owner records observed commands, environment, results, and defects before acceptance. An unrun check is not a pass; a skipped privileged or platform test is not coverage.

For each milestone, distinguish implementation from evidence. Update implemented files/features, tests added, benchmark results, known defects, remaining work, and decisions as work lands. A buildable stub, successful cross-compilation, CI configuration, or capability descriptor is not completed functionality. Unsupported capabilities must return precise structured status rather than fake data.

Common acceptance gates are formatting, static analysis, focused unit and integration tests, relevant fuzzing, race detection, changed-hot-path benchmarks, cancellation/resource review, security review, compatibility review, and updated documentation. No mid-flight checks run during delegated edits; the integration owner runs the combined checks afterward. Store actual benchmark methodology and output in [performance documentation](performance.md), not estimated numbers.

## Dependency map

`0 → 1 → 2 → 3 → 4` is the first Linux SSH/process vertical slice. Milestone 5 depends on 2 and 3; native host/network implementation can proceed alongside bootstrap. Milestone 6 depends on 2 and the sequence/history contract from 1. Milestone 7 depends on 3, 5, and 6. Milestones 8 and 9 retain the common contracts but require native runtime acceptance after the Linux core is proven. Milestone 10 depends on acceptance of the features actually included in a release, and must clearly exclude unaccepted optional capabilities.

## Milestone 0 — Repository analysis and architectural baseline

**State:** accepted architectural baseline.

**Implemented baseline:** inventory and dependency assessment in [architecture](architecture.md); selected generated Protobuf/custom framing over SSH stdio; documented trust boundaries in [security](security.md); established this ledger, development guidance, generator/release scripts, CI configuration, README, and license. Initial contracts are `broker.v1` and immutable typed `extension.Probe` batches. The repository was created private before implementation. Workspace discovery found no reusable systems, SSH, or protocol implementation.

**Evidence:** inspected the multi-repository workspace and new repository; existing application and SDK searches found no reusable systems protocol or collector. Created the private GitHub repository before implementation. Generated real Protobuf bindings in Docker, then regenerated successfully using the pinned `bash scripts/generate.sh` toolchain. Initial contracts were committed and pushed as `4aaa155`. No runtime or benchmark result is implied.

**Acceptance:** coherent architecture; verified inventory and no duplicated reusable functionality; explicit protocol decision; reviewed dependencies and security risks; implementable milestone decomposition; generated contracts match the schema and pinned tools.

**Remaining risks:** host Homebrew `protoc` is unusable due to a missing Abseil dylib; verified container generation is the workaround. Runtime implementation, dependency behavior, and release artifacts remain subject to later gates.

**Dependencies / risks / decisions:** no predecessor. Custom framing transfers correctness responsibility to this project. Keep transport independent of SSH and collectors; avoid dynamic plugins and unrelated workspace coupling.

## Milestone 1 — Protocol core

**State:** accepted transport core; final patched-toolchain release revalidation remains part of milestone 10.

**Implementation scope:** generated Protobuf, framing, version negotiation, stream IDs/state machines, multiplexing, unary and streaming exchange, byte credit, bounded queues, cancellation/deadlines, structured errors, heartbeats, graceful shutdown, and arbitrary byte-stream/stdio transport.

**Evidence:** golden golangci-lint v2.15.0 reported zero issues for protocol, history, and extension packages. Protocol/history race tests passed. Decoder fuzzing completed 701065 generated cases in ten seconds without a failure. Independent review found control starvation and finite-HISTORY deadline loss; both were fixed with regressions and passing race checks. Independently encoded version fixtures cover v1 negotiation. Measurements used Darwin arm64, Apple M5 Max, Go 1.26.1.

**Acceptance:** real concurrent exchanges and subscriptions complete correctly; no unbounded queues; cancellation and control frames remain live under backpressure; decoder bounds precede allocations; compatibility and fuzz checks pass.

**Measured paths / remaining gates:** bounded-memory encode-copy benchmarks replaced misleading discard-only throughput. Local `net.Pipe` round trip measured 149877 ns/op; Protobuf buffer-reusing marshal measured 46750 ns/op with zero allocations. These are local microbenchmarks, not SSH or kernel-collection claims. See `docs/evidence/protocol-baseline.txt`. Additive source-generation fields harden runtime replay without changing framing; integrated source lifecycle acceptance belongs to milestones 2 and 6.

**Dependencies / risks / decisions:** depends on 0. Risks include deadlock, close races, stream reuse, overflow, and ambiguous byte accounting. Wire/API/implementation/probe versions remain separate; never reuse Protobuf field numbers.

## Milestone 2 — Local broker and core runtime

**State:** pending acceptance.

**Implementation scope:** stdio broker, compiled-in registry, capability registry/watch, shared scheduler, subscription lifecycle, limits, diagnostics, local SDK, bounded pagination, filtering, immutable data ownership, and bounded fanout.

**Tests to record:** shared-work counts; different-field/filter/policy isolation; last-subscriber cleanup; cancellation; deadline and resource exhaustion; partial scans; diagnostics; pagination/cursor bounds and consistency; native resource closure; concurrent registration/shutdown. No passing results or benchmark runs are recorded yet.

**Acceptance:** local broker serves actual registered capabilities; compatible clients share work; budgets are enforced; cancellation/shutdown releases owned resources; unavailable probes do not claim availability; slow readers cannot grow memory without bound.

**Remaining work / defects:** record runtime implementation/test inventory and fanout/delta/history/idle measurements after integration. Native API cancellation limitations need explicit coverage.

**Dependencies / risks / decisions:** depends on 1. Default page 256, maximum 4096; native cap 65536 with partial metadata. Avoid ticker/goroutine-per-subscriber design and shared mutable batches.

## Milestone 3 — Linux process monitoring

**State:** pending acceptance.

**Implementation scope:** structured `/proc` parsing and enumeration; host/boot/namespace/PID/start-token identity; parent references; CPU, memory, threads and I/O; optional sensitive enrichment; polling watch/deltas; reconciliation; explicit permission/visibility reporting; independently authorized typed process control.

**Tests to record:** real process tree and churn; parser fixtures/fuzzing; names containing parentheses; PID reuse; exit during reads; restricted/missing/malformed files; lazy field reads; namespace boundaries; slow subscribers; stale process action refusal. Benchmark realistic process tables and allocation costs. None are accepted yet.

**Acceptance:** reference CLI displays real visible processes and correct visible parent relationships; PID reuse produces a new identity; observed changes reach clients; permission gaps remain explicit; scan performance is measured rather than asserted.

**Remaining work / defects:** record actual Linux runtime and benchmark results, process-control identity guarantees, and unsupported fields. Polling can miss short-lived processes and must not be labeled complete event capture.

**Dependencies / risks / decisions:** depends on 2. Read only requested enrichment; no environment collection. Prefer pidfds for actions. Incomplete enumeration must not become false exits.

## Milestone 4 — SSH bootstrap and remote SDK

**State:** pending acceptance.

**Implementation scope:** verified host keys, existing SSH authentication, controlled platform discovery, six-target artifact selection, bounded manifest parsing, SHA-256/size checks, optional detached signature verification, private temporary upload, no-PTY execution, protocol handshake, lifecycle/cancellation, cleanup, noexec fallback, opt-in bounded content cache, and stale-session reconciliation.

**Tests to record:** actual Linux SSH server; process list/watch over SSH; wrong key/host key; unsupported platform; malformed/wrong-hash/wrong-size manifest; signature rejection; quoting/path traversal/symlink/concurrency; interrupted upload; transport loss; stderr flood; noexec; cache integrity/limits; stale-directory cleanup. Bootstrap/upload/startup measurements remain unrecorded.

**Acceptance:** authenticated client starts broker without installation and receives real structured snapshots/deltas; normal disconnect releases resources; failure and stale-artifact cleanup tests pass; ownership and artifact verification precede execution.

**Remaining work / defects:** record real SSH environment and results. Windows shell/ACL/executable cleanup behavior needs separate runtime proof. Cleanup cannot be guaranteed after power loss or forced termination.

**Dependencies / risks / decisions:** depends on 1–3 and release artifact contract. An unsigned manifest digest does not authenticate the manifest. No automatic elevation or persistent cache; fixed bootstrap commands only.

## Milestone 5 — Linux host and networking

**State:** pending acceptance.

**Implementation scope:** host identity/kernel/boot, cumulative CPU, memory/swap/load, filesystems, basic disk I/O, interfaces/addresses/counters, routes/neighbors, native socket diagnostics, process ownership correlation, filters, socket watch/deltas, namespace and ownership completeness.

**Tests to record:** real listening TCP/UDP sockets and active connections; IPv4/IPv6; shared/unowned sockets; namespace and fd permission restrictions; process/socket lifetime races; netlink/native decoder fixtures/fuzzing; interface/route changes; capped tables; unit semantics; socket/host scan benchmarks. None are accepted yet.

**Acceptance:** real endpoints and visible owners appear correctly; unknown ownership stays unknown; restrictions and partial views are explicit; changes stream through the common SDK; no shell-output parsing; measured resource use and native runtime tests support claims.

**Remaining work / defects:** record native integrations and benchmarks; no claim of per-socket byte accounting, physical hardware inventory, complete namespace coverage, or events missed between polls.

**Dependencies / risks / decisions:** depends on 2 and 3. Prefer route netlink and `NETLINK_SOCK_DIAG`; socket ownership is many-to-many. Filter/page caps must not hide native unbounded allocation.

## Milestone 6 — Services, identity, and history

**State:** pending acceptance.

**Implementation scope:** read-only current/local identities and groups; effective identity and provenance; bounded native lookups/cache; structured systemd D-Bus units/relationships and state watch; byte/record/age-bounded history; sequence replay; resume failures and coverage; client history integration example.

**Tests to record:** real D-Bus service data and state changes; absent systemd; denied bus/account access; malformed/bounded account data; membership semantics; lookup timeout/concurrency; history eviction boundaries, instance mismatch, sequence gaps, replay ordering, coverage, resync, and concurrent append/replay. No passing results or history benchmarks are recorded yet.

**Acceptance:** actual user/service data is typed; service changes propagate; history remains bounded; explicit replay/gap semantics work; local account enumeration never claims enterprise-directory completeness.

**Remaining work / defects:** record identity source limits, systemd runtime evidence, history integration example, and bounded-history performance. Logs and account administration are not silently included in read-only identity support.

**Dependencies / risks / decisions:** depends on 1 and 2. Do not parse `getent`, `id`, or `systemctl`. No SQLite broker dependency or permanent history by default; NSS/LDAP calls may block and need honest limitations.

## Milestone 7 — Linux advanced tracing

**State:** pending acceptance; optional, separately gated capability.

**Implementation scope:** safe eBPF feature detection, real embedded precompiled objects, portability/BTF review, process lifecycle and selected TCP lifecycle/failure events, bounded rings/maps, source loss/decode accounting, reconciliation, owned resource cleanup, and narrowly scoped privileged helper only if justified and separately authorized.

**Tests to record:** supported real kernel/object load/attach/event/decode/detach; restricted/no-BTF/lockdown/seccomp cases; permission denial; ring pressure/loss; activation failure; normal and interrupted cleanup; privileged-boundary review; measured overhead. None are accepted yet.

**Acceptance:** real events on tested kernels with documented privileges; standard inspection works without tracing; no escalation; loss surfaced; owned links detached on normal shutdown; measured overhead published.

**Remaining work / defects:** no availability claim based solely on detection, interface definitions, or disabled descriptors. Real objects, runtime tracing evidence, loss tests, and cleanup evidence are required.

**Dependencies / risks / decisions:** depends on 3, 5, and 6. Use maintained cilium/ebpf unless research justifies an alternative. No target-side compiler/header requirement and no synthetic tracing fallback.

## Milestone 8 — macOS backend

**State:** pending acceptance.

**Implementation scope:** common contracts backed by native process/sysctl/Mach, host/filesystem, available network, identity, and service interfaces; explicit permission and unsupported-feature reporting; optional entitled tracing separated from transient unprivileged execution.

**Tests to record:** native macOS process/host/network conformance; restricted process access; stable identities; cancellation/handle cleanup; static-build/native ABI behavior; SDK/CLI tests; amd64 and arm64 runtime environments for architecture-specific claims. No platform acceptance or benchmark result is recorded yet.

**Acceptance:** process and host monitoring work; advertised networking works; restrictions are accurate; native conformance passes; no claim that an ordinary SSH-uploaded executable has Endpoint Security entitlements.

**Remaining work / defects:** list actual native coverage and unsupported features after integration. macOS CI does not automatically validate both architectures or SSH bootstrap.

**Dependencies / risks / decisions:** depends on proven Linux core contracts. Cross-compilation is not acceptance. Native API availability, CGO/static constraints, privileges, and signing requirements must remain explicit.

## Milestone 9 — Windows backend

**State:** pending acceptance; Windows runtime validation remains required.

**Implementation scope:** native process/thread/host, IP Helper networking, SCM services, SID/token identity, stable process creation identity, handle lifecycle, filesystem/executable cleanup, Windows OpenSSH discovery/launch, and optional ETW restrictions.

**Tests to record:** actual Windows process/host/network and SID conformance; denied handles; creation-time identity reuse; native buffer bounds; handle cleanup; real OpenSSH bootstrap; executable cleanup; amd64 and arm64 architecture-specific runtime proof. No passing results or benchmark runs are recorded yet.

**Acceptance:** native monitoring and permitted network inspection work; identities use Windows semantics; SSH launch works; platform conformance passes; unsupported tracing/elevation remains explicit.

**Remaining work / defects:** run actual Windows checks and document architecture coverage. A Windows binary in `dist` or CI configuration alone does not validate native collectors or Windows arm64.

**Dependencies / risks / decisions:** depends on proven Linux core contracts and 4 for SSH launch. Never parse PowerShell, WMI command output, `tasklist`, or `netstat`; do not substitute Unix ownership/cleanup assumptions.

## Milestone 10 — Hardening and release

**State:** pending acceptance; artifacts are not a production-readiness claim.

**Implemented tooling baseline:** pinned container Protobuf generation; native Linux/macOS/Windows test workflow; Linux integration/race/fuzz workflow; six-target `CGO_ENABLED=0` release script; manifest schema/version/platform/architecture/size/SHA-256/protocol/build metadata; checksums; draft release workflow. Execution and produced artifacts remain unverified in this baseline.

**Tests to record:** final formatting/vet/unit/integration/race/fuzz results; independent security and compatibility review; failure injection; leak/budget checks; all advertised native platform/architecture checks; generation drift; release checksum/manifest/parser/signature tests; real performance report with environment and unchanged workloads.

**Acceptance:** reviewed release scope matches implemented and runtime-tested capabilities; critical defects fixed; reproducible tooling and versioned artifacts verified; security/limits/unsupported configurations documented; CLI/SDK examples run; final report cites actual evidence. Optional unaccepted capabilities must remain unavailable and explicitly excluded.

**Remaining work / defects:** all final integration, measured performance, API/security review, release notes, signing/trust setup, artifact execution, and publication approval. No binary artifacts belong in source control.

**Dependencies / risks / decisions:** depends on all advertised features' acceptance. Six builds are required where pure-Go implementations permit; any unsupported build fails visibly. Review final dependencies, sums, licenses, and vulnerabilities. Draft publication is intentional until acceptance and optional manifest-signature policy are settled.

## Researched investigation and remediation follow-ups

The user requested filesystem browsing and streamed updates, optional file edits, agent commands, and package management. Sol research is complete; implementation is deliberately deferred until current core hardening is accepted. The [investigation roadmap](investigation-roadmap.md) records the cohesive model, security boundaries, ordering, and acceptance gates. This is an explicit scope decision, not an implemented capability.

| Follow-up | First accepted slice | Required gate before expansion |
| --- | --- | --- |
| F1 Filesystem inspection | Named-root metadata, incremental directory pages, bounded range reads | Native containment and policy tests on Linux, Darwin, and Windows; no whole-tree/file buffering |
| F2 Filesystem updates | Shared directory watches and reconciliation | Native loss, recursive coverage, source generations, bounded handles, resynchronization |
| F3 Conditional edits | Explicit staged write with expected revision | Independent write policy, atomic replacement/durability conflicts, mode/ownership semantics, race tests |
| C1 Agent commands | Separately authorized application-owned SSH sessions | Exact shell semantics, bounded byte I/O, approval and audit; no implied broker executor |
| C2 Supervised execution | Versioned native executor only after proven need | Independent policy, native argv, descendant lifecycle, cancellation and disconnect proof |
| P1 Package inspection | Offline provider-qualified installed inventory | Native coverage and revision semantics; no implicit refresh, repair, downloads, or elevation |
| P2 Package advice and mutation | Cached advice, then authorized planning and apply | Separate network authorization, provider locks and irreversible phases, recovery lifetime, post-apply verification |

No path/command/package strings are added to telemetry selectors or process actions. File contents bypass telemetry journals. Package transactions do not inherit transient disconnect cancellation blindly. The initial Go 1.26.1 root-safety findings informed a toolchain upgrade; the active project pin is now the user's requested latest stable Go 1.27.4.
