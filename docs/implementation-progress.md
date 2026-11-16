# Native management implementation progress

This ledger tracks delivered code separately from the [management roadmap](management-roadmap.md) and [ten implementation plans](plans/README.md). A started workstream is not a completed plan. Proposed schemas, provider matrices and acceptance criteria elsewhere remain proposals until their specific implementation is accepted here.

## First milestone: installed evidence and shared directory ownership

### Native package evidence

The existing `packages` probe now supplies `native_kind`: `deb`, `formula` or `cask` for its implemented providers. This is a native typed-record field, not a frontend interpretation of an opaque installation ID. Unknown future kinds remain data, not an authorization decision.

An explicit `metadata` or `installed_package.metadata` selector requests bounded `PackageMetadata`. Ordinary inventory does not allocate or return that message. Description enrichment remains independent. Native identities, versions, architectures, desired/error/installation states and weak provider revisions keep their existing meaning.

Selected dpkg fields include recorded homepage, source package/name version when actually present, maintainer, section and checked `Installed-Size` conversion. Size is a database estimate in bytes, not measured disk usage. Homebrew projection uses installed structured evidence for applicable homepage, receipt request/dependency flags, integral installation time, source tap and recorded manager version. Missing, false and zero remain distinct. Invalid or unsupported selected evidence is not coerced into invented facts.

`Client.InspectPackage(ctx, recordID)` performs one exact GET with metadata and description. It neither discovers providers, assembles inventory, refreshes sources nor retries unsupported selectors. The Console uses it only when the user opens a selected package. Moving selection, filtering away the row, closing, refreshing or rebinding invalidates late detail results. Compact detail rendering preserves native provenance and optional values.

This is a bounded first part of package plan **P02 / W1**, not all installed-evidence work. APK, provider-instance capability records, retained/link/pin facts, dependency graphs, ownership, catalogues, comparisons, candidates, repositories and transactions are not enabled by this milestone.

### SDK directory ownership

`NewFilesystemDirectory` validates and snapshots an exact initial root/path/options request without issuing a list. `Next` returns one native-order page and owns the rotating continuation. It retains no pages, file contents, directory tree or navigation history. A final actual page is returned once; later calls report `io.EOF` without another native list.

An admitted rotation uses the live session context. Caller cancellation or abandonment cannot discard an unknown returned token and release ownership early. `Abandon` synchronously stops admission without launching work; `Close` joins deterministic cleanup. Concurrent `Next` is rejected rather than queued. The initiating cleanup waits for its session-owned RPC; a joining close caller may cancel its wait without ending ownership. Operation and cleanup errors remain inspectable. Session termination can prevent explicit disposal; native session teardown or expiry remains the documented limit.

Console now delegates cursor lifetime to that SDK owner. Its remaining adapter handles Tea messages and the pane-wide RPC gate, not tokens, cursor mutexes or native disposal algorithms. Existing page/window/history bounds, lossless native names, explicit preview authority and remote deny-by-default grants remain unchanged.

This completes the directory-cursor component of filesystem plan **phase 1**. It does not claim every preview/read ownership helper is migrated, and it adds no metadata watch, reconciliation history, recursive tree scan or filesystem edit.

### Acceptance and limits

- [Native Darwin/Linux SDK evidence](evidence/read-only-wave1-native.json): real installed metadata and a 10,000-entry owned directory fixture; bounded pages, EOF and cleanup; sampled timing attribution.
- [Actual Console evidence](https://github.com/omniviewdev/systems-console/blob/main/docs/evidence/read-only-wave1-console.json): real local package inspection and filesystem navigation at both accepted PTY sizes. Private recordings contain native data and are not public README assets.
- Targeted race suites exercise package parsing, SDK request/result semantics, consumed-token rotation, abandonment, cancellation, cleanup errors, native temporary-root transport, late selected results and Console navigation/preview isolation.
- Golden Go lint/format and pinned protobuf formatting/lint/generation remain required. No new lint exception or production module replacement is part of this milestone.

Native observations are scoped evidence, not full software inventory, payload integrity, a vulnerability assessment or proof that an application works. Timing samples are not universal latency guarantees, historical-source speedups or Console frame-rate measurements. Cross-builds do not establish additional native platform acceptance.

## Second milestone: process resources and usable directory order

The portable process provider now derives explicitly requested `cpu_cores` from native cumulative CPU counters and monotonic timestamps captured around the native reads. One logical core is `1.0`; concurrent work can exceed that value. First samples, missing counters, resets, reused lifetimes, source changes, stale gaps, and invalid timing do not become measured zero. Probe-owned admission and two bounded, reused lifetime maps prevent overlapping native collections and unbounded retained rate state. Consumer filters do not redefine the sampling baseline.

Darwin task information retains the public 96-byte ABI and overflow-safe hardware-timebase conversion. A failed timebase query no longer hides independently available RSS, virtual size, or thread counts. Same-user/MAC restrictions still apply; this work does not elevate privileges, bypass protected-process visibility, or equate RSS with physical footprint. [Metric semantics and pinned native sources](metrics.md) explain those limits.

`NewFilesystemSortedDirectory` composes the existing native directory owner into an SDK-owned, globally name-ordered view of one immediate directory. It completes bounded enumeration before returning any derived page. Known directories come first; natural Unicode-simple-folded names and exact raw-name ties preserve human ordering and lookup identity. The native wire remains native order, and derived pages never invent native continuation tokens.

Index construction caps observations at 65,536, conservatively charged retained storage at 8 MiB, and elapsed work at 10 seconds. Sorting checks cancellation in place without a second index. Bounds or native errors discard the partial index and retain cleanup ownership; callers can explicitly choose native streaming instead. This is not a recursive scan, an atomic snapshot, a filesystem watch, or new content/edit authority.

[Controlled native Darwin evidence](evidence/resource-ux-native.json) and a [non-root Linux container scenario](evidence/resource-ux-linux.json) record owned CPU, touched-memory, and idle workloads through the real SDK watch. [Native directory evidence](evidence/resource-ux-sorted-directory.json) validates 200 exact fixture names across 29 globally ordered pages, lowered index limits without partial success, explicit independent native fallback, EOF behavior, and cleanup. Timings are scoped samples, not universal guarantees. Targeted race suites cover native rate boundaries and sorted-index lifetime, bounds, raw names, cancellation, and cleanup. Console resource ranking, visual inspectors, full-width Files, service focus, and help consume these shared facts; their actual terminal acceptance remains recorded by the Console ledger.

The [sustained native SDK profile](evidence/resource-ux-profile.json) separately records receiver CPU/heap samples and Broker diagnostic counters for a normal desktop process population. It is not Console frame-rate evidence or a cross-host performance guarantee. The [node_exporter collector study](research/node-exporter-collectors.md) prioritizes availability/sample clocks before richer memory, pressure, disk, network and sensor facts; those new fields remain proposed.

### Remaining delivery order

This milestone closes reported usability gaps; it does **not** complete the ten management plans. The next useful read-only slices are provider/field capability records and APK evidence, remaining selected-file ownership, filesystem metadata observation with gap/reconciliation semantics, and structured service/log evidence. Common approval/job/receipt ownership must precede new package transactions or filesystem mutations. Storage, network, workload, identity/configuration, and security work retain their separate acceptance gates below.

## Third milestone: provider evidence, APK, and shared previews

`packages.providers` now returns typed provider-instance support, native read status, field support/selectors, installed-format contract and bounds without scanning installed packages. Current engine versions stay absent unless directly established. Homebrew provider scopes are opaque per-prefix hashes; installed Homebrew row/native IDs and legacy scopes remain unchanged. `InstalledPackage.provider_instance_id` supplies the exact join. Inventory output accounting includes those joins. Generic capability checks use this bounded discovery rather than a full enriched inventory scan.

The Linux installed reader selects dpkg when its database exists, or APK root-layer installed text only when dpkg is absent. Denial, malformed input and unexpected object types never trigger a fallback. Explicit offline files retain dpkg meaning unless the operator selects APK. The [APK format contract](packages-apk.md) preserves native version/architecture absence, recorded license/origin/build/commit/size, broken flags, held-file revision evidence and strict input/output limits. It adds no world solver, catalogue, comparator, repository query or package execution.

`NewFilesystemPreview` moves pending read-result ownership into SDK. An admitted unary range drains with live session ownership; abandonment wipes pending/late bytes; `Take` transfers content once without copying it; the consumer closes transferred content explicitly. Console no longer owns a duplicate preview lifecycle. Existing grants, per-pane admission, 32 KiB explicit ranges and epochs remain intact. Stat stays a bounded primitive rather than a fictional persistent file handle. Watch, read-stream, edit and snapshot guarantees are not added.

[Native acceptance](evidence/read-only-wave3-native.json) joins two actual Darwin Homebrew provider instances to 439 installed records and one non-root Alpine provider to 16 APK entries. Both verify an exact 32 KiB fixture range, one-time transfer, independent owner close and consumer byte wiping. Selected missing metadata remains unknown. These are scoped samples; actual Console interaction and staged standalone pins are recorded in its acceptance ledger.

This delivers the initial P01 provider/field evidence boundary, another P02 installed-evidence adapter, and shared selected-preview ownership. It does not complete all provider root/lifetime provenance, Homebrew receipt/link/pin facts, package relationships, metadata observation, jobs or transactions.

## Fourth milestone: separately granted native directory invalidation

The [native observation contract](filesystem-observation.md) adds one exact immediate directory per source, two separately charged sources per session, a 32-component observation depth and 37 reserved descriptors per source. Linux uses held-ancestry inotify/procfs attachment; Darwin uses held-ancestry kqueue. No directory baseline, recursive registration, child names, content tracking, polling or implicit reattachment is added. Ordinary read grants and local convenience roots do not gain observation authority.

The dedicated operation requires contract version 1 and an initial typed Ready acknowledgement. Batch instance/source/sequence remains the sole ordering envelope. Native loss aborts the exact stream independently of blocked DATA delivery, discards unsent hints and preserves unrelated requests. SDK owns validation, cancellation and opaque listing checkpoints; Console retains stale rows/preview evidence and requires explicit refresh or restart. Name mode deliberately rebuilds only its existing bounded immediate-directory index on explicit `r`.

Periodic architecture review ran before source work, during native/policy integration, and across the final native/core, protocol/SDK and Console boundaries. It identified terminal-loss priority, aggregate descriptor/mark admission and a stale-preview range crash; all received concrete fixes. Actual TUI testing additionally found Enter could discard stale cached evidence and stat against a canceled view. Metadata admission now rejects that action before mutation; both real terminal sizes verify the fix.

[Native evidence](evidence/filesystem-observation-native.json) records Darwin and non-root Linux arm64 attachment, denial without the independent grant, content-right independence, a 10,000-entry directory, blocked-reader terminal loss, ancestor move-out, root rename, checkpoint invalidation and continued unary requests. The Linux filesystem race suite passed in a non-root, no-network container. A native in-process Broker/SDK CPU/heap scenario exercised 10,000 owned file creations; its allocations include fixture and transport work, not only the collector. Native Windows observation remains unsupported.

The bounded reconciliation boundary is delivered in the fifth milestone below. Metadata history, optional content-stream ownership and conditional edits remain separate. Edits require shared approval/operation ownership and honest native concurrency/publication guarantees first.

## Fifth milestone: bounded directory reconciliation

Explicit observation contract version 2 adds names/types reconciliation for one held immediate directory. Version 1 remains enumeration-free. The Broker owns native enumeration, proof, baseline/diffs, admission and loss; SDK owns atomic reconstruction, shared natural ordering and bounded epoch pages; Console adds explicit `W` and keeps `w` cheap. No frontend collector, history, recursive widening, content stream, write authority or automatic restart is added.

Prior-name removal requires held-parent no-follow native `ENOENT`, not omission at EOF. Successful lookups retain bindings; inaccessible/unresolved names cannot become deletions. Each source reserves committed/candidate state and work separately. Two passes share finite records, inspections, native calls and elapsed budget; two reconciliation workers remain within the four-worker pool. Shared source/SDK capacity accounting includes map high-water and the ordered index.

Architecture review found and fixed post-scan hint loss, canceled-waiter wake theft, mismatched source/SDK state charges, excessive removal-bookkeeping charges, and key allocation before admission. Review also fixed cached Live-to-cheap selections showing another file's bytes. Native interaction exposed premature small-burst stops and budget errors mislabeled as resync: fixed native-hint coalescing remains inside the original finite cycle, and exhaustion stays `RESOURCE_EXHAUSTED`. Tight churn still ends visibly when finite passes cannot converge.

Actual terminals retain selected cached bytes as STALE across name commits and clear them when selection disappears. `r` restarts only active Live; stopped sources need `W`; `S` exits into real Native streaming. Idle Native cursors exposed a separate false cleanup failure after 33 seconds. Authorized release is now idempotent when the owner is absent; expiring/concurrent closes atomically claim and join actual native completion, retaining resource charges until then. List replay, query and root-generation checks remain strict.

[Native evidence](evidence/filesystem-reconciliation-native.json) covers thirteen distinct Darwin scenarios and eleven non-root Linux scenarios: independent rights, exact name changes/absence proofs, scope/root continuity, two-source admission, conservative limits, real DATA-credit stall and loss delivery without DATA credit. Darwin profiles exercise 256/512 names over 96 controlled cycles each; fixture/transport overhead and sampling limits remain explicit. Actual 120×40 and 80×24 captures cover Live changes/bursts, preview identity/staleness, selected removal, LIMIT, STOPPED, help/navigation and fixed idle-expiry refresh. Native Linux filesystem races also pass in a no-network, capability-free container. Cross-builds do not establish native Windows or SSH-specific reconciliation acceptance.

Remaining filesystem work: metadata history/replay policy, optional content streams, then common approval/job/receipt ownership before conditional edits and native mutations. This milestone does not complete the ten management plans.

## Sixth milestone: native package management and rich consumers

The public catalogue component has [native HTTPS and allocation-profile evidence](evidence/package-catalogue-native.json). Fixed official formula/cask refresh, bounded immutable projections, generation-bound paging and cache-only search are implemented separately from installed inventory and native update authority. Real downloaded source digests and complete page totals remain unchanged after reusing one bounded parser scratch map. The sampled allocation comparison includes network/parser/harness overhead; it is not a universal latency or live-heap guarantee.

The user explicitly approved the [managed Homebrew effect envelope](package-management.md), not a complete frozen solver changeset. The dedicated protocol/SDK, explicit same-binary durable owner, reviewed executor and Console workspace are implemented. [Native SDK acceptance](evidence/package-owner-native.json) proves a genuine isolated formula update from 1.0.0 to 2.0.0, immediate initiating-client closure, worker/native survival across listener restart, authenticated read-only recovery, successful native wait/drain, target verification and existing-admission idempotency. Actual Console acceptance covers full reviews at 120×40 and 80×24 and one exact typed update to 3.0.0 with visible APPLYING, native exit zero, complete drainage and independently verified target; all three native installed versions remain represented. Native ACL/trust controls, genuine detached-worker regressions, focused races and uncapped golden lint pass. An earlier failed acceptance retains its uncertain admission and barrier; the successful independent case neither clears nor retries it.

The existing read-only milestones and remaining cross-provider plans below keep their acceptance boundaries. This integration section does not grant package execution by default or mark broader transactions, package repositories, vulnerability correlation or filesystem edits complete.

## Workstream ledger

| Plan | Code status | Remaining next boundary |
| --- | --- | --- |
| [Package evidence/catalogues](plans/package-evidence-catalogues.md) | Typed provider/field evidence, dpkg/APK/Homebrew inventory and selected metadata; bounded official Homebrew catalogues; explicit durable Homebrew formula updates with native SDK acceptance | Stronger root/lifetime provenance, receipt/link/pin and dependency/ownership facts; additional reviewed native adapters; repositories and vulnerability correlation |
| [Filesystem convergence/edits](plans/filesystem-convergence-edits.md) | Started: shared cursor/name-index/preview owners; separately granted Linux/Darwin invalidation and bounded reconciled intervals with native absence proofs, SDK reconstruction and actual Console integration | Metadata history/replay policy; optional content streams; common operation ownership before conditional edits |
| [Host diagnostics/services/logs](plans/host-diagnostics-services-logs.md) | Existing observations/actions retained; portable process CPU rates and independent memory availability improved | H0 qualified-evidence contracts, broader native resource facts, and dedicated structured-log domain |
| [Agent jobs/evidence](plans/agent-jobs-evidence.md) | Dedicated package-owner approval/admission/worker/receipt/recovery lifecycle implemented with native acceptance; common cross-domain lifecycle remains proposed | Reusable cross-domain approval authority and exact target/revision bindings without widening the package-specific native effect envelope |
| [Native package transactions](plans/native-package-transactions.md) | Explicit durable Homebrew formula upgrades have native SDK acceptance under the approved current-policy effect envelope; default-off, cask/other-manager mutations unsupported | Additional reviewed native adapters and provider-specific planning/fencing/recovery; stronger frozen-plan guarantees only where native interfaces can support them |
| [Storage topology/operations](plans/storage-topology-operations.md) | Proposed topology/actions not started | Qualified resource identities and nonactivating native read graph before destructive actions |
| [Network diagnostics/policy](plans/network-diagnostics-policy.md) | Proposed extensions not started | Scoped native topology/probe contracts; protected manager-specific changes later |
| [Workloads/images/backups](plans/workloads-images-backups.md) | Not started | Detected optional native managers, owner/rootless identity and read evidence before workload/restore actions |
| [Identity/application configuration](plans/identity-application-configuration.md) | Proposed administration/configuration not started | Provider/version provenance, explicit content authority, conditional plans and validated native apply |
| [Package security/SBOM](plans/package-security-sbom.md) | Not started | Strong native software evidence and SDK interchange; optional isolated assessment and external feed ownership later |

Native read workstreams can advance independently. A package selector is not execution authority; a directory owner is not a watch grant; a filesystem edit is not a service reload; an approval dialog is not native permission. Future milestones must retain those boundaries and migrate actual SDK/GUI/agent consumers rather than introduce parallel frontend collectors.
