# Implementation plan and acceptance ledger

This ledger is kept as history of the first acceptance work. It records what was true when each entry was written; for the current state, read the [README](../README.md), [platform support](platform-support.md) and the [delivery ledger](implementation-progress.md).

## Status rules

This is the authoritative milestone ledger. Milestones 0–8 have observed Linux/Darwin baseline evidence below; final release gates remain part of milestone 10. Windows native/OpenSSH validation runs separately on amd64 and arm64. Parallel implementation alone is not acceptance. An unrun check is not a pass; a skipped privileged or platform test is not coverage.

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

**State:** accepted transport core, revalidated with the final Go 1.27.4 integration/race/fuzz gates recorded under milestone 10.

**Implementation scope:** generated Protobuf, framing, version negotiation, stream IDs/state machines, multiplexing, unary and streaming exchange, byte credit, bounded queues, cancellation/deadlines, structured errors, heartbeats, graceful shutdown, and arbitrary byte-stream/stdio transport.

**Evidence:** golden golangci-lint v2.15.0 reported zero issues for protocol, history, and extension packages. Protocol/history race tests passed. Decoder fuzzing completed 701065 generated cases in ten seconds without a failure. Independent review found control starvation and finite-HISTORY deadline loss; both were fixed with regressions and passing race checks. Independently encoded version fixtures cover v1 negotiation. Measurements used Darwin arm64, Apple M5 Max, Go 1.26.1.

**Acceptance:** real concurrent exchanges and subscriptions complete correctly; no unbounded queues; cancellation and control frames remain live under backpressure; decoder bounds precede allocations; compatibility and fuzz checks pass.

**Measured paths / remaining gates:** bounded-memory encode-copy benchmarks replaced misleading discard-only throughput. Local `net.Pipe` round trip measured 149877 ns/op; Protobuf buffer-reusing marshal measured 46750 ns/op with zero allocations. These are local microbenchmarks, not SSH or kernel-collection claims. See `docs/evidence/protocol-baseline.txt`. Additive source-generation fields harden runtime replay without changing framing; integrated source lifecycle acceptance belongs to milestones 2 and 6.

**Dependencies / risks / decisions:** depends on 0. Risks include deadlock, close races, stream reuse, overflow, and ambiguous byte accounting. Wire/API/implementation/probe versions remain separate; never reuse Protobuf field numbers.

## Milestone 2 — Local broker and core runtime

**State:** accepted Linux/Darwin runtime baseline on Go 1.27.4.

**Implementation scope:** stdio broker, compiled-in registry, capability registry/watch, shared scheduler, subscription lifecycle, limits, diagnostics, local SDK, bounded pagination, filtering, immutable data ownership, and bounded fanout.

**Evidence:** full module race suites passed on Darwin arm64 and Docker Linux arm64. Runtime regressions cover shared work, query isolation, last-reference cancellation, immutable ownership, pagination, bounded slow consumers, coverage transitions, source-generation replay, and candidate-only absence proofs. SDK regressions preserve unknown → measured zero → unknown metrics and atomic snapshots. See `docs/evidence/darwin-race-presence-final.txt` and `docs/evidence/linux-ssh-presence-final.txt`.

**Acceptance:** local broker serves actual registered capabilities; compatible clients share work; budgets are enforced; cancellation/shutdown releases owned resources; unavailable probes do not claim availability; slow readers cannot grow memory without bound.

**Limits:** synchronous native calls cannot always be interrupted; worker/source limits contain stalls. Incomplete membership retains unknown rows, while `MembershipProbe` can prove individual old identities absent without discarding positive observations. Live workload methodology and evidence are linked from [performance](performance.md).

**Dependencies / risks / decisions:** depends on 1. Default page 256, maximum 4096; native cap 65536 with partial metadata. Avoid ticker/goroutine-per-subscriber design and shared mutable batches.

## Milestone 3 — Linux process monitoring

**State:** accepted native Linux arm64 baseline.

**Implementation scope:** structured `/proc` parsing and enumeration; host/boot/namespace/PID/start-token identity; parent references; CPU, memory, threads and I/O; optional sensitive enrichment; polling watch/deltas; reconciliation; explicit permission/visibility reporting; independently authorized typed process control.

**Evidence:** real non-root SSH process create/exit/delete, reconnect, and snapshot/watch paths passed with the race detector. Native parser, identity, permission, PID-filter, lazy-enrichment, pidfd control, and immutable metric-storage fixtures passed. Real 100/1000-process runs observed every fixture child with stable native identity; see `docs/evidence/live-linux-1000-publication-fixed.ndjson`.

**Acceptance:** reference CLI displays real visible processes and correct visible parent relationships; PID reuse produces a new identity; observed changes reach clients; permission gaps remain explicit; scan performance is measured rather than asserted.

**Limits:** process control remains disabled by default and uses verified pidfds when authorized. Missing native identity prerequisites fail explicitly. Visibility gaps and field absence remain distinct; polling can miss short-lived processes and is not complete event capture.

**Dependencies / risks / decisions:** depends on 2. Read only requested enrichment; no environment collection. Prefer pidfds for actions. Incomplete enumeration must not become false exits.

## Milestone 4 — SSH bootstrap and remote SDK

**State:** accepted real Linux SSH baseline; Windows proof belongs to milestone 9.

**Implementation scope:** verified host keys, existing SSH authentication, controlled platform discovery, six-target artifact selection, bounded manifest parsing, SHA-256/size checks, optional detached signature verification, private temporary upload, no-PTY execution, protocol handshake, lifecycle/cancellation, cleanup, noexec fallback, opt-in bounded content cache, and stale-session reconciliation.

**Evidence:** `bash tests/integration/run.sh -race` passed against a real isolated OpenSSH server and non-root account. Unit/security regressions cover hash/size/signature rejection, unsafe ancestors, Unicode PowerShell quoting, noexec/cache/reconciliation, bounded blocked-write shutdown, EOF serialization, and concurrent Close/Wait. A discovered SSH half-close/write race was fixed rather than suppressed.

**Acceptance:** authenticated client starts broker without installation and receives real structured snapshots/deltas; normal disconnect releases resources; failure and stale-artifact cleanup tests pass; ownership and artifact verification precede execution.

**Limits:** Linux cleanup and disconnect paths have runtime evidence; Windows ACL/executable cleanup requires its own native run. Host power loss and forced termination can prevent immediate cleanup. Unsigned manifest integrity is not publisher authentication.

**Dependencies / risks / decisions:** depends on 1–3 and release artifact contract. An unsigned manifest digest does not authenticate the manifest. No automatic elevation; a copy of the broker stays on a Linux node only with the explicit `ssh.broker.keep_broker` option (default off, see [bootstrap](bootstrap.md)); fixed bootstrap commands only.

## Milestone 5 — Linux host and networking

**State:** accepted native Linux arm64 baseline.

**Implementation scope:** host identity/kernel/boot, cumulative CPU, memory/swap/load, filesystems, basic disk I/O, interfaces/addresses/counters, routes/neighbors, native socket diagnostics, process ownership correlation, filters, socket watch/deltas, namespace and ownership completeness.

**Evidence:** native process/socket/host/identity/service race suites passed. Real SSH socket lifecycle tests passed. The active-delivery fix passed race regressions for publications larger than resume history, pre-due polls, oldest-cursor isolation, and byte accounting. Frozen-source 100/1000-process workloads held 1024 connected TCP pairs and completed concurrent SDK watches with zero unexpected stream/collection errors; all children were reaped. The 1000-process native scan measured 36.38 ms. See [performance evidence](performance.md). Netlink/SOCK_DIAG fixtures cover malformed buffers, ownership races, namespace/boot identity, truncation, and membership proof.

**Acceptance:** real endpoints and visible owners appear correctly; unknown ownership stays unknown; restrictions and partial views are explicit; changes stream through the common SDK; no shell-output parsing; measured resource use and native runtime tests support claims.

**Limits:** no per-socket byte-accounting claim, full physical inventory, complete foreign-namespace visibility, or capture of transitions between polls. Resource measurements describe the recorded LinuxKit container, not bare-metal Linux.

**Dependencies / risks / decisions:** depends on 2 and 3. Prefer route netlink and `NETLINK_SOCK_DIAG`; socket ownership is many-to-many. Filter/page caps must not hide native unbounded allocation.

## Milestone 6 — Services, identity, and history

**State:** accepted Linux services/identity/history baseline.

**Implementation scope:** read-only current/local identities and groups; effective identity and provenance; bounded native lookups/cache; structured systemd D-Bus units/relationships and state watch; byte/record/age-bounded history; sequence replay; resume failures and coverage; client history integration example.

**Evidence:** actual systemd 252.39 D-Bus List/GET/MainPID/Requires/Wants and active → inactive → active SDK watches passed in an isolated systemd container. Local identity parsing and bounded-cache tests passed; Darwin CGO-free OpenDirectory inspection also passed. Journal/replay/source-generation/coverage and immutable ownership regressions passed with race detection.

**Acceptance:** actual user/service data is typed; service changes propagate; history remains bounded; explicit replay/gap semantics work; local account enumeration never claims enterprise-directory completeness.

**Limits:** identity sources describe native local/search-domain visibility, not universal enterprise membership. History is transient and byte/count/age bounded. Logs, account administration, filesystem browsing, commands, and package transactions are not hidden inside this read-only surface.

**Dependencies / risks / decisions:** depends on 1 and 2. Do not parse `getent`, `id`, or `systemctl`. No SQLite broker dependency or permanent history by default; NSS/LDAP calls may block and need honest limitations.

## Milestone 7 — Linux advanced tracing

**State:** real Linux kernel functionality and bounded overhead measurement accepted on the recorded kernel and workload.

**Implementation scope:** safe eBPF feature detection, real embedded precompiled objects, portability/BTF review, process lifecycle and selected TCP lifecycle/failure events, bounded rings/maps, source loss/decode accounting, reconciliation, owned resource cleanup, and narrowly scoped privileged helper only if justified and separately authorized.

**Evidence:** explicit privileged LinuxKit activation passed real process exec/exit, parent-filtered fork, TCP connect/failure, and owned-resource cleanup tests. Precompiled CO-RE object/map ABI, decoding, bounded loss accounting, unavailable/permission cases, and rollback fixtures passed. The bounded real-kernel activation/process/TCP overhead benchmark also passed; its measured results and caveats are published in [performance evidence](performance.md). See `docs/evidence/tracing-live-go1274.txt` and `docs/evidence/tracing-overhead-go1274.txt`.

**Acceptance:** real events on tested kernels with documented privileges; standard inspection works without tracing; no escalation; loss surfaced; owned links detached on normal shutdown; measured overhead published.

**Limits:** disabled by default, requires suitable privileges/BTF/kernel hooks and initial PID namespace for reliable PID filtering. No target compiler or escalation. Functional evidence does not establish overhead on every kernel; the final benchmark records its exact filter/workload.

**Dependencies / risks / decisions:** depends on 3, 5, and 6. Use maintained cilium/ebpf unless research justifies an alternative. No target-side compiler/header requirement and no synthetic tracing fallback.

## Milestone 8 — macOS backend

**State:** accepted native Darwin 27 arm64 baseline, including CGO-disabled binaries.

**Implementation scope:** common contracts backed by native process/sysctl/Mach, host/filesystem, available network, identity, and service interfaces; explicit permission and unsupported-feature reporting; optional entitled tracing separated from transient unprivileged execution.

**Evidence:** real process/interface/socket/route/neighbor conformance passed with CGO disabled on Apple M5 Max. Native Mach host fixtures/integration and actual OpenDirectory local identities passed. Final Go 1.27.4 native conformance and vet passed both Darwin architectures in CI run 43601383019. Separate status/byte-count conventions fixed stale errno; first-NUL decoding fixed leaked native name padding, both with native regressions. The stripped Darwin arm64 release binary also served a real SDK host-metrics request; see `docs/evidence/release-d95-native-sdk.json`.

**Acceptance:** process and host monitoring work; advertised networking works; restrictions are accurate; native conformance passes; no claim that an ordinary SSH-uploaded executable has Endpoint Security entitlements.

**Limits:** local native proof does not establish macOS SSH deployment or every macOS release. Launchd management and entitled tracing are unsupported rather than shell-parsed fallbacks. Inaccessible task metrics remain absent; zero is reserved for measured zero.

**Dependencies / risks / decisions:** depends on proven Linux core contracts. Cross-compilation is not acceptance. Native API availability, CGO/static constraints, privileges, and signing requirements must remain explicit.

## Milestone 9 — Windows backend

**State:** accepted native amd64/arm64 backend and real Windows OpenSSH deployment/cleanup baseline.

**Implementation scope:** native process/thread/host, IP Helper networking, SCM services, SID/token identity, stable process creation identity, handle lifecycle, filesystem/executable cleanup, Windows OpenSSH discovery/launch, and optional ETW restrictions.

**Recorded evidence:** native process/host/network/SID checks, local SDK/CLI scenarios, full native module tests, and vet passed on both Windows architectures in CI run 43583306520. Real Windows OpenSSH conformance passed both architectures in run 43598109519 of 2026-11-14 (no longer available), source `8af2ccb0965fb131f872e5a0f66060597a471875`: host-key/hash rejection, corrupted real upload, genuine verified upload/launch, native SDK snapshots and process create/remove watches, executable cleanup, and complete owned fixture cleanup. Earlier stalled-upload and cleanup runs remain failures, not retroactive passes.

**Acceptance:** native monitoring and permitted network inspection work; identities use Windows semantics; SSH launch works; platform conformance passes; unsupported tracing/elevation remains explicit.

**Limits / resolved defects:** native event-backed byte streams fix inherited overlapped stdin/stdout/stderr, child stdin flush preserves interactive protocol frames, and UTF-8 without a preamble preserves binary boundaries. The disposable fixture uses verified isolated OpenSSH 10.4 on both architectures because the built-in 9.5.6.4 server leaked loaded profiles; authenticated monitors must reap children before job termination. Module-qualified stock cmdlet resolution fixes the separately observed cold ARM launch delay; final uninstrumented native tests and real SSH conformance passed in runs 43601383019 and 43601382987. No ETW, elevation, or arbitrary command capability is implied.

**Dependencies / risks / decisions:** depends on proven Linux core contracts and 4 for SSH launch. Never parse PowerShell, WMI command output, `tasklist`, or `netstat`; do not substitute Unix ownership/cleanup assumptions.

## Milestone 10 — Hardening and release

**State:** accepted `v0.1.0` draft from source `3237750fd6ab31f6b4b3cc84329a8d4f4e438721`. The draft was never published and has no users; the first public release will be `v0.2.0`. This is scoped acceptance, not a production-readiness certification.

**Final source evidence:** all five workflows passed on the accepted source in runs of 2026-11-14 that are no longer available: six native targets, Linux integration/race/fuzz, and reproducible generation (run 43601383019); real Windows SSH on both architectures (run 43601382987); three-OS golden lint (run 43601383000); Protobuf format/lint (run 43601383017); and native systemd (run 43601383070). See `docs/evidence/final-d95-gates.json`. Independent security/compatibility reviews, failure-injection regressions, bounded ownership/publication checks, three-OS vulnerability checks, controlled live workloads, real SSH delay/upload measurements, and real-kernel tracing overhead are recorded in the linked evidence.

**Release evidence:** two clean-source Go 1.27.4 builds produced matching SHA-256 values for all ten assets. Six binaries report correct OS/architecture, source revision, `CGO_ENABLED=0`, and `vcs.modified=false`; both checksum sets and the complete 13-module/3,185-file license/source inventory passed verification. The exact release binaries served real SDK host-metrics requests on Darwin arm64 and isolated non-root Linux arm64. Windows runtime proof uses native binaries from the same accepted source, not a claim that their bytes match the cross-built release artifacts. See [release proof](evidence/release-d95-reproducibility.txt), [native SDK smoke](evidence/release-d95-native-sdk.json), and [remote asset verification](evidence/release-d95-published.json).

**Acceptance:** reviewed release scope matches implemented and runtime-tested capabilities; critical defects fixed; reproducible tooling and versioned artifacts verified; security/limits/unsupported configurations documented; CLI/SDK examples run; final report cites actual evidence. Optional unaccepted capabilities must remain unavailable and explicitly excluded.

**Operational limit:** GitHub rejected the draft-packaging job before its first step. The accepted local artifacts were uploaded to the draft instead, and every uploaded asset's size and GitHub-computed SHA-256 matched its local counterpart. This is not a successful hosted packaging run. No required implementation defect remains in the accepted core scope. Manifest signing is an explicit optional caller trust policy, not an invented default signing identity; binary artifacts stay outside source control.

**Release policy:** source `3237750` is the accepted source of `v0.1.0`, whose tag and draft are not published; this ledger records later evidence without changing those artifact inputs. The first public release, `v0.2.0`, needs its own release review. Cross-compilation does not establish runtime support, the recorded kernels/OS versions do not cover every host, and researched filesystem/command/package workflows remain explicitly separate scope below.

## Researched investigation and remediation follow-ups

The user requested filesystem browsing and streamed updates, optional file edits, agent commands, and package management. Sol research is complete; these workflows remain outside the accepted `v0.1.0` core release. F1 has since been implemented as the separately scoped follow-up below. The [investigation roadmap](investigation-roadmap.md) records the cohesive model, security boundaries, ordering, and remaining acceptance gates.

| Follow-up | First accepted slice | Required gate before expansion |
| --- | --- | --- |
| F1 Filesystem inspection — implemented | Named-root metadata, incremental directory pages, bounded range reads | Linux/macOS runtime proof recorded; Windows explicitly experimental by operator approval; no whole-tree/file buffering |
| F2 Filesystem updates | Shared directory watches and reconciliation | Native loss, recursive coverage, source generations, bounded handles, resynchronization |
| F3 Conditional edits | Explicit staged write with expected revision | Independent write policy, atomic replacement/durability conflicts, mode/ownership semantics, race tests |
| C1 Agent commands | Separately authorized application-owned SSH sessions | Exact shell semantics, bounded byte I/O, approval and audit; no implied broker executor |
| C2 Supervised execution | Versioned native executor only after proven need | Independent policy, native argv, descendant lifecycle, cancellation and disconnect proof |
| P1 Package inspection | Offline provider-qualified installed inventory | Native coverage and revision semantics; no implicit refresh, repair, downloads, or elevation |
| P2 Package advice and mutation | Cached advice, then authorized planning and apply | Separate network authorization, provider locks and irreversible phases, recovery lifetime, post-apply verification |

No path/command/package strings are added to telemetry selectors or process actions. File contents bypass telemetry journals. Package transactions do not inherit transient disconnect cancellation blindly. The initial Go 1.26.1 root-safety findings informed a toolchain upgrade; the active project pin is now the user's requested latest stable Go 1.27.4.

## Milestone 11 — Read-only filesystem follow-up

**State:** implemented through native backends, typed protocol, immutable local/SSH startup grants, SDK, and actual CLI in final code source `cb55afb01bcce7d175ff25f41be8afc672e046b6`. This includes the independently reviewed Intel Darwin `$INODE64` symbol fix; Intel execution attempts remained unavailable. Workload measurements retain their separate `bd324f4` source pin. The unpublished `v0.1.0` draft and its assets remain unchanged.

**Acceptance:** Linux arm64 and Darwin arm64 native race checks, runtime/SDK/CLI regression checks, authenticated non-root Linux SSH, exact binary CLI output, link/traversal/policy denials, rotating bounded cursors, native metadata-free types, golden lint, and Protobuf generation/format/lint passed. Native 100,002-entry workloads used bounded 128-entry pages; sparse 1 TiB ranges returned only requested bytes. Independent service, native, consumer, and new directory-parser reviews cover the new boundaries. See [filesystem details](filesystem.md) and [retained evidence](evidence/filesystem-readonly-arm64.json).

**Approved limitation:** Windows filesystem support is experimental and not natively accepted. Windows arm64 broker/native/live-test executables cross-build and tagged lint passes; unavailable hosted runners, failed local Parallels initialization, and no repository self-hosted runner blocked execution. The operator explicitly approved this completion bar. Older telemetry-only native CI is not reused as filesystem evidence.

**Still separate:** directory watches, file edits, arbitrary execution, and package inventory/remediation are not implied by read-only browsing. Roots are not OS sandboxes; hard-link provenance, mounts, native provider blocking, weak metadata revisions, and Darwin device-open residuals remain documented limits. A separate TUI consumer follows only after this slice's documentation, cleanup, and pushes finish.

## Milestone 12 — Native service control and offline package inventory

**State:** accepted Linux arm64 non-root SSH baseline for the exercised management slice; additive contracts consumed by the separate Systems Console project.

**Implemented:** typed `service.control` inspection and generation-bound systemd actions; independent exact unit/action launch grants; native permission checks without interactive authorization or elevation; subscribe-before-submit job correlation; explicit submission, completion and uncertainty; bounded private bus resources; Linux offline dpkg inventory with native states, multiarch identity, opt-in descriptions and revision evidence; SDK methods and local/POSIX/Windows authority forwarding. Unary side-effect requests reserve response capacity atomically before handler admission.

**Observed evidence:** [native management acceptance](evidence/console-management-native-arm64.json) records actual CGO-disabled Linux arm64 broker deployment through strict-trust non-root SSH, all 663 dpkg records over three pages, an approved harmless unit restart with native `done` evidence, a separately broker-granted/native-denied unit, broker rejection of an ungranted SSH unit action, one explicit filesystem root, and successful session cleanup. The 353 ms fixture observation is not a throughput benchmark.

**Automated gates:** affected service-policy, native-control, package, protocol, runtime, SDK, bootstrap and broker race suites passed on Darwin arm64 and native Docker Linux arm64. Whole-module golden lint reported zero issues on Darwin, Linux and Windows arm64 analysis. Pinned protobuf generation, Buf formatting and lint passed. Regressions cover response reservations and release paths, native permission classification, contradictory success evidence, aggregate Windows UTF-16 launch bounds, authority snapshot ownership, and bounded/raced dpkg reads.

**Limits:** native service mutation remains Linux systemd system-scope only; default package inventory remains Linux dpkg only. Read-only defaults remain unchanged. Live bus replacement and cancellation fault injection are not newly claimed beyond deterministic regressions. Windows analysis is not native runtime acceptance. The protected `v0.1.0` draft and its artifacts remain unchanged. See [service control](service-control.md) and [package inventory](packages.md) for contracts and operational effects. Filesystem writes, arbitrary commands and package transactions remain separate unimplemented APIs, not hidden remediation behavior.
