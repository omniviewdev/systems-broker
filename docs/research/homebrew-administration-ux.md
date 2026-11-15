# Homebrew administration: metadata, GUI workflows, and native capability plan

## Decision and research boundary

Keep the current Broker Homebrew collector read-only and command-free. Extend evidence before adding package actions. Give SDK typed reconstruction and relation helpers. Keep presentation, tags, search state, and local target defaults in Console or a future IDE GUI. Keep fleet policy and rollout scheduling in an orchestrator.

This catalogue contains **100 granular features**: **32 P0**, **37 P1**, and **31 P2**. Matching JSONL has one feature per line. Each record separates view, observe, configure, and mutate operations. Catalogue operations describe reference capabilities or proposals, **not capabilities currently implemented in Broker**.

Research date: **2026-11-14**. Public repositories were cloned under `.research/BrewAdministrationResearch/`. No Homebrew commands, application builds, installers, package refreshes, package scans, service changes, tests, or benchmarks were run. Public documentation and targeted source were inspected. Existing Broker documentation/source established its baseline. No host package payload or secrets were inspected.

### Revisions, official status, platform scope, and licenses

| Project | Pinned revision and commit date | Status/license | Permitted research boundary used here |
| --- | --- | --- | --- |
| Homebrew/brew | [1cd7b3e1341b257955f5d31106637d7696019129](https://github.com/Homebrew/brew/commit/1cd7b3e1341b257955f5d31106637d7696019129), 2026-11-14 | [BSD-2-Clause](https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/LICENSE.txt). Formulae span macOS, Linux and WSL; exact target support varies. | Official docs and targeted source establish metadata/command semantics. No Ruby execution or embedding. |
| Homebrew/BrewUI | [f0ad87cedb846d4ef54689fd4a40f587616333ad](https://github.com/Homebrew/BrewUI/commit/f0ad87cedb846d4ef54689fd4a40f587616333ad), 2026-11-13 | [AGPL-3.0](https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/LICENSE). Current [manifest](https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Package.swift#L1-L9) requires macOS 26. | Workflow/pattern research only. No source, assets, UI code or dependencies are copied into MIT projects. |
| buresdv/Cork | [649a6f635b408fe050ac9656ece2274045d05877](https://github.com/buresdv/Cork/commit/649a6f635b408fe050ac9656ece2274045d05877), 2026-11-11 | [Custom provisional license][corklicense], described as Commons-Clause-based. It prohibits competing-product use and reuse of its parts. It is not an MIT/BSD/GPL/AGPL grant. | **License barrier:** further Cork implementation inspection stopped. Any earlier code-derived notes are non-reusable and excluded from this catalogue and native implementation plan. Retained Cork facts come only from public product prose, feature tables and README feature descriptions. No Cork command wiring, algorithms or assets are retained. |

**Official status is verified, not assumed.** Homebrew's own [7.0.0 announcement][official] calls BrewUI its fully released official macOS GUI. Cork's own [product sheet][corkproduct] explicitly says Cork is **not affiliated with Homebrew**. Do not label both official.

Cork's product sheet states macOS 14+, no beta/pre-release OS support, and Homebrew 4/5/6. Homebrew 7 compatibility was not established. Cork's website calls its source open source, but the actual pinned license is restrictive. Public speed, memory and completeness statements remain **author claims**, not independent proof or permission to reuse an implementation. [cork][cork] [corkfeatures][corkfeatures] [corkproduct][corkproduct]

Homebrew 7.0 changed important assumptions: current upstream supports cask pins and cask link control, tap/item trust, structured setup steps, structured doctor output and vulnerability workflows. Linux cask support is package-specific; neither GUI becomes a Linux app because the package manager supports Linux. Current Broker Homebrew support remains Darwin-only. [official][official] [pin][pin] [cask][cask]

## Current Broker baseline

The repository's [package contract](../packages.md) and `internal/platform/packages/homebrew*_darwin.go` establish current behavior:

- Direct reads of installed formula receipts and timestamped Caskroom metadata.
- Existing conventional/configured/absolute-PATH prefix discovery without executing brew.
- One formula row per installed keg/version; stable cask row per token; distinct prefix scopes.
- Optional receipt architecture and bounded opt-in descriptions from already structured cask metadata.
- Cancellation, bounded enumeration/output, explicit partial coverage and weak metadata revision polling.
- No catalog, authoritative candidate/comparator, dependency graph, tap trust manager, package mutation, downloads, provider execution, Ruby evaluation, automatic elevation or arbitrary filesystem edits.

Existing limits include a five-second collection budget, 65,536 records, 64 MiB input, output below 8 MiB, and 1 MiB per JSON metadata file. Preserve these bounds. Weak revision bytes are neither a lock, transaction token nor content digest.

Homebrew provides a documented JSON CLI and public HTTPS JSON catalogs. **No supported external native install/upgrade library was established.** A Ruby subprocess is not a native API. Under current policy, executable workflows remain reference semantics and unadvertised future actions. This research grants no exception. Do not import Ruby internals, execute definitions, launch a login shell, install helpers, or fall back to human-output scraping. [query][query] [api][api] [trust][trust]

## Verified reference workflows

### BrewUI: source-backed workflows, patterns only

| Surface | User-visible workflow | Verified data/action path | Independent lesson |
| --- | --- | --- | --- |
| Installed | Kind filters; description; installed/latest versions; date; request reason; license; source/homepage; pin/keg-only/caveats; dependency and dependent drill-down. | `info --installed --json=v2`; mapped UI models; shared dependency graph. [uiinventory][uiinventory] [uimap][uimap] [uimetadetail][uimetadetail] [uidetail][uidetail] | Share one typed snapshot. Preserve per-keg evidence, not first-keg summary semantics. |
| Discover | Trending landing, formula/cask/all search, installed badges, detail, install. | Official catalog/analytics APIs; local name/display-name matching; prefix-first ranking; default 50 search results. [uicatalog][uicatalog] [uinetwork][uinetwork] [uidiscover][uidiscover] | Search cached data; no provider process or network request per keystroke. |
| Upgrades | Individual upgrade; all, kind-specific or search-narrowed batch. | Same selection type builds displayed command and argv. [uibatch][uibatch] [uicommands][uicommands] | Bind confirmation to exact visible selection and typed effects. |
| Uninstall | Visible command, dependency blocker, destructive confirmation, busy/error state. | Detail confirmation routes through command factory and operation center. [uidetail][uidetail] | Show requested target and full affected scope. |
| Services | Status/detail; ownership-aware start/stop/restart; registration preservation; state verification. | Structured service info; refresh before control; intermediate/final verification. [uiservices][uiservices] | Native identity/scope matters. Current Darwin public API limits remain real. |
| Doctor | Findings, explanation, links, raw transcript and selected Run Fix affordances. | Version-sensitive `doctor --json` plus parallel prose run; executable steps restricted to structured remediation commands. [uidoctor][uidoctor] [uidoctorjson][uidoctorjson] [uidoctorfix][uidoctorfix] | Adopt clarity, not duplicate work or returned command authority. |
| Configuration | Effective environment report and copyable diagnostics. | Isolated system zsh and documented `brew.env` files, not login aliases. [uia][uia] | Expose sanitized observed facts; do not inherit desktop shell or askpass behavior. |
| Console/operations | Copyable command; phase/output stream; copy/save transcript; cancellation and failures. | Serialized center; duplicate-ID coalescing; process-group teardown and output drain before settlement; suffix transcript updates. [uia][uia] [uiqueue][uiqueue] [uiconsole][uiconsole] | Preserve ordering/transparency. Do not copy unbounded queues or treat prose as progress truth. |
| Caches | Immediate cached display; ETags, coalescing and visible refresh errors. | Catalog TTL one hour; analytics TTL one day; default top ten per kind over 30 days. [uicatalog][uicatalog] [uitrending][uitrending] | Separate cache domains. Repainting cache is not a successful fresh check. |
| Export/self-upgrade | Brewfile export; helper waits for GUI exit, upgrades, records outcome and relaunches. | Bundle dump builder and self-upgrade handoff; normal GUI lists exclude own cask, raw inventory retains it. [uicommands][uicommands] [uia][uia] [uiself][uiself] | Export needs file-write authority. GUI lifecycle belongs to consumer. General inventory must not hide presenting app. |

**Do not copy refresh coupling.** BrewUI's installed fetch calls `update --quiet` for user refresh and `update-if-needed` otherwise before JSON inventory. That can update provider/tap code and use network. Broker inventory stays offline/observational. [uiinventory][uiinventory]

**Do not copy lossy projections.** BrewUI's UI decoder defaults some missing values, maps current-definition dependencies, and summarizes some fields from the first installed entry. Broker needs optional presence, per-keg facts and explicit coverage errors. This distinction concerns authoritative data modeling, not the GUI's intended presentation. [uidecoder][uidecoder] [uimap][uimap]

### Cork: public product facts only

| Public surface | User-visible feature stated by author | Evidence and limitation |
| --- | --- | --- |
| Search/install | Find formulae/casks, choose result, press Install. | Public site prose, not command implementation. [cork][cork] |
| Package information | Central details, dependencies, dependents, intentional-install status and cask linked executable. | Public feature table/README; completeness and accuracy claims unverified. [corkfeatures][corkfeatures] [corkreadme][corkreadme] |
| Taps | Add tap, inspect tap information and contained packages. | Public prose; trust design derives only from official Homebrew docs. [cork][cork] [corkfeatures][corkfeatures] |
| Maintenance | Cache visibility/clearing, cached-download clearing, uninstall. | Public prose; no deletion algorithm reused. [cork][cork] [corkreadme][corkreadme] |
| Selected updates/menu bar | Update selected packages; menu-bar updates without opening main app. | Public README claims; no underlying command choice or background refresh behavior inferred. [corkreadme][corkreadme] |
| Services | Separate service window with start/stop. | Public prose; no unverified restart/kill semantics attributed. [cork][cork] [corkreadme][corkreadme] |
| Backup/restore | Custom locations and Brewfile compatibility. | Public comparison; not proof of exact-version/user-data rollback. [corkfeatures][corkfeatures] [bundle][bundle] |
| Preferences/discoverability | Automatic system proxy, package tags, localization, convenience and pinning claims. | Public product descriptions only; implementation excluded. [cork][cork] [corkreadme][corkreadme] |
| Performance | Site claims faster inventory/taps/pinning and about 120 MB average RAM. | Author claims only; no benchmark protocol, inventory or variance established. Do not use as Broker targets. [cork][cork] [corkfeatures][corkfeatures] |

Cork's comparison mentions formulae “including support for --zap.” Current official uninstall conflicts `--formula` with `--zap`; zap removes cask-associated data and may delete shared files. Preserve this discrepancy instead of translating marketing wording into API behavior. [corkfeatures][corkfeatures] [uninstall][uninstall]

Screenshots alone and feature-list absence do not prove support or lack of support. Cork-specific command wiring, diagnostic parsers, pin algorithms, adoption/migration, app downgrade and cancellation internals are **excluded**. Where public documents lack detail, entries describe official Homebrew capability or an independent proposal, not a Cork claim.

## Exact identity, versions, and evidence

### Installed identity is not available definition identity

Use returned Broker record IDs; never reconstruct them from display names.

| Entity | Identity/evidence | Non-equivalence |
| --- | --- | --- |
| Host | Existing Broker host identity and continuity epoch. | Hostname or prefix is not globally unique host identity. |
| Provider instance | `homebrew` plus canonical observed prefix; separate owner/context and version evidence. | Conventional/custom prefixes are distinct. Host CPU cannot fill missing installed architecture. |
| Formula installation | Current `scope=prefix:<absolute-prefix>` and `native_id=formula/<rack>/<raw-keg-version>`; returned ID authoritative. | Retained kegs are separate rows. `1.2.3_4` is not catalog `versions.stable`. `foo@1` is a distinct definition name. |
| Cask installation | Stable `native_id=cask/<token>` under prefix; version separately optional. | Upgrade changes version, not row ID. `1.2,345` and `latest` stay raw. Vendor self-update can diverge from receipt. |
| Definition | Kind, canonical token/name, exact tap/source reference, catalog revision and selected target variation. | Formula and cask sharing a name differ. `full_name`/`full_token` are qualified provider references, not physical installed IDs. |
| Tap/source | Canonical name, exact remote, Git head/digest, trust evidence and origin class. | Name alone proves neither canonical remote, trust nor package approval. |
| Alias/rename | Typed relation at source revision. | Lookup aid, not installation ID. Changed alias target does not inherit trust. |

Rack/token is a physical namespace within a prefix. Do not fabricate two installed packages from competing catalog taps when only one rack exists. Source replacement/migration is explicit provenance change. Missing source remains installed evidence with unknown origin. [inventory][inventory] [formula][formula] [caskroom][caskroom] [trust][trust]

**Package URL distinction:** provider ID `homebrew` is not the canonical purl type. Pinned package-url definition specifies `pkg:brew`. Pinned Syft's actual Homebrew builder constructs package URLs with type `brew`, despite other capability labels saying homebrew. Preserve original supplied purl and canonical normalization separately. Do not invent `pkg:homebrew` from display/provider naming. Package URLs identify components, not host/prefix installation instances. The canonical type definition lowercases tap/name, percent-encodes `@` inside versioned formula names, and permits a `repository_url` qualifier. Syft's inspected builder leaves namespace and qualifiers empty, so its purl alone does not prove tap origin. [purl][purl] [syftpurl][syftpurl]

### Version-tested private receipts and metadata

Formula evidence starts at `Cellar/<rack>/<raw-keg-version>/INSTALL_RECEIPT.json`. Optional data includes `arch`, `time`, `installed_on_request`, Homebrew version, build OS/compiler, used options, bottle origin, source tap/Git head/spec/SCM revision and installed runtime dependencies. Historic fields vary. Preserve presence and receipt version instead of upstream in-memory defaults. Keg path supplies installed version; `source.versions.stable` must not overwrite it. [abstracttab][abstracttab] [tab][tab]

Current upstream selects the installed cask definition from the **newest timestamp** beneath `Caskroom/<token>/.metadata/<version>/<timestamp>/Casks/`. Extension priority is `.json`, `.internal.json`, then legacy `.rb`. Installed version derives from that selected path. Do not sort versions as SemVer, use directory enumeration order, or silently fall back to older incomplete metadata. Old-token resolution is a separate relation. Current Broker treats legacy Ruby only as a regular-file installation marker. [caskroom][caskroom]

Cask receipts can record intent, architecture, time, origin and runtime dependencies separated into formula/cask arrays. Current catalog `depends_on` is a different graph. Casks are **not dependency-free**. Public catalog `installed` arrays/fields are not this host's inventory. [casktab][casktab] [cask][cask] [api][api]

These are internal layouts, not supported stable native ABI. Adopt only bounded version-tested projections. Unknown/malformed data cannot become a healthy empty inventory. Local uninstall artifacts are never command authority. Homebrew's 7.0 announcement records a fixed security issue involving unsigned cask-removal metadata; do not recreate that trust mistake. [official][official]

### Native version semantics

- `PkgVersion` combines native `Version` and integer revision. It compares native version, then revision. Formula `version_scheme` can intentionally change ordering across conventions. HEAD and SCM state remain separate. [pkgversion][pkgversion] [version][version] [formula][formula]
- A versioned formula, feature variant, retained keg and bottle rebuild are distinct. [versions][versions] [formula][formula]
- Cask comma/build versions, `latest`, vendor self-updaters and greedy flags change advice. Greedy latest can download/hash artifacts; it is not automatically offline. [cask][cask] [outdated][outdated]
- `outdated` is a provider conclusion under metadata revision, target, pin and policy. Do not substitute SemVer or lexical sorting. Without authorized authoritative evaluation, show comparison unknown or explicitly non-authoritative advice. [outdated][outdated]
- `--minimum-version` selects packages below threshold; it does not pin target version. Vulnerable upgrade candidates need not fix every finding. [upgrade][upgrade] [versions][versions]

### Independent typed model

These are design entities, not new public API promises:

1. **PackageProviderInstance:** host, provider, prefix, owner scope, observed version, revision, coverage and limitations.
2. **PackageInstallation:** current stable ID, raw version, optional architecture, per-keg/receipt provenance, intent, retained/linked evidence.
3. **PackageDefinition:** kind, exact source reference, aliases/renames, digest, target variation, description/license/homepage, lifecycle and requirements. No host installed state from public catalog.
4. **DependencyEdge:** source installation or definition, target reference, role, declared-directly flag, exact recorded version/revision, evidence kind, unresolved state and revision. Installed-runtime and current-definition graphs remain separate.
5. **PackageArtifactObservation:** scoped path/file identity, artifact kind, declared/observed source, link target, optional size and incomplete state. Declaration does not prove exclusive ownership or integrity.
6. **PackageServiceBinding:** package to exact native manager domain/service ID with evidence; registration and process incarnation separate. Basename or PID alone is insufficient.
7. **PackageAdvice:** installed/candidate references, comparator provenance, catalog revision/time, policy, skip/block reasons and coverage. Advisory assessment is separate.
8. **PackageActionPlan:** capability version, typed effects, exact targets, actor, evidence revisions, trust/origin changes, privilege, dependency/service effects, budgets, expiry and verification rules.
9. **PackageOperation:** operation/plan identity, idempotency key, state, cancellation support, per-target outcomes, bounded progress cursor and audit evidence.

Relationships include `installed_from`, `retained_version_of`, `linked_as`, `depends_on`, `requires_platform`, `replaces`, `declares_artifact`, `observed_contains`, `provides_service`, `runs_process_incarnation`, `has_candidate`, `has_sbom` and `assessed_by`. Every relationship carries evidence and completeness. Absence of evidence is not a negative fact.

## Feature-by-feature matrix

All 100 JSONL IDs appear below. View, observe, configure and mutate remain separate. A data facility is a proposed native projection. A provider command is a documented reference workflow, **not a current execution route**. All package mutation rows remain disabled until an explicitly accepted provider and authorization design exists. “Console / IDE” means both presentations, not web frontend code.

### Inventory

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.001: Homebrew provider and prefix discovery | BrewUI configuration identifies installation; Cork public documentation assumes existing Homebrew. | view: List readable provider instances and coverage. observe: Reconcile scoped inventory. Facility: Held-directory native filesystem reads; Existing Broker prefix discovery. Gap: Existing Darwin discovery needs richer provider context, not replacement. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [caskroom][caskroom] |
| PKG.BREW.002: Every installed formula keg | BrewUI detail lists installed versions and latest release separately. | view: List each raw keg version and revision. observe: Detect keg membership changes. Facility: Cellar/<rack>/<keg>/INSTALL_RECEIPT.json. Gap: Current inventory already preserves keg rows; richer receipt fields remain absent. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [formula][formula] [tab][tab] [uimetadetail][uimetadetail] |
| PKG.BREW.003: Stable cask installation identity | Cork public feature table lists cask inventory and linked-executable detail. | view: Show token with recorded installed version. observe: Reconcile newest metadata generation. Facility: Caskroom/<token>/.metadata/<version>/<timestamp>/Casks/<token>.{json,internal.json,rb}. Gap: Current cask identity is already stable; more metadata needs independently version-tested readers. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [caskroom][caskroom] [cask][cask] [corkfeatures][corkfeatures] |
| PKG.BREW.007: Installation intent per keg or cask receipt | Both GUIs highlight intentional installations; preserve per-keg evidence instead of a first-keg summary. | view: Show requested/dependency/unknown status. Facility: installed_on_request with presence; Legacy installed_as_dependency only with explicit version semantics. Gap: Current public record omits request intent. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [abstracttab][abstracttab] [casktab][casktab] [uimap][uimap] [corkreadme][corkreadme] |
| PKG.BREW.008: Install time and build context | BrewUI detail exposes installation date. | view: Show receipt install time, Homebrew version, build OS and compiler. Facility: Receipt time, homebrew_version, built_on, compiler. Gap: Current inventory lacks typed build and installation context. | Broker / SDK / Console / IDE; P1 | [abstracttab][abstracttab] [tab][tab] [casktab][casktab] [uimetadetail][uimetadetail] |

### Identity

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.004: Tap-qualified names, aliases, and renames | Disambiguate formula versus cask and third-party origin before any action. | view: Show canonical token, source tap, aliases and old names. Facility: Receipt source.tap; Catalog full_name/full_token/oldnames/old_tokens/aliases. Gap: Inventory lacks a distinct catalog-definition identity and alias relations. | Broker / SDK; P0 | [formula][formula] [cask][cask] [taps][taps] [trust][trust] |

### Versions

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.005: Native version semantics and comparability | Use provider outdated evidence where authorized, otherwise report comparison unknown. | view: Show raw version, formula revision, version_scheme and channel. Facility: Homebrew PkgVersion and Version semantics as reference; Receipt source.versions. Gap: No native update comparator is currently exposed. | Broker / SDK; P0 | [pkgversion][pkgversion] [version][version] [versions][versions] [outdated][outdated] |

### Platform

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.006: Architecture, OS requirements, and variations | BrewUI is macOS 26+; Cork public product sheet supports macOS 14+. | view: Show recorded architecture and catalog target variants. Facility: Receipt arch and built_on; Catalog variations, requirements, depends_on. Gap: Current record has optional receipt architecture but no compatibility model. | Broker / SDK / Console / IDE; P0 | [api][api] [formula][formula] [cask][cask] [official][official] |
| PKG.BREW.014: Conflicts and installability requirements | Show blockers before install, not only terminal failures. | view: Show conflicts, OS/architecture constraints and requirement reasons. Facility: Catalog conflicts_with, requirements, depends_on and variations. Gap: No typed compatibility/conflict model exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [cask][cask] [api][api] [install][install] |

### Linkage

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.009: Linked, opt-linked, unlinked, and keg-only state | BrewUI detail labels keg-only and installed versus latest versions. | view: Show active links and keg-only reason. observe: Invalidate on link changes. Facility: Catalog keg_only and reason; Bounded observed prefix symlinks; Documented JSON linked_keg. Gap: Current installed rows do not expose active linkage. | Broker / SDK / Console / IDE; P0 | [formula][formula] [query][query] [list][list] [uimap][uimap] |

### Policy

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.010: Pinned state and pinned version | BrewUI shows pinned metadata; Cork public documentation highlights pinning performance claims. | view: Show formula and cask pin targets. observe: Observe pin changes. Facility: Provider pin symlinks as private versioned evidence. Gap: Pin state is absent from current package schema. | Broker / SDK / Console / IDE; P0 | [pin][pin] [formulapin][formulapin] [cask][cask] [versions][versions] [uimetadetail][uimetadetail] |
| PKG.BREW.054: Pin, minimum-version and vulnerability selection effects | Do not hide pinned vulnerable packages by removing them from inventory. | view: Show blocked/skipped targets and threshold meaning. configure: Select named minimum-version or vulnerability policy. Facility: Provider-defined candidate selection semantics. Gap: No update policy reasoning exists. | Broker / SDK / Console / IDE; P1 | [upgrade][upgrade] [outdated][outdated] [versions][versions] [vulns][vulns] |

### Dependencies

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.011: Installed runtime dependency graph | Cork advertises dependency detail; derive native model only from official Homebrew receipt contracts. | view: Show recorded exact dependency package/version/revision and directness. observe: Invalidate on receipt changes. Facility: Formula receipt runtime_dependencies; Cask receipt runtime_dependencies.formula and .cask. Gap: Current package schema has no dependency edges. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [abstracttab][abstracttab] [casktab][casktab] [tab][tab] [deps][deps] |
| PKG.BREW.012: Current-definition dependency roles | BrewUI projects current dependencies; do not label those exact installed linkage. | view: Show runtime/build/test/optional/recommended/implicit and OS-supplied requirements. Facility: Public catalog dependency arrays and uses_from_macos bounds. Gap: No catalog dependency capability exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [api][api] [deps][deps] [uidecoder][uidecoder] |
| PKG.BREW.013: Reverse dependencies and removal impact | Both GUIs make dependents discoverable; BrewUI blocks dependent removals in its detail workflow. | view: Show installed dependents with graph coverage. Facility: Reverse index of installed runtime edges; Separate current-definition reverse index. Gap: No dependency/removal-impact API exists. | Broker / SDK / Console / IDE; P0 | [uses][uses] [inventory][inventory] [uidetail][uidetail] [corkreadme][corkreadme] |

### Catalog

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.015: Official formula and cask catalogs | BrewUI Discover loads official JSON catalogs, not one brew subprocess per row. | view: Browse available official definitions. observe: Observe cache-generation changes. Facility: HTTPS JSON formula.json and cask.json; Native HTTP and JSON parsing. Gap: No package catalog API or network collector exists. | Broker / SDK / Console / IDE; P1 | [api][api] [uinetwork][uinetwork] [uicatalog][uicatalog] |
| PKG.BREW.016: Search and ranked package discovery | BrewUI caps default results at 50 and ranks prefix matches; Cork publicly offers formula/cask search. | view: Search canonical and display names, descriptions and origin. Facility: Bounded catalog search index. Gap: No catalog search capability exists. | Broker / SDK / Console / IDE; P1 | [api][api] [uicatalog][uicatalog] [uidiscover][uidiscover] [cork][cork] |

### Metadata

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.017: Descriptions and human display names | Both GUIs place package descriptions beside actions. | view: Show description, names, token and kind. Facility: Public catalog desc/name; Already structured installed metadata. Gap: Current opt-in descriptions cover structured casks, not general formula metadata. | Broker / SDK / Console / IDE; P1 | [formula][formula] [cask][cask] [api][api] [uimetadetail][uimetadetail] [cork][cork] |
| PKG.BREW.018: Declared license metadata | BrewUI shows license when available. | view: Show formula license expression and missing cask coverage. Facility: Catalog SPDX expression; per-keg SBOM reference. Gap: No typed license enrichment exists. | Broker / SDK / Console / IDE; P1 | [inventory][inventory] [formula][formula] [api][api] [uimetadetail][uimetadetail] |
| PKG.BREW.019: Homepages and source links | Both products centralize package and tap information. | view: Show and optionally open approved external links. Facility: Catalog homepage, ruby_source_path and tap metadata. Gap: No typed homepage/source metadata exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [cask][cask] [api][api] [uimetadetail][uimetadetail] [cork][cork] |
| PKG.BREW.028: Caveats and follow-up instructions | BrewUI places caveats in package detail. | view: Show package caveats as untrusted text. Facility: Catalog caveats and caveats_rosetta. Gap: No caveat enrichment exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [cask][cask] [uimetadetail][uimetadetail] [api][api] |

### Provenance

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.020: Repository origin and definition revision | Make origin and trust visible beside package kind. | view: Show tap remote, source checksum and tap Git head. Facility: Receipt source.tap and source.tap_git_head; Catalog ruby_source_path/ruby_source_checksum; Versioned tap metadata. Gap: Source tap is folded into name; origin evidence is not separately typed. | Broker / SDK / Console / IDE; P0 | [formula][formula] [cask][cask] [tap][tap] [tapinfo][tapinfo] |
| PKG.BREW.021: Metadata authenticity and evidence level | Distinguish data transport integrity, tap trust and package approval. | view: Show transport origin, digest, signature verification and freshness. Facility: HTTPS public metadata; Homebrew JWS envelopes as separately versioned optional source. Gap: No provenance/authenticity model exists. | Broker / SDK / Console / IDE; P0 | [api][api] [bottle][bottle] [official][official] [trust][trust] |

### Bottles

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.022: Bottle variants and relocatability | Show potential source-build cost before selecting an action. | view: Show platform tag, cellar requirement, rebuild and available bottle. Facility: Catalog bottle.stable.files and variations. Gap: No bottle capability metadata exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [api][api] [official][official] |
| PKG.BREW.023: Bottle checksums and attestation context | Render verified, available and unknown distinctly. | view: Show artifact checksum, source URL and provenance coverage. Facility: Catalog bottle SHA256/URL; Homebrew verification and attestation documentation. Gap: No artifact provenance enrichment exists. | Broker / SDK / Console / IDE; P1 | [formula][formula] [api][api] [official][official] [security][security] |

### Build

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.024: Source versus bottle, options and HEAD context | BrewUI projects bottle origin; preserve per-keg detail independently. | view: Show poured/built-as-bottle, used options, source spec and SCM revision. Facility: Receipt poured_from_bottle, built_as_bottle, used_options, source.spec/scm_revision. Gap: Current record omits build provenance and options. | Broker / SDK / Console / IDE; P1 | [formula][formula] [tab][tab] [abstracttab][abstracttab] [uimap][uimap] |

### Casks

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.025: Cask artifact types and intended destinations | Cork publicly lists linked-executable detail; native plan uses official artifacts only. | view: Show app, binary, font, pkg, installer and uninstall metadata as data. Facility: Catalog artifacts, container, rename, url_specs. Gap: No artifact/destination model exists. | Broker / SDK / Console / IDE; P0 | [cask][cask] [api][api] [official][official] |
| PKG.BREW.026: Cask language and target variants | Expose effective variant before a future action. | view: Show languages and OS/architecture-specific download choices. Facility: Official cask API language variations and depends_on. Gap: No typed cask selection metadata exists. | Broker / SDK / Console / IDE; P1 | [cask][cask] [api][api] [official][official] |
| PKG.BREW.027: Self-updated application version evidence | Label Homebrew-installed and observed application versions separately. | view: Show receipt version separately from bundle short/long version. observe: Observe explicitly scoped bundle metadata when authorized. Facility: Cask installed, bundle_version, bundle_short_version and auto_updates. Gap: Current inventory intentionally reports installation metadata, not live application version. | Broker / SDK / Console / IDE; P0 | [cask][cask] [inventory][inventory] [versions][versions] |

### Lifecycle

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.029: Deprecated, disabled and replacement packages | BrewUI shows deprecation badges; distinguish disabled from merely old. | view: Show dates, reasons and replacement relations. observe: Observe catalog revision changes. Facility: Catalog deprecation/disable fields and replacement formula/cask. Gap: No lifecycle state exists beyond installed metadata state. | Broker / SDK / Console / IDE; P0 | [formula][formula] [cask][cask] [api][api] [uidetail][uidetail] |

### Files

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.030: Package file and artifact inspection | Offer file drill-down without inflating base inventory. | view: List bounded files for one keg or cask artifact. Facility: Scoped native directory enumeration; Catalog artifacts are intent, not complete installed manifest. Gap: No package-owned file-list API exists; general filesystem preview is separate. | Broker / SDK / Console / IDE; P1 | [list][list] [inventory][inventory] [cask][cask] |
| PKG.BREW.031: File ownership and application associations | Explain shared, generated and outside-prefix artifacts. | view: Show evidence linking package, path and application. Facility: Exact observed keg containment; Artifact declarations; Independent Installer receipts where authorized. Gap: No authoritative Homebrew ownership index is exposed. | Broker / SDK / Console / IDE; P1 | [list][list] [cask][cask] [inventory][inventory] |

### Resources

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.032: Installed disk consumption | Cork public site highlights package/cache space; no performance numbers are accepted as benchmarks. | view: Show logical/allocated bytes, retained-keg totals and incomplete status. Facility: Native stat/fstat and bounded directory enumeration. Gap: Current inventory deliberately does not walk package payloads. | Broker / SDK / Console / IDE; P1 | [list][list] [cleanup][cleanup] [cork][cork] |
| PKG.BREW.033: Homebrew cache overview | Cork maintenance and start-page prose emphasizes cache visibility. | view: Show cache root, age, size and measurement coverage. Facility: Authorized cache directory metadata. Gap: No cache inventory capability exists. | Broker / SDK / Console / IDE; P1 | [cleanup][cleanup] [man][man] [cork][cork] |
| PKG.BREW.034: Cached artifact detail and package attribution | Cork publicly offers clearing cached downloads; independent model separates attribution from deletion. | view: Show bounded download records, sizes and uncertain attribution. Facility: Native cache file metadata and checksum/catalog cross-reference. Gap: No typed cached-download records exist. | Broker / SDK / Console / IDE; P1 | [cleanup][cleanup] [api][api] [corkreadme][corkreadme] |
| PKG.BREW.037: Package, service and process resource relationships | Adds observability beyond package metadata without borrowing GUI implementation. | view: Show CPU, RSS, I/O and process incarnation for proven bindings. observe: Observe process metrics through existing native streams. Facility: Existing Broker process and service collectors. Gap: No package-to-runtime-resource relationship exists. | Broker / SDK / Console / IDE; P1 | [services][services] [inventory][inventory] [uiservices][uiservices] |

### Services

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.035: Package-to-native-service associations | Both GUIs expose services; BrewUI sources verify ownership before control. | view: Show service declaration and resolved native identity. observe: Reconcile service bindings. Facility: Catalog service; Observed launchd domain/label or systemd unit. Gap: No package-service binding exists; Darwin service coverage remains partial. | Broker / SDK / Console / IDE; P0 | [formula][formula] [services][services] [official][official] [uiservices][uiservices] |
| PKG.BREW.036: Service status, registration and diagnostics | BrewUI services fetch JSON and preserve stale state on failures; Cork publicly promises start/stop. | view: Show running/loaded/registered/scheduled, PID, exit status and log paths. observe: Observe native service state. Facility: Existing Broker launchd/systemd observations; Future optional tested structured provider projection. Gap: Current service/package data are separate; no Homebrew service status facade exists. | Broker / SDK / Console / IDE; P0 | [services][services] [uiservices][uiservices] [cork][cork] |
| PKG.BREW.085: Persistent service environment overrides | Treat config save and runtime restart as two independently authorized effects. | view: Show allowlisted override keys and activation timing. configure: Set approved per-service override keys. mutate: Restart separately if authorized. Facility: Documented services/<formula>.env KEY=value files. Gap: No service config-write capability exists. | Broker / SDK / Console / IDE; P2 | [services][services] [official][official] |

### Updates

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.038: Outdated packages and candidate evidence | BrewUI Upgrades and Cork selected updates make advice prominent. | view: Show installed versions, candidate, pin and catalog age. observe: Observe advice-generation changes. Facility: Official outdated JSON as reference protocol; Catalog/receipt evidence for non-authoritative advice. Gap: No authoritative update-advice capability exists. | Broker / SDK / Console / IDE; P0 | [outdated][outdated] [inventory][inventory] [uiinventory][uiinventory] [corkreadme][corkreadme] |
| PKG.BREW.039: Greedy, latest and self-update selection policy | Expose skipped self-updating applications rather than showing everything up to date. | view: Show included/skipped casks and reasons. configure: Choose explicit advice/upgrade selection policy. Facility: Homebrew greedy/latest/auto_updates semantics. Gap: No typed policy or skip reasons exist. | Broker / SDK / Console / IDE; P0 | [outdated][outdated] [cask][cask] [versions][versions] [official][official] |
| PKG.BREW.040: HEAD freshness checks | Keep current release advice and upstream HEAD probes separate. | view: Show known SCM revision and unverified HEAD freshness. mutate: Explicitly refresh selected upstream HEAD advice. Facility: Receipt source.scm_revision; Provider fetch-HEAD semantics. Gap: No HEAD advice capability exists. | Broker / SDK; P2 | [outdated][outdated] [tab][tab] [versions][versions] |

### History

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.041: Package definition history versus upstream changelog | Label change source precisely; neither catalog nor receipt provides a universal changelog. | view: Show definition source revision and user-selected history links. Facility: Catalog source path/checksum/tap head; Explicit public repository history links. Gap: No changelog/history API exists. | Broker / SDK / Console / IDE; P1 | [log][log] [formula][formula] [cask][cask] [api][api] |

### Refresh

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.042: Refresh official catalog cache | BrewUI uses conditional requests and one-hour catalog TTL. | view: Show refresh source, age and error. mutate: Fetch official metadata into broker-owned cache. Facility: Native HTTPS client, ETag/Last-Modified, bounded JSON. Gap: No catalog fetch or cache action exists. | Broker / SDK / Console / IDE; P1 | [api][api] [uicatalog][uicatalog] [uinetwork][uinetwork] |
| PKG.BREW.043: Update Homebrew and tap metadata | BrewUI inventory refresh calls update or update-if-needed; this coupling must not be copied. | view: Show update scope and before/after provider version. mutate: Explicit provider/tap refresh. Facility: Documented brew update workflow only; no supported external native mutation API established. Gap: No provider refresh action exists. | Broker / SDK / Console / IDE; P2 | [man][man] [official][official] [uiinventory][uiinventory] |

### Preferences

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.044: Automatic-update and cleanup preferences | BrewUI documents brew.env precedence rather than shell aliases. | view: Show effective allowlisted Homebrew policy. configure: Change explicit scoped provider preferences. Facility: brew.env user/prefix/system scopes as documented data. Gap: No provider preference API exists. | Broker / SDK / Console / IDE; P1 | [env][env] [versions][versions] [uia][uia] |
| PKG.BREW.045: Proxy and network route policy | Cork publicly advertises automatic system proxy support; implementation is excluded by license boundary. | view: Show sanitized effective proxy source and network intent. configure: Select scoped proxy policy. Facility: Documented http_proxy/https_proxy/no_proxy; Native HTTP client configuration. Gap: No package-network preference API exists. | Broker / SDK / Console / IDE; P1 | [env][env] [corkreadme][corkreadme] [uia][uia] |
| PKG.BREW.046: Analytics consent and disclosure | Keep network/telemetry consent visible independently of discovery trends. | view: Show provider analytics setting and separate catalog analytics data. configure: Set explicit analytics policy. Facility: HOMEBREW_NO_ANALYTICS documented control. Gap: No provider analytics settings API exists. | Broker / SDK / Console / IDE; P1 | [env][env] [uia][uia] [cork][cork] |
| PKG.BREW.100: Preference ownership and safe defaults | Cork public product sheet lists Homebrew 4/5/6; do not infer tested Homebrew 7 support. | view: Show local target, effective scope and network/write capability availability. observe: Observe capability changes. configure: Set explicit consumer defaults; provider configuration separately. Facility: Existing Broker/SDK capability separation and consumer preference storage. Gap: No package preference boundary exists beyond current read-only scope. | Broker / SDK / Console / IDE; P0 | [uia][uia] [env][env] [corkproduct][corkproduct] [trust][trust] |

### Diagnostics

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.047: Sanitized provider configuration and support context | BrewUI has a Configuration page and copyable report. | view: Show prefix, version, target support, environment provenance and limitations. Facility: Existing observed prefix and receipt metadata; Documented config fields as optional future projection. Gap: No typed Homebrew configuration report exists. | Broker / SDK / Console / IDE; P1 | [man][man] [official][official] [uia][uia] |
| PKG.BREW.067: Homebrew doctor findings | BrewUI Doctor offers structured findings and transcript; Cork public maintenance claims health visibility. | view: Show checks, findings, support tier and evidence. Facility: doctor --json is hidden/version-sensitive in pinned source. Gap: No doctor capability exists. | Broker / SDK / Console / IDE; P1 | [doctor][doctor] [uidoctor][uidoctor] [uidoctorjson][uidoctorjson] [official][official] [cork][cork] |
| PKG.BREW.068: Reviewed diagnostic remediation | BrewUI limits Run Fix to structured remediation commands; Broker must enforce its own stronger typed boundary. | view: Show explanation and a typed, reviewed action proposal. mutate: Run only an independently defined approved fix. Facility: Typed allowlisted Broker actions, not remediation command strings. Gap: No package diagnostic fixes exist. | Broker / SDK / Console / IDE; P2 | [uidoctorfix][uidoctorfix] [doctor][doctor] [trust][trust] |

### Actions

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.048: Install selected formula | Both GUIs expose install from discovery detail; retain command transparency without generic command RPC. | view: Show proposed formula, origin and impact. mutate: Install explicitly selected formula. Facility: No supported public native install library found; documented CLI is reference only. Gap: No package action capability exists. | Broker / SDK / Console / IDE; P2 | [install][install] [trust][trust] [uicommands][uicommands] [cork][cork] |
| PKG.BREW.049: Install selected cask | Both public GUI workflows offer cask installation. | view: Show artifacts, requirements, destination and privileged installer risk. mutate: Install explicitly selected cask. Facility: Provider install engine required; native metadata collector cannot install. Gap: No cask install action exists. | Broker / SDK / Console / IDE; P2 | [install][install] [cask][cask] [official][official] [uicommands][uicommands] [cork][cork] |
| PKG.BREW.050: Install strategy and build options | Expose actual scope before confirmation rather than a generic Install button only. | view: Show bottle/source/HEAD, dependencies, estimated cost and options. configure: Choose typed supported install strategy. mutate: Apply approved install strategy. Facility: Documented provider options and bottle metadata. Gap: No typed build/install strategy exists. | Broker / SDK / Console / IDE; P2 | [install][install] [formula][formula] [official][official] |
| PKG.BREW.051: Adopt existing cask artifacts | Catalogued as official Homebrew action; Cork source-derived adoption notes are excluded. | view: Preview identical existing artifacts and resulting ownership. mutate: Explicitly adopt a selected matching application. Facility: Official install --adopt semantics only. Gap: No adoption capability exists. | Broker / SDK / Console / IDE; P2 | [install][install] [cask][cask] |
| PKG.BREW.052: Upgrade selected packages | BrewUI explicit selection tracks visible search scope; Cork publicly advertises selected updates. | view: Show exact selected native identities and dependent impact. mutate: Upgrade explicit selected set. Facility: Provider transaction engine required. Gap: No upgrade action exists. | Broker / SDK / Console / IDE; P2 | [upgrade][upgrade] [uibatch][uibatch] [uicommands][uicommands] [corkreadme][corkreadme] |
| PKG.BREW.053: Scoped batch upgrades | BrewUI ties batch scope to active kind filter and query. | view: Show all/formula/cask/filter set with count and exact targets. mutate: Upgrade approved immutable target set. Facility: Explicit selection in future typed action contract. Gap: No batch plan or action exists. | Broker / SDK / Console / IDE; P2 | [upgrade][upgrade] [uibatch][uibatch] [uidiscover][uidiscover] [corkreadme][corkreadme] |
| PKG.BREW.055: Uninstall formula with dependency checks | BrewUI confirms destructive removal and reveals dependency blockers; Cork offers uninstall publicly. | view: Preview keg set, dependents, autoremove and active-service impact. mutate: Uninstall approved formula scope. Facility: Provider uninstall engine; direct deletion is not equivalent. Gap: No uninstall action exists. | Broker / SDK / Console / IDE; P2 | [uninstall][uninstall] [uidetail][uidetail] [cork][cork] |
| PKG.BREW.056: Uninstall cask without zap | Cork publicly offers uninstall; native plan derives only from official provider semantics. | view: Preview artifacts, uninstaller scripts and expected leftovers. mutate: Uninstall approved cask. Facility: Provider cask uninstall semantics. Gap: No cask uninstall action exists. | Broker / SDK / Console / IDE; P2 | [uninstall][uninstall] [cask][cask] [official][official] [cork][cork] |
| PKG.BREW.057: Zap cask-associated data | Do not import a competitor marketing claim as cross-platform action truth. | view: Preview broad data-removal scope and shared-file warnings. mutate: Explicit separately confirmed cask zap. Facility: Official cask zap semantics. Gap: No zap or arbitrary filesystem-delete capability exists. | Broker / SDK / Console / IDE; P2 | [uninstall][uninstall] [reinstall][reinstall] [cask][cask] |
| PKG.BREW.058: Reinstall selected package | Keep reinstall distinct from upgrade; no Cork implementation command mapping is retained. | view: Show uninstall/reinstall effects, options and dependency impact. mutate: Reinstall selected formula or cask. Facility: Official reinstall workflow only. Gap: No reinstall/repair action exists. | Broker / SDK / Console / IDE; P2 | [reinstall][reinstall] [install][install] |
| PKG.BREW.059: Link or unlink formula and cask commands | Homebrew 7.0 supports cask binaries/manpages/completions link control too. | view: Preview link targets and conflicts. mutate: Link or unlink approved package artifacts. Facility: Provider link/unlink semantics; native symlink writes alone are insufficient. Gap: No package-link action exists. | Broker / SDK / Console / IDE; P2 | [official][official] [query][query] [formula][formula] |
| PKG.BREW.060: Pin or unpin formula | Cork public site compares pinning speed; no timing is adopted. | view: Show exact pin target and consequences. configure: Set formula pin policy. mutate: Apply approved formula pin or unpin. Facility: Provider pin semantics; private symlink layout is observation only. Gap: No pin write action exists. | Broker / SDK / Console / IDE; P2 | [pin][pin] [formulapin][formulapin] [versions][versions] |
| PKG.BREW.061: Pin or unpin cask | Do not retain old formula-only pin assumptions in portable package UI. | view: Show pinned receipt version and external updater caveat. configure: Set cask pin policy. mutate: Apply approved cask pin or unpin. Facility: Current Homebrew cask pin semantics. Gap: No cask pin action exists. | Broker / SDK / Console / IDE; P2 | [pin][pin] [cask][cask] [versions][versions] |

### Repositories

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.062: Tap inventory and contents | Cork public site offers tap information and contained package overview. | view: Show origin, official/trusted, formula/cask/command membership and counts. observe: Observe tap metadata invalidation. Facility: Bounded tap directory/config metadata; Official tap-info JSON as future reference. Gap: No tap inventory capability exists. | Broker / SDK / Console / IDE; P1 | [taps][taps] [tap][tap] [tapinfo][tapinfo] [corkfeatures][corkfeatures] |
| PKG.BREW.063: Add a named tap or explicit remote | Cork publicly offers Add Any Tap; action needs more than a text box in Broker. | view: Preview canonical name, exact remote, network and trust implications. mutate: Add approved tap repository. Facility: Documented tap workflow only. Gap: No tap action exists. | Broker / SDK / Console / IDE; P2 | [taps][taps] [trust][trust] [tap][tap] [cork][cork] |
| PKG.BREW.064: Remove a tap with package impact | Keep remove-source and uninstall-packages as distinct confirmed intents. | view: Show installed dependents and trust changes before removal. mutate: Remove approved tap; package removal separately approved. Facility: Documented untap and native repository state. Gap: No untap action exists. | Broker / SDK / Console / IDE; P2 | [taps][taps] [official][official] [tap][tap] |
| PKG.BREW.065: Tap, item and command trust management | Trust, package approval and repository presence require separate UX and audit fields. | view: Show trusted and untrusted scopes and exact references. configure: Grant or revoke a specific trust entry. mutate: Apply explicitly authorized trust change. Facility: Official trust semantics and canonical remote matching. Gap: No trust read/write model exists. | Broker / SDK / Console / IDE; P0 | [trust][trust] [tap][tap] [taps][taps] |

### Security

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.066: Executable definitions, scripts and privileged artifacts | Explicit warning applies to information commands too when provider code can load; never sudo brew automatically. | view: Show execution classes and unmet authorization before planning. Facility: Official package definition/setup-step and sandbox semantics. Gap: No typed package execution-risk disclosure exists. | Broker / SDK / Console / IDE; P0 | [trust][trust] [official][official] [install][install] [uninstall][uninstall] [security][security] |
| PKG.BREW.098: Per-keg SBOM and vulnerability handoff | Official Homebrew 7.0 adds built-in vulnerability workflows; GUI inventory alone is not assessment. | view: Show SPDX path/coverage, advisory source/revision and scan identity. observe: Observe separately authorized assessment result changes. Facility: Per-keg sbom.spdx.json; Homebrew advisory database/OSV reference semantics. Gap: No SBOM/vulnerability capability exists; separate domain owns full design. | Broker / SDK / Console / IDE / orchestrator; P0 | [inventory][inventory] [vulns][vulns] [official][official] [formula][formula] |

### Maintenance

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.069: Cleanup preview | Cork publicly exposes maintenance and cache information. | view: Show retained-keg/download/lock scope and approximate reclaim. Facility: Official cleanup --dry-run semantics as reference; Native bounded size observations. Gap: No authoritative cleanup-plan capability exists. | Broker / SDK / Console / IDE; P1 | [cleanup][cleanup] [man][man] [cork][cork] |
| PKG.BREW.070: Cleanup selected packages or cache age | Make prune age, scrub and prune-prefix distinct options. | view: Show exact cleanup options and lost retained versions. mutate: Execute approved cleanup scope. Facility: Provider cleanup engine only. Gap: No cleanup action exists. | Broker / SDK / Console / IDE; P2 | [cleanup][cleanup] [install][install] [upgrade][upgrade] [cork][cork] |
| PKG.BREW.071: Autoremove preview | Separate orphan advice from blanket cleanup. | view: Show no-longer-needed dependency-installed formulae and graph coverage. Facility: Provider autoremove selection; Receipt intent and runtime graph for advisory view. Gap: No autoremove plan exists. | Broker / SDK / Console / IDE; P1 | [autoremove][autoremove] [inventory][inventory] [uses][uses] |
| PKG.BREW.072: Autoremove no-longer-needed dependencies | Do not turn a convenience maintenance checkbox into automatic package deletion. | view: Show planned removals and verification outcome. mutate: Remove approved orphan set. Facility: Provider autoremove engine. Gap: No autoremove action exists. | Broker / SDK / Console / IDE; P2 | [autoremove][autoremove] [uninstall][uninstall] [inventory][inventory] |
| PKG.BREW.073: Delete cached downloads | Cork publicly advertises cache clearing; no Cork deletion implementation is reused. | view: Preview exact selected files, bytes and loss of offline recovery. mutate: Delete separately approved cache scope. Facility: Provider cleanup preferred; scoped native deletion requires separate future filesystem-write design. Gap: No cache delete capability exists. | Broker / SDK / Console / IDE; P2 | [cleanup][cleanup] [cork][cork] [corkreadme][corkreadme] |

### Bundle

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.074: Export a Brewfile provisioning manifest | BrewUI builds bundle dump with file URL; Cork publicly offers customizable backup locations. | view: Preview selected provider types, trust entries and output location. mutate: Write explicitly selected manifest destination. Facility: Official Bundle dump semantics; Native typed export only for accurately modeled subset with explicit coverage. Gap: No Brewfile export action exists. | Broker / SDK / Console / IDE; P1 | [bundle][bundle] [uicommands][uicommands] [corkfeatures][corkfeatures] |
| PKG.BREW.075: Import or restore a Brewfile | Cork public docs say backups restore via Brewfile; this is not universal rollback. | view: Show every declared ecosystem, service and trust side effect. mutate: Apply approved manifest provisioning plan. Facility: Official Bundle semantics; Brewfile is executable Ruby DSL. Gap: No manifest import or arbitrary code execution exists. | Broker / SDK / Console / IDE; P2 | [bundle][bundle] [trust][trust] [corkfeatures][corkfeatures] |
| PKG.BREW.076: Check manifest satisfaction and declared dependencies | Use check/preview before restore; never execute brew bundle merely to inspect. | view: Show unmet requirements and declared scope without applying. Facility: Official Bundle check and deps --brewfile as reference; independent declarative subset parser only if explicitly bounded. Gap: No Brewfile inspection API exists. | Broker / SDK / Console / IDE; P1 | [bundle][bundle] [deps][deps] [versions][versions] |
| PKG.BREW.077: Reconcile manifest extras and trust cleanup | Surface trust diff beside software diff. | view: Show package removals and global trust revocations. mutate: Apply approved Bundle cleanup effect set. Facility: Official Bundle cleanup semantics. Gap: No Bundle reconcile action exists. | Broker / SDK / Console / IDE; P2 | [bundle][bundle] [trust][trust] |

### Migration

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.078: Renamed formula and cask migration | Native plan derives from official rename migration, not competitor behavior. | view: Show old/new identity and source evidence. mutate: Apply explicitly approved rename migration. Facility: Official migrate --dry-run workflow; Catalog oldnames/old_tokens/replacements. Gap: No migration relation or action exists. | Broker / SDK / Console / IDE; P2 | [migrate][migrate] [formula][formula] [cask][cask] [trust][trust] |
| PKG.BREW.079: Architecture, prefix and host migration planning | Separate source inventory from destination desired state and support tier. | view: Show platform support, bottle differences and manifest coverage. Facility: Typed provider instances and target catalogs; Brewfile provisioning semantics. Gap: No portable migration-plan capability exists. | Broker / SDK / Console / IDE / orchestrator; P1 | [inventory][inventory] [versions][versions] [bundle][bundle] [official][official] |

### Recovery

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.080: Historical versions and rollback limitations | Do not label Brewfile restore, reinstall or app self-downgrade as transactional package rollback. | view: Show retained kegs, versioned formulae and exact recovery prerequisites. mutate: Historical formula extraction/install only under separately approved provider design. Facility: Official version-install/extract semantics; no universal rollback API. Gap: No rollback action exists or is promised. | Broker / SDK / Console / IDE / orchestrator; P0 | [versions][versions] [versioninstall][versioninstall] [cleanup][cleanup] [bundle][bundle] |

### Services-actions

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.081: Run service without login registration | BrewUI preserves registration in its runtime-control workflow. | view: Show temporary run semantics and native service scope. mutate: Run selected service without registration. Facility: Native service-manager operation only where supported and authorized. Gap: No Homebrew run action exists; Linux typed systemd actions are separate. | Broker / SDK / Console / IDE; P2 | [servicerun][servicerun] [services][services] [uiservices][uiservices] |
| PKG.BREW.082: Start and register service at login or boot | Cork public start button does not establish Broker native capability. | view: Show start plus registration changes. mutate: Start and register approved service. Facility: Existing systemd native actions where supported; no private launchd API. Gap: No Homebrew registration action exists. | Broker / SDK / Console / IDE; P2 | [servicestart][servicestart] [services][services] [cork][cork] [uiservices][uiservices] |
| PKG.BREW.083: Stop service with explicit registration policy | BrewUI control rechecks state; user-visible stop semantics must state registration impact. | view: Show stop-and-unregister versus keep-registration effect. mutate: Stop selected service with explicit keep policy. Facility: Native manager stop/disable operations where separately supported. Gap: No Homebrew stop facade exists. | Broker / SDK / Console / IDE; P2 | [servicestop][servicestop] [services][services] [uiservices][uiservices] [cork][cork] |
| PKG.BREW.084: Restart service preserving intended registration | BrewUI distinguishes running registered jobs from other restart cases. | view: Show expected stop/start and failure boundary. mutate: Restart approved native service identity. Facility: Native manager restart or explicit stop/start where available. Gap: No package-mediated restart action exists; Linux native restart is separate. | Broker / SDK / Console / IDE; P2 | [servicerestart][servicerestart] [services][services] [uiservices][uiservices] |

### Consumer

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.086: GUI self-upgrade handoff is not package inventory | BrewUI excludes homebrew-app from normal lists and hands upgrade to a helper after quit. | view: Show GUI version and handoff result if consumer owns that workflow. mutate: Consumer-specific self-update only. Facility: Consumer-owned lifecycle protocol; not Broker provider discovery. Gap: Broker has no GUI self-update role and should not acquire one. | Console / IDE; P2 | [uia][uia] [uiself][uiself] [official][official] |
| PKG.BREW.092: Tags, filters, sorting and display preferences | Cork publicly advertises tagging; BrewUI separates formula/cask/all scopes. | view: Show consumer-owned grouping without changing package state. configure: Set local tags, filters, columns and sort. Facility: Consumer preference store keyed by returned host/provider/package IDs. Gap: No shared presentation preference model is needed in native collector. | SDK / Console / IDE; P1 | [corkreadme][corkreadme] [uidiscover][uidiscover] [uia][uia] |
| PKG.BREW.094: Notifications and menu-bar or Console summaries | Cork publicly offers menu-bar updates; Broker separates observe from execute. | view: Show stale/outdated counts, failures and links to exact target. observe: Observe already-authorized state changes. configure: Set consumer notification preferences. Facility: SDK state subscriptions and local notification facilities. Gap: No package notification policy exists. | SDK / Console / IDE / orchestrator; P1 | [corkreadme][corkreadme] [inventory][inventory] [uia][uia] |
| PKG.BREW.095: Accessible navigation and consistent action vocabulary | BrewUI uses copyable commands and localized views; Cork public site emphasizes ease of use and localization. | view: Show keyboard-reachable list/detail/actions and explicit refresh versus upgrade. configure: Set presentation language/layout. Facility: Console/IDE presentation facilities; no frontend code imported. Gap: Presentation must consume shared typed facts, not call provider commands itself. | Console / IDE; P1 | [official][official] [uia][uia] [uidetail][uidetail] [uidiscover][uidiscover] [cork][cork] |

### Operations

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.087: Progress, transcript and outcome streaming | BrewUI shows underlying commands and console; adopt transparency only, not source or assets. | view: Show phases, bounded stdout/stderr evidence and final reconciliation. observe: Observe ordered per-operation events. Facility: Existing Broker bounded stream transport for future typed operations. Gap: No package-operation stream contract exists. | Broker / SDK / Console / IDE; P0 | [uia][uia] [uiqueue][uiqueue] [uiconsole][uiconsole] [uicommands][uicommands] |
| PKG.BREW.088: Cancellation and disconnect semantics | BrewUI tears down process groups and drains PTY output; native plan must preserve current Broker lifetime model. | view: Show cancellation support, requested state and partial outcome. observe: Observe terminal result or continuity gap. mutate: Request cancel of eligible operation. Facility: Operation-specific cancellation contract; existing Broker contexts. Gap: No package cancellation or detached-operation contract exists. | Broker / SDK / Console / IDE; P0 | [uia][uia] [uiqueue][uiqueue] [upgrade][upgrade] [reinstall][reinstall] |
| PKG.BREW.089: Confirmation and noninteractive authorization | BrewUI confirms uninstall and offers local askpass; remote Broker must not copy its desktop authentication model. | view: Show exact targets, origin, scripts, privilege, data loss and stale-plan changes. configure: Approve only typed effects with expiry. Facility: Broker capability and typed ActionProbe boundaries. Gap: No package plan/approve/commit model exists. | Broker / SDK / Console / IDE; P0 | [uidetail][uidetail] [uia][uia] [trust][trust] [install][install] [upgrade][upgrade] |
| PKG.BREW.090: Provider locking, batches and idempotency | BrewUI serializes and coalesces operation IDs; Homebrew itself overlaps safe internal preparation. | view: Show lock owner context, queued/running state and per-target outcome. observe: Observe operation state. mutate: Submit typed batch with idempotency key. Facility: Future provider-instance operation state and native provider locking. Gap: No package operation registry exists. | Broker / SDK / orchestrator; P0 | [uiqueue][uiqueue] [install][install] [upgrade][upgrade] [bundle][bundle] |

### Caching

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.091: Stale-while-revalidate with honest freshness | BrewUI preserves visible state on refresh failure; do not copy automatic brew update coupling. | view: Show snapshot age, refresh error, catalog revision and partial status. observe: Reconcile after invalidation and mutations. Facility: Separate installed/catalog/advice/service caches and native evidence. Gap: Current inventory has weak revisions; richer cross-domain cache metadata is absent. | Broker / SDK / Console / IDE; P0 | [uia][uia] [uiinventory][uiinventory] [uicatalog][uicatalog] [uiservices][uiservices] |

### Discovery

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.093: Popularity and trending discovery | BrewUI defaults to top 10 per kind over 30 days with daily analytics cache. | view: Show source window/count and installed badge. Facility: Public aggregate Homebrew analytics API. Gap: No popularity catalog exists; optional consumer discovery feature. | Broker / SDK / Console / IDE; P2 | [api][api] [uitrending][uitrending] [uidiscover][uidiscover] [corkreadme][corkreadme] |

### Audit

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.096: Typed inventory and action evidence export | BrewUI copy/save console inspires transparency; inventory guide requires failed-job evidence retention. | view: Show before/after snapshots, coverage, identity, plan and outcome. observe: Observe operation audit events. mutate: Export explicitly selected redacted records. Facility: Existing typed transport plus future bounded export schema. Gap: No package-specific audit envelope exists. | Broker / SDK / Console / IDE / orchestrator; P0 | [inventory][inventory] [bundle][bundle] [uia][uia] |

### Continuity

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.097: Snapshot continuity, external change and incomplete coverage | Keep previous visible data while surfacing collection failures and coverage. | view: Show unavailable, stale, partial, truncated and resync-required distinctly. observe: Observe weak-revision polling and snapshot replacement. Facility: Current Broker complete/partial enumeration and weak revisions. Gap: Existing continuity must be preserved as metadata enrichments arrive. | Broker / SDK / Console / IDE; P0 | [inventory][inventory] [uia][uia] [uiinventory][uiinventory] [caskroom][caskroom] |

### Fleet

| ID / feature | Reference GUI or official workflow | Independent data/action boundary and gap | Home / priority | Sources |
| --- | --- | --- | --- | --- |
| PKG.BREW.099: Fleet package policy and staged remediation | Use Homebrew public fleet guidance without introducing local inventory upload by default. | view: Show desired baseline, stale hosts, package exceptions and rollout outcomes. observe: Observe host continuity and post-change evidence. configure: Set orchestrator package approval/rollout policy. mutate: Orchestrator submits separately authorized per-host typed actions. Facility: Existing host identity/continuity; Future typed package capabilities. Gap: Broker is not a fleet scheduler or policy database. | Broker / SDK / Console / IDE / orchestrator; P1 | [fleet][fleet] [inventory][inventory] [trust][trust] [vulns][vulns] |

## Native options, stability, and performance

| Option | Fit | Stability/constraint | Decision |
| --- | --- | --- | --- |
| Direct installed metadata | Fast offline inventory and selected receipt enrichment. | Private/version-tested layouts, bounded held-directory reads, race evidence, no Ruby. | Extend existing adapter. No second collector convention. |
| Official HTTPS JSON | Catalog/search, descriptions, license, source, bottle and dependency metadata. | Documented public read API; additive fields; catalog not device state; ordinary JSON not automatically signed. | Separate opt-in capability and broker-owned bounded cache. |
| Signed internal API | Potential authenticated metadata. | Upstream JWS verification/key lifecycle and internal schema are not a supported external native ABI. | Do not bind core to internal cache files or replay setup instructions. Any future use needs version/key-rotation policy. |
| Documented JSON CLI | Provider-resolved info/outdated/service projection. | Mutable provider code; incidental cache writes/network/trusted tap execution; no current exception. | Reference only; unsupported instead of silent execution. |
| Human CLI output | Unparsed diagnostic transcript after authorized future actions. | Localized/version-sensitive; no safe general framing for filenames/actions. | Never turn search columns, doctor prose, config, Git log or terminal percentages into typed authority. |
| Embedded Ruby/provider internals | Mirrors some provider behavior. | Private API churn, code execution, dependencies, startup/memory overhead. | Reject for native read-only Broker. |
| Existing native OS collectors | Service identity, process metrics and scoped files. | Current Linux systemd actions separate; Darwin public ServiceManagement remains partial/read-only. | Reuse collectors and IDs; no private launchd control escape. |

Homebrew's fast `list --versions --json` path also is not a native shortcut. Pinned source restricts it to a Bash fast path with jq, no named arguments and versions mode. Do not add jq or execute it to evade no-command/no-new-dependency policy. [list][list]

### Bounded data and cache design

- Keep base inventory metadata-only. Do not walk payloads for sizes, file lists, icons, ownership or SBOMs during each poll.
- Decode only requested typed optional fields. Reuse held file/directory evidence. Apply input, entry, string, array, record and encoded-output admission before unbounded allocation.
- Build dependency/reverse indexes once in O(V+E) per evidence generation. Cap transitive depth and visited nodes; retain unresolved references.
- Separate installed, catalog, advice, service and measurement caches. Keys include provider instance where needed, revision, target OS/architecture/language, origin and selection policy.
- Share public catalog data across hosts without uploading inventory. Stream bounded JSON into compact indexes. ETag/Last-Modified refresh atomically promotes valid snapshots; a 304 requires an existing valid cache.
- Record retrieval time, source generation time when supplied and refresh error separately. Coalesce requests. Cancel obsolete search presentation. Consumer owns debounce, virtualized rows, tags and columns.
- Disk use is lazy/cancellable. Distinguish logical bytes, allocated bytes and estimated reclaim. Unreadable data is unknown, not zero. Hardlinks, compression, APFS clones and shared artifacts prevent naive sums.
- Do not follow receipt paths, symlinks or artifact URLs outside separate authorized scopes. Cache observation permission does not authorize deletion.
- Preserve visible data while refreshing and retain errors until actual successful collection. Cached repaint cannot clear refresh failure.
- No performance result is claimed. Cork percentages remain marketing claims. Separate local Broker fixture timings are not general package benchmarks.

### Events, continuity, cancellation and backpressure

Homebrew catalogs/CLI provide no complete reliable installed-package event log established here. Current Broker polls weak metadata evidence. Preserve this contract. Future native filesystem notifications can invalidate caches, not prove every package transition.

Each snapshot carries provider instance, revision/epoch, observation time, coverage, partial/truncation reasons and synchronization state. Failure to read a prefix, newest cask definition or receipt must not synthesize removals. Replace membership only after complete enumeration. Keep last-known data with stale/resync-required status after gaps.

SDK reconstructs typed state and relationships with stable IDs. It exposes optional presence, comparison unknown, age and failed refresh directly. A partial snapshot cannot become complete through client merging. Consumers retain selection and scroll position through bounded incremental changes.

Future operation events distinguish accepted, locking, resolving/verifying, download/preparation, applying, reconciling and terminal state. These are Broker-controlled facts. Terminal prose is diagnostic evidence. Never invent percentage/ETA/bytes without reliable provider measurements.

Drain output/native completion before terminal settlement. Bound events and retained bytes. Slow consumers use current Broker backpressure/continuity rules, not unbounded GUI queues. Expired replay retention requires explicit gap/resync signaling.

Cancel observation, stop waiting, and request action cancellation are different operations. Before mutation cancellation may prevent work. Download cancellation may stop transfers. Scripts/installers/post-install steps can leave state changed. Transport loss can leave outcome unknown. Reconnect queries operation identity and reconciles state; it does not replay a write.

No arbitrary detached package job is approved. Operation lifetime must be decided before long writes become capabilities. Future provider processes, if explicitly accepted, need fixed typed argv, absolute verified provider identity, reviewed environment, bounded process-group teardown and ordered drain. These requirements do not grant execution permission today.

## Trust, authentication, confirmation and audit

### Five independent decisions

1. Repository exists or catalog source is configured.
2. Metadata/definition has a specific origin, revision and authenticity level.
3. Homebrew trusts a tap, item or command and may load its executable definition.
4. Organization approves software/version/target.
5. Broker actor may perform exact typed effects on this host/prefix.

None supplies all others. Third-party fully qualified install implicitly trusts that item, not the whole tap. Whole-tap trust permits current and future formulae, casks and external commands. Changed alias/rename targets do not inherit item trust. Official-looking tap names on custom remotes are not implicitly canonical. Custom remote must retain exact source identity. [trust][trust] [tap][tap]

Add-tap confirmation must show exact sanitized remote, trust scope and network effects. Do not expose embedded credentials or turn Add Tap into trust-all. Do not execute untrusted definitions to list trust.

Definitions and installed applications can execute code. Structured setup steps and sandboxes do not make untrusted software safe. Third-party legacy hooks remain version-sensitive. Vendor pkg installers may run outside sandbox and need elevation. Information commands can load code too. Running brew through sudo trusts the mutable prefix owner as root. No automatic sudo, user switch, askpass, GUI privilege agent or shell startup is introduced. [official][official] [trust][trust] [services][services]

### Future plan/approve/commit/reconcile protocol

1. **Discover:** identify existing provider and actual supported capability without executing mutable provider code under current policy.
2. **Plan:** bind exact selected installations/definitions, origin/trust revision, pins/requirements, dependencies/dependents, services/outage, downloads, data loss, budgets and evidence gaps.
3. **Approve:** bind actor, host/prefix, plan digest, typed effects/options, network, privilege and expiry. Ordinary package-write approval does not authorize broad trust or zap.
4. **Commit:** revalidate identity, capabilities, inputs and lock. Current weak revision is not atomic compare-and-swap. Changed scope yields stale-plan, not silent expansion.
5. **Observe:** bounded ordered events and per-target outcome. Accepted is not complete; partial batch is not atomic success.
6. **Reconcile:** fresh installation/link/service evidence even after failure/cancel. Verification failure remains visible after a provider reports success.

No passwords or inherited environment dumps cross SDK. CLI ask prompts can be skipped without TTY, so provider prompts cannot enforce remote approval. Confirmation must show exact selected set and incidental effects. Force, overwrite, ignore-dependencies, greedy/latest, HEAD, source builds, broad trust, zap, service registration and Bundle cleanup are distinct effects. [install][install] [upgrade][upgrade] [uninstall][uninstall]

Use one future writer per prefix and actual provider locking. Same idempotency key returns existing operation/result, not duplicate reinstall/scripts/deletion. Retention is explicit and bounded; expired keys do not imply safe replay. Homebrew already overlaps safe internal preparation/downloads; Broker must not launch conflicting per-package processes for apparent speed. [official][official] [uibatch][uibatch] [uiqueue][uiqueue]

Audit actor, host/provider identity, typed effects, plan/policy, origin/trust evidence, options, timestamps, disconnect/cancel, before/after state, coverage and per-target verification. Redact transcripts. Export requires explicit audience/destination. Neutralize CSV formula injection; quoting alone does not prevent spreadsheet execution. Never upload local inventory to public metadata APIs. [inventory][inventory]

## Granular action semantics and recovery limits

| Action | Exact reference behavior | Limit |
| --- | --- | --- |
| Catalog refresh | Fetch official JSON into broker-owned cache. | Not brew update or local tap refresh. |
| brew update | Changes Homebrew/taps and metadata. | Network and executable provider-state mutation, not inventory. |
| Install | Dependencies, outdated installed formula upgrades, dependent repair/upgrade and cleanup can occur. [install][install] | Requested package is not full effect set; dry-run is not no-code/no-network sandbox. |
| Upgrade | Outdated/unpinned targets; dependent effects and cleanup. [upgrade][upgrade] | Available candidate need not fix all findings; no universal transaction rollback. |
| Formula uninstall | Default keg selection differs from force/all versions; dependency checks and autoremove matter. [uninstall][uninstall] | Direct directory deletion is not equivalent; never ignore dependencies by default. |
| Cask uninstall/zap | Ordinary uninstall can leave app data; zap removes associated files, possibly shared. [uninstall][uninstall] | Separate data-loss authority; not generic formula purge. Missing catalog definition may leave leftovers. |
| Reinstall | Uninstall/reinstall with prior options plus approved changes; dependent/cleanup effects. [reinstall][reinstall] | Not exact prior-byte or user-data restore. |
| Pins | Current provider supports formulae and casks. [pin][pin] [versions][versions] | Blocks Homebrew security upgrades; cask vendor updater can still run. |
| Link/unlink | Formula/cask commands, manpages and completions can be controlled. [official][official] | Overwrite/force distinct; native symlink write alone is not full provider operation. |
| Tap/untap | Add/remove repositories; current untap can offer package removal. [taps][taps] [official][official] | Presence, trust and removal are separate approvals. No automatic prompt answers. |
| Cleanup | Stale locks, old downloads and old formula kegs; prune/scrub/prune-prefix differ. [cleanup][cleanup] | Approximate reclaim; destroys retained recovery material. |
| Autoremove | Dependency-installed formulae no longer needed. [autoremove][autoremove] | Leaves are not equivalent to safe orphans or user-requested state. |
| Doctor/fix | Findings can return nonzero; pinned JSON switch hidden/version-sensitive. [doctor][doctor] | Support tier not vulnerability severity; returned text/commands not action authority. |
| Bundle dump | Provisioning declarations for supported ecosystems/trust. [bundle][bundle] | Not complete inventory/SBOM/version lock/user-data backup. |
| Bundle import/check | Ruby DSL can cover tools, IDE extensions, App Store, services, trust and other ecosystems. [bundle][bundle] | File-read permission does not authorize Ruby evaluation. No-upgrade is not locking. |
| Bundle cleanup | Removes extras and reconciles global trust against selected manifest. [bundle][bundle] | Can revoke trust granted elsewhere; no declarations can remove all explicit trust. |
| Rename migrate | Formula/cask rename migration with dry-run. [migrate][migrate] | Forced cross-tap migration changes provenance assumptions; aliases alone cannot rewrite identity. |
| Historical version | version-install can reuse available version or extract into personal tap, then install. [versioninstall][versioninstall] [versions][versions] | Tap/network/code effects; user maintains security fixes; not universal downgrade transaction. |
| Services | run omits registration; start registers; stop normally unregisters unless keep; restart has registration semantics. [servicerun][servicerun] [servicestart][servicestart] [servicestop][servicestop] [servicerestart][servicerestart] | Native scope and state explicit; current Darwin Broker remains read-only. |

Retained kegs are recovery evidence, not rollback guarantee. Dependencies, links, services and user data can already have changed. Cleanup may remove old kegs/downloads. Cask vendors may not publish older installers, and data migrations are not reversed by reinstall. Brewfile does not lock exact versions. Historical extraction does not maintain security fixes. Show recovery prerequisites and limitations rather than an unconditional Roll Back button.

## Prioritized native improvements

### P0: accurate evidence and shared reconstruction

1. Preserve exact current formula/cask identity, bounds and weak continuity. Add optional version-tested receipt facts without provider execution.
2. Model installation intent, build/source evidence, linkage, retained kegs and pins with unknown-preserving presence.
3. Add installed runtime edges/reverse indexes, including cask formula/cask dependencies. Keep available-definition graph separate.
4. Join packages to native services/process incarnations using evidence, not basenames. Reuse existing observations; no brew-services loop.
5. Establish common freshness/coverage/authenticity and comparator-unknown contracts before update advice.
6. Define bounded operation/approval/idempotency/cancellation semantics before package writes. Unsupported capability remains honest result until accepted provider design exists.
7. Show executable scripts, installer privilege, shared-data deletion, external cask updates and recovery limits before actions.

### P1: read-only administration

1. Explicit official catalog fetch/search/enrichment through native HTTP/JSON, ETags and bounded shared cache; no inventory upload.
2. Lazy files/artifacts, disk/cache measurements and definition-history links; no base collector expansion into payload scan.
3. Sanitized configuration, lifecycle/replacements, target/bottle context and explicit advice skip reasons.
4. Typed redacted export with coverage; distinguish inventory from Brewfile. Consumer tags/filters/notifications remain presentation state.
5. Orchestrator baselines/stale hosts and evidence for staged remediation; Broker remains per-host authority, not scheduler.

### P2: gated writes and optional polish

Install/upgrade/uninstall/reinstall, pin/link writes, taps/trust, cleanup/autoremove, Bundle apply, history extraction and service registration each require explicit action design. No command becomes approved because a GUI runs it. Expose only working native/tested structured capabilities, never stubs or arbitrary command fallback.

Popularity, menu-bar convenience and GUI self-upgrade follow accurate evidence and safe boundaries. Consumer implementation stays independent of BrewUI AGPL source/assets and Cork's restrictive implementation.

## Coverage checklist and explicit unknowns

| Required area | IDs | Coverage/remaining proof |
| --- | --- | --- |
| Provider/prefix/formula keg/stable cask/native versions | 001–005 | Baseline exists; richer private formats require version fixtures. |
| Architecture/intent/time/build/linkage/pins | 006–010, 024, 060–061 | Per-keg optional evidence; no host architecture substitution. |
| Dependencies/reverse dependencies/conflicts/requirements | 011–014 | Runtime versus current definition and cask relationships preserved. |
| Catalog/search/description/license/homepage/origin/history | 015–021, 028–029, 041–042 | Official available catalog only; no universal changelog or arbitrary tap completeness. |
| Bottles/architecture/checksum/provenance | 022–024 | Presence is not installability or verified attestation. |
| Cask artifacts/languages/self-updates | 025–027 | Live payload version separately authorized. |
| Files/ownership/disk/cache | 030–034 | Scoped lazy work; declaration is not exclusive ownership/reclaim proof. |
| Services/process/resources | 035–037, 081–085 | Native identity; Darwin partial/read-only boundary. |
| Outdated/candidate/greedy/HEAD/pins/threshold | 038–040, 054 | No authoritative native comparator currently; latest can download. |
| Update/refresh/preferences/proxy/analytics/config | 042–047, 100 | No hidden refresh, shell startup or secret dump. |
| Install/upgrade/uninstall/reinstall/zap/link/adopt | 048–059 | Reference semantics only; no new waiver or package action. |
| Tap/trust/scripts | 062–066 | Repository, executable trust, approval and action authority separate. |
| Doctor/fix/cleanup/autoremove/cache delete | 067–073 | Hidden JSON sensitivity; no text-to-command execution or implicit delete. |
| Bundle export/import/check/cleanup | 074–077 | Ruby DSL/cross-ecosystem effects; not lockfile/rollback. |
| Rename/prefix/architecture migration/recovery | 078–080 | Historical install differs from rollback; user data excluded. |
| Discoverability/batch/confirmation/progress/cancel/cache | 086–095 | Independent consumer behavior; no copied frontend. |
| Audit/continuity/SBOM/vulnerability/fleet | 096–099 | Separate assessment research owns scan/provider details; none run here. |

Unknowns are explicit: native mutation API availability, deployed-version behavior, private receipt variants, atomic plan/commit guarantees, cancellation inside vendor installers, complete artifact ownership and exact recovery all need future targeted proof. Reference GUI behavior does not close these gaps.

## Portable package-plan differences

- Provider `homebrew` and purl type `brew` differ. Preserve canonical purl evidence and raw supplied identifiers. [purl][purl] [syftpurl][syftpurl]
- Formula keg version is part of installed identity under current contract; cask version is not. Other providers may use stable package rows across upgrades.
- Tap origin, installed runtime dependencies and current catalog definition are separate evidence layers.
- Native revision/version_scheme, HEAD, cask latest and vendor auto-updaters defeat a generic SemVer comparator.
- Repository addition, trust grant, package approval and action authorization are different effects; fully qualified install can itself grant item trust.
- Rollback is operation/provider/version-specific, never inferred from Homebrew limitations. Do not generalize to APT history support.
- Brewfile spans ecosystems and executable Ruby; it is not a passive portable inventory or exact restore lockfile.
- Direct receipt observation is private-format/version-tested; official HTTPS catalog is separate documented service.

## Sources

Implementation URLs pin inspected revisions. Rolling public documentation was observed on research date. Cork links are only product documents and license barrier; no Cork implementation source supports this plan.

[official]: https://brew.sh/2026/09/13/homebrew-7.0.0/
[api]: https://formulae.brew.sh/docs/api/
[query]: https://docs.brew.sh/Querying-Brew
[inventory]: https://docs.brew.sh/Homebrew-Inventory-and-SBOM
[versions]: https://docs.brew.sh/Versions
[taps]: https://docs.brew.sh/Taps
[trust]: https://docs.brew.sh/Tap-Trust
[bundle]: https://docs.brew.sh/Brew-Bundle-and-Brewfile
[man]: https://docs.brew.sh/Manpage
[security]: https://docs.brew.sh/Homebrew-Security-and-Supply-Chain
[fleet]: https://docs.brew.sh/Homebrew-Fleet-Management
[vulns]: https://docs.brew.sh/Homebrew-Vulnerability-Management
[cork]: https://corkmac.app/
[corkfeatures]: https://corkmac.app/comparison/homebrew-features/
[corkproduct]: https://corkmac.app/legal/product-sheet/
[corkreadme]: https://github.com/buresdv/Cork/blob/649a6f635b408fe050ac9656ece2274045d05877/README.md
[corklicense]: https://github.com/buresdv/Cork/blob/649a6f635b408fe050ac9656ece2274045d05877/LICENSE.md
[formula]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/formula.rb#L3171-L3269
[cask]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cask/cask.rb#L620-L674
[abstracttab]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/tab.rb
[tab]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/tab/tab.rb
[casktab]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cask/tab.rb
[caskroom]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cask/caskroom.rb#L14-L69
[pkgversion]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/pkg_version.rb
[version]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/version.rb
[bottle]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/api.rb
[tapinfo]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/tap-info.rb
[tap]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/tap.rb
[install]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/install.rb
[upgrade]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/upgrade.rb
[uninstall]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/uninstall.rb
[reinstall]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/reinstall.rb
[cleanup]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/cleanup.rb
[autoremove]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/autoremove.rb
[pin]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/pin.rb
[formulapin]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/formula_pin.rb
[outdated]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/outdated.rb
[deps]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/deps.rb
[uses]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/uses.rb
[list]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/list.rb
[log]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/log.rb
[migrate]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/migrate.rb
[versioninstall]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/version-install.rb
[doctor]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/doctor.rb
[services]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/cmd/services.rb
[servicerun]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/services/subcommand/run.rb
[servicestart]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/services/subcommand/start.rb
[servicestop]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/services/subcommand/stop.rb
[servicerestart]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/services/subcommand/restart.rb
[env]: https://github.com/Homebrew/brew/blob/1cd7b3e1341b257955f5d31106637d7696019129/Library/Homebrew/env_config.rb
[uia]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/ARCHITECTURE.md
[uicommands]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewCore/Operations/BrewCommands.swift
[uiinventory]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/BrewInstalledPackagesRepository.swift
[uimap]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewCLI/JSON/BrewInfoJSON+Mapping.swift
[uidecoder]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewCLI/JSON/BrewInfoJSON.swift
[uicatalog]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/BrewCatalogueRepository.swift
[uinetwork]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewNetworking/BrewAPIClient.swift
[uidetail]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewFeatureInstalled/Views/InstalledPackageDetailView.swift
[uimetadetail]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewFeatureInstalled/Views/InstalledPackageDetailSubviewSections.swift
[uibatch]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewCore/Operations/BrewUpgradeSelection.swift
[uiservices]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/BrewServicesRepository.swift
[uidoctor]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/BrewDoctorRepository.swift
[uidoctorjson]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/DoctorJSON.swift
[uidoctorfix]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/DoctorJSONParser.swift
[uiqueue]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewCLI/SerialBrewCommandCenter.swift
[uiconsole]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewFeatureConsole/ViewModels/ConsoleTranscript.swift
[uidiscover]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewFeatureDiscover/ViewModels/DiscoverViewModel.swift
[uitrending]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewRepositories/BrewDiscoverPackagesRepository.swift
[uiself]: https://github.com/Homebrew/BrewUI/blob/f0ad87cedb846d4ef54689fd4a40f587616333ad/Sources/BrewFeatureSelfUpgrade/ViewModels/SelfUpgradeCoordinator.swift
[purl]: https://github.com/package-url/purl-spec/blob/26671718c3da7225c582a94da319c0c6c3a60cf7/types/brew-definition.json
[syftpurl]: https://github.com/anchore/syft/blob/e543a0007a0a2a812d13815a021b7a927f9013ac/syft/pkg/cataloger/homebrew/package.go#L41-L50
