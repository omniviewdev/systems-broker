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

## Workstream ledger

| Plan | Code status | Remaining next boundary |
| --- | --- | --- |
| [Package evidence/catalogues](plans/package-evidence-catalogues.md) | Started: implemented-provider native kind and selected installed metadata; SDK and Console consumers | P01 provider/field capability model; remaining W1 APK/receipt evidence; then exact dependency/ownership evidence |
| [Filesystem convergence/edits](plans/filesystem-convergence-edits.md) | Started: reusable SDK directory cursor owner and clean Console cutover | Remaining selected read/preview ownership; separately granted native metadata observation and gap/reconciliation contracts |
| [Host diagnostics/services/logs](plans/host-diagnostics-services-logs.md) | Proposed additions not started; existing observations/actions retained | H0 contracts, qualified evidence and dedicated structured-log domain |
| [Agent jobs/evidence](plans/agent-jobs-evidence.md) | Proposed common lifecycle not started | Approval authority, exact target/revision bindings, admission, receipts and truthful durability/unknown outcomes |
| [Native package transactions](plans/native-package-transactions.md) | Not enabled | Accepted native adapters/execution policy, common operation ownership, native planning/fencing and provider-specific recovery |
| [Storage topology/operations](plans/storage-topology-operations.md) | Proposed topology/actions not started | Qualified resource identities and nonactivating native read graph before destructive actions |
| [Network diagnostics/policy](plans/network-diagnostics-policy.md) | Proposed extensions not started | Scoped native topology/probe contracts; protected manager-specific changes later |
| [Workloads/images/backups](plans/workloads-images-backups.md) | Not started | Detected optional native managers, owner/rootless identity and read evidence before workload/restore actions |
| [Identity/application configuration](plans/identity-application-configuration.md) | Proposed administration/configuration not started | Provider/version provenance, explicit content authority, conditional plans and validated native apply |
| [Package security/SBOM](plans/package-security-sbom.md) | Not started | Strong native software evidence and SDK interchange; optional isolated assessment and external feed ownership later |

Native read workstreams can advance independently. A package selector is not execution authority; a directory owner is not a watch grant; a filesystem edit is not a service reload; an approval dialog is not native permission. Future milestones must retain those boundaries and migrate actual SDK/GUI/agent consumers rather than introduce parallel frontend collectors.
