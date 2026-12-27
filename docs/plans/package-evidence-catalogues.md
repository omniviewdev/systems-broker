# Package evidence, native catalogues, and SDK joins

## Decision and status

This is a documentation-only implementation plan. It proposes **12 bounded changes in six work phases**. It does not add APIs, dependencies, provider execution, package actions, network access, or host configuration. The ownership decision in [server-management-architecture.md](../server-management-architecture.md) is fixed: Broker supplies native, host-local facts and authority checks; SDK reconstructs and joins evidence; Console and IDE present those results. Frontends must not acquire independent package collectors.

Implementation has started with native package kinds, bounded opt-in dpkg/Homebrew metadata and real SDK/Console consumers. See [implementation progress](../implementation-progress.md) for the accepted slice and remaining P02/W1 work. The broader records, providers, catalogues and operation names below remain proposals unless that ledger explicitly records delivery; this document's inspected source baseline is historical.

Preserve cheap, command-free installed observations. Add selected metadata, provider context, declared relationships, and exact ownership evidence before catalogues or update advice. Keep installation identity, native release identity, interchange coordinates, repository availability, and artifact identity distinct. Add cached native catalogue queries only through a source-correct, offline adapter. Add explicitly requested official Homebrew HTTPS metadata through a separate network/cache capability. Do not make inventory, selection changes, or search keystrokes refresh repositories, update Homebrew, evaluate definitions, or download artifacts.

Native comparison and candidate policy remain authoritative. A capability that lacks a supported native comparator or policy adapter returns unavailable/unknown; SDK must not substitute SemVer, lexical ordering, or a guessed highest version. In particular, no supported external Homebrew native comparator/solver library was established. APT's full cache/policy surface and APK's native APIs require a separately accepted deployment, ABI, and licensing decision. This plan does not grant that exception.

### Scope boundaries and adjacent owners

- [native-package-transactions.md](native-package-transactions.md) owns resolver change plans, repository/key/credential writes, native refresh, downloads, package changes, cleanup/autoremove previews and execution, configuration changes, repair, compensation, approval, locks, and cancellation. This document supplies their read-side evidence references, not transaction machinery.
- [package-security-sbom.md](package-security-sbom.md) owns SBOM formats and discovery, advisory acquisition and matching, scanner integration, VEX, vulnerability conclusions, and standards-specific export mappings. This document supplies native identities, source context, optional file evidence, and join keys. It does not implement an advisory matcher.
- [agent-jobs-evidence.md](agent-jobs-evidence.md) owns the generic proposed job, receipt, retention, and evidence lifecycle. Expensive package inspections must use that accepted lifecycle rather than create another detached job system.
- [filesystem-convergence-edits.md](filesystem-convergence-edits.md) owns broader filesystem convergence, content inspection, and any future edit authority. A package manifest or receipt never creates filesystem authority.
- Fleet retention, cross-host history, baseline policy, staged remediation, and notifications remain orchestrator/consumer responsibilities. No transient Broker fleet database is proposed.

The completed inputs are [136 native-package features](../research/native-package-management.jsonl) and [100 Homebrew features](../research/homebrew-administration-ux.jsonl), with their [native rationale](../research/native-package-management.md) and [Homebrew rationale](../research/homebrew-administration-ux.md). Section 13 routes every feature ID, including out-of-scope actions. Source citations below retain provider/version gates; a research capability is not current Broker support.

## 1. Current source and compatibility baseline

The baseline is source revision `73bb8dc`. Console's pinned Broker dependency is `v0.1.1-0.20261115015627-a3c18a2aef0d`; documentation written afterward does not change that implementation.

| Actual interface | Current behavior and constraint |
| --- | --- |
| [`packages.proto`](../../api/proto/broker/v1/packages.proto), `InstalledPackage` | Eleven fields: provider, scope, native ID, name, optional version/architecture/description, native state triplet, and weak provider revision. No catalogue, repository, dependency, owner, coordinate, or candidate record exists. |
| [`packages.go`](../../internal/platform/packages/packages.go), `Probe.Descriptor`, `Collect`, `Options` | `packages` descriptor version `1`; `LIST`, `GET`, and polling `WATCH`. Linux reads dpkg status; Darwin reads installed Homebrew metadata. `DatabasePath` is operator/internal configuration, never a client-controlled path or grant. One collection gate and a five-second budget apply. Capability probing currently calls collection; richer discovery should not repeat a full enrichment scan. |
| [`database.go`](../../internal/platform/packages/database.go) and [`parse.go`](../../internal/platform/packages/parse.go) | Held regular-file dpkg reads preserve optional fields and all native status components. Metadata/path comparisons expose races; pending dpkg update fragments are not merged. A weak revision is not content identity or an atomic snapshot. |
| [`homebrew_darwin.go`](../../internal/platform/packages/homebrew_darwin.go) and [`homebrew_files_darwin.go`](../../internal/platform/packages/homebrew_files_darwin.go) | Direct receipt/Caskroom observation, confined held-directory traversal, every formula keg, stable cask token, newest timestamped cask metadata, and optional receipt architecture. Legacy Ruby is only an installation marker. Current receipt projection contains Homebrew version, architecture, source tap, and source version; richer receipt fields below are proposals. |
| [`broker.proto`](../../api/proto/broker/v1/broker.proto) | `Request.fields` controls optional enrichment, not a general package projection. Current `Filter` has no package selectors. `Metadata` supplies host/boot/namespace, time, source, limitations, and optional enumeration completeness. `Record.installed_package` is the only package payload. |
| [`snapshot.go`](../../internal/runtime/snapshot.go), `page` | Current cursor contains a query key and last record ID. It is not a reserved generation. Pages sort records by ID, default to 256 rows, accept at most 4096 requested rows, and fit a 512 KiB frame. Do not silently redefine this cursor contract. |
| [`pkg/client/packages.go`](../../pkg/client/packages.go), `Client.Packages` | Returns one bounded page without capability discovery, retry, assembly, or enrichment. It validates required identities and the result domain. Preserve this inexpensive method and its meaning. |
| [`pkg/client/client.go`](../../pkg/client/client.go), `View`, `Subscription.RecvBatch` | `View` stages snapshots until `SNAPSHOT_END` and validates stream continuity. Snapshot access clones and sorts records. `RecvBatch` drains at most eight available ordered frames. New package joins must not force complete snapshot cloning per row or expose shared mutable protobuf pointers. |
| Existing file/process/service types | `FilesystemTarget` binds a root generation and lossless relative names. `ProcessRef` qualifies PID with host/boot/namespace/start token; optional executable is a path, not executable-object identity. `Service` has native manager/scope and an unqualified observed MainPID. Existing systemd control inspection does not expose all unit-path/configured-executable facts needed below. Those joins require explicit future native evidence, not claims about current fields. |

Existing inventory limits remain: 64 MiB input, 65,536 records, encoded output below 8 MiB, five seconds including admission, and 16 KiB opt-in descriptions. Homebrew also caps JSON files at 1 MiB, traversal at 131,072 directory entries, discovery at 16 prefixes/128 PATH entries, and paths at 4096 bytes. [The package contract](../packages.md) remains authoritative for current errors and partial coverage. New catalogue or selected-inspection budgets do not enlarge these limits implicitly.

## 2. Twelve proposals and ownership

All names and fields in this section are proposed design vocabulary, not existing generated Go methods or RPCs.

| Proposal | Decision and deliverable | Main implementation owner |
| --- | --- | --- |
| P01 | Provider-instance, root, identity, format/ABI, permission, and field-capability records | Broker; SDK exposes typed references |
| P02 | Optional installed metadata, source/build context, reason, selection, and native state | Broker; SDK preserves presence |
| P03 | Read-only effective repositories, expanded targets, trust, and sanitized authentication presence | Broker |
| P04 | Revision-bound local/native cached catalogue, versions, and available-release pages | Broker native adapter; SDK page consumer |
| P05 | Explicit public Homebrew catalogue fetch, bounded search, and separate aggregate popularity metadata | Broker native HTTP/JSON; SDK indexes/views |
| P06 | Native comparison, cached policy candidates, and non-security update advice | Broker native comparator/policy adapter |
| P07 | Declared dependency/capability expressions, satisfier evidence, and bounded reverse/closure queries | Broker facts; SDK bounded derived indexes |
| P08 | File claims, exact owner queries, receipts/provenance, configuration declarations, and explicit verification evidence | Broker; separate filesystem grants for payloads |
| P09 | Selected installed/cache measurements and cached-artifact attribution | Broker bounded inspection; SDK aggregation |
| P10 | File/process/service joins, local history evidence, and restart/reboot advice | Broker native edges; SDK evidence joins |
| P11 | Typed read/query boundary, generation consistency, continuation, caches, invalidation, and resource accounting | Broker/runtime; SDK reconstruction |
| P12 | SDK format-ready views/export envelope, consumer navigation, migration, and native acceptance | SDK and consumer owners; no frontend collectors |

## 3. Provider and version support matrix

“Existing” means implemented installed observation, not support for all fields in this plan. “Proposed direct read” means a bounded format-tested projection that requires implementation and native acceptance. “Gated” means the capability must remain unadvertised until its named dependency is accepted. Unknown versions/layouts fail with explicit unsupported/degraded coverage; there is no generic command fallback.

| Provider/version family | Current support | Proposed no-execution/offline read | Gated or unsupported boundary |
| --- | --- | --- | --- |
| Linux dpkg; deployed 1.22.22 and researched 1.23.13 source | Status-file inventory, including residual/broken states | P02 status/control metadata; version-tested database file claims, conffile declarations, source relationships, and exact owner evidence with framing limitations | `libdpkg` is internal/volatile, not a stable public ABI. Do not link it as an assumed dependency. Native audit/verification and a more general framed ownership interface require an accepted adapter. No arbitrary installed scripts run. [D1], [D2], [D3] |
| APT 3.0.3, typical deployed stable baseline | No APT catalogue/policy provider | Read allowlisted source/preferences/extended-state metadata as configuration evidence. Retain dpkg as the single installed database. | Full effective index discovery, cache/policy candidates, and comparison use a tested libapt/native-service boundary. APT may regenerate caches even for a query. Do not infer index names in `/var/lib/apt/lists` or run `apt-cache` under a no-write claim. 3.0.3 has no new history-compensation commands. [A1], [A2], [A3], [A4] |
| APT 3.1.6; 3.1.7+; researched 3.3.7 | No extra current support | Bounded local history evidence; native structured history parsing only with its supported adapter | Parsing/listing arrived in 3.1.6. Redo/undo/rollback compensation starts at **3.1.7**, not every deployed APT. All compensation belongs to transactions; it restores neither configuration nor application data. [A5] |
| apk-tools 2.14.13 | Unsupported today | Proposed installed text-database/world/config reader, selected manifests, raw dependency expressions, broken state, and known-format cached metadata | No v2 JSON query API. Never parse `apk info` prose as structured truth. Native comparison, full candidate resolution, and stronger queries need a 2.x-specific adapter; researched SO version is 2.14.10. [K1], [K2] |
| apk-tools 3.0.9 | Unsupported today | Proposed installed text-database/layer reader; independent engine, installed-database, package, and index format evidence | v3 `query` has documented JSON/YAML, but execution needs explicit policy acceptance. ABI is 3.0.0, distinct from v2. Tool v3 does not imply package/index format v3; Alpine's transition retains v2 distribution formats. Never run `convdb` during discovery. [K3], [K4], [K5] |
| APK v2/v3 cached catalogues and candidates | Unsupported today | Read already-authorized, recognized local inputs without refresh; preserve cache age, repository tags, hashes, and source coverage | Disable network and write opens explicitly in any future native boundary. `--no-cache` is not no-network; write opens may auto-refresh. v3 JSON queries collect/sort arrays before writing, so wire streaming does not bound native allocation. Native candidate policy is gated, not a handwritten world solver. [K3], [K5] |
| Homebrew on Darwin; researched Homebrew 7.0-era source | Direct installed formula/cask metadata | Version-tested receipt additions, safe link/pin observations, installed-runtime graph, structured cask facts, bounded tap/config metadata | Private receipt layouts are not a supported stable ABI. Prior 4/5/6 layouts need fixtures and explicit field coverage. Current cask pins, tap/item/command trust, and cask-link semantics require 7.0-era gates, not assumed older behavior. No Ruby evaluation or `brew` execution. [B1], [B2], [B3], [B4] |
| Official Homebrew formula/cask HTTPS API | No current fetch/search capability | P05 native HTTP/JSON fetch under explicit network/cache authority; search existing snapshots offline | No arbitrary tap completeness. Public `installed` fields are not this host's inventory. Public JSON is not automatically JWS-verified. No `brew update`, Git fetch, artifact download, or provider code load. [B5], [B6] |
| Homebrew native comparison/outdated/doctor/HEAD | Unsupported today | Raw native versions, pins, receipt SCM revisions, target metadata, and explicit comparison-unknown advice | No external native comparison/solver library was established. Do not port Ruby internals, scrape `brew config`, use hidden doctor JSON as an unversioned contract, or label static catalogue comparison authoritative. Greedy `latest` and HEAD checks can download/fetch. [B3], [B7] |
| Homebrew Linux/WSL | Broker implementation is Darwin-only | Common records must preserve Linux target requirements for supplied catalogue data | Native installed-reader enablement is a separate Linux/WSL acceptance target. Do not infer Linux cask support from formula support or GUI support; support is package-specific. [B1], [B5] |
| RPM | Unsupported; future adapter only | Future librpm header/database iterator/cookie route; preserve NEVRA, parallel installs, source RPM, file hashes, vendor, and rich relations | Never assume a fixed rpmdb path/backend or parse its internals as universal SQLite. RPM inventory is not DNF/zypper catalogue policy. License/deployment review required. [F1] |
| DNF5 | Unsupported; future adapter only | Existing detected D-Bus v0 service or separately approved libdnf5 adapter; suppress available-repository loading for installed-only reads | Service/version/roles must be detected. Available repositories load by default. `list_fd` JSON has provider-side backpressure and a 30-second blocked-pipe limit. History and offline-update facilities are distinct capabilities, not offline-inventory guarantees. [F2] |
| Zypper/libzypp | Unsupported; future adapter only | Future version-tested XML/native adapter; packages, patches, patterns, products, repository services, locks, and restart metadata stay typed | XML schema is work-in-progress. No assumed stable libzypp ABI or executable waiver. Dry-run conflict coverage can depend on downloaded artifacts. Snapper is optional filesystem recovery, not package evidence or universal rollback. [F3] |
| pacman/libalpm | Unsupported; future adapter only | Future public native library queries for local/sync packages, version order, explicit/dependency reason, files, and backup metadata | ABI/license/deployment review required. Do not refresh live sync metadata just to search: Arch partial upgrades are unsupported. Advice needs isolated cached metadata or an approved complete native workflow. [F4] |
| Windows WinGet | Unsupported; future adapter only | Future native COM/WinRT local catalogue, installed/version correlations, and unknown-preserving comparator | Feature-detect contracts, activation, caller context, and headless support. Disable background update requires contract 8, installed-information-only contract 9, silent authentication contract 10. Contract numbers are not Windows versions. No install/register-on-discovery. No generic owner/reverse-dependency graph is established. [F5] |
| Windows Installer/MSI | Unsupported; future adapter only | Future `MsiEnumProductsExW` and product/context/SID, patch/component evidence | Preserve advertised versus installed and cross-user visibility. A component key path can be registry data, not a file manifest. Never use `Win32_Product`: it can trigger repair. WinGet/ARP/MSIX/MSI identities must not collapse by display name. [F6] |
| MacPorts | Unsupported; future adapter only | Future prefix-scoped registry projection with epoch/version/revision/variants, active versus retained images, requested flag, and registered files | Registry internals are not a proven stable public API. Normal initialization may migrate/vacuum. No Tcl/Portfile evaluation during reads. Config files may intentionally be unregistered. Snapshot JSON does not retain exact old versions/revisions. [F7] |
| PackageKit | Unsupported; optional future service adapter only | Detect an already-installed service, actual backend, roles, and API family | No service installation. Cache age is not offline enforcement. A PackageKit label does not establish native parity, ownership coverage, or history durability. [F8] |

The recommended core remains command-free Go metadata readers and native HTTP/JSON. Where full native semantics cannot be met, choose a separately reviewed, versioned, read-only native boundary before advertising that capability. APT's C++ ABI and APK 2.x/3.x must not share an unversioned dynamic loader. A helper, cgo artifact, existing service, or provider executable each changes deployment and security assumptions. None is approved here. Existing Go dependencies do not establish a libapt, libapk, Homebrew Ruby, libalpm, or MSI feature implementation.

## 4. P01–P02: proposed evidence records and identity

### 4.1 Common evidence envelope

Use a compact shared `EvidenceRef` and page-level evidence table rather than repeating large provenance maps on every scalar. Proposed fields are:

- `evidence_id`, `host_id`, `boot_id` when relevant, `provider_instance_id`, `root_context_id`, `observer_instance_id`, `source_generation`, `observed_start`, and `observed_end`.
- `source_kind` such as `native_database`, `installed_receipt`, `cached_index`, `public_catalogue`, `native_policy`, `filesystem_observation`, or `derived_join`; `adapter_id/version`; source format and native version evidence.
- `installed_revision`, `repository_snapshot_ids`, `policy_revision`, and `trust_revision` as separately named observations. Mark each revision `weak_metadata`, `native_generation`, or `content_digest`; equality has only that declared strength.
- `consistency` as `single_held_file`, `generation_bound_cache`, `multi_source_observation`, or `native_locked_read` only when actually obtained. Multi-source time ranges are not atomic snapshots.
- Optional `enumeration_complete`, `field_projection`, field-status exceptions, `scope_coverage`, `truncated`, `unreadable_count`, and bounded limitation codes/details. Distinguish membership, requested-field coverage, relationship coverage, and continuity.
- `freshness` with local observation/retrieval times, native source generation time when supplied, native validity/expiry, stale policy, last refresh attempt/error, and the clock basis. A receipt mtime is not an installation time.

Use ordinary optional typed fields and sparse projection/status metadata. Do not allocate a wrapper object around every scalar. Field absence must distinguish `not_requested`, `not_recorded`, `not_supported`, `permission_denied`, `malformed`, and `temporarily_unavailable`; omission of a numeric zero in APK JSON must not become measured zero. Native unknown enums retain bounded raw labels alongside a known/unknown discriminant. Bad identity or framing is a request/data error, not a successful empty page.

### 4.2 Provider instances and release/installation separation

| Proposed record | Concrete fields and invariant |
| --- | --- |
| `PackageProviderInstance` | Opaque `provider_instance_id`; `host_id`; `provider_family`; `inventory_backend`; `adapter_id/version`; optional native engine/library/service version with evidence source; opaque operator-selected `database_ref`/`root_context_id`; scope kind/prefix or account display label; owner UID/SID where observed; native namespace/layer; separate engine/package/index/installed-format/ABI versions; capability entries, effective read permissions, required native privilege, limits, and unsupported reasons. No client-supplied arbitrary root path. |
| `PackageInstallation` | Existing returned `Record.id` as authoritative `installation_ref`; provider reference; native installation/slot key; kind; native name; optional raw installed version/architecture; release reference; native state; reason/selection/link/pin facts; evidence references; `lifetime_distinguishability`. Preserve legacy ID and scope rather than make enrichment churn rows. |
| `PackageRelease` | Provider-native name, kind, raw version, optional native epoch/upstream/release/revision/version-scheme/channel, architecture, source-package reference, native build hash/SCM revision, declared metadata, and comparator-system ID. A release can have several repository/artifact offers; identical display versions are insufficient to merge different builds. |
| `NativeCoordinate` | Ecosystem, canonical name/namespace, raw version and qualifiers with their sources, optional original supplied purl, optional canonical purl, mapping/version, and normalization limitations. A coordinate is neither a host installation ID nor proof of file ownership, trust, applicability, or an advisory finding. |
| `PackageDefinitionRef` | Kind, exact native canonical name/full name, tap/repository reference, target variation, source snapshot/digest, aliases, old names/tokens, and lifecycle. Aliases/renames are revision-scoped relationships, not physical installed IDs. |
| `SourcePackage` | Native source name/version, distribution/build context, repository commit when present, and typed binary-built-from / Built-Using / Static-Built-Using edges. It is not repository identity or a runtime dependency. |

Identity rules:

1. **dpkg/APT:** APT enriches the same dpkg root/database; it does not create duplicate installed rows. Preserve `dpkg/<scope>/<name>:<architecture>` where architecture exists. An upgrade changes release, not slot. APT cache integer IDs are snapshot-local. Same-version reinstall lifetime can be indistinguishable; report that limitation.
2. **APK:** Scope by authorized root/database and layer, then the native installed name/key supported by that layout. Installed version/hash is separate release evidence. Replacing a root changes the root-context generation, even if path text repeats. Keep installed tags and world requirements outside installation identity. Do not claim a public stable key before fixtures prove the selected layout.
3. **Homebrew:** Preserve existing `scope=prefix:<canonical-prefix>`, formula `native_id=formula/<rack>/<raw-keg-version>`, and stable cask `native_id=cask/<token>`. Each retained formula keg remains distinct. A cask upgrade changes optional version, not row ID. Physical rack/token is not split into fictitious installations because two taps publish the same name. Source tap is separate provenance; old folded display names are not authoritative join keys.
4. **Coordinates:** Canonical Homebrew purl type is **`pkg:brew`**, not `pkg:homebrew`; provider ID remains `homebrew`. Preserve supplied identifiers separately. Versioned-formula names, tap namespace, and repository qualifiers require the canonical mapping rules and actual evidence. Do not manufacture missing distribution/tap/architecture qualifiers. Broader standards mappings are owned by security, not by name guessing. [I1]
5. **Future providers:** Preserve RPM parallel instances/NEVRA; MSI product/context/SID; MacPorts prefix and retained image version/revision/variants. Never use provider database offsets, current cache numbers, PID, display name, or a bare path as universal identity.

### 4.3 Installed enrichment

Base inventory stays small. Selected detail fields are grouped into `metadata`, `source_build`, `reason_policy`, `runtime_dependencies`, `configuration_declarations`, and `provenance`; the request must name groups explicitly.

- **dpkg/APT:** Preserve desired selection, error flag, and current state separately. Add synopsis/description, homepage, maintainer, section, priority, Essential/Protected, Multi-Arch, source/version, Built-Using/Static-Built-Using, and installed-size estimate where recorded. `Installed-Size` is approximate KiB converted with its unit/provenance retained; archive size is bytes. No mandatory universal Debian License field exists. Optional copyright/DEP-5 evidence requires a separate bounded path read; missing/complex text is not a guessed SPDX license.
- **APT reason/policy:** Read manual/automatic state from its real extended-state/native policy source, not dpkg status. Missing source coverage means reason unknown. Hold, queued deinstall/purge selection, pin priority, phased exclusion, and solver-kept state differ. An automatic package is not automatically removable. Read configured native/foreign architectures without silently granting architecture changes.
- **APK:** Preserve license declaration, description, URL, maintainer, native architecture/noarch, origin source name, repository commit, build time, sizes, layer, and broken-files/broken-scripts/broken-xattr flags where supported. APK `origin` is the source-package name, not mirror/publisher. World is a constraint list, including capability/tag/hash/negative constraints. Record the original requirement plus native selected satisfier; do not classify reason by simple name membership. If satisfaction cannot be established, distinguish `declared_world_requirement` from `installed_as_root` unknown.
- **Homebrew:** Project per-receipt installed-on-request/dependency evidence, recorded install time, Homebrew version, build OS/compiler, architecture, used options, bottle/source context, tap/Git head/spec/SCM revision, and runtime dependencies only when present in a tested layout. Keg-path version wins over current `source.versions.stable`. Cask runtime formula/cask dependencies are real; current-definition dependencies are a different graph. Retained, linked, opt-linked, unlinked, keg-only, and pin facts remain distinct. Read links as links; do not follow them into ungranted locations.
- **Cask payload version:** Optional bundle-short-version/build-version observation is a separate payload-metadata request. Store installation version, observed application version, source path/object evidence, and observation time separately. A cask pin cannot stop a vendor self-updater. No app launch or arbitrary bundle-tree scan is allowed.

## 5. P03: repository, trust, and provenance inspection

Separate mutable source configuration from the metadata snapshot currently available. A source's presence, its native enablement, its configured signing policy, actual verification, organization approval, and caller authority are independent decisions.

| Proposed resource | Fields and read semantics |
| --- | --- |
| `RepositoryDefinition` | Stable provider-scoped config/stanza/native reference; format; config revision; owner/management status; enabled state with presence; binary/source types; sanitized endpoint identity; suite/codename/component/channel/tag/priority; architectures/languages; variable/fragment/service parent references; scoped verification-policy reference; opaque credential binding/mechanism presence; supported/unknown options. Do not return raw configuration or secret values. |
| `RepositoryTarget` | Definition reference plus effective expanded URI identity, architecture/component/language/index kind, precedence, and target-native identity. One stanza can expand to many targets. |
| `RepositorySnapshot` | Target, catalogue generation, native metadata identity/digest, observed/fetched time, declared valid-from/valid-until, native verification result, cache presence, stale reason, source-specific refresh error, and completeness. “Configured” does not mean downloaded or current. |
| `TrustObservation` | Policy source/revision; applicable public fingerprint/key identity/algorithm; verification kind; `not_performed` / `provider_reported` / `verified` / `failed` / `unknown`; verifier identity/version; exact metadata/artifact digest verified; timestamp; coverage. Reading a signature field is not verifying it. |
| `ProvenanceClaim` | Installation/release/definition/artifact subject; claim kind; claimed source/tap/build/receipt; evidence ID; recorded versus observed/verified strength; conflicting claims. Current availability is never promoted to historical installed origin. |

Provider rules:

- **APT:** Parse legacy `.list` and deb822 `.sources` as different formats. Preserve stanza expansion, `Enabled`, architectures, suite/component, `Signed-By`, embedded public-key presence, date/valid-until policy, By-Hash/PDiff/snapshot policy, and unknown options. Native effective configuration and real index targets remain the accepted adapter's responsibility. A hostname-origin pin is not a Release `Origin` label. Preserve Release Origin, Label, Suite, Codename, Component, and version separately. Do not guess list filenames. [A2], [A3], [A6]
- **APT trust:** The secure chain covers signed Release metadata, index hashes, and package hashes. It is not a preserved per-deb uploader signature. Expose insecure/trusted overrides as warnings with actual policy, never silently enable them. A configured key is not proof that a cached snapshot verified. Authentication inspection returns mechanism/configured presence and an opaque binding only; never auth.conf content, URL userinfo, passwords, proxy tokens, or client private keys. [A6], [A7]
- **APK:** Version-test v2 and v3 repository grammars independently. v3 includes variables, typed declarations/components, and `/etc` versus `/lib` fragment precedence. Preserve repository tags without claiming exclusive origin pinning; suitable untagged repositories can still satisfy tagged constraints. Preserve signature format and v2 filename-sensitive key identity versus intrinsic v3 key identity. No APT-style per-source Signed-By guarantee was established. Never normalize `--allow-untrusted` or weakened TLS into read behavior. [K4], [K6]
- **Homebrew:** Read bounded authorized tap names, exact sanitized remote identity, already-present Git head/config evidence, and a version-tested trust store without Git execution, fetch, credential helpers, or Ruby evaluation. Core/cask catalogue availability does not require cloned taps. A canonical-looking tap name with a custom remote is not canonical trust. Distinguish tap, item, and command trust; alias/rename changes do not inherit approval. Definitions and installed receipts are untrusted data, never executable action authority. [B2], [B4]
- **Homebrew provenance:** Keep receipt source tap/Git head distinct from current catalogue source path/checksum and current tap head. Public HTTPS JSON has transport-origin evidence only unless an independently accepted, versioned JWS verification path actually runs. Bottle checksum/attestation declarations are not verified local bytes or verified attestations. Catalogues can expose declared source/bottle/options/HEAD context, cask artifact kinds/destinations, language/OS/architecture variations, caveats, lifecycle and replacements. Preserve all as declarations, not a successful installability check. [B3], [B5], [B6]

For endpoints, return scheme/host/port and only a policy-approved redacted path; arbitrary path/query text can contain credentials. Keep an opaque source reference for exact matching. Repository definitions from broader authority must not leak through a narrower cache subscriber. All CRUD, key changes, credential binding, trust grants, native refresh, and source-code updates route to transactions.

## 6. P04–P06: local catalogues, remote metadata, search, and candidates

### 6.1 Three different catalogue paths

1. **Remote Broker connection:** The SDK can page facts from a remote host exactly as from a local host. Transport location never changes that host's provider/root or permissions.
2. **Offline native cache:** Query only identified already-present native metadata and policy inputs. An absent cache produces `missing_metadata`, not an automatic refresh or an empty authoritative catalogue. An unsupported adapter/version produces `UNSUPPORTED`, not a human-output fallback.
3. **Explicit public metadata enrichment:** P05 fetches official Homebrew API documents using native HTTP/JSON under a separate grant. This writes only its explicitly allowed Broker-owned cache. It neither refreshes native APT/APK repositories nor changes Homebrew/taps. Native repository refresh remains in transactions.

The proposed `CatalogueEntry` contains `entry_ref`, `provider_instance_or_public_source_ref`, `catalogue_snapshot_id`, `definition_ref`, `release_ref`, native name/full name/kind, architecture/target/channel, origin target references, declared metadata projection, artifact references, native dependency expression references, lifecycle, and evidence/coverage. A catalogue entry is not an installation. The same version from several indexes retains all offers; identical version strings do not prove identical artifacts. Pure virtual capabilities remain capability nodes, not downloadable releases.

### 6.2 Proposed queries and continuation

Use a new negotiated typed `PackageReadRequest` / `PackageReadResult` domain with an explicit operation discriminant. Exact schema names may change during schema review; semantics must not. Do not overload current `Filter`, concatenate selectors into `id`, or use generic `EXECUTE`. A proposed additive package-read operation and request/result payloads require capability negotiation and strict rejection of unsupported domains.

| Query family | Proposed request fields | Required result semantics |
| --- | --- | --- |
| Provider discovery/read | Provider family filter; opaque provider/root reference; requested capability groups | Instances, actual adapter/format/privilege/offline coverage, supported fields/limits, and detection evidence. Discovery does not execute providers or scan payloads. |
| Installed list/detail | Provider refs; exact installation refs; requested field groups; typed native state/kind/reason selectors; page limit/cursor | Stable existing IDs; result evidence; filter coverage; optional fields. Names are not authorization targets. |
| Catalogue/list versions | Source/provider refs; exact native name/kind/architecture/channel; `installed_only`, `available_only`, or explicit all-versions; requested projection; consistency mode; limit/cursor | Catalogue snapshot IDs; complete source coverage; native versions unsorted by invented order; all-offer versus best-match distinction. |
| Search | Explicit catalogue snapshot/source set; text; exact/prefix/substring mode; kind; target OS/version/architecture/language; source filters; ranking version; limit/cursor | Match field/reason; deterministic rank; searched-snapshot set; `query_scope=native_cached_catalogue`, `public_catalogue`, or `loaded_rows`; total count only if actually computed; truncation/continuation. |
| Compare | Same-provider comparator context; bounded raw version/constraint pairs; optional native version-scheme/channel | `less`, `equal`, `greater`, `incomparable`, or `unknown`; comparator adapter/version; scope and reason. Cross-provider comparison is incomparable. |
| Candidate/advice | Exact installation refs; selected installed/catalogue/policy revisions; target context; declared selection-policy ref | Native candidate and applicability or explicit unknown/block reason; no changeset, approval, or apply token. |
| Relationships/files/cache/history | Exact typed subjects; graph/path/source selectors; explicit evidence groups and workload budgets | Bounded typed pages with relation/measurement coverage. No arbitrary SQL, regex, native command, executable, configuration path, or endpoint string. |

Search defaults to 50 results, at most 256 per page. Proposed text limit is 256 UTF-8 bytes and eight terms. Use bounded exact/prefix/substring matching, not caller regex. Match canonical names, known aliases, display names, and selected descriptions; never transform a display match into installation identity. Rank exact canonical match, exact alias, prefix, then substring with a stable native-key tie-breaker. Any popularity boost is an explicit optional ranking mode, not default package approval or safety.

Preserve native sort semantics: available pages can use deterministic name/architecture/raw-key order. A `version_order=native` request is unsupported without that comparator. SDK display sorting may label lexical/display order but cannot advertise it as native update order. Apply source/target filters before paging; loaded-row filtering must remain visibly distinct from a whole-catalogue search.

New catalogue cursors bind session/authority, query digest, projection, target, ranking version, exact source generation/snapshot IDs, last ordering key, expiry, and any bounded traversal state. Opaque references are not grants. The server retains only bounded immutable generations; eviction or expiry returns an explicit restart/resync reason. Never silently continue against a newer catalogue, alter ranking mid-query, or claim an atomic multi-source inventory. Existing `packages` cursors retain their existing non-snapshot semantics.

### 6.3 Explicit public Homebrew fetch

Allow only configured official catalogue endpoints initially. Fetch formula and cask documents independently, with endpoint, ETag/Last-Modified, retrieval time, source-generated time when supplied, content digest, transport verification, target/schema coverage, and last failed refresh. A validated 304 requires an existing valid matching cache; otherwise it is an error. Stage bounded parsing and promote atomically only after structural validation. Retain the last valid snapshot and stale/error state on failure; repainting cached data cannot clear that error.

No network request follows selection movement or each search keystroke. Coalesce identical authorized refreshes; SDK/consumer debounce and cancel obsolete display queries. Cache-only reads are always possible while the retained snapshot exists. A caller may explicitly request refresh or opt into bounded revalidation within a granted network policy. Default read behavior never performs stale-while-revalidate network work secretly.

Do not upload installed names, versions, receipts, host identity, or search-derived inventory to public APIs. Fetch aggregate catalogue documents rather than host-personalized lookups. Public popularity/trending metadata is optional, separately granted and cached; show time window/source. Suggested application freshness policies are one hour for catalogue revalidation and one day for aggregate popularity, not provider validity guarantees or measured performance targets. They never authorize an automatic fetch by themselves. [B5]

Catalogued URLs, bottle locations, cask icons/artifacts, source links, and changelog links remain inert. No metadata-driven fetch, arbitrary redirect, tap clone, Git history walk, or download is permitted. Definition-history links are not upstream changelogs. Source paths/checksums and shallow/local history coverage should be labeled rather than silently fetched to complete detail pages.

### 6.4 Native candidates and update advice

Proposed `CandidateAdvice` fields are `advice_id`, installation/release refs, optional native policy candidate, all candidate offer/source refs, native comparator result/provenance, effective policy context, target applicability, metadata/policy/installed/trust revisions, generated time/expiry, stale/partial flags, and typed skip/block/unknown reasons.

- **APT:** Preserve native priorities, target release, source order, holds, desired selection, native/foreign architectures, and phased eligibility. Installed version, policy candidate, requested version, and resolver-selected install version differ. Phasing output includes outcome and available percentage, not machine ID or a synthesized cohort. A newer version may be held, pinned, phased out, unavailable for the root, or unsuitable under policy. No override makes the row look upgradable.
- **APK:** Preserve world constraints, tags, identity hashes, provider priority, compatible architectures, installed repository tags, and source snapshots. A best-match JSON query is not all versions; recursive selection is not an old/new transaction plan. Full world effects belong to transactions. Return candidate applicability only from a supported native policy/solver projection.
- **Homebrew:** Preserve raw version/revision/version_scheme, formula kind/channel/HEAD, cask comma/build/`latest`, pins, auto-updates, target variants, and explicit greedy selection policy. Without an accepted native comparison path, show available definition/version evidence and `comparison=unknown`; do not report authoritative outdated counts. Receipt SCM revision does not establish current remote HEAD. Greedy latest can require download/hash and is not this read capability. Minimum-version selection is not a pin. [B3], [B7]
- **All providers:** “Candidate exists” does not establish complete installability, a security fix, retained recovery bytes, or authorization. No advisory severity/fix conclusion is computed here. External security findings can attach by their exact subject/evidence/revision through the security plan.

## 7. P07: dependencies, capabilities, and bounded graphs

A flat list of package-name strings loses native meaning. Proposed `DependencyExpression` fields are subject release/installation, graph kind, native relation kind, raw expression, structured AND/OR/native predicate tree, operator/version text, name/capability namespace, architecture/profile/tag qualifiers, declaring source revision, optional selected satisfier refs, evaluation context, and unresolved/unsupported reason. Preserve the raw expression even when a supported typed projection exists. A parser must not pretend to be a native solver.

Keep at least these graph kinds separate: `installed_recorded_runtime`, `available_definition_declared`, `native_current_satisfaction`, `native_candidate_satisfaction`, `source_build`, and `conditional_install`. An edge carries evidence, time, root/provider generation, direction, direct/transitive status, strength, and coverage. Derived SDK edges retain every contributing evidence reference; the SDK does not upgrade their strength.

- **Debian:** Preserve alternative groups, conjunctions, version operators, architecture qualifiers/restrictions, Multi-Arch, versioned Provides, Pre-Depends/Depends/Recommends/Suggests, Conflicts, Breaks, and Replaces. A reverse declared edge is not proof that the package is the active satisfier. Replaces is not synonymous with deletion. Built-Using/Static-Built-Using remain build-source edges. [D4]
- **APK:** Preserve native operators, negative constraints, tags/hashes, name/cmd/so capabilities, versioned/unversioned provides, provider priority, replaces/replaces-priority, install-if, reverse install-if, and world requirements. v3.0.9 stores recommends but does not use it for active solving. Virtual metapackage changes are actions; reading a virtual package is not proof of an installed payload. [K3], [K7]
- **Homebrew:** Receipt runtime dependencies include exact recorded versions/revisions when present, including cask-to-formula and cask-to-cask arrays. Current catalogue build/test/recommended/optional/runtime requirements and `uses_from_macos` target bounds form a separate graph. Retained kegs can have different recorded edges. Missing targets remain unresolved; do not silently bind by basename or current latest definition. Conflicts/requirements are declarations, not a complete solver. [B3]
- **Future:** RPM rich dependencies and obsoletes need typed provider nodes; pacman dependency/reason semantics remain native. WinGet manifest dependencies do not establish a generic reverse/file-owner graph.

Queries take exact subject refs, graph kinds, relation filters, direction, depth, node/edge budget, target context, and optional native satisfaction projection. Initial maximums are depth 16, 4096 visited nodes, and 16,384 returned/visited edges per query. Batch at most 128 roots under the same aggregate limits. Return explicit unexpanded frontier, truncation, unsupported predicates, and graph-source coverage. Cycles and duplicate capability providers must terminate deterministically. A bounded continuation binds the same generations and retained visited/frontier state; if that state cannot fit, return a truncated result, not a fabricated complete closure.

Build compact adjacency and reverse indexes once per requested graph generation in O(V+E), not once per visible row. Do not build the complete available graph for base inventory. SDK derived reverse graphs describe only the loaded complete scope; label a loaded-row graph incomplete when source coverage is incomplete. Removal safety and full resolver effects remain transaction queries even when a reverse graph looks empty.

## 8. P08–P09: ownership, receipts, measurements, and cached artifacts

### 8.1 Exact file claims and owner lookups

`PackageFileClaim` proposes installation/release ref, manifest source/generation, root context, lossless native path representation, declared type/link target, optional expected digest/algorithm/mode/owner metadata, conffile/protected flags, and evidence strength. A package name attached to a path is a database claim, not filesystem UID/GID ownership, exclusive ownership, observed existence, or verified bytes.

`FindOwners` accepts up to 128 exact root-qualified targets. It returns a result for each input: `claimed`, `multiple_claims`, `no_recorded_owner_with_complete_coverage`, `unknown`, `inaccessible`, `unsupported_path_encoding`, `missing_database`, or `gone`. Include queried path, native matching mode, direct versus symlink-target lookup, resolved target evidence if separately authorized, matching installation refs, diversion/alternative relations, manifest coverage/revision, and observation time. A negative answer requires complete relevant provider coverage. Directory containment alone cannot produce the strong negative or native-owner label.

- **dpkg:** Native file fields and `.list`-style storage use newline framing; `dpkg-query -L/-S` can mix localized diversion prose. Do not scrape that output or claim arbitrary filename-safe results. A version-tested direct database reader may supply framed native claims only for representable inputs with declared format coverage; unsupported encodings/names remain explicit. A stronger native ownership adapter must prove its framing. Preserve multiple owners/diversions and alternatives as separate evidence. Script-generated files and alternatives may be absent from manifests. [D1]
- **APK:** Version-tested installed contents can provide direct file/directory claims. Native v3 owner lookup can fall back through an absolute symlink target; preserve `direct` versus `path_target` evidence. This fallback must not bypass root confinement or filesystem grants. Available indexes do not contain complete installed manifests; obtaining an artifact to inspect its manifest is an explicit separate download/inspection decision. [K3]
- **Homebrew:** A file observed inside a selected keg is scoped containment evidence. An external app/cask artifact declaration is intended location, not complete installed ownership. Link observations, Installer receipts, and actual bundle metadata are independent facts. Do not infer ownership of all `/Applications`, prefix, or launchd paths. Receipt-only inventory does not walk payload trees. [B3], [B8]

Use existing `FilesystemTarget` root generation and lossless `FilesystemPath` encoding where the caller has that grant. A native package-database path can be returned as an inert manifest name without granting access; resolving it to a filesystem target requires an independent authorized root mapping. No broad host root is synthesized from a package grant. POSIX byte names and Windows UTF-16 names must round-trip without Unicode normalization; escaped display names are never lookup input. Reject ambiguous framing rather than guess a path. Any symlink-target request states whether target observation is permitted and remains inside held authority.

### 8.2 Provenance and selected inspection

`ReceiptEvidence` proposes source file/record reference, format/version, installation subject, recorded fields, revision/digest strength, observation time, parse coverage, and conflicting/absent facts. Never send complete receipt/config blobs merely to support a table. Source metadata and uninstall artifacts remain untrusted claims. Homebrew's recorded metadata is not command authority; current security fixes around removal metadata must not be undone by trusting local uninstall instructions. [B1]

Conffile and protected-path inspection returns declared paths, expected hashes/flags, policy and pending candidate existence, not configuration contents. `.apk-new` metadata and Debian conffile declarations do not authorize replacing or merging files. Script/trigger/hook inspection initially returns types/presence and execution-risk disclosure. Reading bounded bodies requires a separate sensitive-content grant; never run hooks to discover effects. Debconf template/answer/reconfiguration work is routed to transactions and must not inventory secret databases.

Verification is a separately requested, scoped workload using the generic future job/evidence boundary. Record expected digest provenance, observed digest/algorithm, object identity before/after, bytes inspected, skipped paths, and per-file result. Dpkg stored-MD5 checks are limited database comparisons, not security attestation. APK audit backup/system/full scopes and xattr/mode/content work differ. Never silently run a whole-tree audit, follow an out-of-root symlink, inspect special-file contents, or turn missing expected hashes into verified files. Hash equality does not establish source trust or runtime bytes.

### 8.3 Measurements and cached artifacts

`PackageMeasurement` contains subject/path scope, measurement kind (`metadata_installed_estimate`, `logical_bytes`, `allocated_bytes`, `cache_bytes`, or `potential_reclaim_estimate`), optional value/unit, time, generation, traversal policy, entries/bytes visited, deduplication policy, partial/skipped counts, and caveats. Do not equate approximate installed size, download size, logical length, allocated disk space, and reclaim. Hardlinks, APFS clones, compression, shared resources, and unreadable subtrees make naive sums wrong. Unknown is not zero.

`CachedArtifactObservation` contains explicit cache-scope reference, inert path/object evidence, native filename/format, optional size/time, declared digest/source, observed digest only if requested, linked release/definition candidates, attribution method/strength, verification status, and presence/staleness. Filename resemblance alone is weak attribution. Cache presence is not installation or guaranteed future offline availability. “Ready offline” requires exact required artifacts and metadata/policy evidence, not a count of cached files; full resolved-set readiness belongs to transaction planning.

Inspect only configured authorized caches. Homebrew cache paths can be user-configured; no inherited environment or arbitrary user-cache crawl supplies authority. Read a selected manifest/cache once and reuse bounded indexes for batched lookups. Deletion/cleanup previews, cleaning, autoclean, sync, download, and retention changes belong to transactions. Measurements never promise exact reclaim or safe deletion.

## 9. P10: package relationships, history, and update aftermath

### 9.1 Join contracts and evidence strength

`PackageRelation` proposes relation kind, typed from/to references, contributing evidence refs, root/namespace, observation interval, direct/derived flag, strength, ambiguity, and coverage. Useful relations are `claims_file`, `observed_contains`, `links_to`, `built_from`, `available_from`, `has_candidate`, `service_declares_path`, `service_runs_process`, `process_executes_object`, `process_maps_object`, and `time_correlated_with_change`. “Installed from” needs historical proof; otherwise use current-availability or receipt-claimed-origin relations.

A selected process-to-package query must:

1. Start with a current qualified `ProcessRef`, not PID or executable basename.
2. Observe executable path/object and root/mount context through an explicitly granted process/filesystem enrichment. Existing executable text alone supports only a weaker path association.
3. Resolve exact ownership in the same native root/database and relevant namespace. A container `/usr/bin/x` must not be looked up in the host database by matching text. Do not enter namespaces or mount another root implicitly.
4. Retain object identity/deletion evidence and read interval. A renamed/replaced executable or deleted mapped library may differ from current on-disk package bytes.
5. Return multiple/unknown associations and failed permissions. Do not collapse interpreter, wrapper, script, plugin, and data ownership into one package.

Selected file-backed mappings need their own explicit grant and resource budget. Linux maps paths have escape/deleted-suffix ambiguities; use native object/device/inode evidence where possible and retain ambiguity. Do not scan every host process's maps during package polling. Native executable-object/mapping projections and namespace/root bindings are dependencies of the process/filesystem workstreams, not existing fields. [C1]

For services, preserve manager + native scope/domain + name and manager generation when available. Unit fragment/source/drop-ins, configured executable, live MainPID association, qualified live process, and package-owned service declaration are different edges. The package owning a unit file need not own its executable or workload. MainPID must be requalified against a live process before resource joins. Homebrew catalogue service declarations can support expected-service relations, but actual launchd/systemd records determine native presence and state. Do not infer domain solely from `sh.brew` naming, or run `brew services` to fill gaps. Darwin launchd remains partial/read-only. Existing Windows SCM observation does not imply a Windows package provider. [C2]

SDK may present package-associated process/service CPU or RSS as a scoped union of qualified observed processes. Deduplicate process refs, retain shared/ambiguous associations, state time windows, and do not claim exclusive package resource consumption. No process launch, service restart, kill, or registration follows a join.

### 9.2 Bounded local history and advice

Proposed `PackageHistoryEvidence` contains provider/root, source/log identity and revision, bounded native entry reference when available, interval, sanitized actor/action/package/version facts only when a version-tested parser supports them, raw-diagnostic reference if separately authorized, and rotation/gap/coverage. Local log indexes are not globally durable operation IDs. APK log prose remains diagnostic evidence unless a tested parser can establish a specific fact; it is not an invented recoverable transaction API. Homebrew definition Git history is neither install history nor upstream changelog. No Git execution or remote history fetch occurs for a detail page.

Correlate history to service/process changes by time and exact evidence only. Label temporal correlation, not causation. Direct dpkg actions, external managers, disabled/rotated logs, clock changes, and interrupted writes can leave gaps. Durable cross-host timelines belong outside Broker.

Proposed `RestartAdvice` contains observed indicator kind/source, affected package/path/process/service refs, native root/boot, evidence time, reason, confidence/coverage, and `required`, `suggested`, `not_observed`, or `unknown`. Debian `/run/reboot-required` and its package list are convention/policy evidence, not comprehensive kernel/service detection. APK has no universal established reboot-required contract; retain diskless/root-persistence and kernel coverage limitations. Selected stale executable/mapping evidence can suggest restart, but current disk ownership does not prove resident bytes are updated. Optional needrestart execution is not accepted here and may itself invoke configured code. [C1], [C3]

Display advice beside update evidence without automatically restarting, rebooting, repairing, or fetching packages. Service actions use their independently authorized native lifecycle; package success cannot be promoted to service health or reboot completion. Security severity and vulnerability remediation matching remain separate.

## 10. P11: authority, consistency, caches, and limits

### 10.1 Permission and no-execution classes

These are proposed capability distinctions, not new grants currently available. Native filesystem/OS privilege must be checked independently from application authorization. Root execution context is not consent; no automatic sudo/doas/Polkit/UAC, user switch, askpass, login shell, or namespace entry is introduced.

| Read class | Authority and allowed effects | Forbidden implication |
| --- | --- | --- |
| Base installed observation | Existing package policy and readable configured metadata; no new default expansion | Does not authorize payloads, arbitrary paths, network, native code execution, or catalogue refresh |
| Selected metadata/configuration | Explicit provider/root + field-group grant; bounded approved metadata files; sanitized output | No secret/config dump, provider initialization, scripts, plugins, migrations, or inferred filesystem root |
| Offline native catalogue/policy | Exact provider/root/source set, read-only/no-network adapter mode, declared incidental-write guarantee | Cached data can be stale; absence cannot trigger refresh. A tool's “offline” flag does not waive executable policy or sandbox hooks |
| Payload/file/cache inspection | Separate granted roots/targets; metadata versus content/hash authority; bounded scope/job | No symlink escape, special-file content, whole-host scan, delete, merge, or write |
| Public catalogue network | Explicit approved source/egress/cache-write grant and request/revalidation policy | No local inventory upload, native repository refresh, artifact fetch, arbitrary URL, credential helper, or tap/provider update |
| Native adapter execution | Separately accepted artifact/ABI/service/provider policy, if any; negotiated supported read roles only | Structured output alone is not approval. No shell, arbitrary argv, plugin path, environment, or client-selected executable |
| Export | Explicit audience/destination and field policy applied by SDK/consumer | Observation does not authorize file writes or remote upload |

All new enrichment/network/content/adapter capabilities default denied until granted. Existing Console-only local Home conveniences do not alter SDK/remote deny-by-default filesystem behavior. Cache keys include effective authority so privileged metadata cannot leak to another subscriber. Revocation ends access and invalidates cursors/derived caches; retained presentation data must be marked unavailable under the new policy rather than silently refetched through broader authority.

Treat configuration, receipts, names, paths, dependency expressions, descriptions, URIs, JSON, signatures, and native errors as hostile. Validate bounds before allocation/decompression, confine held-root opens, reject substituted symlinks/special files, and escape terminal/markup output. Do not follow links in descriptions automatically. For public HTTP, enforce the approved origin, TLS verification, redirect policy, response/media/schema bounds, deadlines, and egress restrictions; DNS/redirect changes must not bypass SSRF policy. No credential-bearing URL or inherited proxy/environment dump crosses the wire.

### 10.2 Consistency, continuation, and invalidation

Installed polling is an observation, not a transaction history. Filesystem notifications can invalidate caches; they do not prove every transition. Preserve current `instance_id`, source generation, sequence, snapshot boundaries, loss, and resync behavior. Only a complete relevant enumeration can establish membership absence. A failed read or incomplete prefix must not remove old rows. Partial field coverage can coexist with complete membership; expose both. Joining partial pages cannot manufacture completeness.

Use separately keyed immutable cache domains:

| Domain | Key and invalidation inputs |
| --- | --- |
| Installed summaries/details | Host/provider/root/authority, projection, installed revision, format/adapter version; invalidate on database/root/prefix replacement and relevant metadata changes |
| Repositories/trust/policy | Effective config, preferences/world/extended-state, architecture, trust/credential-binding revision, adapter version; invalidate candidate/repository views without deleting installed evidence |
| Catalogue snapshots/search | Source set, snapshot/digest, target OS/version/architecture/language, projection/ranking version, authority; public target-independent documents may be shared without inventory upload |
| Candidates | Installed + catalogue + policy + trust input revisions, target and native comparator/resolver version; any changed input makes old advice stale, not silently recomputed under a displayed revision |
| Graphs/reverse indexes | Graph kind + declaring generation + native satisfaction context + projection; source graph and installed graph remain separate |
| Owners/manifests | Provider/root/mount context, manifest generation, exact path bytes, matching mode, authority; file bytes have separate object/revision evidence |
| Measurements/history/joins | Exact requested scope, evidence generations, process/boot lifetime where relevant, limits and authority; short explicit TTLs never replace identity checks |

Native contexts with process-global state or uncertain thread safety use one serialized read worker per provider/database. Coalesce identical authorized work, not different projections/roots/policies. Do not acquire package write locks or alter caches merely to make an inventory look atomic. If an accepted native read needs a lock, disclose its scope and bound wait. A cancelled caller stops publication promptly; resource admission stays charged until any non-preemptible native call actually returns. Do not spawn unlimited timeout goroutines or detach readers.

The Broker owns only explicitly bounded transient/optional Broker-owned caches. Persistent public catalogue retention, if chosen, needs an explicit owned directory/size policy; it is not written into package-manager caches. Fleet catalogue/advisory retention remains external. No process-global unbounded cache is justified by a transient deployment.

### 10.3 Initial resource contract

These are proposed admission defaults to validate on target hosts, not benchmark results or guarantees that every catalogue fits. Operators may lower them. Raising a limit requires a documented supported deployment budget; it never silently changes base inventory limits. Count native/provider work before serialization, not merely wire pages.

| Workload/resource | Initial bounded contract |
| --- | --- |
| Base installed snapshot | Preserve existing 64 MiB input, 65,536 rows, less-than-8-MiB encoded result, five seconds, one collection gate, and Homebrew-specific limits |
| Typed read response | 512 KiB encoded frame including envelope/cursor/evidence; default 256 rows, max 4096 requested except search; a single oversize row fails explicitly |
| Selected details/comparisons/owner subjects | At most 128 exact subjects per request; 16 KiB descriptions, 4096-byte versions, 1 MiB individual metadata objects; aggregate 64 MiB read budget and five-second default deadline |
| Search | 256-byte text/eight terms; default 50, max 256 results per page; deterministic finite matching; no regex or remote request per query |
| Catalogue fetch | One in-flight fetch per approved source and two per runtime; 30-second default deadline; 64 MiB wire bytes, 256 MiB decoded bytes, 32:1 expansion ceiling, 1 MiB object, explicit per-document record cap of 250,000 |
| Catalogue/cache memory | 256 MiB aggregate runtime budget for decoded records, compact indexes, retained generations, and staging; at most two generations per source; reserve staging before fetch so old+new cannot exceed budget |
| Native optional read worker | One per admitted database, at most two runtime-wide; deployment must enforce a measured RSS ceiling, initially 256 MiB, plus input/output/deadline limits. Unsupported isolation/ABI means no capability, not an unbounded in-process fallback |
| New revision-bound continuations | Four active per session, 16 runtime-wide, 60-second lease, authority/query/generation bound; eviction/expiry is explicit. They do not pin unlimited native resources |
| Graph traversal | Depth 16; 4096 nodes; 16,384 edges across all roots; frontier/visited state charged to the same cache/request budget |
| Selected manifests/tree metadata | Default 65,536 visited entries and 64 MiB metadata/name input per request; five-second read budget; paged output. No base-inventory payload traversal |
| Hashing or disk measurement | Explicit target list/scope; default 256 MiB content bytes, 65,536 entries, 30 seconds; enforce independent byte/entry/time limits and report partial coverage; use generic job/evidence lifecycle when not a bounded unary read |
| Local history | At most 1 MiB source bytes and 256 entries per request, selected native sources only; rotation and unparsed/remaining range explicit |
| SDK derived views | Caller-selectable scope with default 64 MiB derived-index budget and bounded node/edge counts; eviction cannot silently mark partial data complete. Stream exports instead of assembling a second full inventory |
| Transport | Preserve current byte credit and eight outstanding payload frames; no unbounded per-row queues. Apply ordered frames and explicit gaps/resync; do not silently drop observations |

If a native API allocates all matches first, narrow its selectors or reject before invoking a request that cannot fit its supported budget. Page slicing afterward does not solve provider memory cost. A catalogue beyond admitted size returns a clear resource/coverage result; no truncated catalogue can claim “no match.” Cancellable decoding and admission checks must run between bounded work units. Idle resources close on expiry, revocation, disconnect, and runtime shutdown.

### 10.4 Workloads and measurements required

Measure cold parse/index build, warm unchanged revision, selected detail, cached search, all-version paging, exact 128-path owner batch, graph expansion, cached candidate lookup/native policy work, payload measurement, cancellation, slow readers, and reconnect separately. Record wall/CPU time, allocations, peak Go/native RSS, handles, native calls, bytes read/decoded/hashed, network requests/bytes, cache writes, cache hit rate, and response frames. Prove no provider execution/network/payload reads for base inventory through instrumentation, not just a UI observation.

Required scale fixtures are 100/10,000/65,536 installed rows; many Homebrew kegs/cask timestamp generations and 16 prefixes; 250,000 catalogue entries with multiple offers/architectures; 4096-node/16,384-edge cyclic and high-fanout graphs; 128 owner requests spanning shared/unowned/inaccessible paths; and the declared over-limit cases. Use ordinary local Darwin and real minimal Linux hosts as well as remote disposable machines. Measure coexistence with active process/service watches and eight-frame slow consumers. Do not borrow Cork marketing numbers or treat existing synthetic transport results as package/UI benchmarks. Tune numeric budgets only from retained reproducible measurements and documented supported workloads.

## 11. P12: SDK and frontend consumption

### 11.1 Additive protocol and SDK migration

1. Keep `InstalledPackage` fields 1–11, current record IDs, `packages` operations, and `Client.Packages(ctx)` semantics unchanged. Add only optional typed summary references/facts where cheap; detailed resources use the new typed read boundary. Do not ship duplicate legacy/new inventory collectors.
2. Add provider/read capability negotiation with schema/adapter versions and field/operation/offline/limit declarations. Introduce proposed typed package-read request/result discriminants additively; reject unknown operations and mixed telemetry/filesystem/service/package payloads before native work. Unknown protobuf fields alone are not capability negotiation. Review generated Go and protobuf JSON compatibility. A framing/wire-version change is unnecessary only if the existing v1 transport safely carries the additive domain with strict dispatch; otherwise require an explicit new negotiated wire version, not reinterpretation.
3. Add explicit SDK page iterators and selected detail/search/owner/graph/advice calls. Keep capability checks visible and memoized within the correct provider generation. Default helpers never refresh, enrich, scan, or retry with another provider. Expose stale cursor, unsupported ABI, denied field, missing metadata, and partial coverage distinctly. No automatically assembling “all packages” helper without caller-provided memory/deadline limits.
4. Reuse ordered watch reconstruction. Provide immutable bounded package indexes and incremental change access so joins do not call cloning `View.Snapshot()` per row/frame. Maintain one ownership boundary: clone input once as required or retain immutable owned records; return copied/immutable projections. Do not expose mutable protobuf pointers or rely on a separate stale frontend cache as truth.
5. Join by host/provider/root-qualified installation refs, release/definition refs, source snapshot IDs, exact path/object evidence, qualified process refs, and native service refs. Carry evidence/coverage through each derived result. A join with mismatched generations returns stale/mixed-time evidence explicitly or requires a fresh requested read; never silently claims atomicity.
6. Export a bounded native evidence envelope with schema version, subjects, source revisions/times, native versions/architectures/states, coordinates and mapping provenance, relations, limitations, and field presence. Stream JSON/JSONL or typed tabular projections under caller destination/audience policy. Escape controls and neutralize spreadsheet formula injection; CSV quoting alone is insufficient. Do not include secrets or raw scripts/configuration by default. SBOM-specific serializers and advisory correlation stay in the security plan; Brewfile provisioning/export semantics stay in transactions/SDK's separately scoped manifest work.
7. Migrate Console's existing pinned dependency and every other package caller together when the implementation is ready. Preserve old-broker installed-only behavior with visible unsupported richer views, not fake empty catalogues. Remove frontend-derived package parsing/ownership assumptions during cutover rather than retaining compatibility shims or two identity conventions.

Format-ready means optional display name/synopsis, raw native version/revision/channel, architecture/target, state labels, reason/pin/hold explanations, source/trust badges, freshness/coverage labels, source links, unit-qualified sizes, and escaped names are available alongside stable references. SDK must not preformat away raw facts, localize native identifiers, infer a severity, or make display labels authorization input.

### 11.2 Views, not collectors

- **Installed:** Provider/root selector; full native state with installed-only display filter labeled; every keg/multiarch row; optional intent/pin/link/source/age columns; explicit stale/partial status.
- **Package detail:** Separate installed evidence, available definition, source/build/provenance, declared license, target/bottle/cask artifact context, lifecycle, receipts, and caveats. A cached definition must not overwrite a receipt's installed version.
- **Repositories/trust:** Configured versus cached targets, enablement, sanitized endpoint, source revision/validity, verification strength and errors, scoped key/trust presence, and credential mechanism presence without values.
- **Discover/search:** Exact source/target/snapshot and offline/network state; kind/alias/source filters; cached result ranking; optional installed badge from a qualified SDK join. No “installed” badge from public catalogue fields and no network per keystroke.
- **Versions/updates:** Installed versus candidate versus other offers; comparator unknown; holds/pins/phasing/world blocks; explicit refresh age; no unsupported authoritative outdated total or security verdict.
- **Graph:** Toggle recorded-runtime/current-definition/native-satisfaction/source-build views; visible alternative/capability/unresolved nodes; depth/frontier/coverage; no “safe to remove” inference.
- **Files/owners/cache:** Database claims versus observed containment versus verified content; exact source/root; selected payload read/measurement action; unknown/shared/reclaim caveats. File preview remains separately granted.
- **Related activity:** Native services and qualified processes, mapping/object evidence, time windows, deduplicated shared resource associations, and local history gaps. Restart/reboot is advice; action controls belong to their independent capabilities.
- **Presentation policy:** Tags, columns, display sorting, localization, accessible keyboard/navigation, debounce, notifications, and menu-bar summaries belong to consumers. Target/prefix migration comparisons can reuse evidence but cannot imply Cellar copying, exact restore, or provisioning. Fleet baselines/rollouts consume exports externally.

BrewUI workflow research and Cork's public product descriptions inform information architecture only. Do not copy AGPL UI code/assets or inspect/reuse Cork's restricted implementation. Provider semantics here derive from official Homebrew interfaces, not either GUI's command wiring. A package UI must retain its own package row; hiding the presenting application's cask is not a general inventory rule.

## 12. Six implementation phases and acceptance gates

No implementation or acceptance command runs as part of this document. Each phase below describes future deliverables and observable native acceptance. A capability is enabled only after its own gates pass, not merely after a cross-build.

| Phase | Concrete implementation work | Exit condition and dependencies |
| --- | --- | --- |
| W0 — contracts and native boundary decision | Finalize P01/P11 typed schemas, capability/read permissions, identity/revision/coverage semantics, resource accounting, and additive protocol negotiation. Identify exact supported formats/artifacts and source/license obligations. Select or explicitly leave unsupported the APT/APK native read boundary and Homebrew authoritative comparison. Align generic jobs, filesystem/process/service evidence, and security references with their owners. | Fixture schemas preserve current IDs and optionality; old/new protocol incompatibilities fail closed; dependency/deployment decisions name supported ABI/service versions, offline/write guarantees, isolation, and licensing. No dependency or execution exception is presumed. |
| W1 — installed evidence | Extend selected dpkg/Homebrew receipts and add APK text-database/world format adapters; cheap provider discovery/capabilities; reason/state/source/build projections; retained/link/pin facts under known versions. Keep narrow base collector and limits. | Native Debian/Ubuntu, Alpine v2/v3, and Darwin scenarios below prove no execution/network/payload traversal; identity/presence/coverage remain truthful under replacement, malformed fields, permission denial, and missing metadata. Unsupported layouts never become empty success. |
| W2 — selected graph/ownership | Add P07 expressions and compact indexes; selected per-package manifests/owner batches; receipt/config declarations, source edges, artifact/cache metadata and bounded measurement; qualified process/service relation consumption. | Exact path framing, multiowner/diversion/symlink distinctions, runtime versus definition graph, root isolation, graph truncation, and non-exclusive containment all pass native/security cases. Missing cross-domain object evidence produces weaker/unknown joins, not guessed edges. |
| W3 — native repositories and offline catalogues | Add P03 source/target/trust observations, P04 cached available/version pages, P06 native comparisons/candidates through only accepted adapters; local history and restart advice. | Source expansion/precedence, trust/freshness, offline enforcement, ABI detection, native version order/policy, and generation cursors pass deployed targets. No source filename guessing, silent cache regeneration, or unapproved adapter execution. Transaction plans/changesets remain outside this work. |
| W4 — explicit public catalogue and SDK views | Add P05 Homebrew HTTP/JSON fetch/cache/search and optional aggregate popularity; implement bounded SDK iterators/indexes/evidence export and common consumer views. Preserve Homebrew candidate unknown where no native comparator is accepted. | Native HTTP/cache tests prove explicit egress, no inventory upload, atomic promotion/304 correctness, denial/SSRF handling, bounded parsing, and cached search without network. Both consumers share typed joins; no frontend collector is introduced. |
| W5 — migration and release acceptance | Upgrade real SDK consumers, remove obsolete frontend derivation, document actual enabled capabilities/provider versions and measured budgets; run contract/security/native/performance acceptance with evidence retention. | All requested implemented read capabilities satisfy their declared native matrices. Gated or unsupported capabilities are explicit. No build-only runtime claims, fake fallback, silently narrowed coverage, or invented performance results. |

### 12.1 Required denial and hostile-input acceptance

- Deny package enrichment, payload content, cache root, native adapter, catalogue egress, and export independently. Confirm every denial leaves base inventory usable where permitted, does not trigger another provider, and leaks no broader cached metadata.
- Exercise revoked root generations, changed authority, cross-session/cross-query/cross-target cursors, expired/evicted catalogue snapshots, broker/source-generation restart, gaps, failed page reads, and stale last-good views. No incomplete response confirms removal or “no owner/no update/no match.”
- Feed oversized/duplicate/malformed deb822 and JSON fields, invalid UTF-8, unknown state/format enums, excessive cask timestamp trees, hostile native paths, newline-framing ambiguity, controls/ANSI/markup, formula-leading CSV cells, cyclic dependency expressions, high-fanout capabilities, and alias/rename conflicts. Confirm bounds before allocation and escaped output without changing lookup identity.
- Replace metadata/root paths during held reads; substitute directories, symlinks, FIFOs/devices, or out-of-root links. Confirm explicit races/partial data and no special-file read or escape. Include hardlinks/shared artifacts and inaccessible directories in size/owner tests.
- Test expired/unsigned/wrong-key metadata, changed source identities, declared-but-unverified signatures, malicious source URLs/userinfo/query secrets, cross-origin redirects, private-address redirects, bad media types, decompression bombs, truncated arrays, 304 without cache, corrupt disk cache, and failed refresh with a valid old snapshot. No insecure fallback or stale-error erasure.
- If any native adapter is accepted, test missing/wrong SONAME/ABI/service, crashes, unavailable read roles, incidental write attempts, native global-state concurrency, blocked calls, worker limits, slow output, cancellation, and privilege mismatch. A killed request cannot release its resource charge while native work still runs.
- Confirm descriptions/receipts/Bundle files/uninstall metadata/returned diagnostic text never execute. No Git helpers, Ruby evaluation, shell startup, environment dump, authentication prompt, `Win32_Product`, repair, key import, or package/database migration occurs during evidence reads.

### 12.2 Required real native scenarios

| Platform | Future native acceptance scenario |
| --- | --- |
| Debian/Ubuntu amd64 and arm64 | At least deployed dpkg 1.22.22/APT 3.0.3 plus a supported newer APT target, including 3.3.7 research behavior. Observe multiarch, every state-triplet variant, residual conffiles, triggers, manual/auto/hold, pins, phased eligibility, missing extended state, multiple equal-version origins/build hashes, source/Built-Using, configured versus fetched targets, stale/expired signatures, diversions/alternatives and unlisted script files. Compare versions with epoch/tilde/revision/native edge cases through the accepted native comparator. Read during an authorized disposable external writer; no false atomic snapshot/removal. Separate 3.1.6 history parsing and 3.1.7 compensation capability gates without executing compensation in this evidence suite. |
| Alpine musl, apk-tools 2.14.13 | Observe installed text database, world capability/tag/hash/conflict constraints, subpackage origin, broken flags, file/directory claims, protects/config metadata, multiple providers, native version suffix/revision cases, and cache-only behavior. Prove no v3 JSON assumption and no v2 prose scraping; wrong adapter ABI is unsupported. |
| Alpine musl, apk-tools 3.0.9 | Exercise tools-v3 with v2 distribution indexes/packages and supported v3 inputs separately; layered database/root context; fragment/variable precedence; intrinsic key identity; query-array memory and omitted-zero fields if an executable adapter is explicitly accepted; direct versus path-target ownership; install-if/reverse-install-if and inactive recommends. Inventory never converts the DB or opens for write/auto-refresh. Missing artifacts/manifests remain missing. |
| Darwin Apple Silicon and Intel | Real `/opt/homebrew`, `/usr/local`, custom authorized prefix, and multiple prefixes/kegs under tested Homebrew versions. Include 7.0-era pins/trust plus older receipt fixtures with field-specific coverage, newest/incomplete cask metadata, legacy Ruby markers, missing arch/source/reason, formula revisions/HEAD/version-scheme, cask `latest`/comma versions/self-update, links/pins, runtime versus current dependency graphs, cask formula/cask edges, shared/external artifacts, APFS/hardlink measurement caveats, and partial launchd visibility. No `brew`, Ruby, app launch, Git fetch, or remote HEAD check is permitted. Public catalogue can coexist with installed-only/no-network mode. |
| Cross-domain Linux/Darwin | Selected qualified process and native service joins prove root/namespace isolation, PID reuse resistance, replaced/deleted executable/mapping ambiguity, generated service/wrapper differences, and no basename-based ownership. Lack of executable-object or manager-path evidence remains unknown. |
| Unsupported/future targets | Windows native inventory, Homebrew Linux/WSL, RPM/DNF/zypper/pacman, MacPorts, and PackageKit remain unsupported until their separately approved provider/runtime suite exists. Verify truthful capability reports, not placeholder empty inventories. Future suites must cover WinGet contract/headless denial, MSI contexts/registry key paths, RPM parallel versions/backend changes, DNF service restart/backpressure/offline mode, Zypper schema drift, Arch partial-upgrade prevention, and MacPorts migration avoidance. |

Use disposable explicitly authorized native hosts and seeded public fixtures. Builds and cross-compilation are necessary integration checks, not proof of these native contracts. This planning task ran no build, test, formatter, package command, host scan, refresh, mutation, or benchmark.

## 13. Research-ID coverage and routing

This ledger covers all **136 `PKG.NATIVE.*` and 100 `PKG.BREW.*` IDs**. Grouped rows list exact stable IDs. `Pxx` identifies read-side proposals above. `T` means [native-package-transactions.md](native-package-transactions.md), including read-only action previews that are part of action planning. `S` means [package-security-sbom.md](package-security-sbom.md). `F` means a future-provider shape in section 3, not scheduled native support. `C` means consumer/orchestrator ownership in section 11. `G` marks a real adapter/version/policy gate, never an assumed exception. In mixed rows, only the named read facts belong here; all configuration/mutation verbs route to the named owner.

### 13.1 Portable and APT/dpkg IDs (61)

| Research feature IDs | Plan/owner and exact boundary |
| --- | --- |
| `PKG.NATIVE.MODEL.PROVIDER` | P01/P11: provider/root/adapter and capability context. |
| `PKG.NATIVE.MODEL.VERSION` | P06/G: native comparator and match predicates; no generic SemVer. |
| `PKG.NATIVE.MODEL.ENTITY` | P01/P02/P08: slots, releases, artifacts, repositories, and source packages remain distinct. |
| `PKG.NATIVE.MODEL.OPERATIONS` | P01/P11 permission inspection; T owns grant/configuration and action permissions. |
| `PKG.NATIVE.MODEL.SNAPSHOT` | P11: bounded snapshots, optionality, revision/freshness and resync. |
| `PKG.NATIVE.MODEL.PLAN`, `PKG.NATIVE.MODEL.TRANSACTION`, `PKG.NATIVE.MODEL.AUTHAUDIT` | T: resolved changesets, lifecycle/cancel/unknown outcomes, approval/idempotency/durable audit. P12 can export supplied read evidence, not design these mechanisms. |
| `PKG.NATIVE.MODEL.EXECUTION` | P01/P11/G: adapter transport/offline/ABI disclosure; no execution waiver. |
| `PKG.NATIVE.MODEL.SECRETS` | P03/P11 sanitized mechanism/presence only; T owns credential binding/removal. |
| `PKG.NATIVE.APT.INSTALLED`, `PKG.NATIVE.APT.METADATA` | P02/P11: full state triplet and selected metadata. |
| `PKG.NATIVE.APT.ARCH` | P01/P02 native/foreign/multiarch evidence; T owns architecture changes. |
| `PKG.NATIVE.APT.SOURCE`, `PKG.NATIVE.APT.LICENSE`, `PKG.NATIVE.APT.SIZE` | P02/P08/P09 source/build links, optional scoped license evidence, unit-qualified estimates. S owns SBOM/license format mapping. |
| `PKG.NATIVE.APT.FILES`, `PKG.NATIVE.APT.OWNER` | P08/G: bounded manifests and exact framed owner claims, diversions/alternatives and unknown coverage. |
| `PKG.NATIVE.APT.DEPENDS`, `PKG.NATIVE.APT.REVERSE`, `PKG.NATIVE.APT.PROVIDES`, `PKG.NATIVE.APT.CONFLICTS` | P07: native relation expressions/capabilities; T owns removal impact changesets, not reverse-name guesses. |
| `PKG.NATIVE.APT.REASON`, `PKG.NATIVE.APT.HOLD`, `PKG.NATIVE.APT.PINS` | P02/P03/P06 read reason/selections/preferences; T owns mark/hold/pin/selection writes. |
| `PKG.NATIVE.APT.PHASING` | P06/G: native eligibility, not machine-ID disclosure or forced update selection. |
| `PKG.NATIVE.APT.AVAILABLE`, `PKG.NATIVE.APT.CANDIDATE`, `PKG.NATIVE.APT.ORIGIN` | P04/P06/G: cached versions/offers/native policy candidate; no inferred installed origin. |
| `PKG.NATIVE.APT.INDEX`, `PKG.NATIVE.APT.REPOS.READ`, `PKG.NATIVE.APT.TRUST.READ` | P03/P04/G: effective config/index targets and actual trust/validity evidence. |
| `PKG.NATIVE.APT.REPOS.CREATE`, `PKG.NATIVE.APT.REPOS.UPDATE`, `PKG.NATIVE.APT.REPOS.DELETE`, `PKG.NATIVE.APT.TRUST.WRITE` | T: all source/key changes and their previews; no edits here. |
| `PKG.NATIVE.APT.CREDENTIALS` | P03 sanitized presence/mechanism; T owns bind/rotate/remove. |
| `PKG.NATIVE.APT.REFRESH`, `PKG.NATIVE.APT.DOWNLOAD`, `PKG.NATIVE.APT.CACHE.CLEAN` | T: native index refresh, download and cleanup/autoclean planning/application. P09 observes cache contents only. |
| `PKG.NATIVE.APT.CACHE.READ` | P04/P09: offline metadata/artifact presence and limits, not native refresh. |
| `PKG.NATIVE.APT.PLAN`, `PKG.NATIVE.APT.INSTALL`, `PKG.NATIVE.APT.UPGRADE`, `PKG.NATIVE.APT.REMOVE`, `PKG.NATIVE.APT.PURGE`, `PKG.NATIVE.APT.AUTOREMOVE`, `PKG.NATIVE.APT.REINSTALL`, `PKG.NATIVE.APT.DOWNGRADE` | T: all action modes, previews, effects, and apply. P06 advice is not a solver changeset. |
| `PKG.NATIVE.APT.HEALTH` | P02/P08/G: recorded broken state and explicitly authorized native audit/integrity evidence; no automatic `apt-get check` cache write or security attestation. |
| `PKG.NATIVE.APT.REPAIR` | T: configuration/trigger/fix-broken repair actions. |
| `PKG.NATIVE.APT.CONFFILES` | P08 declaration/path/hash/pending evidence only; T plus filesystem owner handles prompt/replace/merge policy. |
| `PKG.NATIVE.APT.DEBCONF` | T: template/question/answer/reconfigure boundary; no debconf database inventory here. |
| `PKG.NATIVE.APT.SCRIPTS` | P08 typed script/trigger/hook risk and selected authorized content; T owns any execution. |
| `PKG.NATIVE.APT.PROGRESS`, `PKG.NATIVE.APT.JSONHOOK`, `PKG.NATIVE.APT.LOCKS`, `PKG.NATIVE.APT.CANCEL` | T: execution protocols, JSON hook negotiation, write-lock contention, and interruption/reconciliation. No hook installation for read discovery. |
| `PKG.NATIVE.APT.HISTORY` | P10/G: bounded sanitized local history with rotation and gaps; parser version gate retained. |
| `PKG.NATIVE.APT.HISTORY.UNDO` | T/G: 3.1.7+ compensation; not universal APT rollback or data restoration. |
| `PKG.NATIVE.APT.REBOOT` | P10: observed reboot/stale-service advice; service/reboot actions remain separate. |

### 13.2 APK IDs (44)

| Research feature IDs | Plan/owner and exact boundary |
| --- | --- |
| `PKG.NATIVE.APK.FORMAT` | P01: engine/ABI/installed/package/index format evidence independently. |
| `PKG.NATIVE.APK.INSTALLED`, `PKG.NATIVE.APK.METADATA`, `PKG.NATIVE.APK.SOURCE`, `PKG.NATIVE.APK.ARCH`, `PKG.NATIVE.APK.SIZE` | P01/P02/P09: version-tested installed metadata/layers/broken flags, source origin, native architecture and size units. |
| `PKG.NATIVE.APK.QUERY.V3`, `PKG.NATIVE.APK.QUERY.V2` | P01/P04/P07/G: v3 structured query is executable-policy gated; v2 uses approved direct/native format adapters, never invented JSON or prose scraping. |
| `PKG.NATIVE.APK.FILES`, `PKG.NATIVE.APK.OWNER` | P08: installed manifests, direct/path-target evidence, root confinement and incomplete available-manifest coverage. |
| `PKG.NATIVE.APK.DEPENDS`, `PKG.NATIVE.APK.PROVIDES`, `PKG.NATIVE.APK.REVERSE`, `PKG.NATIVE.APK.CONFLICTS` | P07: native constraints/cmd/so capabilities/provider priority/reverse install-if/replaces semantics. |
| `PKG.NATIVE.APK.AUTOINSTALL` | P02/P07: install-if/virtual metadata and inactive recommends; T owns creation/deletion of virtual/world constraints. |
| `PKG.NATIVE.APK.WORLD`, `PKG.NATIVE.APK.PIN` | P02/P03/P06: original requirements/tags/hashes and native satisfiers; T owns all world/pin/mask writes. |
| `PKG.NATIVE.APK.AVAILABLE`, `PKG.NATIVE.APK.CANDIDATE`, `PKG.NATIVE.APK.ORIGIN.REPO` | P04/P06/G: cached offers/native candidates and installed-tag uncertainty; T owns complete world-transition plans. |
| `PKG.NATIVE.APK.REPOS.READ` | P03: versioned effective repository grammar/fragment precedence. |
| `PKG.NATIVE.APK.REPOS.CREATE`, `PKG.NATIVE.APK.REPOS.UPDATE`, `PKG.NATIVE.APK.REPOS.DELETE` | T: source edits and stranded-world-constraint action previews. |
| `PKG.NATIVE.APK.TRUST`, `PKG.NATIVE.APK.CREDENTIALS` | P03 read policy/key/verification and sanitized mechanism; T owns key/credential/TLS configuration changes. |
| `PKG.NATIVE.APK.REFRESH`, `PKG.NATIVE.APK.DOWNLOAD`, `PKG.NATIVE.APK.CACHE.CLEAN` | T: native refresh, exact/resolved download, clean/purge/sync previews and execution. |
| `PKG.NATIVE.APK.OFFLINE` | P01/P04/P09: no-network/cache readiness evidence; no-cache is not offline. |
| `PKG.NATIVE.APK.PLAN`, `PKG.NATIVE.APK.ADD`, `PKG.NATIVE.APK.UPGRADE`, `PKG.NATIVE.APK.DELETE`, `PKG.NATIVE.APK.PURGE`, `PKG.NATIVE.APK.REPAIR` | T: native changesets/world transitions, preupgrade/reset/prune, deletion/config purge and distinct repairs. |
| `PKG.NATIVE.APK.AUDIT` | P08/P09/G: explicitly scoped content/metadata audit and coverage; S owns vulnerability assessment. No automatic fix pipeline. |
| `PKG.NATIVE.APK.CONFIG` | P08 protected-path/`.apk-new` observations; T plus filesystem owner handles any merge/replace/policy change. |
| `PKG.NATIVE.APK.SCRIPTS` | P08 script/trigger/hook presence and selected sensitive reads; T owns execution. |
| `PKG.NATIVE.APK.PROGRESS`, `PKG.NATIVE.APK.LOCKS.CANCEL` | T: versioned execution progress, write locks, cancellation and unknown outcomes. |
| `PKG.NATIVE.APK.HISTORY` | P10: bounded local log evidence; no invented structured recoverable transaction history. |
| `PKG.NATIVE.APK.RECOVERY` | T: exact-artifact/world/root-persistence compensation; P09 supplies observed retained-artifact evidence only. |
| `PKG.NATIVE.APK.RESTART` | P10: native selected process/persistence/restart advice with unknown coverage, no universal APK signal. |

### 13.3 Future-provider and correlation IDs (31)

| Research feature IDs | Plan/owner and exact boundary |
| --- | --- |
| `PKG.NATIVE.FUTURE.RPM.INVENTORY`, `PKG.NATIVE.FUTURE.RPM.RELATIONS` | F/P01/P02/P07/P08: future native header/parallel-instance/rich-relation shape only. |
| `PKG.NATIVE.FUTURE.DNF.QUERY`, `PKG.NATIVE.FUTURE.DNF.REPOS` | F/P03/P04/G: detected offline service/read roles; T owns repository/key changes. |
| `PKG.NATIVE.FUTURE.DNF.PLAN`, `PKG.NATIVE.FUTURE.DNF.APPLY`, `PKG.NATIVE.FUTURE.DNF.OFFLINE` | F/T: native goals, download/apply/cancel and staged offline update actions, not inventory. |
| `PKG.NATIVE.FUTURE.DNF.HISTORY` | F/P10 read history evidence; T owns undo/redo/rollback/replay. |
| `PKG.NATIVE.FUTURE.ZYPPER.QUERY`, `PKG.NATIVE.FUTURE.ZYPPER.REPOS` | F/P03/P04/P10/G: typed resolvables/repositories/services/locks/restart evidence; T owns writes. |
| `PKG.NATIVE.FUTURE.ZYPPER.PLAN`, `PKG.NATIVE.FUTURE.ZYPPER.ROLLBACK` | F/T: check-coverage/download/native plans; optional Snapper belongs to its filesystem/recovery owner. |
| `PKG.NATIVE.FUTURE.PACMAN.INVENTORY` | F/P02/P07/P08: native local/sync/reason/file evidence; T owns reason changes. |
| `PKG.NATIVE.FUTURE.PACMAN.TRANSACTION`, `PKG.NATIVE.FUTURE.PACMAN.UPGRADE.POLICY` | F/T: prepare/commit/interrupt and Arch safe-refresh/full-upgrade policy. No live sync refresh for search. |
| `PKG.NATIVE.FUTURE.WINGET.INVENTORY`, `PKG.NATIVE.FUTURE.WINGET.OFFLINE` | F/P01/P02/P04/G: native local catalogue/correlation and contract/headless/offline gates. |
| `PKG.NATIVE.FUTURE.WINGET.SOURCES` | F/P03 read source identity; T owns source CRUD/refresh/trust/agreement/authentication actions. |
| `PKG.NATIVE.FUTURE.WINGET.TRANSACTION` | F/T: install/upgrade/remove/download/repair/cancel. |
| `PKG.NATIVE.FUTURE.MSI.INVENTORY` | F/P01/P02/P08: product/context/SID and limited component evidence; no Win32_Product. |
| `PKG.NATIVE.FUTURE.MSI.TRANSACTION` | F/T: installer progress/failure rollback limitations. |
| `PKG.NATIVE.FUTURE.MACPORTS.INVENTORY`, `PKG.NATIVE.FUTURE.MACPORTS.CATALOG`, `PKG.NATIVE.FUTURE.MACPORTS.OWNER` | F/P01/P02/P04/P08/G: safe registry/current-definition/registered-file shape; T owns requested flags, sync/selfupdate and package actions. |
| `PKG.NATIVE.FUTURE.MACPORTS.SNAPSHOT` | F/P10 read snapshot evidence only; T owns create/restore, without an exact-version/data-rollback claim. |
| `PKG.NATIVE.FUTURE.PACKAGEKIT` | F/P01/G: optional existing service/roles/offline limitations; T owns all transaction roles. |
| `PKG.NATIVE.CORRELATION.PROCESS`, `PKG.NATIVE.CORRELATION.MAPPINGS`, `PKG.NATIVE.CORRELATION.SERVICE` | P08/P10: root/object/process-lifetime/native-service evidence joins; no basename/PID-only attribution. |
| `PKG.NATIVE.CORRELATION.SBOM` | S: document/component/matcher design. P01/P02/P08/P12 supply native evidence and coordinate provenance only. |
| `PKG.NATIVE.CORRELATION.OUTAGE` | P10/C: time/evidence correlation, not causation; T/service owner handles repair/actions; fleet owner handles health gates and rollout. |

### 13.4 Homebrew IDs (100)

| Research feature IDs | Plan/owner and exact boundary |
| --- | --- |
| `PKG.BREW.001`, `PKG.BREW.002`, `PKG.BREW.003`, `PKG.BREW.004` | P01/P02: provider/prefix, every keg, stable cask, tap-qualified definition/alias/rename versus installation identity. |
| `PKG.BREW.005` | P06/G: raw native semantics, comparator unknown without an accepted authoritative route. |
| `PKG.BREW.006`, `PKG.BREW.007`, `PKG.BREW.008`, `PKG.BREW.009`, `PKG.BREW.010` | P02: target/arch, receipt intent/time/build, linkage/retained/keg-only and version-gated pin observations; no host-arch substitution or pin/link writes. |
| `PKG.BREW.011`, `PKG.BREW.012`, `PKG.BREW.013`, `PKG.BREW.014` | P07: installed runtime/current-definition/reverse/conflict/platform graph separation; T owns removal/installability changesets. |
| `PKG.BREW.015`, `PKG.BREW.016` | P04/P05: explicit official catalogue and cached finite search; public installed fields never host truth. |
| `PKG.BREW.017`, `PKG.BREW.018`, `PKG.BREW.019`, `PKG.BREW.020`, `PKG.BREW.021` | P02/P03/P05: display/license/homepage, source revision, and declared versus verified authenticity. S owns standards/security conclusions. |
| `PKG.BREW.022`, `PKG.BREW.023`, `PKG.BREW.024`, `PKG.BREW.025`, `PKG.BREW.026` | P02/P03/P08: bottle/attestation/build/HEAD/artifact/language/target declarations; no download, verification claim, or execution from metadata. |
| `PKG.BREW.027`, `PKG.BREW.028`, `PKG.BREW.029` | P02/P05/P08: separately authorized observed bundle version, inert caveats and lifecycle/replacements. |
| `PKG.BREW.030`, `PKG.BREW.031`, `PKG.BREW.032`, `PKG.BREW.033`, `PKG.BREW.034` | P08/P09: selected files/containment/artifact claims, measurements, cache observation/attribution; no exclusive ownership/reclaim/deletion promise. |
| `PKG.BREW.035`, `PKG.BREW.036`, `PKG.BREW.037` | P10: native service registration/status/process/resource joins; partial/read-only Darwin preserved. |
| `PKG.BREW.038`, `PKG.BREW.039` | P06/G: native advice and explicit greedy/latest/self-update selection context; T owns provider policy writes or fetch/download effects. |
| `PKG.BREW.040` | P02/P06 records local SCM revision/unknown HEAD freshness; T/G owns explicit remote HEAD fetch and cache effects. |
| `PKG.BREW.041` | P03/P05/P10: definition revision/history links versus upstream changelog; no implicit clone/fetch. |
| `PKG.BREW.042` | P05: explicitly authorized official public catalogue cache refresh only; not native provider update or a transaction side channel. |
| `PKG.BREW.043` | T: Homebrew/tap code/metadata update and its effects. |
| `PKG.BREW.044`, `PKG.BREW.045`, `PKG.BREW.046`, `PKG.BREW.047` | P03/P11/P12: allowlisted observed preference/proxy/analytics/support facts and policy disclosure; T owns provider preference writes. No environment or `brew config` scrape. |
| `PKG.BREW.048`, `PKG.BREW.049`, `PKG.BREW.050`, `PKG.BREW.051`, `PKG.BREW.052`, `PKG.BREW.053` | T: formula/cask install strategy/adopt/selected or scoped batch upgrades and full effects. |
| `PKG.BREW.054` | P06 reads pin/threshold/selection context; T owns policy changes/upgrade selection; S owns vulnerability filtering and fix conclusions. |
| `PKG.BREW.055`, `PKG.BREW.056`, `PKG.BREW.057`, `PKG.BREW.058`, `PKG.BREW.059`, `PKG.BREW.060`, `PKG.BREW.061` | T: formula/cask uninstall, separate zap, reinstall, link/unlink, formula/cask pin changes. |
| `PKG.BREW.062` | P03/P04: bounded tap identity/contents without Ruby/Git execution or required core/cask clone. |
| `PKG.BREW.063`, `PKG.BREW.064` | T: add/remove tap and package impact. |
| `PKG.BREW.065` | P03/G reads versioned tap/item/command trust evidence; T owns trust management and any implicit trust effect of installation. |
| `PKG.BREW.066` | P03/P08: code/script/privilege-risk declarations; no metadata execution or safety claim. |
| `PKG.BREW.067` | P01/G: doctor remains unsupported until independently accepted/version-tested structured provider execution; no hidden JSON/prose fallback or duplicate runs. |
| `PKG.BREW.068`, `PKG.BREW.069`, `PKG.BREW.070`, `PKG.BREW.071`, `PKG.BREW.072`, `PKG.BREW.073` | T: diagnostic fix and cleanup/autoremove/download-delete previews/apply. P09 supplies cache/size facts, not deletion machinery. |
| `PKG.BREW.074`, `PKG.BREW.075`, `PKG.BREW.076`, `PKG.BREW.077` | T/SDK manifest work: Brewfile export/import/check/reconcile. No general Ruby DSL parser/evaluator, lockfile, SBOM, or backup claim in this plan. |
| `PKG.BREW.078` | T: rename/cross-tap migration actions; P01 aliases never rewrite installed identity. |
| `PKG.BREW.079` | P01/P05/P12/C: target/prefix/host evidence comparison; T/fleet owner handles provisioning/migration plans. No Cellar copying or data restore. |
| `PKG.BREW.080` | T: historical version/extraction/compensation; P02/P09 expose retained evidence only, not rollback. |
| `PKG.BREW.081`, `PKG.BREW.082`, `PKG.BREW.083`, `PKG.BREW.084`, `PKG.BREW.085` | T/native service workstream: run/start/register/stop/restart/environment changes; P10 supplies only observed relations/state. |
| `PKG.BREW.086` | C/T: GUI self-upgrade lifecycle, not inventory or a hidden provider capability. |
| `PKG.BREW.087`, `PKG.BREW.088`, `PKG.BREW.089`, `PKG.BREW.090` | T plus generic job/evidence owner: action progress/transcript/cancel/approval/locking/idempotency. P11 only preserves read continuity/backpressure. |
| `PKG.BREW.091` | P05/P11: cached display, explicit revalidation authority, honest age/error, coalescing and bounded generations. |
| `PKG.BREW.092` | P12/C: tags/filter/display state; native query scope versus loaded-row filtering remains explicit. |
| `PKG.BREW.093` | P05/P12/C: optional separately fetched aggregate popularity/time-window data; not security or approval. |
| `PKG.BREW.094`, `PKG.BREW.095` | P12/C: summaries/notifications/accessibility/navigation; no background provider refresh grant implied. |
| `PKG.BREW.096` | P12: bounded typed read-evidence export; T owns operation audit, S owns SBOM formats, generic evidence owner supplies receipts/retention. |
| `PKG.BREW.097` | P11: weak polling continuity, external change, partial newest metadata, last-good stale state and resync. |
| `PKG.BREW.098` | S: per-keg SBOM/advisory workflows and differing cask coverage; P01/P02/P12 supply installation/evidence/coordinate references, canonical `pkg:brew`, no scan or matcher here. |
| `PKG.BREW.099` | C/fleet owner: baselines/stale hosts/staged remediation; P12 exports evidence and T owns per-host actions. |
| `PKG.BREW.100` | P03/P11/P12/C: explicit preference ownership/defaults; T owns native provider writes, no implicit networking/elevation. |

## 14. Decisions closed and real dependencies still open

Closed decisions are the twelve-proposal cut; unchanged cheap inventory; provider/root-qualified identities; separate installation/release/coordinate/artifact/source entities; canonical `pkg:brew`; version-native comparison; opt-in bounded enrichment; no frontend collectors; no hidden network or execution; read-only repository/trust distinctions; immutable revision-bound new catalogue pages; and explicit action/security ownership. These do not require reopening the architecture owner decision.

The implementation dependencies that require real evidence or approval are:

1. **APT/APK native boundary:** Select supported deployed ABI/service/helper artifacts, license/distribution obligations, read-only/offline behavior, isolation/cancellation, and installation policy. No current dependency or subprocess exception satisfies this automatically. Until accepted and tested, full native candidates/comparison/catalogue discovery remain unsupported rather than approximated.
2. **Homebrew authoritative advice:** Establish an acceptable supported native comparison/policy interface, or retain explicit unknown authoritative outdated/candidate state. Official JSON catalogue access and receipt enrichment do not solve that dependency. No Ruby-internal port or executable fallback is approved.
3. **Exact owner format coverage:** Prove version-tested dpkg/APK path framing and negative-coverage behavior, including unsupported native names. Do not claim arbitrary-filename-safe ownership from human output or newline fields.
4. **Cross-domain object evidence:** Accept process executable/mapping object/root bindings and service path/configured-executable observations with their actual permissions. Current executable strings/MainPID cannot support the strongest joins alone.
5. **Cache/job/protocol integration:** Approve optional Broker-owned cache location/retention and resource budgets; use the generic job/evidence and filesystem authority contracts; complete additive dispatch/capability negotiation review before publishing Go API names. Measure native workloads before enabling supported limits.
6. **Provider/runtime fixtures:** Acquire reproducible supported-version fixtures and authorized native acceptance targets, including old Homebrew metadata and APT/APK ABI families. Future RPM/DNF/zypper/pacman/Windows/MSI/MacPorts support requires its own accepted provider suite; compiling shared types is not support.

No unresolved item authorizes a no-op, guessed result, or silently smaller implementation. These gates determine which capabilities may truthfully be advertised while preserving all requested evidence contracts.

## Sources

Repository source links in section 1 establish the current implementation. The two completed research catalogues retain per-ID sources, inspected revisions, licensing, safety, performance, and confidence. The primary references below anchor the decisions without importing reference code or assets.

[D1]: https://manpages.debian.org/trixie/dpkg/dpkg-query.1.en.html
[D2]: https://git.dpkg.org/cgit/dpkg/dpkg.git/tree/doc/README.api?id=a4a5979089c352f238439fd93b566a369710fea8
[D3]: https://manpages.debian.org/trixie/dpkg/dpkg.1.en.html
[D4]: https://www.debian.org/doc/debian-policy/ch-relationships.html
[A1]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/apt-pkg/pkgcache.h
[A2]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/doc/sources.list.5.xml
[A3]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/doc/acquire-additional-files.md
[A4]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/doc/apt_preferences.5.xml
[A5]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/debian/changelog#L422-441
[A6]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/doc/apt-secure.8.xml
[A7]: https://salsa.debian.org/apt-team/apt/-/blob/2679139373f6c09b2112eccb0aea76878a406bd4/doc/apt_auth.conf.5.xml
[K1]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/179aba9f22c2e22d45b21bd68e9478fe06d8896a/doc/apk-info.8.scd
[K2]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/179aba9f22c2e22d45b21bd68e9478fe06d8896a/src/apk_solver.h
[K3]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/doc/apk-query.8.scd
[K4]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/doc/apk-repositories.5.scd
[K5]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/database.c
[K6]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/doc/apk-keys.5.scd
[K7]: https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/doc/apk-package.5.scd
[B1]: https://brew.sh/2026/09/13/homebrew-7.0.0/
[B2]: https://docs.brew.sh/Tap-Trust
[B3]: https://docs.brew.sh/Homebrew-Inventory-and-SBOM
[B4]: https://docs.brew.sh/Taps
[B5]: https://formulae.brew.sh/docs/api/
[B6]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/api.rb
[B7]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/outdated.rb
[B8]: https://docs.brew.sh/Manpage
[I1]: https://github.com/package-url/purl-spec/blob/26671718c3da7225c582a94da319c0c6c3a60cf7/types/brew-definition.json
[F1]: https://github.com/rpm-software-management/rpm/blob/4187d693cfd4704e3ffdf6483ea91a0d56134333/include/rpm/rpmdb.h
[F2]: https://github.com/rpm-software-management/dnf5/blob/c3d6b6294c9cc0ccba251cccd2d5aefec9544fa1/dnf5daemon-server/dbus/interfaces/org.rpm.dnf.v0.rpm.Rpm.xml
[F3]: https://github.com/openSUSE/zypper/blob/b0fdc555d40a4420d68cd787cc6dd81f63449960/src/output/xmlout.rnc
[F4]: https://gitlab.archlinux.org/pacman/pacman/-/blob/a6f7467d8c7c4d7e9cc846884e74c0ab7215c48d/lib/libalpm/alpm.h
[F5]: https://github.com/microsoft/winget-cli/blob/1c5fda6a7148c9b83f5cbe70212cea5d96d94dfe/src/Microsoft.Management.Deployment/PackageManager.idl
[F6]: https://learn.microsoft.com/en-us/windows/win32/api/msi/nf-msi-msienumproductsexw
[F7]: https://github.com/macports/macports-base/blob/4a410ca6ce9c86eabfa39fcf79de5f6fe78cc1bd/src/cregistry/entry.h
[F8]: https://github.com/PackageKit/PackageKit/blob/v1.3.6/src/org.freedesktop.PackageKit.Transaction.xml
[C1]: https://man7.org/linux/man-pages/man5/proc_pid_exe.5.html
[C2]: https://www.freedesktop.org/software/systemd/man/260/org.freedesktop.systemd1.html
[C3]: https://www.debian.org/doc/debian-policy/ch-opersys.html#signaling-that-a-reboot-is-required
