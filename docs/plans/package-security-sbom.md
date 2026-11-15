# Package security, SBOM and advisory assessment plan

Status: proposed design, not implemented functionality. This plan changes no code, dependency, permission, package, service or host state. No scan or verification command was run for this plan. Source evidence comes from the completed research catalogues; current Broker interfaces were also inspected directly.

## 1. Decisions and scope

Keep native installation inventory inexpensive, offline and authoritative within its stated scope. Add typed evidence and SDK interchange before optional assessment. Ship broad cataloguing and matching as a separately installed, version-pinned worker, not a mandatory Syft/Grype dependency of the transient Broker. Keep durable feed ingestion, publication, fleet matching caches and retained incident history outside the Broker.

This plan has **six implementation phases**. Every API and type named below is proposed unless the baseline section identifies it as existing. The feature ledger maps all **123 `SEC.PKG.*` research IDs**. A feature's research priority does not override its prerequisite, authority or native acceptance gate.

The following boundaries are non-negotiable:

- No all-host scan, implicit home-directory traversal, public inventory/document upload, online matching request, automatic remediation or automatic elevation.
- No frontend-native package collector, vulnerability matcher or filesystem crawler. Console and IDE use SDK evidence and the same assessment results.
- No arbitrary command, shell fallback, Ruby evaluation, package script execution or runtime/registry source auto-detection.
- No advisory database, source document, payload bytes or command transcript in shared telemetry snapshots or their history.
- No durable fleet scheduler, feed builder or central feed retention inside the transient Broker.
- No claim that inventory, a purl, an SBOM, a signature, a match or package-owned path establishes runtime use or exploitability.
- No GPL/AGPL code or assets are imported. Cork implementation and code-derived design are excluded. Homebrew decisions derive from official interfaces and independently specified semantics.

### Source and research contract

The normative ownership direction is [native server-management architecture](../server-management-architecture.md). Its package and vulnerability boundaries apply here. The supplied baseline is `a3c18a2`; Console's recorded dependency is `v0.1.1-0.20261115015627-a3c18a2aef0d`. This document does not claim a runtime result from that source reference.

Primary inputs are [security research](../research/sbom-vulnerability-integration.md) and its [123-record JSONL](../research/sbom-vulnerability-integration.jsonl), [native package research](../research/native-package-management.md) and [JSONL](../research/native-package-management.jsonl), and [Homebrew administration research](../research/homebrew-administration-ux.md) and [JSONL](../research/homebrew-administration-ux.jsonl). Feature IDs below identify exact JSONL records, including their pinned source URLs, reference capability and documentary confidence. Documentary confidence is not match confidence or native runtime acceptance.

Decisive upstream evidence includes:

| Evidence | Source-backed fact and planning consequence |
| --- | --- |
| [Registered Homebrew purl type](https://github.com/package-url/purl-spec/blob/26671718c3da7225c582a94da319c0c6c3a60cf7/types/brew-definition.json) | Canonical type is `brew`. Broker provider `homebrew` remains a distinct namespace. |
| [Actual Syft Homebrew writer](https://github.com/anchore/syft/blob/e543a0007a0a2a812d13815a021b7a927f9013ac/syft/pkg/cataloger/homebrew/package.go), [Grype-pinned writer](https://github.com/anchore/syft/blob/a0c0d3890a9d79421c403e8fcadec50a2e55bf21/syft/pkg/cataloger/homebrew/package.go) and [type mapping](https://github.com/anchore/syft/blob/e543a0007a0a2a812d13815a021b7a927f9013ac/syft/pkg/type.go) | Writers emit `pkg:brew`; other internal mappings use `homebrew`. Treat this as an adapter compatibility gate, not a new public alias. |
| [Grype ecosystem guide](https://oss.anchore.com/docs/guides/vulnerability/ecosystems/), [matcher registry](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/matcher/matchers.go) and [version dispatch](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/pkg/version_format.go) | Inspected Homebrew path is conditional NVD/CPE fallback, not a native Homebrew matcher or comparator. |
| [Published DB providers](https://github.com/anchore/grype-db/blob/285adacdb6c4bd2e8923c9505503be43a1fb9074/config/grype-db/publish-nightly-r2.yaml) and [OSV transformer strategies](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/db/v6/build/transformers/osv/transform.go) | Generic OSV syntax does not establish Homebrew ingestion. A separate provider is required. |
| [Homebrew vulnerability documentation](https://docs.brew.sh/Homebrew-Vulnerability-Management), [inventory/SBOM documentation](https://docs.brew.sh/Homebrew-Inventory-and-SBOM), [review rules](https://github.com/Homebrew/advisory-database/blob/677b16a7dc2d11a7ff1c521f82c73128796e0f90/CONTRIBUTING.md) and [index](https://github.com/Homebrew/advisory-database/blob/677b16a7dc2d11a7ff1c521f82c73128796e0f90/lib/advisory_index.rb) | Per-keg SBOM and formula coverage are distinct. Reviewed CC0 advisory data includes native revision ranges and patch/resource evidence; cask completeness is not established. |
| [Grype package preparation](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/pkg/package.go), [dpkg matcher](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/matcher/dpkg/matcher.go) and [APK matcher](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/matcher/apk/matcher.go) | Preserve source-package lineage, native versions and distro context. Direct, indirect and CPE matches remain distinguishable. |
| [Syft decoders](https://github.com/anchore/syft/blob/e543a0007a0a2a812d13815a021b7a927f9013ac/syft/format/decoders.go), [archive settings](https://github.com/anchore/syft/blob/e543a0007a0a2a812d13815a021b7a927f9013ac/syft/cataloging/archive_search.go) and [Grype inline provider](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/pkg/syft_provider.go) | Format support, expansion bounds and cancellation must be verified. Inline source uses `context.Background`; a context parameter does not establish a hard stop. |
| [DB curator](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/db/v6/installation/curator.go), [distribution client](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/db/v6/distribution/client.go) and [listing](https://github.com/anchore/grype/blob/6b58d49475713089136ce884a103a867c487bca9/grype/db/v6/distribution/latest.go) | Pin immutable generations. Checksums and TLS are not evidence of enforced publisher-signature verification. |

The inspected Syft revision is `e543a0007a0a2a812d13815a021b7a927f9013ac`; Grype is `6b58d49475713089136ce884a103a867c487bca9`, with Syft `v1.57.1` pinned by its manifest. The inspected Homebrew advisory revision is `677b16a7dc2d11a7ff1c521f82c73128796e0f90`. These identify research, not approved binary versions. Shipping gates must pin actual tool binaries, adapter builds, schemas and database generations together.

## 2. Current typed baseline and gaps

Current source was inspected through file/symbol reads; no LSP tool was exposed in this task. Existing interfaces are not repurposed into fictional security APIs.

| Existing surface | Observed implementation | Gap this plan addresses |
| --- | --- | --- |
| [`InstalledPackage`](../../api/proto/broker/v1/packages.proto) | `provider`, `scope`, `native_id`, `name`, optional raw `version`/`architecture`/`description`, native `state`, `desired_state`, `error_state`, opaque `provider_revision`. | No component/artifact identity, source version, evidence graph, advisory or assessment types. Preserve optional presence and native states. |
| [Package probe](../../internal/platform/packages/packages.go) | `LIST`, `GET`, polling `WATCH`; Linux dpkg status or Darwin direct Homebrew metadata. No package filters, `EXECUTE` or `HISTORY`. One collection admission gate; five-second context budget, 64 MiB input, 65,536 records and less than 8 MiB encoded output. | Security work needs distinct capabilities, jobs and result pages. It must not widen ordinary polling. |
| [Package contract](../packages.md) | dpkg status only, no pending fragments/ownership sidecars. Homebrew keeps each formula keg and prefix; cask ID remains token-based. Receipts establish metadata presence, not current payload. Default APK/RPM/Windows collection is unsupported. | Native evidence owners add source/sidecar facts with coverage. Security consumers must not infer these missing facts. |
| [`Client.Packages`](../../pkg/client/packages.go) | Returns one bounded `*v1.Batch`; no capability discovery, full-inventory assembly, retry, enrichment or fallback. Maps an old peer's exact `unknown probe` response to `UNSUPPORTED`. | Add separately named SDK manifest/assessment helpers. Do not change this helper into an implicit scan. |
| [`Request`, `Record`, `Batch`](../../api/proto/broker/v1/broker.proto) | `Record.installed_package` is one typed telemetry payload. Filesystem/service-control results already use separate result envelopes. Unknown protobuf fields are discarded by current decoding. | Add capability-negotiated typed security request/results outside ordinary telemetry records. Unknown fields cannot carry essential security truth through old peers. |
| [Rooted filesystem types](../../api/proto/broker/v1/filesystem.proto) | `FilesystemRootRef{id,generation}`, exact encoded relative components, independent content permission, no-follow operations; revision is metadata evidence, not a hash. | Reuse authority and native name semantics, not preview calls as a recursive scanning API. Recursive/content jobs require new explicit authority. |
| [SDK subscription](../../pkg/client/client.go) and [wire contract](../protocol.md) | `RecvBatch` drains at most eight available batches in order. Wire v1 bounds byte credit and eight outstanding payload frames. | Retain exact ordered events, control independence and explicit gap/resync. Do not solve scanner volume with larger buffers or silent dropping. |
| [`go.mod`](../../go.mod) | Go `1.27.4`; no Syft or Grype dependency. | Keep core dependency boundary. Optional worker dependency/license/toolchain review is separate. |

Native package evidence, available catalogues and transactions remain separate domains. This plan consumes their typed resources; it does not define their resolver, repository-edit or package-apply APIs.

## 3. Ownership and chosen implementation cut

| Layer | Proposed responsibility | Explicit exclusion |
| --- | --- | --- |
| Core Broker | Host/root/provider identity; cheap native installation facts; capability/coverage; evidence references; permission and target validation; bounded selected enrichment supplied by native evidence providers; assessment admission/supervision when separately enabled. | Recursive scanner in polling, mandatory scanner dependencies, arbitrary commands, policy-derived risk truth, automatic DB refresh or fleet storage. |
| Go SDK and an adjacent optional adapter module | Immutable normalized manifest/finding models; page reconstruction; evidence joins; format adapters; portable filter/export definitions; conversion diagnostics; explicit local import from a bounded reader. | Independent host collectors, implicit filesystem fill-in, online identity queries, invented authority or matcher rules hidden in display code. |
| Isolated optional assessment worker | Pinned static cataloguing or matching against exact inputs; tool capability manifest; private scratch; typed progress/results; OS-specific enforcement and termination. A fixed worker protocol, not a general plugin engine. | Caller-supplied executable/argv, CLI target inference, ambient user configuration/credentials, package scripts, remediation or an unbounded daemon. |
| Separate vulnerability-data/fleet owner | Feed retrieval, license/trust policy, normalized advisory publication, immutable DB generations, fleet deduplication, retained audit and matching caches. Can run the same explicit worker over retained manifests. | Host grants, endpoint-native identity, endpoint package mutation authority or retroactive claims about offline hosts. |
| Console and IDE | Display, target selection, named filters, explanation, approval and local report destination. Show coverage and uncertainty in both interfaces. | Native crawling, parser forks, purl-to-exploitability guesses or browser-only security state. |

Choose isolation for broad Syft/Grype work. Native dpkg/Homebrew readers remain direct and lightweight. A small independent Homebrew advisory adapter may share the normalized model, but runs through the assessment boundary and stays disabled until its comparator and source applicability gates pass. Grype is not extended through an unverified “generic OSV works” shortcut.

A supplied SBOM is preferably imported and exported locally by the SDK. An endpoint worker may inspect an explicitly granted local SBOM file, or match a Broker-created immutable native manifest. This plan adds no public upload or online matching operation. Caller-side matching may use the same separately installed worker, with no host collection and no implicit network access.

## 4. Proposed evidence and identity contract

### 4.1 Identity and occurrence rules

Use separate typed identities; never overload a purl or content hash as every entity key.

1. **Installation reference:** existing host identity plus returned package `Record.id`, provider scope and native key. Preserve raw `provider_revision` as weak evidence. Bind an assessment occurrence to a specific manifest observation and version/state evidence. A dpkg slot can survive upgrades; same-version reinstall lifetime may remain unknown.
2. **Component coordinate:** ecosystem, raw namespace/name/version and canonical purl when valid. Preserve original input and normalization source. Same coordinate may occur in multiple hosts, prefixes, environments, archives or image layers.
3. **Artifact subject:** digest algorithm/value and content size, plus whether digest was declared, observed or verified. Bind source/build attestations to exact immutable subjects, not tags or matching filenames.
4. **Source target:** kind, authorized root generation or artifact handle, selected image digest/platform, source security context and observation window. Imported document identity is document digest plus document-local ID, not endpoint identity.
5. **Evidence and graph IDs:** scoped to an immutable manifest, with source hashes and exact coordinates. IDs from another document remain namespaced; duplicate `SPDXID` or `bom-ref` values do not merge across documents.
6. **Assessment and finding IDs:** bind inventory manifest, matcher/configuration, DB generation and overlays. A stable comparison key can group occurrence/advisory candidates, but cannot erase changed match evidence.

Canonical Homebrew type is `pkg:brew`. Keep provider `homebrew`, formula/cask kind, prefix, rack/token, raw keg revision and optional tap as separate native fields. Use registry case/encoding rules, including `%40` inside versioned formula names. Do not publish `pkg:homebrew` as a Broker alias or invent a canonical cask qualifier. Preserve noncanonical imported IDs as source evidence plus diagnostics, not as silently accepted canonical identity.

Preserve Debian vendor namespace, epoch/revision and architecture; Alpine origin/source name and `-rN`; RPM epoch/version/release, sourceRPM and module/channel. Optional absence stays absent. Host architecture does not fill missing package or image-platform evidence.

Research: `SEC.PKG.IDENTITY`, `FORMAT_PURL`, `FORMAT_CPE`, `DECLARED`, `SNAPSHOT`; `PKG.NATIVE.MODEL.ENTITY`, `PKG.BREW.001`–`.006`.

### 4.2 Typed records

All names below are proposed schema concepts. Common facts are typed; opaque bounded extensions are not a substitute for them.

| Proposed type | Required fields and presence rules |
| --- | --- |
| `SoftwareSource` | `source_id`, kind (`native_database`, `root`, `file`, `archive`, `image`, `supplied_sbom`, `literal`), host/context when applicable, root/artifact reference, source digest and its basis, selected platform/layer scope, collection start/end, native revision, visibility and consistency. Imported assertions do not acquire host provenance. |
| `ComponentIdentity` | Raw ecosystem/name/namespace/version, native version format, optional canonical purl, original identifiers, normalization rule/version and diagnostics. CPE candidates include raw binding, parsed attributes, supplied/dictionary/generated origin and candidate status. Invalid or versionless input remains representable but may be unmatchable. |
| `SoftwareOccurrence` | Manifest-scoped ID, source reference, optional exact native installation reference, component reference, lifecycle (`declared`, `resolved`, `installed`, `bundled`, `on_disk`, `observed_running`), native state/error/selection, prefix/environment/keg, architecture with provenance and observation revision. Residual dpkg configuration is not installed payload. |
| `ArtifactEvidence` | Subject digest/size/media type and basis; native object evidence when observed; file/archive/layer coordinates; declared source versus observed source; signatures/attestations and explicit verification/trust outcomes. File metadata revision is not a content digest. |
| `EvidenceRecord` | Evidence ID/kind, collector name/version/build/config digest, primary/supporting status, source/document digest and local reference, exact native path encoding, archive entry sequence/layer digest, observation time/window, parse/read status and bounded reason. Store claimed and observed digests separately. |
| `SoftwareRelation` | From/to scoped IDs; relation kind; declared/derived/observed basis; evidence references; valid observation window; scope and strength; unresolved target/condition when necessary. Original dependency predicates, alternatives, architecture/marker and dependency role remain attached. |
| `InventoryManifest` | Manifest digest/schema, source references, generation, component/occurrence/evidence/relation page digests and counts, collector/configuration digests, observation window, coverage ledger, consistency and attachment projection. Completion of pages does not imply atomic OS observation. |
| `CoverageEntry` | Stage/domain/ecosystem/source selector, requested/visited/eligible/assessed counts with known-denominator flag; exclusions, unreadable/truncated/unsupported/unmatchable counts and keyed reasons; completeness, freshness, enforcement and consistency states. Unknown count is not zero. |
| `AdvisoryRecord` | Provider/native advisory ID, source URL/document hash/schema/version, issuer, published/modified/withdrawn times and status; aliases versus upstream/related IDs; affected product/component/ranges and comparator requirements; fix assertions, references, severities and explicit provider coverage. Preserve conflicting source records. |
| `MatchEvidence` | Matcher ID/version/build/config digest; DB/provider/context selected; component/occurrence and advisory/range refs; direct/binary-to-source/CPE/symbol method; searched identities, compared raw versions, comparator/configuration/result, matched constraints and unresolved conditions. Store actual assumptions, overrides, reconciliation and failure reasons. |
| `Finding` | Assessment ID, occurrence/component/advisory/match refs, raw applicability (`affected`, `not_affected`, `unknown`), affected/fix assertions, optional upstream/native fixed version with evidence, and independent effective disposition. Retain every raw, reconciled and ignored result. A display grouping never deletes candidates. |
| `RiskSignal` | Kind/source/document digest, subject binding, data date and retrieval/capture date, version/model, optional value/vector and source type. CVSS, EPSS, KEV and local priority remain separate records. Missing scores are not zero. |
| `VexAssertion` and `PolicyDecision` | Document/statement ID/version, issuer/role, subject and subcomponent binding, publication/modification time, status/justification/action/impact, trust/verification decision, supersession/conflict, rule owner/reason/expiry and input policy digest. Raw finding remains unchanged. |
| `DatabaseGeneration` | Generation digest/schema/build/tool, size, acquisition source and trust basis, expected and observed hashes, signature mechanism/result/signer/trust-root policy, hydration state; per-provider version/capture/input digest/license/support/failure state. Build date is not input-feed date. |
| `AssessmentManifest` | Assessment ID/schema, inventory/source digests, worker/matcher builds/configuration, exact DB generation, VEX/policy digests, start/end times, raw/ignored/effective result page digests/counts, per-component assessment states and full coverage. Include input-age and network/enforcement declarations. |
| `AssessmentJob` | Broker instance/job epoch/ID, actor/grant/plan digest, idempotency key, lease/deadline, state/stage/sequence, limits/enforcement/usage, cancellation state, retained-result expiry and terminal manifest or explicit terminal failure. No package operation identity is implied. |

Use explicit optional fields or presence-bearing states for version, architecture, severity, comparison, source lineage, counts and verification. Do not infer “false” from an omitted boolean-like fact. Unknown extensions carry a namespaced type/schema, source digest and capped attachment reference; exports explain which extensions survived conversion.

Keep high-cardinality data in immutable auxiliary pages. Ordinary installed rows gain, at most, bounded typed common facts and evidence references coordinated with the package-evidence owner. Source documents and license text remain opt-in local attachments outside telemetry/history. A manifest's content digest proves the captured representation, not the authenticity or completeness of its claims.

### 4.3 Relationship strength and runtime separation

| Edge | Evidence needed | What it does not establish |
| --- | --- | --- |
| Installation → claimed file | Native file-list/receipt sidecar and exact scope/revision. | Current existence, integrity or exclusive ownership. |
| File → observed bytes | Explicit content-read authority, held object, observed digest and read consistency. | Publisher authenticity or safe code. |
| Component → metadata file | Parser/cataloger location and document provenance. | Ownership of every nearby file. |
| Source package → binary | Native source name/version or build relationship with evidence. | Runtime dependency or current repository origin. |
| Image → layer → occurrence | Manifest/platform/layer digest and selected visibility scope. | Runtime presence when occurrence exists only in deleted/hidden layers. |
| Process → executable/file mapping | Lifetime-qualified process reference, native object/mapping evidence and time. | Vulnerable code path reached, complete loaded-module coverage or exploitability. |
| Service → process → package candidate | Native service scope, process lifetime, executable identity and ownership edge. | Every service using the package or exclusive package ownership. |
| Finding → component | Advisory/range, matcher/context/comparator and exact source occurrence. | Exploitation, compromise or a safe remediation command. |
| VEX → product/build | Trusted issuer, exact product/subject/subcomponent and temporal policy. | Suppression for unrelated copies, versions or builds. |

A shared pathname, package basename, receipt dependency or imported-library name is insufficient to assert runtime use. File overlap creates an evidence edge, not automatic deduplication. Preserve native package and embedded language detections even when a reconciliation rule groups their displayed findings.

Research: `SEC.PKG.EVIDENCE`, `OWNERSHIP`, `INTEGRITY`, `DEPENDENCY`, `LICENSE`, `RISK_CONTEXT`, `MATCH_GO_SYMBOLS`; `PKG.NATIVE.CORRELATION.SBOM`, `PKG.BREW.011`, `.012`, `.098`.

## 5. Coverage and assessment truth

Expose five separate dimensions:

1. **Inventory scope:** selected sources, provider databases, roots, mounts, files, archives, image layers and collector versions actually examined.
2. **Feed coverage:** ecosystems, vendor/releases/channels, advisory input revisions, support/EOL state and known omission boundaries.
3. **Matchability:** concrete identity/version, compatible comparator, required architecture/source context and any generated CPE evidence.
4. **Assessment execution:** attempted/completed/skipped/failed matching, database trust/freshness, truncation, cancellation and resource limits.
5. **Local applicability/runtime context:** VEX and independent runtime evidence, unknown reachability and unresolved custom-build assumptions.

The terminal job state and security result are different discriminants. A worker can complete successfully with partial or unassessed components. A process exit code alone never determines assessment completeness; findings and operational errors can share nonzero CLI exits.

| Proposed per-component assessment state | Meaning |
| --- | --- |
| `assessed_with_findings` | Eligible component was matched within declared coverage and produced raw findings. Effective VEX/policy overlays remain visible. |
| `assessed_no_findings` | Matching completed for that component and named sources/context without findings. State includes DB/input ages and limitations. It does not mean secure. |
| `partially_assessed` | Some eligible match paths completed, but another required feed, comparator, read or applicability condition failed or was skipped. |
| `unassessed` | Unsupported ecosystem/version/architecture/source, absent trusted DB, omitted scope or unmet authority prevented assessment. |
| `assessment_failed` | Attempted work failed; retain stage/reason and any bounded partial result. |

The UI must say “No findings in the assessed scope,” never “secure” or “clean.” An aggregate cannot show an unqualified no-findings banner when any requested denominator is unknown, skipped or unsupported. Filters may narrow display but must retain overall counts and coverage indicators.

Stale DB handling is explicit policy: reject, or permit a labelled stale result with the precise maximum age and affected providers. A rejected/missing/corrupt/schema-incompatible DB produces no current verdict. Preserve inventory observation age, DB build age, provider capture age and advisory modification/withdrawal time separately. A rematch now does not refresh old endpoint observations.

Compare assessments using material input differences: inventory/scope, collector, DB/provider, matcher/configuration, VEX and policy. A disappearing finding can mean withdrawal, filtering, omission, failed work or lost agent continuity. Only separately verified post-operation evidence can support a remediation closure; even then retained running bytes may remain unknown.

Research: `SEC.PKG.COVERAGE`, `UNKNOWNS`, `MATCH_UNKNOWN_VERSION`, `MATCH_EOL_CHANNEL`, `DB_STATUS`, `RESULT_COMPARE`, `FLEET_COVERAGE`.

## 6. Standards and adapter boundaries

SDK adapters should be separately versioned and selectable without adding the full scanner dependency graph. Each capability reports direction, exact wire format/schema/profile versions, retained fields, unsupported fields and extension-loss behavior. Do not claim support merely because a standard or upstream tool can express something.

| Standard/dataset | Proposed adapter and semantic boundary | Release/acceptance gate |
| --- | --- | --- |
| PURL / ECMA-427 | Parse and normalize type/namespace/name/version/qualifiers/subpath; preserve original input and rule version. Purl is a coordinate, not install authority, ownership, integrity or vulnerability evidence. Redact credential-bearing URLs. | Registry-specific fixtures, including `pkg:brew`, `%40`, tap casing, Debian/APK namespace and versionless input. Do not imply that a valid type has a matcher. |
| CPE 2.3 | Preserve product-class attributes and candidate provenance, match criteria and applicability configuration. Supplied, dictionary and generated candidates differ. | Parse actual bindings; retain AND/OR/NEGATE NVD conditions. CPE 3.0 is development, not an enabled contract. |
| Syft JSON | Import/export source, packages/type metadata, evidence, files, unknowns and relationships through a versioned adapter. Preserve document hash and conversion diagnostics. | Pin actual schema/tool combinations, especially brew/homebrew round trips. No source resolution while decoding. |
| SPDX 2.3 family | Initial JSON and tag-value import/export for package/file/checksum/license/external-reference/relationship data. Preserve `NONE`, `NOASSERTION`, missing relationships and document namespace semantics. | Published maintenance spec is [2.3.1](https://spdx.github.io/spdx-spec/v2.3.1/); inspected Syft selects `2.3`. Do not invent a `2.3.1` CLI selector. No SPDX XML decoder claim. |
| SPDX 3.0.1 | Explicit JSON/JSON-LD Core/Software baseline; separately gate security and provenance profiles, supplying agent and temporal assessment relations. Unsupported profile fields remain diagnostics/attachments. | [3.0.1 is published](https://github.com/spdx/spdx-spec/releases/tag/3.0.1); 3.1 development is not an approved release. Never fetch remote contexts. Generic Syft conversion does not prove Security-profile fidelity. |
| CycloneDX 1.7 | Initial JSON and XML adapters for components, dependencies/compositions, lifecycle, evidence/pedigree and separately scoped vulnerability analysis/VEX. Preserve dependency absence versus explicit composition completeness. | [Current specification](https://cyclonedx.org/specification/overview/) and actual adapter version fixtures. Protobuf is not implied by JSON/XML support. Unknown formulation/services/annotations receive explicit preservation/loss declarations. |
| OSV | Source-aware advisory adapter for ID/aliases/upstream/related, dates/withdrawal, ecosystem/purl, explicit versions and GIT/SEMVER/ECOSYSTEM ranges/events. Preserve source-specific evidence. | Research checked schema 1.9.2; inspected Homebrew records use 1.7.3. Dispatch a verified ecosystem comparator, not one generic range parser. Schema registration does not imply OSV.dev/Grype ingestion. |
| CVE / NVD | CVE Record Format 5.2.0 identity/state and distinct CNA/ADP assertions; NVD API 2.0 analysis/status/metrics/configurations/change data are separate records. Optional CVE purl is versionless. | Preserve source container, configurations, delayed/missing analysis and withdrawal/rejection. No direct online NVD queries from Broker. |
| CSAF | Stable [2.0](https://docs.oasis-open.org/csaf/csaf/v2.0/os/csaf-v2.0-os.html) product tree/IDs/helpers, vendor statuses, remediations, scores and document tracking. Use exact product binding for VEX. | Version-gate 2.1 CSD04 as a draft import only. Imported product helpers cannot automatically create package equivalence or trust. |
| OpenVEX | [0.2.0](https://github.com/openvex/spec/blob/93139bd2c65390b504e47f82f11c50451289f93a/OPENVEX-SPEC.md) statements with author/role/time/version, vulnerability, product/subcomponent, status, justification and action/impact. | Exact subject/build, trusted issuer, supersession/conflict and expiry rules before applying an overlay. Keep raw/ignored findings. |
| CVSS | Versioned vectors/scores/source/type; accept 2.0/3.0/3.1 and [4.0](https://www.first.org/cvss/) when parser supports them. Keep competing sources. | Vector validity and source attribution fixtures. Severity is not match certainty, exploitation likelihood or tenant risk. |
| EPSS | Dated probability and percentile, model metadata and source snapshot. [FIRST](https://www.first.org/epss/) describes a 30-day population prediction; current research page describes model v5. | Do not infer model version from today's date. Missing is not zero; probability does not establish local applicability, reachability or exploitation. |
| CISA KEV | Snapshot digest/date, date added, vendor/product, required action/due date, ransomware and unknown source fields. | [Catalog](https://www.cisa.gov/known-exploited-vulnerabilities-catalog) evidence means exploitation in the wild, not compromise of this host. Do not turn source due dates into universal tenant deadlines. |
| SWID | Supplied ISO/IEC 19770-2:2015 tag identity/entity/link/payload/evidence attachment only. | Phase 6 enterprise opt-in. No general host tag discovery or Syft decoder is established. |
| in-toto / SLSA | Statement/v1 subject digests and predicate; SLSA 1.2 uses build provenance/v1. Retain buildDefinition/resolvedDependencies, builder/runDetails and times. | Subject binding, signature verification, builder trust and SLSA claims are separate decisions. No remote subject/certificate/context fetching. |

A normalized export must emit a conversion report containing source schema/profile, target schema/profile, preserved/omitted/truncated/unresolved field paths, original document hash and attachment availability. A lossy re-export must not claim byte/signature preservation. Where a target standard lacks a coverage concept, include a documented typed sidecar and a conspicuous loss diagnostic; do not silently encode complete coverage.

Risk overlays never overwrite matcher truth. A caller-selected priority policy may combine CVSS, EPSS, KEV and local context only with labelled inputs, dates, policy owner/version and missing-input handling. Keep the policy score separate from detection confidence and exploitability.

Research: all `SEC.PKG.FORMAT_*`, `RISK_CVSS`, `RISK_EPSS`, `RISK_KEV`, `RISK_VEX_POLICY`.

## 7. Native matching and source coverage

### 7.1 Provider and platform matrix

| Source/provider | Current native state | Proposed security treatment and capability gate |
| --- | --- | --- |
| Linux dpkg | Implemented status-only inventory; retains residual/broken/multiarch rows. | Native evidence owner adds source name/version, exact status provenance and optional sidecars. Distro/release/channel and compatible comparator are required for authoritative distro matching. No automatic APT refresh. |
| Darwin Homebrew formula | Implemented direct receipt-backed per-prefix/per-keg inventory. | Prefer native occurrence over Syft formula text. Add separately authorized exact-keg SBOM/source/patch/build evidence. Conditional CPE and future Homebrew OSV assessments remain separate. |
| Darwin Homebrew cask | Implemented installed metadata, optional version/architecture. | Keep inventory; label native advisory coverage unsupported. Apple bundle/build evidence can add product candidates, not cask-complete matching. `latest` is unmatchable without independent concrete evidence. |
| Linux/WSL Homebrew | Not an implemented default Broker provider. | Do not inherit Darwin support. Require native provider acceptance and independent target/receipt/platform fixtures before advertising collection or Homebrew-native assessment. |
| Alpine APK | No current Broker provider. | Native evidence owner owns flat-file/native-format collection. Preserve origin and tool/database format distinction; v2/v3 tool versions are not package format versions. Worker/imported manifests can carry APK evidence before host collection exists. |
| RPM, ALPM | No current Broker provider. | Native evidence owner supplies versioned DB adapters and scope. RPM EVR/sourceRPM/module/arch and ALPM base/native version matter; a Syft parser alone does not establish a native provider or authoritative advisory coverage. |
| Portage, Nix, Snap, opkg | No current Broker provider. | Phase 6 explicit static/imported-source adapters; native collectors remain separate owners. No generic Debian identity for opkg, Nix evaluation or claim that build inputs are runtime dependencies. |
| Windows | No current native package inventory claim. | Supplied SBOM or explicitly selected readable artifact only after worker/native path acceptance. MSI/WinGet collection belongs to package-evidence work, not a fake cross-platform dpkg provider. |
| Language projects/environments | No current broad project/runtime package collection. | Optional selected-root static adapters distinguish declarations, resolved locks, installed environments and binary-embedded components. Never execute language/build configuration. |
| OCI/image/archive | No current package source capability. | Explicit artifact digest/platform/layer scope and bounded archive worker. Runtime socket and registry acquisition are distinct capabilities, not implicit local file access. |

Syft research accounts for 67 named catalogers across 37 families and 55 granular inventory features. These are discovery capabilities, not 55 vulnerability-covered ecosystems. The worker advertises tested cataloger IDs, parser versions and source kinds, not a blanket “supports Syft” flag. Deprecated catalogers are not enabled as duplicate defaults.

### 7.2 Distro, source and backport rules

Keep installed binary name/version, native source package/version and advisory affected identity separate. Indirect source matching must point back to the installed occurrence. Debian `Source`, `Built-Using` and `Static-Built-Using` relationships have different meanings; Alpine `origin` is source package, not repository origin. RPM sourceRPM is not the installed binary version.

Use exact vendor/release/security channel when available. Parent-distro mapping through `ID_LIKE` or an override must be recorded as an assumption. Do not infer extended-support entitlement from an OS name, and do not silently downgrade an EOL/unsupported feed to upstream CPE matching.

Prefer a correct authoritative vendor fixed/unaffected assertion over an upstream-only vulnerable range for the same native occurrence. Preserve both records and reconciliation reasoning. A backported native release can be fixed while its upstream version appears old. Do not convert upstream fixed versions into installable distro targets.

Debian epoch/tilde/revision, APK suffix/revision, RPM EVR and other ecosystem orderings require the named comparator and configuration. Comparison failure is unknown, not lexical or SemVer fallback. Grype's inspected dpkg epoch strategy differs from RPM; store actual strategy. Source/binary rebuild suffixes and architecture may alter applicability.

Alpine secfix records do not enumerate every unfixed disclosure. Preserve direct/origin distro results, rejected/unaffected evidence and any NVD/CPE fallback independently. Current APK matcher can supplement feed silence with NVD and strips upstream-only fixed versions when distro context exists. That behavior is pinned-matcher evidence, not a promise of complete Alpine coverage.

### 7.3 Independent Homebrew assessment paths

**Path A: Grype conditional CPE/NVD.** Preserve canonical `pkg:brew`, native occurrence and any original Syft type. A formula parser reads recipe text, not receipts, casks, patches or full dependencies. A tap recipe is declared source evidence, not proof of installation. Current Syft formula scalar parsing cannot replace exact receipt-backed facts.

A CPE result requires usable CPE evidence and an enabled compatible match path. Missing-CPE generation is explicit, never silently enabled for an imported SBOM. Label each result `conditional_cpe`, with candidate origin, compared upstream version and unresolved native revision/patch/build conditions. A result cannot claim native Homebrew fixed revision, cask coverage or exact available upgrade. No findings with no matchable CPE is unassessed, not clean.

**Path B: Homebrew reviewed CC0 OSV data.** Create a distinct provider namespace and immutable feed generation. Ingest the reviewed formula index and source records with schema, capture time, native formula identity, OSV ID, original ranges and source digest. Preserve patch-resolves generation, reviewed matched candidates and direct contributed advisory provenance. Preserve `range_state`, patch URLs/apply evidence, resource/resource_purl and upstream applicability evidence. Review current contribution/index/filter evidence rather than treating the stale patch-only README as current coverage. Make no unsupported claim about OSV.dev aggregation.

This provider is not Grype's Homebrew matcher. The inspected Grype provider/transformer registry does not establish ingestion of these records, and its version dispatch has no Homebrew comparator. A future Grype release must independently pass the same provider/comparator fixtures before that conclusion changes.

Enable native Homebrew findings only after all gates below pass:

| Gate | Required proof and failure behavior |
| --- | --- |
| Feed identity/terms | CC0 source generation and reviewed-record inclusion rules are pinned. Unknown source/range strategy remains unsupported; feed presence alone is insufficient. |
| Native version comparator | Original, independently implemented/versioned comparison agrees with official Homebrew semantics for supported concrete `Version`/`PkgVersion`, integer `_N` revision and relevant `version_scheme`. Never treat `_N` as a SemVer prerelease. HEAD, SCM, malformed or unproven version forms remain unassessed. No Ruby execution or unsupported external native library is presumed. |
| Installed subject | Bind exact host/prefix/rack/keg/raw version and receipt/source revision. Current remote recipe cannot describe an older installed keg. Missing installed-source identity remains a coverage gap. |
| Formula/tap/platform | Match exact formula/source and tested platform scope. Do not map distro product names or same-name third-party taps by basename. Unknown/untrusted/custom taps remain explicit. |
| Patch/resource applicability | Preserve whether fix applies to installed source, bundled versus system library, build options and recorded resources. Resource changes without revision bumps and conflicting upstream ranges keep applicability unknown unless stronger exact evidence resolves them. |
| Native boundary/fix | Retain reviewed affected/fixed boundary, raw version plus revision and provenance. A fix record does not prove a current catalogue candidate exists or is installable. |
| Cask/custom-build exclusions | Casks, non-default builds, absent per-keg SBOM and unsupported sources retain checked/skipped/complete-style coverage distinctions. No cask completeness is claimed. |

Official `brew vulns` documentation is reference semantics, not current Broker execution authority. It covers formulae, dependency/Brewfile scope, patch-resolved findings and coverage such as checked, complete, skipped formulae, outdated-without-SBOM and unscanned formulae. This plan does not run it or add it as a fallback. A future structured native assessment adapter requires its own versioned execution/authority review and cannot erase its skips because exit status was zero.

**Unresolved matcher support:** no native Homebrew feed/comparator support is established for the inspected Grype. Independent Homebrew OSV comparison remains unadvertised until native comparator and installed-source gates pass. Casks, custom builds, unsupported ecosystems, incomplete vendor channels and unproven artifact-format versions remain explicitly unsupported or partial. These are release blockers for those capabilities, not reasons to invent compatibility shims.

Research: `SEC.PKG.MATCH_DISTRO`, `MATCH_NATIVE_VERSION`, `MATCH_ALPINE`, `MATCH_BREW_CPE`, `MATCH_BREW_OSV`, `MATCH_UNKNOWN_VERSION`, `MATCH_EOL_CHANNEL`, `MATCH_ALIAS`, `MATCH_FIX`; `PKG.NATIVE.MODEL.VERSION`, `PKG.NATIVE.APT.SOURCE`, `PKG.NATIVE.APK.SOURCE`, `PKG.BREW.005`, `.054`, `.098`.

## 8. Authority, bounded sources and hostile inputs

### 8.1 Distinct grants

Assessment is read-only with respect to installed software, but can disclose content and consume substantial resources. Native user privilege and application authority remain separate.

| Proposed authority | Allowed target/effect | Not implied |
| --- | --- | --- |
| Inventory evidence read | Existing package scope, selected evidence fields and native sidecars explicitly supported by that provider. | Arbitrary root traversal, payload content, integrity hashing or network. |
| Selected artifact content | Held root generation plus exact native relative path/object or approved immutable artifact handle; explicit byte limit. | Following links outside root, executing content, reading all nearby files or upload. |
| Bounded root cataloguing | Named selected project/offline mounted root, exclusions/mount policy, static cataloger allowlist and all quotas. Reject an all-host live-root or implicit home target. | Crossing ungranted bind/network mounts, `/proc`/`/sys`/devices, ambient cwd/HOME or recursive permissions from directory listing alone. |
| Local assessment execution | Approved worker digest/version, input manifest/source, read-only DB generation, configuration, limits, lease and owner. | Package mutation, source refresh, arbitrary executable/arguments or inheritance of frontend permissions. |
| Runtime image access | Exact socket/storage provider and selected digest/platform, separately approved by privilege and policy. | Container lifecycle operations, unrelated image enumeration or pull. Runtime socket access can be root-equivalent. |
| Artifact acquisition | Separate fleet/artifact-owner allowlisted registry/digest/platform, credential handle and transfer budget. Endpoint receives a verified local artifact only when explicitly authorized. | Inventory upload, missing-image auto-pull, host credential helpers or registry scanning. |
| DB input read/staging | Selected preseeded local generation, schema/trust validation and bounded private hydration scratch. | Endpoint feed refresh, activation of a fleet cache or long-term central feed retention. |
| Report export | Caller-approved destination/projection, bounded local file output and retention. | Source attachment inclusion, overwrite of unrelated files, remote publication or cloud upload. |

No SDK or remote profile gains a default root. Local Console convenience defaults are not assessment grants. Worker admission checks authenticated actor, root generation, subject revision/digest, native permissions and capability again immediately before opening work. Expired or changed inputs require a new preview; neither UI confirmation nor purl text grants authority.

### 8.2 Source behavior

- **Supplied document:** parse the bounded reader/local file only. Do not inspect referenced paths, fetch external documents or attach host identity automatically. Literal purl/CPE lists are assertions/queries, not installed observations.
- **Selected regular file:** hold no-follow native object evidence, reject special files/reparse escapes and detect mutation before/after reading. Report a weak/inconsistent read if immutable bytes cannot be established.
- **Selected directory/offline root:** enumerate beneath held root with exact native name encoding. Exclude virtual/special files and network mounts by default. Retain requested/visited/unreadable/excluded boundaries. A parser can request only content authorized by this job.
- **Archive:** process virtual coordinates or private extraction, never arbitrary filesystem paths from entries. Reject absolute/parent-traversal entries, escaping links, devices and executable extraction behavior. No permission/owner restoration. Keep archive names as data, including nested separators; do not split arbitrary native filenames on `!/`.
- **Image:** pin digest and explicit platform, OS and architecture. Do not default an unspecified multiarch image silently to the host or upstream's documented linux/amd64 default. Distinguish squashed runtime-visible, all-layers historical and deep-squashed scopes. Hidden/deleted components stay historical.
- **Runtime/registry:** remain unavailable unless separately enabled and natively accepted. Acquisition never follows ambient Docker/Podman configuration, SSH agents or credential helpers. Image labels/config/history are sensitive opt-in attachments.

### 8.3 Hostile document and parser policy

Bound compressed input, expanded bytes, file count, per-entry bytes, depth, expansion ratio, CPU, elapsed work, RSS where enforceable, scratch and output independently. General nested archive depth defaults to zero; Java nesting has a separate explicit policy and aggregate quotas. Never inherit Syft's 2 GB memory/100 GB disk archive policy as a Broker default. An unexpanded/encrypted/unsupported archive contributes a coverage gap.

Disable XML external entities, DTD expansion and external schema loading. Use vendored allowlisted JSON-LD contexts and schemas; do not dereference imported URLs, attestations, certificates, package download links or SPDX document references. Bound JSON/XML nesting, tokens, string length, IDs, duplicate-ID diagnostics, components, relationships, unresolved references and extension attachments. Parse serialized language metadata without object construction or code execution. Never evaluate Ruby/gemspecs, Python setup scripts, Lua, Prolog, `Package.swift`, Nix or build configuration.

Reject a structurally unsafe/oversized document with a typed error. A supported document with unsupported fields produces explicit loss/coverage diagnostics, not invented defaults. Preserve unknown source fields only within configured attachment quotas. Render untrusted names/URLs/text safely in terminal, HTML, JSON and CSV; guard report paths and spreadsheet-formula injection.

## 9. Optional job and transport contract

Proposed operations are capability discovery, plan preview, start, cancel, job status/events and paged immutable result retrieval. These are typed operations, not command strings and not additions to `packages` filtering or mutation behavior.

A preview binds actor/endpoint, source and revisions/digests, catalogers/source kinds, enrichment, DB generation/trust/freshness, VEX/policy, network denial, numeric limits/enforcement, output projection, expiry and worker identity. Any change requires a new plan digest. Starting requires exact approval and successful revalidation. Native busy/permission/policy/unsupported/resource failures remain distinct.

Use job states `accepted`, `queued`, `running`, `finalizing`, `completed`, `partial`, `failed`, `cancelled`, `deadline_exceeded` and `resource_exhausted`, with stages such as cataloguing, matching and finalizing. Track cancel requested/acknowledged/worker stopped separately. Record one terminal outcome and manifest or explicit result-unavailable reason. Do not translate finding count into operational failure or successful exit into complete coverage.

Idempotency binds actor, Broker instance, plan digest and all material inputs. Repeated keys with identical inputs return the same live/retained job; changed inputs are rejected. After retention expiry, return expired rather than starting work. After Broker loss, no durable job guarantee is invented; report unavailable/unknown result and require a new explicit request. This read-only workload still must not retry expensive work silently.

Default lifetime is the approved session lease/deadline. Disconnect cancels work unless a separately negotiated bounded detached-job capability exists. Durable scheduling is fleet-owned. A reconnect to a surviving instance resumes or fetches the current job; it does not restart a scan.

Cancellation stops admission and new reads, propagates cancellation, then terminates only the approved worker/process group after bounded grace. Drain bounded ordered diagnostics, preserve partial coverage and clean owned scratch. Hold resource charges until the worker/native call actually stops; returning from a cancelled request does not free an uncancellable native operation's slot. If termination/cleanup cannot be proved, report it explicitly. Do not kill another scanner or package manager.

Job epoch and monotonic sequence qualify events. Preserve every assigned semantic event in order; do not silently coalesce or drop findings, transitions or diagnostics. Sampled progress counters may be emitted at a declared cadence before sequence assignment. Replay deduplicates exact events and reports explicit gap/reset on bounded-history loss. A gap requires current job/manifest reconstruction. It never implies a skipped stage succeeded.

Keep v1's byte credit, eight outstanding payload-frame limit, reserved control capacity and `RecvBatch` ordering. Findings/evidence are paged outside shared telemetry snapshots; events carry bounded references/counters, not source bytes or transcripts. Slow subscribers must not block cancellation/control traffic or cause unbounded per-result queues.

Additive protobuf messages/fields can remain on wire v1 only with explicit capability/API negotiation. New operation/result variants require upgraded peers; old decoders discard unknown fields and may reject enum/operation values. SDK must fail `UNSUPPORTED`/`INCOMPATIBLE_VERSION`, not accept an empty old-peer response as a no-findings assessment. New frame types, flags, fragmentation or altered flow-control semantics would require a separately negotiated wire version and are not proposed here.

Use opaque cursors bound to assessment/manifest digest, page kind, projection/filter and stable ordering. Results remain immutable until declared expiry. Suggested page ceiling is 128 entities and 256 KiB encoded, reduced to negotiated frame/window limits. A single over-limit entity becomes a bounded diagnostic/attachment reference or explicit resource error, not silent truncation. Page exhaustion and unknown total count remain distinct. SDK iterators stream pages and preserve immutable ownership; they do not clone entire manifests per event.

Research: `SEC.PKG.PLUGIN_BOUNDARY`, `SCAN_PLAN`, `SCAN_START`, `SCAN_EVENTS`, `SCAN_CANCEL`, `SCAN_LIMITS`, `SCAN_OFFLINE`, `SNAPSHOT`.

## 10. Resource, cache, retention and privacy gates

### 10.1 Bounded work, not performance promises

Scanning is disabled until an operator-approved policy supplies every relevant numeric limit and the platform advertises enforceability. The following is a proposed **acceptance workload envelope**, not measured production capacity or a guarantee that Grype/Syft fits it:

| Work dimension | Initial acceptance envelope / required behavior |
| --- | --- |
| Endpoint admission | One running worker and one queued job per endpoint; per-actor and global byte/work admission also bounded. No worker per package. |
| Documents | Up to 64 MiB input, 100,000 components and 250,000 relationships; 16 KiB common string ceiling, explicit smaller ID/URL bounds and aggregate extension cap. Fixtures test exact boundary and boundary+1. |
| Selected-root fixture | Up to 10,000 regular files and 256 MiB content reads; bounded depth, handles and directory entries. Enumerating does not authorize content reads. |
| Archives | General nested depth zero by default; explicit test profile permits depth three, 512 MiB aggregate expanded data, 100:1 expansion ratio and 1 GiB scratch cap. Lower cap wins; Java/general expansion shares aggregate accounting. |
| Worker lifecycle | 120-second wall deadline and five-second stop grace in the acceptance profile; CPU quota, read I/O and result bytes are separately set and measured. Operators may approve a different measured profile, never an implicit unlimited fallback. |
| Memory enforcement | Test a 1 GiB worker-memory policy where enforceable and declare OS mechanism/coverage. Darwin or another backend must report best-effort monitoring when no strict RSS control is established; reject a plan requiring an unavailable hard cap. |
| DB use | Declare DB file/mapping/input sizes, schema/hydration cost and cache settings independently from source quotas. A DB that cannot fit approved memory/disk policy fails preflight. Do not claim upstream DB-build cache size is scanner RSS. |
| Results and retention | Cap entity count, encoded bytes, event history, attachments and per-actor retention separately. Initial completed-result lease is at most 15 minutes within the transient session and approved aggregate storage budget; expiry is explicit. No durable history by default. |

Actual production maxima require cold/warm measurements on declared host architectures and realistic datasets. Measure native collector overhead separately from worker startup, DB hydration/load, matching, root reads, archives, cancellation and slow-subscriber drain. Record scope/cardinality, source bytes, DB sizes/revisions, cache state, OS/architecture, peak RSS, CPU, I/O, scratch, output, duration and coverage. If the envelope fails, reduce advertised capability or approve a newly measured policy; never hide clipping or relax a hard limit.

The existing [Darwin performance evidence](../evidence/local-darwin-performance.json) attributes allocation cost to SDK snapshot reconstruction in its specific workload. It is not a scanner benchmark, Console FPS result or evidence of a Syft/Grype speedup. This plan makes no scanner throughput, latency or memory claim.

### 10.2 Data/cache lifecycle

Fleet owner maintains content-addressed immutable feed/DB generations. Stage with quotas; validate schema, content digest, per-feed status/terms and required publisher/distribution trust; hydrate/index in private staging; atomically activate; pin while jobs read; evict only unpinned generations. Rollback changes cache activation only. It does not reverse packages or rewrite old assessments.

Upstream TLS plus checksum is not signature verification. Record expected origin, digest acquisition/trust basis, signer and verified mechanism separately. If policy requires a verified signed distribution envelope and none is available, reject promotion. Do not imply Grype's inspected client enforces detached signatures. A distribution service can sign its own validated generation, explicitly identifying that signer and validation policy rather than claiming every upstream feed signed its contents.

Endpoint Broker consumes a selected preseeded read-only generation or a bounded session-private staged copy. It does not poll public feeds, run Vunnel/grype-db builds or retain a fleet cache. Grype may hydrate metadata; complete that work before exposing a supposedly immutable read-only generation. Cache/config changes cannot alter an active job's pinned inputs.

Reuse a completed inventory manifest for DB-only rematching. Cache assessment results by inventory/source, worker/matcher/configuration, DB, VEX, policy and projection digests within the same authority/tenant context. Do not key only by purl or reuse one architecture/distro result across another. Digest-based reuse must preserve each occurrence's observation age and permissions. No cross-tenant cache-hit oracle or unauthorized source attachment sharing.

Freshness changes mark results stale or invalidate their eligibility for a caller policy. They do not start a filesystem scan. Source change, grant/root generation change, provider revision change or evidence expiry invalidates the relevant local join. A weak native revision is only a hint; content-sensitive reuse requires observed content evidence or explicit weak-cache status.

### 10.3 Offline and privacy defaults

Offline mode disables database and application update checks, registry/runtime fallback, remote Maven/npm/PyPI enrichment, telemetry and credential helpers. A test must prove no network attempt, not merely successful operation without connectivity. Public advisory downloads can happen in the separately authorized data service without sending installed names; Broker never performs online per-package queries or report upload.

The worker receives a minimal controlled environment and explicit roots/handles, not ambient HOME, user tool configs, proxy secrets, shell history, SSH agents or registry credentials. Do not dump environment, raw source URL userinfo, tokens, labels, image config, author emails, license text or stderr into diagnostics. Paths and private namespaces are sensitive even when no payload bytes are exported.

Keep document digests and typed provenance by default. Original bytes, source text and license evidence are opt-in bounded local attachments with explicit retention and export consent. Export projection, destination and byte cap appear in approval. Purge session scratch/results at lease end or shutdown and audit actual cleanup. Crash/power-loss cleanup is best effort; reconcile only provably owned stale directories on a later authorized session. Durable encrypted retention, tenancy and deletion belong to the fleet/caller owner.

### 10.4 Version and licensing release gates

| Layer | Required gate before shipping |
| --- | --- |
| Worker/tools | Pin actual Syft/Grype binary/build/dependency graph and schema support; verify integrity and approved provenance; review Apache-2.0 notices and distribution obligations. Inspected manifests use Go 1.26.8; Broker remains Go 1.27.4. Research pins are not automatically approved releases. |
| Feed data | Review each upstream dataset's redistribution/attribution/update terms independently from tool licensing. Homebrew advisory repository is [CC0-1.0](https://github.com/Homebrew/advisory-database/blob/677b16a7dc2d11a7ff1c521f82c73128796e0f90/LICENSE). Do not infer that every Grype DB input has identical terms. |
| Standards/adapters | Review library licenses separately from PURL/ECMA, SPDX, CycloneDX/ECMA and other specification/document terms. Preserve required notices and avoid copying specification assets unnecessarily. |
| Native adapters | Independently authored interface/format readers; no GPL/AGPL transplant or new native-linking waiver. Native package owners must gate any helper/library distribution separately. |
| Homebrew UX/reference | Official Homebrew BSD-2-Clause interfaces and public independent semantics may inform design. No BrewUI AGPL code/assets or Cork implementation/code-derived plan is reused. Author performance claims are not acceptance measurements. |

Research: `SEC.PKG.DB_STATUS`, `DB_REFRESH`, `DB_TRUST`, `DB_ATOMIC`, `DB_SERVICE`, `SCAN_PRIVACY`, `SCAN_LICENSE`.

## 11. SDK filters, exports and consumer behavior

### Portable filters

Define a versioned typed filter model shared by SDK, Console, IDE and fleet consumers. Supported fields include source/manifest/occurrence, lifecycle/native state, ecosystem, advisory provider/ID, raw/effective disposition, match method, fix kind/state, CVSS source/version/severity, EPSS date/threshold, KEV membership, assessment state, age and coverage reason. Do not add arbitrary expression execution or a regex engine as the common contract.

Use presence-aware comparisons and explicit `is_unknown`/`include_unknown` choices. A severity/fix filter cannot erase unknown scores or unassessed denominators. Native version/range filters require the advertised comparator; ordinary name sorting must never masquerade as version ordering. Cap predicates, values, output and evaluation work; a proposed initial maximum is 32 predicates with bounded conjunction/disjunction depth.

A query declares `complete_manifest` versus `loaded_pages` evaluation and returned/total-known counts. Named filters store display intent, owner and version, not a new assessment. Filtering cannot trigger collection, DB refresh, CPE generation, enrichment or policy suppression. Stable cursors bind manifest, normalized filter/projection and sort key; immutable tie-breaking uses occurrence, advisory-source ID and match ID.

### Export profiles

| Proposed profile | Contents and authority | Required diagnostics |
| --- | --- | --- |
| `inventory-minimal` | Components, exact occurrence/native state, source scope, manifest/provenance and coverage; no paths, author emails, raw config or original documents by default. | Omitted-sensitive-field projection and absence versus no assertion. |
| `inventory-evidence` | Explicitly selected evidence/relationship/path/hash/license attachments, within caller-approved local destination and byte cap. | Claimed versus observed, attachment omissions, native path encoding and conversion loss. |
| `assessment-audit` | Raw/reconciled/ignored/effective findings, match explanations, DB/provider ages/trust, VEX/policy decisions, coverage and all input digests. | Staleness, unsupported/unassessed items and exact filter/projection. Never export only visible rows as an unqualified complete assessment. |
| `standards-interchange` | Explicit Syft/SPDX/CycloneDX version/profile; optional separately selected VEX/provenance attachment. | Source/target versions, loss map, unsupported security profiles and standard-sidecar coverage. No claim of unchanged signatures after conversion. |
| `review-summary` | Bounded redacted JSON/CSV/human report, selected scope and counts, evidence links and separate remediation review references. | Display-filter scope, unknowns, report expiry and safe escaping. Not machine-authoritative replacement for manifests. |

SDK streams exports to a caller-owned writer. Writing a local report requires a separate destination/overwrite approval in the consumer; exporting never grants endpoint file-write authority or uploads content. Both Console and IDE show the same drill-down: occurrence → discovery/source → advisory/range → match/comparator → DB/source age → overlay → fix/candidate distinction.

Use explicit unavailable/permission/unsupported/stale/partial states instead of disabled buttons with no explanation. Runtime context panels label evidence strength and time. An EPSS/KEV prioritization view keeps unknown values visible and does not assert compromise. Fleet views retain offline/expired agents in the coverage denominator, owned by the fleet service rather than Broker snapshots.

Research: `SEC.PKG.RESULT_FILTER`, `RESULT_EXPORT`, `RESULT_COMPARE`, `FLEET_COVERAGE`, `RISK_CONTEXT`.

## 12. Package catalogue and transaction integration

The **package-evidence/native inventory owner** supplies installation/provider identities, native source version, dependency predicates, ownership claims and selected integrity observations. This plan consumes those types without defining a second package graph or silently broadening sidecar reads. Dependencies retain source, lifecycle and resolved/unresolved state; a Syft name-level edge is not a native solver result.

The **package-catalogue owner** supplies available release/candidate identity, origin/trust, metadata revision/age, architecture, pin/hold/entitlement context and native comparison evidence. An available version is not historical installed origin. A vulnerable package can be pinned, EOL or lack a compatible fixed candidate. Do not automatically refresh a catalogue when rendering a finding.

The **package-transaction owner** receives only a proposed review record: exact finding/assessment/occurrence references; native advisory fixed-boundary evidence; requested candidate or explicit no-candidate gap; source/catalogue revisions; comparator result; retained-keg/image/runtime caveats; and required post-operation verification. The record is not an executable action or grant.

That owner remains responsible for native solver plans, authority/privilege, approvals, target revalidation, locks, scripts/hooks, cancellation, uncertain outcomes and independent verification. This plan adds no command snippets, automatic upgrade, restart, cleanup, rollback or retry. Review records expire when relevant inventory, DB, advisory, source, candidate or policy evidence changes. A newer upstream version alone cannot satisfy native remediation verification.

After a separately approved transaction, request fresh native observation and explicit reassessment against pinned inputs. Compare causes rather than simply counting fewer rows. Removed metadata, an unlinked retained keg, hidden image layer or still-running old executable can require separate evidence. A package-owned path is not proof that a process uses that version, and a restarted process is not proof of exploitability elimination.

Cross-catalogue traceability: `PKG.NATIVE.MODEL.ENTITY`, `MODEL.VERSION`, `APT.SOURCE`, `APT.FILES`, `APT.CANDIDATE`, `APK.SOURCE`, `APK.FILES`, `APK.CANDIDATE`, `CORRELATION.SBOM`; `PKG.BREW.002`–`.006`, `.011`, `.012`, `.018`, `.054`, `.096`, `.098`; security `SEC.PKG.REMEDIATION_HANDOFF`, `MATCH_FIX`, `SNAPSHOT`, `OWNERSHIP`, `DEPENDENCY`.

## 13. Six phases and future acceptance

No acceptance check listed here was executed for this documentation task. Each phase is releasable only with truthful unsupported states for later capabilities; it must not advertise a stub as support. Performance numbers require actual measurement, and native runtime proof is distinct from cross-build success.

| Phase | Concrete deliverable and owner | Dependency and go/no-go acceptance |
| --- | --- | --- |
| **1 — Typed evidence and coverage** | Broker/native-evidence owners add bounded source/identity references; SDK defines immutable manifest, occurrence, evidence and coverage types. Preserve existing package behavior. | Review additive schema/negotiation and native provider coverage. Deterministic dpkg multiarch/residual/broken/source-version and Homebrew multi-prefix/retained-keg/cask fixtures preserve current identity and presence. Native Linux and Darwin collection remains command/network-free within current bounds; expensive sidecars remain opt-in. No scanner required. |
| **2 — SDK interchange and finding semantics** | Versioned minimal Syft JSON, SPDX 2.3 JSON/tag-value and CycloneDX 1.7 JSON/XML adapters; source-aware advisory/finding/overlay models; purl/CPE rules; portable filters/export/loss reports. | Round trips preserve unknowns, document scope and coverage. Fixtures prove canonical brew identity, duplicate document IDs, missing versions, malformed/hostile documents and loss reporting. No filesystem/network fill-in. SPDX 3/SWID and richer security-profile support stay explicitly unadvertised until phase 6 gates. |
| **3 — Isolated offline assessment** | Optional fixed worker, native manifest/local-SBOM matching, pinned local DB, capability/plan/job/events/pages/cancellation and raw/ignored results. Ship Grype support only for fixture-verified ecosystem/DB/comparator combinations. | Prove offline denial, DB trust/staleness states, distro backport/source-indirect results, conditional brew CPE, unsupported/no-findings distinctions, exact ordered slow-consumer delivery and worker termination. Measure startup/load/rematch against the acceptance envelope. Core Broker does not acquire mandatory scanner dependencies. |
| **4 — Explicit bounded cataloguing** | Optional Syft/static worker for selected files/projects/environments, bounded archives and local immutable OCI artifacts; targeted hash/evidence joins. Native source collection remains with its existing owners. | Prove root/content separation, mutation/link/mount races, hostile archive quotas, layer/platform distinctions and selected language/source-versus-binary fixtures. Real Darwin/Linux worker acceptance; Windows readable-artifact capability requires independent Windows acceptance. No live all-host target or implicit runtime/registry access. |
| **5 — External advisory service and Homebrew native gate** | Separate fleet/data owner stages/publishes immutable per-feed generations and risk datasets; trusted VEX/provenance policy; independent reviewed Homebrew OSV provider/comparator; approved external artifact acquisition. SDK exposes feed ages/comparisons and remediation review handoff. | Prove per-feed terms/trust/freshness, staging/pin/rollback, no inventory upload, multi-tenant isolation and feed-only rematch. Homebrew native support remains disabled until `_N`/version_scheme, exact installed source, patch/resource, tap/platform and custom-build exclusion fixtures pass. Fleet outage cannot mark endpoints clean. |
| **6 — Specialized profiles and complete native release gates** | Explicit SPDX 3.0.1 profile preservation, SWID, specialized P2 static adapters, optional Go symbols, deeper provenance and shared Console/IDE evidence views. | Each adapter must have source/version/authority/resource fixtures and a measured use case. Validate security-profile round trips, runtime-evidence limits and every ledger row's acceptance. Publish exact supported matrices, native evidence and exclusions. No universal reachability or ecosystem claim. |

Phase 5 Homebrew feed work can proceed in isolation after phase 2's evidence model, but enabling endpoint-native findings still depends on phase 3's job/trust boundary and phase 1's exact native source evidence. New native APK/RPM/ALPM/etc. collectors are package-evidence work, not silently delivered by phase 4's scanner. They must complete their own native acceptance before a host capability changes.

### Acceptance suites to design during implementation

Use deterministic offline public/synthetic fixtures with fixed bytes, timestamps, tool/schema versions, manifests, DB generations and expected semantic results. Build minimal test advisory/DB datasets from licensed fixtures rather than live feeds. No fixture contacts package registries, OSV/NVD or a real package manager. Native comparator oracle results must be captured through separately approved official/native contract tests; this plan grants no command execution.

| Acceptance ID | Future proof required |
| --- | --- |
| **A1 Identity/state** | dpkg epochs, tilde, multiarch, residual/broken states, differing source/binary versions and rebuild suffixes; multiple Homebrew prefixes/kegs, formula/cask name collision, `%40`, optional tap/arch, cask `latest`, missing version and same-version lifetime uncertainty. No identity collapse. |
| **A2 Evidence/graph** | Claimed MD5 versus observed SHA256, missing/changed/unreadable files, duplicate owners, exact archive coordinates, original dependency alternatives/markers and declaration/resolution/installation distinctions. Runtime association needs qualified process/object/time evidence. |
| **A3 Format/parser** | Exact adapter version/direction/profile matrix; Syft brew/homebrew import discrepancy; SPDX `NONE`/`NOASSERTION`, external refs and Security-profile loss; CycloneDX compositions/VEX; duplicate IDs, unknown fields, schema/nesting/count limits, XML entities and remote contexts denied. |
| **A4 Matching truth** | Distro-backport fixed versus upstream CPE vulnerable; source-indirect match; APK origin/secfix silence/rejection; RPM EVR/module context; CPE collisions/missing candidates; wrong distro override/EOL/entitlement; malformed/unknown version; advisory alias/range conflict and withdrawal. Unsupported comparison is unknown. |
| **A5 Homebrew native** | Reviewed OSV provider inclusion/exclusion, comparable versus missing range_state, `_N` ordering, supported native version_scheme, exact installed-source versus current recipe, formula patches, bundled/system libraries, changed resource without revision, custom tap/build/cask gaps and concrete fixed native boundary. Separate CPE/native assessments cannot masquerade as one. |
| **A6 Overlays/risk** | Wrong/untrusted issuer or product/build, invalid status/justification, superseded/conflicting VEX, expiry and unrelated subcomponent; raw/ignored retention. CVSS multi-source/version vectors, missing EPSS, dated model/probability and KEV snapshot evidence remain independent. |
| **A7 Job/transport** | Duplicate/changed idempotency inputs, revalidation failure, queued/running/finalizing cancel, lease/disconnect/deadline, uncancellable work charge, hard-cap unavailable, killed worker and cleanup failure. Exact event order/replay/gap/reset under slow subscribers; eight-frame/byte-credit bounds and control progress remain intact. |
| **A8 Sources/quotas** | No-follow root/reparse/link/bind-mount escape, source mutation, devices/FIFOs, archive traversal/bomb/nesting/ratio/file-count and scratch caps, encrypted/unknown artifact gaps; OCI multiarch/layer-hidden cases and explicit runtime/registry refusal. No hostile target executes code. |
| **A9 DB/offline/trust** | Missing/stale/corrupt/schema-incompatible DB; fresh build with stale provider; wrong digest/signature/trust root; unsigned-but-checksum-valid data; private hydration, atomic activation/rollback and pinned readers. Prove no update/enrichment/network attempt in offline mode. |
| **A10 Privacy/export** | No ambient config/credentials/HOME/secret reads; field projection and attachment consent; terminal/HTML/CSV escaping, native path round trip, report overwrite/destination enforcement, quotas, retention expiry, tenant isolation and owned cleanup. No raw documents/transcripts enter telemetry/history. |
| **A11 Native/performance** | Actual Linux dpkg and Darwin Homebrew scenarios, accepted Alpine/native future providers separately, and Windows artifact worker only when implemented. Measure cold/warm collection/catalogue/match/cancel/backpressure by architecture and workload. Verify telemetry responsiveness within a measured agreed budget, not a fabricated scanner benchmark. |
| **A12 Compare/handoff/fleet** | Feed-only change without recataloguing; inventory/source/candidate/DB/matcher/VEX/policy cause attribution; offline agent and retained-running-code caveats; expired review records; no automatic transaction or remediation closure from disappearance alone. |

## 14. Exhaustive security feature ledger

Every ID below corresponds to one of the 123 records in [the completed security JSONL](../research/sbom-vulnerability-integration.jsonl). The record's pinned sources establish reference behavior; sections above specify proposed integration. The owner column names who must supply the feature, not a claim that it exists. All rows inherit explicit authority, provenance, pagination/resource, privacy and capability gates in sections 4–11. Acceptance IDs refer to the future suites above.

### Evidence and identity — 10 IDs

| Research ID | Proposed disposition and data/identity boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.IDENTITY` | Separate installation reference, component coordinate and manifest-bound occurrence. | Broker + SDK; 1; A1. |
| `SEC.PKG.EVIDENCE` | Collector/build/configuration, source digest and primary/supporting coordinates in typed evidence pages. | Broker + SDK; 1; A2. |
| `SEC.PKG.DISTRIBUTION` | Preserve detected distro/release/channel and explicit override/entitlement evidence. | Native evidence + SDK; 1; A4. |
| `SEC.PKG.COVERAGE` | Five independent coverage dimensions and per-component assessment discriminant. | Broker + SDK; 1–3; A4, A7. |
| `SEC.PKG.DECLARED` | Lifecycle distinguishes declaration, resolution, installed, bundled, on-disk and observed-running evidence. | SDK + worker; 1, 4; A2. |
| `SEC.PKG.OWNERSHIP` | Native ownership sidecar claims, declared digest/config flags and overlap edges; no implicit payload reads. | Package-evidence owner; 1 integration; A2. |
| `SEC.PKG.INTEGRITY` | Explicit selected-content observation linked to claim; separate algorithms and read consistency. | Package-evidence owner + worker; 4; A2, A8. |
| `SEC.PKG.DEPENDENCY` | Original native requirements and separately typed derived/contained/evidenced relationships. | Package-evidence owner + SDK; 1–2; A2. |
| `SEC.PKG.LICENSE` | Declared expressions versus observed license text/source; bounded opt-in attachment. | Native evidence + SDK; 2, 4; A2, A10. |
| `SEC.PKG.SNAPSHOT` | Immutable paged manifest over a declared observation window; content-aware diffs with weak-native consistency retained. | Broker + SDK; 1–2; A1, A12. |

### Native, language and artifact inventory — 55 IDs

Native installed-provider implementation belongs to the package-evidence owner. This plan supplies security consumption and optional static worker adapters. `N` below denotes a native-provider prerequisite, not delivery of that collector by this plan. `W` denotes the isolated selected-source worker. Unsupported feed/comparator coverage always remains visible.

| Research ID | Proposed fields, evidence and coverage boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.DPKG` | Preserve status triplet, binary/source raw versions, arch and selected sidecar predicates/file claims. Status fragments remain a declared collection gap until native owner supports them. | N + SDK; 1; A1, A2, A4. |
| `SEC.PKG.DEB_ARCHIVE` | Selected `.deb` control/license/file claims and archive digest; never installation. | W; 4; A2, A8. |
| `SEC.PKG.APK` | Origin/version/arch, dependencies/provides, aports/build/checksum and file mode/digest claims; database format gated. | N + SDK, W imported/offline roots; 1 integration, 4 collection adapter; A2, A4, A11. |
| `SEC.PKG.RPM_DB` | EVR/sourceRPM/arch/vendor/module, provides/requires and file/signature metadata. Signature header is not verification. | N; 1 contract, native-owner delivery; A2, A4, A11. |
| `SEC.PKG.RPM_ARCHIVE` | Selected RPM header/sourceRPM/payload claims with content digest; no install or script execution. | W; 4; A2, A8. |
| `SEC.PKG.ALPM` | Base/native version/arch/reason/validation and backup/mtree/file claims. Native ordering and feed support are separate gates. | N; 1 contract, native-owner delivery; A2, A4, A11. |
| `SEC.PKG.PORTAGE` | Selected CONTENTS/license/size/MD5 claims; native package/feed support remains independently gated. | N or W; 6; A2, A8. |
| `SEC.PKG.NIX` | Store output/hash/derivation system and typed input/output/source relations; no evaluation or runtime inference. | N or W; 6; A2, A8. |
| `SEC.PKG.BREW_FORMULA` | Exact receipt/keg/prefix/version/revision primary; formula text separately sourced and never replacement installation proof. | N + SDK; 1; A1, A5. |
| `SEC.PKG.BREW_CASK` | Stable native token occurrence with optional receipt/version/arch, inventory retained despite native advisory gap. | N + SDK; 1; A1, A5. |
| `SEC.PKG.APPLE_BUNDLE` | Bundle ID, short/build versions, executable and platform/SDK metadata; no Apple/cask patch-completeness claim. | W; 4; A1, A2. |
| `SEC.PKG.SNAP` | Selected manifest/base identity and embedded dpkg assertions; not live snapd management. | W; 6; A2, A8. |
| `SEC.PKG.OPKG` | opkg/ipkg status/control and `.ipk` metadata with actual distro/ecosystem; no fabricated Debian purl. | N or W; 6; A1, A4. |
| `SEC.PKG.BITNAMI` | Vendor component JSON/embedded SPDX assertion, document digest and contained identity. | W + SDK; 6; A2, A3. |
| `SEC.PKG.BINARY` | Finite known product signatures/version resources with candidate origin; unknown binaries remain denominator entries. | W; 4; A2, A4. |
| `SEC.PKG.EXECUTABLE` | ELF/Mach-O/PE/build ID/imports/hardening evidence without execution or loaded-path inference. | W; 4; A2, A8. |
| `SEC.PKG.KERNEL` | On-disk image/module version/build/arch/vermagic/license; running kernel is a separate occurrence. | W; 6; A2. |
| `SEC.PKG.GGUF` | Selected model header/version/architecture/quantization/count/hash only; no tensor authentication or general vulnerability coverage. | W; 6; A2, A8. |
| `SEC.PKG.SAFETENSORS` | Header/shard/precision/count and companion-metadata evidence; no model execution or safety verdict. | W; 6; A2, A8. |
| `SEC.PKG.CONAN` | Lock/declaration refs, recipe/package revisions, package IDs and unresolved dependency roles. | W; 6; A2. |
| `SEC.PKG.VCPKG` | Manifest/features/requirements with registry/triplet evidence when supplied; not a resolved installed graph. | W; 6; A2. |
| `SEC.PKG.CONDA` | Environment build/channel/subdir/arch, package/file hashes, dependencies and link-source claims; CPE fallback is not native feed coverage. | W; 4; A2, A4. |
| `SEC.PKG.DART` | Pub declarations versus lock resolutions, hosted/VCS origin and SDK/platform conditions. | W; 6; A2. |
| `SEC.PKG.ELIXIR` | Hex lock identity/package hash and declared edges without evaluating Elixir. | W; 6; A2, A8. |
| `SEC.PKG.ERLANG` | OTP application versus Rebar/Hex resolution identity and dependency evidence. | W; 6; A2. |
| `SEC.PKG.GITHUB_ACTIONS` | Workflow/action `uses` tag/SHA/path as build declarations, not executed workflow or installed software. | W; 4; A2, A8. |
| `SEC.PKG.GO_BINARY` | Embedded module/compiler/GOOS/GOARCH/build/h1 evidence; optional symbols separately selected. | W; 4; A2, A6. |
| `SEC.PKG.GO_SOURCE` | `go.mod`/`go.sum`, replacements/constraints/h1 and supplied build context; not compiled binary inventory. | W; 4; A2. |
| `SEC.PKG.HASKELL` | Cabal/Stack static lock/declaration/snapshot URL/hash evidence with unresolved contexts. | W; 6; A2. |
| `SEC.PKG.JAVA_ARCHIVE` | JAR/WAR/EAR Maven/manifest/POM/hash and exact nesting/containment; shared archive quotas. | W; 4; A2, A8. |
| `SEC.PKG.JAVA_DECLARED` | POM/parent/scope and Gradle lock declaration/resolution identity; no build evaluation. | W; 4; A2, A8. |
| `SEC.PKG.JVM` | Runtime/vendor/full version/module/target evidence; source/build repositories are provenance, not runtime dependencies. | W; 4; A2, A4. |
| `SEC.PKG.GRAALVM` | Supported native-image embedded metadata only; absent metadata remains unassessed. | W; 6; A2, A4. |
| `SEC.PKG.JS_INSTALLED` | Selected installed package metadata, version/private/license/source; nearby files are not automatically owned. | W; 4; A2, A10. |
| `SEC.PKG.JS_LOCK` | npm/Yarn/pnpm/Bun/Deno resolved identity, URL/SRI and dev/optional/peer/platform roles where supplied. | W; 4; A2, A8. |
| `SEC.PKG.LUA` | Static rockspec package/source/license/requirements; no Lua evaluation. | W; 6; A2, A8. |
| `SEC.PKG.DOTNET_BINARY` | deps.json+PE package/project/hashPath/assembly/product evidence; assembly version is not always NuGet version. | W; 4; A2, A4. |
| `SEC.PKG.DOTNET_LOCK` | NuGet resolved/direct/transitive/project identities and content hashes. | W; 4; A2. |
| `SEC.PKG.OCAML` | Static opam name/version/license/source/checksum and dependency constraints. | W; 6; A2, A8. |
| `SEC.PKG.PERL` | Installed distribution/PAUSE/module-version/file claims; distribution and module identity remain separate. | W; 6; A2. |
| `SEC.PKG.PERL_META` | Unpacked META declarations and supplied module/license metadata; not installed proof. | W; 6; A2. |
| `SEC.PKG.COMPOSER` | Installed versus lock identity, source/dist ref/checksum and runtime/dev/provide/suggest roles. | W; 4; A2, A10. |
| `SEC.PKG.PHP_RUNTIME` | Supported static interpreter/extension binary identity; no PHP invocation. | W; 6; A2, A8. |
| `SEC.PKG.PEAR` | Bounded safe serialized registry name/channel/version/license/file claims; no object/code execution. | W; 6; A2, A8. |
| `SEC.PKG.PYTHON_INSTALLED` | Distribution metadata, extras/markers, RECORD/file hashes and direct_url VCS identity; claims versus observed bytes. | W; 4; A2, A10. |
| `SEC.PKG.PYTHON_LOCK` | PDM/uv/Pipfile/Poetry/requirements version/range/markers/hashes/index evidence; unpinned version remains unknown. | W; 4; A2, A4, A8. |
| `SEC.PKG.R` | DESCRIPTION version/license/repository/Built and Imports/Depends/Suggests; no R execution. | W; 6; A2, A8. |
| `SEC.PKG.RUBY` | Lock versus installed/source gemspec identity, requirements and logical file list; static parser, not absolute-file proof. | W; 4; A2, A8. |
| `SEC.PKG.RUST_LOCK` | Cargo crate/source/version/checksum and declaration/resolution graph. | W; 4; A2. |
| `SEC.PKG.RUST_BINARY` | cargo-auditable section and embedded crate relations; unsupported/plain binaries do not produce complete inventories. | W; 4; A2, A4. |
| `SEC.PKG.COCOAPODS` | Pod lock identity/checksum/dependencies and source evidence. | W; 6; A2. |
| `SEC.PKG.SWIFT` | Resolved VCS location/SHA/branch/version; missing comparable release remains unassessed. | W; 6; A2, A4. |
| `SEC.PKG.PROLOG` | Static pack.pl name/version/contact/homepage/requirements; no Prolog evaluation. | W; 6; A2, A8. |
| `SEC.PKG.TERRAFORM` | Provider lock URL/constraint/resolved version/hash, not Terraform state or deployed infrastructure. | W; 6; A2, A10. |
| `SEC.PKG.WORDPRESS` | Plugin header/source/license/directory evidence; conditional CPE is not complete WordPress feed coverage. | W; 6; A2, A4. |

### Explicit targets — 10 IDs

| Research ID | Proposed disposition and authority boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.TARGET_DIRECTORY` | Explicit selected project/offline root; content, mounts, exclusions and catalogers bound in plan. No all-host scan. | Broker + W; 4; A8. |
| `SEC.PKG.TARGET_FILE` | One regular-file/artifact handle and static parser; no execution or implicit adjacent reads. | Broker + W; 4; A8. |
| `SEC.PKG.TARGET_ARCHIVE` | Virtual/private bounded expansion, exact entry coordinates and explicit nesting policy. | W; 4; A8. |
| `SEC.PKG.TARGET_OCI` | Local immutable layout/archive digest, selected platform and layer scope; no pull. | W; 4; A8. |
| `SEC.PKG.TARGET_RUNTIME` | Separate privileged runtime capability; initially unsupported. Enable only exact selected-image read adapter after runtime-owner/native proof, not generic daemon access. | Runtime/artifact owner + W; 4 extension gate; A8, A11. |
| `SEC.PKG.TARGET_REGISTRY` | External artifact acquisition owner handles allowlisted digest/platform/credential/transfer plan; Broker assesses selected local artifact only. No inventory upload. | Fleet/artifact owner; 5; A8, A10. |
| `SEC.PKG.TARGET_SBOM` | SDK bounded local import or endpoint granted local document; no recataloguing or online upload. | SDK + W; 2–3; A3, A9. |
| `SEC.PKG.TARGET_LITERAL` | Bounded supplied purl/CPE assertions, retaining invalid/unmatchable diagnostics; no install claim or online query. | SDK + W; 3; A1, A4. |
| `SEC.PKG.LAYER_SCOPE` | Runtime-visible versus historical/hidden occurrences and explicit squashed/all/deep scope. | W + SDK; 4; A8. |
| `SEC.PKG.UNKNOWNS` | Unknown executable/archive/type/version and skipped-stage reasons retained in denominator and events. | W + SDK; 3–4; A4, A8. |

### Standards and format adapters — 13 IDs

| Research ID | Proposed disposition and semantic boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.FORMAT_SYFT` | Versioned native JSON evidence adapter, no source auto-resolution; brew mapping gate. | SDK; 2; A3. |
| `SEC.PKG.FORMAT_SPDX2` | JSON/tag-value 2.3-family adapter, 2.3.1 semantics and explicit `NONE`/`NOASSERTION`; no XML promise. | SDK; 2; A3. |
| `SEC.PKG.FORMAT_SPDX3` | Explicit 3.0.1 profiles and assessment relationships; loss report when unsupported. | SDK; 6; A3, A6. |
| `SEC.PKG.FORMAT_CYCLONEDX` | 1.7 JSON/XML, dependency/composition/evidence/VEX scope advertised per adapter. | SDK; 2; A3. |
| `SEC.PKG.FORMAT_PURL` | Canonical ecosystem normalization with raw IDs/provenance, never installation authority. | SDK + native evidence; 1–2; A1. |
| `SEC.PKG.FORMAT_CPE` | Product-class candidate origin and applicability conditions, separate from purl. | SDK; 2; A3, A4. |
| `SEC.PKG.FORMAT_OSV` | Source-bearing ranges/events/versions and aliases; provider/comparator dispatch remains explicit. | SDK + data owner; 2 model, 5 feeds; A4, A5. |
| `SEC.PKG.FORMAT_CVE_NVD` | CVE CNA/ADP identity/state distinct from NVD analysis/configurations/metrics. | SDK + data owner; 2 model, 5 feeds; A3, A4. |
| `SEC.PKG.FORMAT_CSAF` | Stable 2.0 product tree/status/remediation/VEX; 2.1 draft import gated. | SDK + data owner; 5; A3, A6. |
| `SEC.PKG.FORMAT_OPENVEX` | Versioned exact-subject issuer assertions applied visibly, never deleting findings. | SDK; 2 model, 5 trust policy; A6. |
| `SEC.PKG.FORMAT_SWID` | Supplied enterprise identity attachment only; no host tag crawler. | SDK; 6; A3. |
| `SEC.PKG.FORMAT_PROVENANCE` | in-toto/SLSA subject/build evidence with separate verification and trust. | SDK + data owner; 5; A3, A6. |
| `SEC.PKG.FORMAT_LOSS` | Field/profile loss, unresolved refs, attachment availability and source digest in every conversion. | SDK; 2; A3, A10. |

### Matching and applicability — 11 IDs

| Research ID | Proposed disposition and evidence boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.MATCH_EVIDENCE` | Exact matcher/build/configuration, searched identity/context/range and comparison explanation. | W + SDK; 3; A4. |
| `SEC.PKG.MATCH_DISTRO` | Native vendor/release/channel and direct/source-indirect evidence; retain binary occurrence. | Native evidence + W; 1, 3; A4. |
| `SEC.PKG.MATCH_NATIVE_VERSION` | Named comparator/version/configuration and explicit failed/unsupported result; no lexical/SemVer fallback. | Native comparison owner + W; 3, 5 brew; A1, A4, A5. |
| `SEC.PKG.MATCH_ALPINE` | Direct/origin secfix/unaffected/rejected evidence plus labelled NVD fallback and fix uncertainty. | W + data owner; 3; A4. |
| `SEC.PKG.MATCH_BREW_CPE` | Conditional CPE/NVD only, missing-CPE/version gaps and unresolved native build/revision. | W + SDK; 3; A4, A5. |
| `SEC.PKG.MATCH_BREW_OSV` | Independent reviewed CC0 provider and verified native version/source/patch/resource gate; not Grype generic OSV. | Data owner + independent adapter; 5; A5. |
| `SEC.PKG.MATCH_UNKNOWN_VERSION` | Missing/devel/HEAD/latest/range-only states stay unassessed with explicit reason. | W + SDK; 3; A1, A4. |
| `SEC.PKG.MATCH_EOL_CHANNEL` | Actual feed namespace, parent mapping, support/entitlement and override evidence. | Native evidence + data owner + SDK; 1, 3, 5; A4. |
| `SEC.PKG.MATCH_ALIAS` | Aliases versus related/upstream records, withdrawal and conflicting ranges retained. | SDK + data owner; 2, 5; A4. |
| `SEC.PKG.MATCH_FIX` | Native/upstream fixed boundary, unavailable/not-fixed/wont-fix/unknown; separate candidate handoff. | W + SDK + catalogue owner; 3, 5; A4, A12. |
| `SEC.PKG.MATCH_GO_SYMBOLS` | Optional symbol intersection and module-only fallback, never runtime reachability. | W + SDK; 6; A2, A6. |

### Risk and assertion overlays — 5 IDs

| Research ID | Proposed disposition and semantic boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.RISK_CVSS` | Versioned multi-source vector/score/type; severity distinct from certainty. | SDK; 2–3; A6. |
| `SEC.PKG.RISK_EPSS` | Dated probability/percentile/model source, missing distinct from zero. | Data owner + SDK; 5; A6. |
| `SEC.PKG.RISK_KEV` | Dated catalog/source fields; exploitation in wild, not host compromise. | Data owner + SDK; 5; A6. |
| `SEC.PKG.RISK_VEX_POLICY` | Exact-subject trust/time/conflict/expiry overlay and raw/ignored retention. | SDK + policy/data owner; 2 model, 5 policy; A6. |
| `SEC.PKG.RISK_CONTEXT` | Independent qualified process/service/file/listener evidence and stale/unknown join strength. | SDK + native-domain evidence; 4–6; A2, A12. |

### Bounded assessment jobs — 7 IDs

| Research ID | Proposed disposition and operational boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.PLUGIN_BOUNDARY` | Fixed optional worker capabilities/build/digest and unavailable reasons; no generic command/plugin engine. | Broker + SDK; 3; A7, A11. |
| `SEC.PKG.SCAN_PLAN` | Immutable exact target/source/worker/DB/policy/grant/limits preview and revalidation. | Broker + SDK; 3; A7, A8. |
| `SEC.PKG.SCAN_START` | Authorized idempotent read-only job; private bounded scratch/results only. | Broker; 3; A7. |
| `SEC.PKG.SCAN_EVENTS` | Epoch/sequence, exact ordered bounded events, replay/gap/reset and immutable result pages. | Broker + SDK; 3; A7. |
| `SEC.PKG.SCAN_CANCEL` | Owner cancellation, bounded grace/worker stop, partial coverage and held resource charge. | Broker + worker supervisor; 3; A7. |
| `SEC.PKG.SCAN_LIMITS` | CPU/wall/memory/I/O/files/archive/scratch/output/admission bounds with enforcement capability. | Broker + W; 3–4; A7, A8, A11. |
| `SEC.PKG.SCAN_OFFLINE` | No update, enrichment, auto-pull, ambient credential or network attempt. | W + SDK; 3; A9, A10. |

### Advisory database lifecycle — 5 IDs

| Research ID | Proposed disposition and ownership boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.DB_STATUS` | Schema/digest/build/per-provider capture/support/trust/freshness, distinct inventory age. | SDK + data owner; 3, 5; A9. |
| `SEC.PKG.DB_REFRESH` | Explicit external maintenance plan with mirror/CA/transfer/freshness authority; no Broker auto-refresh. | Data owner; 5; A9, A10. |
| `SEC.PKG.DB_TRUST` | Actual integrity/authenticity mechanism, signer/root/policy and failure reason; no checksum-as-signature claim. | Data owner + SDK; 3, 5; A9. |
| `SEC.PKG.DB_ATOMIC` | Private staging/hydration, immutable activation/pins/rollback and unpinned-only eviction. | Data owner; 5; A9. |
| `SEC.PKG.DB_SERVICE` | Feed ingestion/build/distribution and fleet caches outside transient endpoint. | Data/fleet owner; 5; A9, A12. |

### Privacy and licensing — 2 IDs

| Research ID | Proposed disposition and safety boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.SCAN_PRIVACY` | Default-minimal projection, explicit attachments/destination/retention, no upload or ambient secret harvesting. | Broker + SDK + consumers/data owner; 1–6; A10. |
| `SEC.PKG.SCAN_LICENSE` | Separate tool/dependency/specification/feed license/version/redistribution review; no GPL/AGPL/Cork reuse. | SDK/worker/data release owners; every phase; A3, A9 release evidence. |

### Shared consumer and fleet interaction — 5 IDs

| Research ID | Proposed disposition and consumer boundary | Owner / phase / acceptance |
| --- | --- | --- |
| `SEC.PKG.RESULT_FILTER` | Versioned presence-aware typed display filters; complete-manifest versus loaded-pages scope and unknown denominator retained. | SDK + Console/IDE; 2–3; A4, A10. |
| `SEC.PKG.RESULT_EXPORT` | Bounded caller-approved local profile export, source provenance/loss/coverage and safe destination. | SDK + Console/IDE; 2, 5; A3, A10. |
| `SEC.PKG.RESULT_COMPARE` | Added/disappeared/withdrawn/suppressed/reopened with inventory/DB/matcher/VEX/policy causes and uncertainty. | SDK + data/fleet owner; 5; A12. |
| `SEC.PKG.FLEET_COVERAGE` | Retained endpoint observation/assessment age, continuity/outage and per-occurrence evidence; not Broker fleet scheduling. | Fleet owner + consumers; 5; A12. |
| `SEC.PKG.REMEDIATION_HANDOFF` | Expiring review references to exact findings/native fix/candidate gaps; transaction owner alone plans/applies separately. | SDK + catalogue/transaction owners; 5; A12. |

## 15. Release decisions that remain gated

The architecture choice is settled: typed native evidence in Broker, interchange/derived views in SDK, expensive optional assessment in isolation, and durable advisory/fleet data outside Broker. No dependency or scan is required to ship phases 1–2.

The unresolved support claims are narrow and explicit:

- Verify each shipped tool/adapter/schema/database combination; inspected upstream source is not released-binary acceptance.
- Prove Homebrew canonical-purl import behavior despite Syft's internal type inconsistency. Do not create a public compatibility alias.
- Prove the independent Homebrew comparator, reviewed-feed dispatch and exact installed-source applicability before advertising native Homebrew assessment. Inspected Grype supplies none of these guarantees.
- Keep casks/custom builds/unknown resources, unsupported ecosystems and incomplete EOL/extended-support channels unassessed or partial until specific evidence closes each gap.
- Prove native worker isolation/cancellation/resource enforcement per OS. A missing hard-cap mechanism is an unavailable capability, not an undocumented best-effort promise.
- Publish measured resource profiles and per-feed redistribution/trust decisions before enabling production worker/feed capabilities. No current evidence establishes universal performance, feed completeness, runtime reachability or exploitability.
