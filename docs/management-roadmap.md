# Native server management roadmap

## Decision

Build a typed host-management substrate, not a terminal wrapper around administration websites. Broker provides authoritative native facts and narrowly authorized operations. SDK makes those facts usable by Console, an IDE GUI and diagnostic agents. Presentation and durable fleet coordination remain separate consumers.

The [ownership decision](server-management-architecture.md) is the architectural baseline. The [source catalogue](research/README.md) preserves reference capabilities, source revisions, licenses, uncertainty and granular feature IDs. Reference products demonstrate useful workflows; they do not establish safe native APIs, permission to copy code, universal platform support or implemented Broker functionality.

## Delivered baseline versus proposed expansion

| Surface | Delivered now | Expansion, not yet implemented |
| --- | --- | --- |
| Local processes | Native observation, typed lifetimes, bounded v1 frame/byte delivery, ordered SDK draining and one Console forest refresh per drain | Richer pressure, cgroup, wait, thread, historical and failure evidence; incremental immutable derived views |
| Filesystem | Explicit root authority, native-order directory pages, metadata/link inspection, separately granted bounded file ranges; local Console grants read-only Home browsing | Reconciled metadata watches, stronger cross-platform proof, conditional edits and validated configuration transactions |
| Services | Linux systemd, Windows SCM and partial caller-visible Darwin launchd observation; separately granted Linux systemd control | Richer dependencies/jobs/failure provenance; provider-specific control only where its native contract is supportable |
| Packages | Offline Linux dpkg and direct Darwin Homebrew installed metadata | APK and other providers; ownership/dependency/provenance; catalogues, candidates, repositories, updates and transactions |
| Security | Explicit observed capability/coverage and independent authority boundaries | SBOM adapters, optional bounded catalogue/assessment workers, advisory provenance, VEX and evidence-based vulnerability correlation |
| Agent operations | Typed observations, existing narrow actions and consuming applications' separate tools | Structured evidence queries, operation receipts, approved remediation and externally owned durable fleet workflows |

Read-only does not mean harmless or complete. File contents, logs, process arguments, package paths and configuration can contain secrets. Each enrichment needs field-level coverage, explicit resource authority and bounded work. Native OS permission and application approval are independent checks.

## Feature improvements by workstream

### 1. Package evidence and discoverable software

Expose provider instances and roots separately from installed package instances, catalogue coordinates and downloadable artifacts. Preserve native version strings, epochs, revisions, architectures, distribution releases, repositories and trust context. A formula with several installed kegs is not one indistinguishable installation; provider ID `homebrew` is not the canonical purl type `brew`.

Add installed reason/state, files owned by a package, declared and resolved dependency edges, alternatives/provides/conflicts, origin, receipts, licenses, source URLs, caveats and service bindings. Distinguish package database ownership from Unix file ownership, payload integrity and actual process use. Join these only with recorded evidence.

Provide paginated installed, available and candidate views; cached search; repository/trust inspection; metadata freshness; holds/pins; download/build requirements and exact unknown states. No provider process or network refresh per keystroke. Ordinary installed inventory remains offline. See [package evidence and catalogues](plans/package-evidence-catalogues.md).

### 2. Package changes and recovery

Treat refresh, download, repository/key changes, install, upgrade, remove, purge, repair, pin and cleanup as distinct authorized effects. Bind a plan to provider, native state, selected packages, solver effects, trust changes, scripts, lock scope and expiration. Revalidate before native execution and verify afterward.

Native managers decide versions, dependencies and interruption semantics. APT history compensation is version-gated, not universal data rollback. APK program versions do not establish package/index format support. Homebrew actions can execute Ruby, hooks and downloaded code; deleting receipts is not uninstall. Cancellation cannot promise to undo an applying transaction. See [native package transactions](plans/native-package-transactions.md).

### 3. Filesystem navigation, live updates and configuration edits

Keep directory expansion lazy and root-scoped. Preserve native names independently of escaped display strings. Do not download, sort or stat an entire tree before presenting the first page. Share native watch work only across compatible authorization, namespace and policy scopes.

Use notifications as invalidation evidence, not a complete audit trail. Declare gaps, reconcile and preserve stable identities separately from revisions. Watch handles, recursive coverage, exclusions, history, scan work and memory all need finite budgets.

Add conditional regular-file replacement only behind its own grant, inspected revision, bounded staging, metadata policy, atomicity/durability declaration and conflict handling. Configuration validation/reload adds another typed application contract, not an implicit permission to run arbitrary tools. See [filesystem convergence and edits](plans/filesystem-convergence-edits.md).

### 4. Host diagnosis, services and logs

Add pressure and resource-limit evidence, exact process/service/cgroup relationships, service dependencies/jobs and failure/restart provenance. Preserve sample intervals, units, cumulative versus rate semantics, host boot identity and process lifetime. Unknown or inaccessible is not zero.

Add bounded structured historical log queries and live tails with source cursor, boot/time context, sensitivity, coverage and gap semantics. Journald, Darwin unified logging and Windows Event Log have different APIs and permissions. Optional historical metrics systems are integrations, not mandatory Broker daemons. Darwin launchd observation does not imply stable generic control. See [host diagnostics, services and logs](plans/host-diagnostics-services-logs.md).

### 5. Storage, networking and workloads

Expose storage topology and relationships before adding destructive operations: drives, partitions, filesystems, mounts, encryption, RAID/LVM, quotas, snapshots, health, capacity and backing resources. Native storage jobs need target validation and truthful partial/recovery states; a mount's path is not a durable disk identity.

Expose network interfaces, addresses, routes, namespaces, resolvers, sockets, firewall state, reachability and TLS/certificate observations with provenance. Separate runtime from persistent configuration. Remote network changes need protected apply/confirm/revert semantics where supported, not a generic promise that every change rolls back.

Expose containers, images, volumes, networks, VMs, snapshots and resource limits through detected manager protocols. Keep guest/container identity and root/package context separate from the host. Do not install Podman, libvirt, PackageKit, PCP or other management daemons through bootstrap merely to provide a tab.

### 6. Accounts, schedules and application configuration

Expose local identities, groups, sessions, authentication configuration, scheduled jobs and application-specific state without returning secret hashes or credentials by default. Account and privilege changes are independently authorized operations with exact identities and consequences.

Web, DNS, mail, database, sharing, printing and backup servers need reviewed typed provider contracts: detected manager/version, structured read evidence, bounded validation and explicit native control. A universal remote file editor plus root shell is not a safe replacement. Keep unsupported and legacy modules visible in the catalogue without promising every reference daemon becomes a built-in provider.

### 7. Package security and software evidence

Export existing typed evidence through SDK adapters before embedding a large scanner in Broker. Optional Syft cataloguing and Grype/native advisory assessment need explicit roots/content/network authority, bounded workers, database provenance and coverage. Fleet-owned advisory retention must not become transient Broker global state.

Preserve package identifiers, artifacts, source/binary relationships, distro backports, match mechanism, fixed-version semantics, assessment time and advisory revision. Missing coverage, stale databases and conditional CPE matches are not a clean bill of health. Homebrew's OSV advisory data requires its own supported matching path; Grype's CPE/NVD fallback is not that path. See [package security and SBOM](plans/package-security-sbom.md).

### 8. Agent evidence and safe operation lifecycles

Support the investigation loop directly: observe, narrow, correlate, inspect, plan, approve, apply, verify and preserve the result. Carry host/boot/resource identity, observed revision, source/coverage, clocks, gaps and evidence edges across that loop.

Separate operation admission from execution and observed outcome. Bind approvals to exact plans, enforce native locks and finite resources, retain truthful receipts and report indeterminate outcomes. No retry should silently duplicate a dangerous side effect. Provider-owned persistent operations and a fleet orchestrator's durable records differ from a transient Broker connection.

Keep general command execution separate, explicit and independently authorized. SSH authentication, permission to inspect a file, approval to restart a unit and authority to execute a package manager are not interchangeable. See [agent jobs and evidence](plans/agent-jobs-evidence.md).

## Delivery order

| Wave | Deliverable | Required gate |
| --- | --- | --- |
| Delivered local baseline | Current process, Home, launchd and Homebrew fixes | Native UI proof, bounded stream regressions, profiling attribution and pinned SDK; [local evidence](evidence/local-darwin-performance.json) |
| 1: trustworthy reads | Package/file/service relations; structured logs; pressure/limits; filesystem convergence; infrastructure read topology | Stable identities, coverage, explicit grants, finite work, native platform tests and representative profiles |
| 2: useful decisions | Cached software catalogues/candidates, repository trust, SDK SBOM exports and explicit advisory assessment | Native comparison, cache provenance, unknown states, privacy and bounded worker/database lifecycle |
| 3: controlled change | Conditional edits, reviewed service/package operations and validated application configuration | Approved plans, revalidation/locks, execution boundary, cancellation/unknown outcomes, receipts and verification |
| 4: infrastructure actions | Native storage/network/workload changes and provider-specific recovery | Native job semantics, remote safety, recovery limits, privilege separation and real failure injection |
| 5: fleet workflows | Cross-host incident evidence, rollout policy, agent approvals and durable reconciliation | External orchestration ownership, per-target results, credentials, concurrency/fencing and auditable human control |

Read workstreams can advance independently; mutations cannot bypass their common authority and outcome gates. Wave labels are dependency order, not delivery dates or claims that every provider supports identical semantics.

## Frontend standard

Console and IDE should look like applications: dense useful tables, trees, timelines, scoped detail and contextual actions. Do not spend the main viewport explaining implementation. Show freshness, partial coverage, gaps and unsupported actions compactly; put reasons and source details in deliberate inspection. Backend work is complete only when real consumers can browse, correlate and act without inventing facts or reimplementing collectors.

## Acceptance before advertising

Every feature needs typed contracts, migrated SDK callers, capability negotiation, native target/permission checks, deterministic consumer-visible regressions and actual supported-platform runtime proof. Measure representative large trees, process populations, package databases, log rates and concurrent clients. Count native buffers, handles, caches, queues, staging files and pending operations, not just encoded payload bytes.

Keep the golden Go lint/format baseline and pinned protobuf format/lint/generation checks. No new lint exception substitutes for a better resource owner or a smaller interface. Source catalogue records and implementation plans are research deliverables, not shipped feature claims.

The [bounded implementation-plan index](plans/README.md) links the concrete package, filesystem, diagnostics, storage, network, workload, configuration, security and operation-lifecycle contracts.
