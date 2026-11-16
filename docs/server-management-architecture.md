# Native server-management architecture

Status: architecture direction and planning constraints, not a claim that the proposed management APIs exist. The current implementation already provides typed observation, rooted read-only files, qualified process actions, Linux systemd control, and platform-specific inventory. The accompanying research catalogues distinguish existing functionality from proposals.

## Put functionality where every consumer can use it

| Layer | Owns | Must not own |
| --- | --- | --- |
| Host Broker | Native discovery and facts; provider identity and scope; capability and privilege checks; bounded collection; local continuity; native version comparison and dependency-solving adapters; typed host operations and their actual outcomes | UI layout, fleet-wide policy decisions, a persistent vulnerability-feed database, arbitrary shell fallbacks, or implicit authority inferred from a frontend |
| Go SDK | Connection ownership; typed requests and errors; ordered bounded draining; snapshot/delta reconstruction; reusable derived views and rates; export/import adapters; convenient consumption of native job progress | Independent Homebrew, launchd, filesystem, or systemd collectors that disagree with the Broker; hiding gaps, retries after uncertain mutation, or ownership-breaking zero-copy shortcuts |
| Systems Console | Target selection and trust interaction; explicitly local convenience policy; navigation, tables, graphs, selections, formatting, confirmations, and diagnostic presentation | Native package parsing, source-derived service scope, vulnerability matching rules, or a separate administration backend |
| omniview IDE | Rich GUI workspaces; cross-domain and cross-host entity correlation; investigation timelines; evidence presentation; interactive planning and approval | Reimplementing native collectors or assuming a displayed button grants host authority |
| Fleet orchestrator | Durable workflows, rollout ordering, maintenance windows, approvals, distributed coordination, artifact/advisory caches, and durable audit retention | Bypassing per-host grants, assuming cancellation undoes a native action, or treating a lost connection as a failed operation safe to retry |

A frontend is a consumer, not the source of native truth. A transient Broker should remain useful without either frontend or an always-on central service.

### Concrete cutovers already made

- Homebrew receipt discovery and launchd observation live in Broker providers. Console consumes their ordinary typed records.
- `Service.scope` comes from the native provider: systemd `system`, Windows SCM `local`, and launchd `system` or `user/<uid>`. Console no longer derives scope from source strings or parses an opaque record ID.
- The process queue failure is fixed in shared transport flow control, not suppressed by a TUI retry. SDK ordered draining reduces repeated complete-view materialization; Console still applies every event.
- `--local` home/working-directory defaults are Console policy translated into explicit grants. Broker and SDK defaults still grant no filesystem access. Remote profiles do not inherit local convenience permissions.

Reusable domain logic still deserves further migration. Process forest construction and source-aware rate sampling are candidates for shared SDK facilities; fold state, column layout, graph styling, and keyboard focus remain presentation concerns. The measured allocation hotspot is complete protobuf snapshot cloning, not proof that native collection itself is slow. Preserve immutable ownership while designing incremental views; exposing mutable shared protobuf pointers is not a performance fix.

## Preserve several kinds of identity

A single package name, PID, or file path is not a universal identity.

| Entity | Required distinction |
| --- | --- |
| Host observation | Host identity, boot/runtime identity, native namespace and security context, source generation, observation clock, revision and coverage |
| Process | Native lifetime-qualified reference, not PID alone; parent references must preserve that qualification |
| Native service | Manager, native scope/domain, label/name, manager generation when meaningful, and separately observed process associations |
| Package installation | Host and provider scope, native installation key, installed version/revision, architecture when supplied, and the evidence that the installation database was observed |
| Package coordinate | Ecosystem-specific canonical name/version and qualifiers suitable for interchange; not a replacement for an installation identity |
| Available package | Repository/catalogue revision, origin/trust, candidate version, architecture, channel and dependency-solver context |
| Package artifact | Digest, source, signature/verification evidence, content type and size; not merely an installation database row |
| File | Root-relative native name and held-root lifetime; native object/revision evidence when available; path identity is not content provenance |
| Vulnerability finding | Advisory identifier and source, database revision, affected component, match method, status, uncertainty and remediation evidence |
| Administrative operation | Actor, host, capability, exact target, plan/revision, idempotency/fencing context, native job identifier if supplied, and observed outcome |

Keep native package versions intact. Debian epochs/revisions, APK ordering, RPM EVR, formula keg revisions, cask `latest`, and application bundle versions cannot share an invented semantic-version comparator. A package URL is an interchange coordinate, not authorization, payload integrity, a file-owner proof, or a vulnerability verdict. Canonical ecosystem mappings must follow their current specifications and provider evidence.

## Native facts form a graph, without inventing edges

Useful relationships include service → observed process, process → executable object, package → claimed installed file, file → mount/filesystem/block device, socket → qualified process, workload → namespace/cgroup/resources, repository → package candidate, artifact → component, and finding → matched component.

An edge needs provenance, scope, observation time and strength. A current PID association does not establish process lifetime. A receipt's file claim does not verify current bytes. A mount can expose data outside an apparently local pathname. A package's presence in an SBOM does not establish exploitability. Missing permission produces an unknown or incomplete edge, not a confidently absent relationship.

The Broker supplies native local edges and bounded selected enrichment. The SDK supplies reusable indexing and reconstruction. The IDE and orchestrator can join hosts and retained evidence without making every transient Broker carry a fleet database.

## Reads, observation and enrichment

- Separate cheap list summaries from selected enrichment, full file ownership indexes, integrity checks, log queries and broad software scans.
- Page catalogues and filesystem names. Preserve revisions and identify which filters apply to loaded rows versus a native query.
- Distinguish native events from polling, snapshots from atomic snapshots, and retained history from durable history.
- Carry source identity, sequence/continuity, loss and resynchronization explicitly. Reconnecting cannot recreate missed events.
- Bound bytes, records, frames, collectors, native handles, subprocesses, scan scope and elapsed work independently. Cancellation can return control before an uncancellable native API finishes; its resource charge must remain held.
- Support projection/field selection and bounded batches rather than a queue per visible row. Do not manufacture zero values or fetch sensitive enrichment merely because selection moved.

The existing compatible wire fix accounts for both byte credit and outstanding frame count. The receiver reserves its negotiated response window before opening a request; a slow consumer does not force a multiplexed reader to drop live data or block unrelated control frames. Future protocols must retain that property rather than rely on larger buffers.

## Management is a planned native transaction, not a command string

A proposed common operation lifecycle is:

1. Discover a specific native capability, provider and scope.
2. Inspect the target and obtain current native revision/identity evidence.
3. Ask the native adapter for a bounded plan: changed objects, dependencies, downloads, trust decisions, scripts/hooks, service impact and reboot implications where actually knowable.
4. Authorize the exact operation and scope. Bind any human/fleet approval to that plan and its expiry/revision.
5. Revalidate relevant facts and acquire the native operation's lock or fencing mechanism.
6. Submit once, retaining native operation identity when available.
7. Stream typed progress and explicit waiting-for-input states without losing ordering or leaking secrets.
8. Report what was observed: not submitted, submitted, running, succeeded, failed, cancelled before submission, or outcome unknown.
9. Verify the resulting native state separately. Offer a rollback only when the provider can define and perform one.

This is a design constraint, not an existing universal transaction RPC. Package managers, storage tools and service managers do not offer identical cancellation, atomicity, dry-run or rollback guarantees. A plan must identify unknown effects instead of promising an exact preview. Native maintainer scripts and Homebrew/cask artifacts can run code; an update grant is substantially stronger than inventory access.

No automatic retry follows an uncertain mutation. No arbitrary command runner serves as a fallback for an unsupported typed operation. If an explicit command-execution surface is later added for agents, it needs its own authority, environment, working-directory, input/output, resource, secret and audit model.

### Approved Homebrew effect-envelope exception

The user explicitly selected managed formula updates under a disclosed native current-policy effect envelope. Homebrew supplies no complete frozen changeset/commit fence here. A separately enabled, same-UID durable package owner—not the transient Broker or frontend—owns admission, authenticated attempt tokens, prefix coordination, typed surviving workers, output drainage and receipts. Normal Broker startup never installs or starts it.

This exception does not grant cask installers, arbitrary commands, repository/trust changes, automatic recovery or native-script containment. Reviewed control-profile support remains independent from an enrolled code digest. Native exit, requested-target verification, continuing effects and storage/worker uncertainty remain separate facts. The [package-management contract](package-management.md) defines policy, compatibility and recovery; the delivery ledger records actual acceptance.


## Packages, repositories and vulnerability data

A reusable package domain needs distinct resources for installed observations, available catalogue entries, repository configuration and trust, native dependency/version semantics, solver plans, execution jobs, history and file claims. Inventory permission does not authorize network refresh, adding a remote, changing a signing key, executing hooks, removing a package, or restarting affected services.

Prefer direct bounded native databases for cheap installed observations and official structured interfaces for operations and catalogues. A trusted native provider executable can be appropriate when no public library or daemon API exists, but it must receive typed arguments, a controlled environment and explicit privilege. Human-facing output scraping and shell interpolation are not portable management contracts.

SBOM export adapters generally belong in the SDK or an adjacent library, using Broker evidence without scanning extra files implicitly. Expensive software discovery and file verification need explicit bounded jobs or plugins. Advisory feeds, vulnerability-database updates and cross-fleet matching caches generally belong outside a short-lived Broker. Optional host-local assessment must be explicit about its database revision, network use, filesystem scope, matching limits and cost.

Findings should retain the exact package/artifact evidence and matching provenance. Vendor backports, absent architecture, stale databases, CPE guesses and incomplete Homebrew advisory coverage can all change a result. VEX and exploitability context must remain separate from an advisory match. Do not turn “no match” into “secure”.

## Performance and verification

The [local Darwin evidence](evidence/local-darwin-performance.json) separates an actual local SDK watch from same-code synthetic publication-drain benchmarks and allocation-profile overhead. It identifies repeated `View.Snapshot` protobuf cloning as a measured SDK hotspot. Those numbers are neither Console frame-rate measurements nor a promise for another host.

Every new native adapter needs deterministic contract/security tests, a real platform scenario, measured cold/steady behavior at realistic cardinality, cancellation/slow-consumer evidence, and clear unsupported/permission states. Cross-builds are necessary but do not establish native runtime acceptance. UI acceptance must include ordinary local workloads, not only a small non-root remote fixture.

## Research and licensing boundaries

Feature parity is measured by information and safe operations, not by copying a web interface or claiming support from a compiled type. Reference-project manifests, source and current official documentation should identify what is actually implemented, optional, third-party or version-dependent.

The implementation remains original. AGPL/GPL reference code and artwork are not imported into the MIT projects. Cork's current custom source license requires a stricter boundary: its public user-facing behavior can inform a feature inventory, but its restricted implementation is not a source for competing implementation code or code-derived plans. Native Homebrew designs must use official provider interfaces and independently specified behavior.
