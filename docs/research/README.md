# Server-management research catalogue

**1,462 source capability and improvement records**, with **4,874 operation descriptions**, connect administration workflows to native Broker/SDK designs. The records cite **2,419 distinct URLs** across pinned source, official documentation and explicitly labeled product claims.

These are **not 1,462 unique product features or delivered capabilities**. Reference projects overlap; some records are design proposals, version-gated features or listing-only extensions. Priorities are recommendations within each domain, not a universal security severity or delivery promise. Current delivered behavior lives in [platform support](../platform-support.md), [filesystem support](../filesystem.md), [package inventory](../packages.md) and [service support](../identity-services.md).

## Read by question

| Question | Research | Records | Operation descriptions |
| --- | --- | ---: | ---: |
| What can a server administrator inspect and change across the OS? | [Webmin system, hardware, network and cluster](webmin-system-network.md) | 274 | 637 |
| What do application, account, configuration and administration modules expose? | [Webmin server applications and core tools](webmin-server-applications.md) | 353 | 1,733 |
| How do modern native host, service, log, network and update workflows behave? | [Cockpit system administration](cockpit-system.md) | 178 | 461 |
| What storage, file, VM, container and immutable-image workflows matter? | [Cockpit storage and workloads](cockpit-storage-workloads.md) | 164 | 1,017 |
| What information and operations do real package managers support? | [APT/dpkg, APK and future native providers](native-package-management.md) | 136 | 441 |
| What should software browsing and management show on macOS? | [Homebrew, official BrewUI and Cork public UX](homebrew-administration-ux.md) | 100 | 178 |
| How should software identity, SBOM and vulnerability evidence fit? | [Syft, Grype, standards and assessment](sbom-vulnerability-integration.md) | 123 | 156 |
| What does a diagnostic/remediation agent need during an outage? | [Agent investigation and remediation](agent-investigation-remediation.md) | 134 | 251 |

Each report includes primary-source links, inspected revisions and licenses, coverage boundaries, current-versus-proposed behavior, native facilities, privilege, continuity, cancellation, resource limits and implementation recommendations. The [architecture decision](../server-management-architecture.md) fixes Broker/SDK/Console/IDE/fleet ownership across the reports.

The later [node_exporter collector study](node-exporter-collectors.md) maps host counters, native APIs, availability, rates, memory categories, pressure, disk/network detail and optional sensors to the same plans. It is a separate source report, not another shard in the counts above. It recommends reusing existing Broker facts and adding qualified missing fields, not installing or scraping an exporter.

## Coverage, not marketing lists

- **Webmin:** the system report checks all **79 assigned category manifests** plus five associated contexts. The application report records **54 module dispositions** and **55 monitor handlers**. Eight daemon/category boundaries overlap intentionally. Do not add these figures and call them distinct supported Broker modules. First-party, third-party, commercial, helper-only and obsolete boundaries remain explicit.
- **Cockpit:** core administration and storage/workloads are separate. Nine repositories are pinned for workload research. Eleven community entries remain **listing-only**, not inspected implementations or promised native providers. Current source supersedes stale documentation where evidence differs.
- **Packages:** 51 APT/dpkg and 44 APK records distinguish installed state, catalogues, trust, native dependency/version behavior and transactions. Homebrew adds 100 records spanning metadata and useful GUI workflows without importing GUI code or coupling inventory to refresh.
- **Security:** 67 Syft catalogers across 37 families are inspected alongside Grype matching, database lifecycle, standards, coverage and privacy. A list of supported identifiers is not proof of an authoritative matcher for every ecosystem.
- **Agents:** 22 incident walkthroughs connect exact evidence and safe actions to outage investigation. Durable orchestration is not quietly assigned to a transient telemetry process.

Counts include proposed improvements and repeated reference workflows. Webmin's system report separately identifies 595 reference operation descriptions; the 637 total above also includes its design proposals.

## Findings that change the design

1. **Do not copy activation side effects.** Loading a reference application's page can activate services, load modules or refresh repositories. Broker discovery and ordinary inventory stay observational unless the caller authorizes that separate effect.
2. **Use native state and exact identity.** A service's label is not its manager scope; a package coordinate is not an installed keg; a mount path is not a disk; a PID is not a process lifetime. Preserve provenance and unknown fields.
3. **Keep file navigation lazy.** Browse actual root-scoped pages and reconcile bounded watches. Do not materialize remote trees or treat notification streams as complete audit records.
4. **Model repository trust and native versions.** APT history compensation starts at **3.1.7**, not every deployed APT. `apk-tools` v3 does not imply v3 package/index formats. Homebrew code/trust behavior and supported flags vary by release.
5. **Do not equate rollback with recovery.** Package history, snapshots, configuration backups, data backups and tested restores have different guarantees. Interrupted operations can leave partial or indeterminate effects.
6. **Keep security evidence honest.** Canonical Homebrew purl type is **`pkg:brew`**; provider ID remains `homebrew`. Grype's conditional CPE/NVD fallback is not a native Homebrew advisory comparator. Homebrew's CC0 OSV data needs separate integration. Stale or unsupported coverage is not “no vulnerabilities.”
7. **Reuse patterns, not restricted code.** BrewUI is official and AGPL-3.0. Cork is independent; its current source license restricts competing-product use. Cork implementation inspection stopped, implementation-derived notes are excluded, and only public product-level UX facts remain. No upstream source or assets are imported.
8. **Preserve the operation lifecycle.** Approval, authority, native permission, revalidation, locks, start, progress, cancellation, receipt and fresh verification are separate facts. Neither exit zero nor connection loss proves successful remediation.

The reports contain the source evidence and qualifications behind these findings; this index is not an alternative implementation specification.

## Machine-readable catalogue

Each report has a matching JSONL shard. [catalogue.json](catalogue.json) records filenames, counts, priorities and SHA-256 hashes without duplicating all feature records. [feature-record.schema.json](feature-record.schema.json) defines the common research format. IDs are stable within this catalogue and unique across all eight shards.

Required fields:

- `id`, `category`, `feature`, `projects`, `sources`, `platforms` and `confidence` identify the evidence.
- `operations` separates `view`, `observe`, `configure` and `mutate`; an empty operation list is meaningful.
- `native_facilities` preserves either a facility list or structured source/proposal/platform notes. This research polymorphism is **not** a proposed product API.
- `privilege`, `current_gap`, `proposed_home`, `safety` and `performance` state design consequences.
- `priority` is domain-relative `P0`, `P1` or `P2`. Source-specific additional fields preserve module, reference-status and UX detail.

For example, list domain-priority records without executing any host-management operation:

```sh
jq -s 'map(select(.priority == "P0") | {id, category, feature, proposed_home})' \
  docs/research/*.jsonl
```

Search the native facilities and source context rather than treating a reference feature name as permission to execute it. A proposed “configure” operation is not an existing Broker capability.

## Earlier design snapshots

The initial [filesystem](filesystem-investigation.md), [command execution](command-investigation.md) and [package](package-management.md) studies preserve their original design context. Their status notices point to current delivery documents. They remain useful for containment, native path encoding, conditional edits, command authority and transaction-lifetime constraints; they do not override current generated APIs or local frontend policy.

## Method and limits

Sol subagents performed bounded, non-overlapping source research. They inspected public documentation and pinned source without running Webmin, Cockpit, package actions, scanners or third-party application scripts. Research performed no privilege elevation, advisory upload or operational host mutation. Integration validated all record IDs, required fields, source URL shapes, operation shapes, counts and shard hashes.

Source inspection is not runtime proof. Native libraries, manager versions, licenses, feature availability and privileges require validation before implementation. Existing local performance evidence is [separately recorded](../evidence/local-darwin-performance.json); synthetic drain comparisons are not native collector speedups or Console frame-rate measurements.

## From evidence to implementation

The [prioritized native roadmap](../management-roadmap.md) groups these findings into cohesive workstreams. The [ten bounded implementation plans](../plans/README.md) specify proposed contracts, native gates and acceptance before code is enabled. Their source-ID ledgers include ranges and prefix routes; they do not turn research priorities into delivered capabilities.
