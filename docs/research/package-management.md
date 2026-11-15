# Package inventory, updates, and management research

## Decision and status

This is the pre-implementation research snapshot, not current delivery status. Typed installed inventory has since shipped for Linux dpkg and Darwin Homebrew, with explicit provider, scope and partial coverage. See [current package support](../packages.md). Ownership, dependency enrichment, catalogues, updates, repository changes and transactions below remain proposals. The remaining sections preserve the original research baseline rather than describe the current generated schema.

The useful first feature is **offline installed inventory**, followed by scoped ownership and dependency inspection. Cached update advice is a separate feature. Repository refresh, downloads, repository changes, and package changes require separate authorization. Installation is execution of provider-controlled code, not merely a broader read permission.

At that research snapshot, the `Probe`, `EventProbe`, and independently authorized `ActionProbe` split was suitable, but requests and records did not yet contain package types. Typed inventory now uses its own domain; package management must not reuse process-control fields or opaque command strings. Future accepted features should add generated typed contracts and migrate SDK callers in one change. No transport or bootstrap redesign is needed for inventory. Mutation requires an explicit operation-lifetime decision before implementation.

This is source research, not runtime proof. Sources were inspected on 2026-11-14. No package commands, network-refresh experiments, native-provider tests, builds, or benchmarks were run. The Apple-supplied `pkgutil(1)` manual was read locally; its linked copy below reproduces that primary manual. API availability and deployed versions require native tests.

## Separate the capabilities

| Capability | Meaning | Boundary |
| --- | --- | --- |
| Installed inventory | Records a provider says are installed, advertised, unpacked, retained, or otherwise present | Local-only collection by default; preserve native state and coverage |
| File ownership | A provider associates a path with one or more package records | Explicit enrichment; database ownership is not filesystem UID ownership, current-file integrity, or proof of runtime use |
| Dependencies | Declared relationships, or separately identified provider-resolved relationships | Preserve alternatives, virtual capabilities, constraints, relationship type, and source; do not invent a universal graph |
| SBOM | A supplied component document or an explicitly scoped export from inventory | Separate evidence and coverage; package inventory alone is not a complete device SBOM |
| Update advice | A provider identifies candidates using particular cached repository metadata and policy | Report metadata age, repository coverage, holds, exclusions, applicability, and unknowns; not permission to install |
| Advisory assessment | A named advisory source links a package/build to a finding or fixed candidate | Preserve advisory revision and distribution context; a newer upstream version is not automatically the correct fix |
| Refresh or download | Contacts repositories, may authenticate, writes caches, consumes bandwidth/disk, and can change subsequent advice | Explicit network-and-cache authorization, deadlines, byte/disk budgets, and audit |
| Management | Installs, upgrades, removes, purges, repairs, changes repositories/keys, or schedules offline updates | Independently authorized provider actions; no automatic elevation, prompts, reboot, or trust changes |
| Rollback | A provider-specific recovery operation with stated guarantees | Never a universal inverse of upgrade; advertise unsupported when guarantees cannot be established |

A successful inventory must not activate update searches. An update watch must not repeatedly refresh repositories. Missing advisory coverage is unknown, not “no vulnerabilities.” Manual installs, language environments, embedded libraries, applications outside the selected provider, containers, and other roots remain outside coverage unless separately collected.

## Linux providers

### PackageKit over the local system D-Bus

PackageKit is the best initial cross-distribution service integration **where already installed and supported**. It avoids linking distribution-specific package libraries into the standalone Go artifact. It is not guaranteed on headless servers or minimal images. Do not install or enable it through bootstrap.

The [versioned PackageKit 1.3.6 manager interface][pk-manager] exposes backend/version information, supported roles and filters, lock state, and transaction creation. The [transaction interface][pk-transaction] documents `GetPackages`, `SearchFiles`, `DependsOn`, `RequiredBy`, `GetUpdates`, `GetUpdateDetail`, and `GetRepoList`. Results arrive through package/detail signals and terminal transaction status. Request installed packages explicitly; do not enumerate every available repository package merely to build installed inventory. Treat accepted method calls as transaction submission, not completed success.

PackageKit's package ID is `name;version;arch;data`. Preserve the complete native ID. Version 1.3.6 documents `installed` and optionally `installed:REPO-NAME` in the data component; lack of origin remains unknown. Record the backend and database scope as well. Do not equate PackageKit's abstraction ID with an RPM or dpkg installation identity without evidence. Choose one authoritative inventory adapter per database and attach optional corroboration instead of double-counting PackageKit and a direct adapter.

The manager's `InstalledChanged`, `UpdatesChanged`, and `RepoListChanged` signals invalidate corresponding caches. They are not complete per-package change logs; `InstalledChanged` says the set has *potentially* changed. Reconcile after invalidation and periodically for external changes. D-Bus owner loss invalidates subscription continuity and any daemon-lifetime revision. Reconnect requires resynchronization.

Use noninteractive hints and inspect `AllowCancel`, backend roles, errors, and terminal status. Crucially, `cache-age` is **not an offline guarantee**: its documented maximum still permits downloads “unless required to return results.” Inventory and cached advice are eligible only after the selected backend proves the requested no-network behavior. Otherwise expose that capability as unsupported under offline policy. Do not call `RefreshCache` from collection. Its specification explicitly describes substantial network, disk, and CPU activity and a separate authorization.

Pin and test supported interface families. [Current upstream source][pk-upstream] uses a different interface name and hint signature from the cited 1.3.6 contract. An implementation must not generate bindings from moving `main` and assume deployed 1.x daemons match. Backend role support and data fidelity also vary independently of the daemon's version.

### libdnf, DNF5 daemon, and librpm

[librpm's database API][rpm-db] supplies native iterators, indexed lookups, handle cleanup, and `rpmdbCookie`, explicitly intended for cache-validity checks. [RPM tags][rpm-tags] cover name, epoch/version/release, architecture, vendor, source package, dependency arrays, and file metadata. Prefer library iteration and indexes for installed RPM ownership queries. Do not decode an RPM database as an assumed SQLite schema or assume one database path/backend across distributions.

libdnf/libdnf5 adds repository configuration, package queries, advisory data, dependency solving, and transaction execution; it is not just an installed-database reader. The [libdnf5 `PackageQuery` interface][dnf-query] includes installed/upgradable filters, file lookup, requirements, and advisory filters. libdnf4 and libdnf5 are distinct integration/version targets, not interchangeable ABIs. Direct C/C++ linkage introduces distribution library, ABI, CGO, and release-artifact costs. It conflicts with treating one `CGO_ENABLED=0` binary as a universal linked package-manager client. Keep it a later explicitly packaged adapter decision, not a hidden new core dependency or arbitrary runtime library loader.

An existing DNF5 daemon offers a structured local alternative. Its [session contract][dnf-session] defaults both installed and available repository loading to true. Inventory must explicitly disable available-repository loading and validate offline behavior. Its [RPM interface][dnf-rpm] supports installed scope and selected attributes. Ordinary `list` returns a potentially large D-Bus array; `list_fd` streams JSON package objects through a local file descriptor and documents a 30-second blocked-pipe timeout. This is a native service protocol, not scraping DNF's terminal output. The remote broker consumes that local descriptor; no descriptor needs to cross SSH or the broker wire.

Use `list_fd` only on tested versions, bound every JSON object and total transfer, drain/close owned descriptors, and honor completion/error signaling. A streaming source does not remove the broker's record, byte, or deadline caps. Never enable files, changelogs, or the available-repository sack by default. RPM cookie invalidation and DNF repository metadata invalidation are different cache keys.

The [DNF goal interface][dnf-goal] separates resolution from execution and returns typed transaction items and solver problems. Its cancellation contract allows cancellation during downloads, **not after the RPM transaction begins**. Mutation methods have interactive defaults in several places. Explicitly disable interaction on supported calls and reject unavailable noninteractive authorization; do not invoke a graphical Polkit agent or weaken native policy. Read-only service access does not confer package-management authorization.

### dpkg and Debian-family inventory

The [dpkg manual][dpkg] documents the administrative directory and `/var/lib/dpkg/status`. The [deb822 format][deb822] documents stanza, continuation, and field rules; the manual notes that dpkg's internal databases use a similar format. A bounded direct reader is viable for a narrowly described **status-file observation**, not a claim of a coherent package-manager transaction snapshot. Capture database identity/change evidence before and after collection; concurrent changes or unsupported database layout must produce partial/stale results, not false removals. Avoid silently expanding this into reverse-engineering every private dpkg file or journal.

[libdpkg's own documentation][libdpkg] requires `LIBDPKG_VOLATILE_API` and labels the API volatile. It is not a low-maintenance universal native ABI for the static Go broker. PackageKit's tested apt backend is an alternative structured service path. When neither service nor a sufficiently correct direct reader is available, the documented `dpkg-query` machine interface is a possible **explicit structured-command exception**, not a fallback to human output.

[`dpkg-query --show --showformat`][dpkg-query] supports named fields including architecture, version, full native status, source package/version, and dependencies. A reviewed adapter can request a fixed set of delimiter-safe scalar fields and reject malformed output, with a fixed executable and argument vector, bounded pipes, timeout, deterministic locale, and pager disabled. Never parse `dpkg -l`: its manual calls that display human-facing and width-dependent. Free text, dependency expressions, and filenames need their own documented framing; do not assume a tab/newline recipe safely encodes arbitrary fields. The documented `db-fsys:Files` field is newline-separated, not a universal escaped filename protocol. `--search` and `--listfiles` also mix localized diversion text into output and omit files created by maintainer scripts and alternatives. Do not promote them into a complete ownership index by stripping presentation strings.

Preserve `installed`, `unpacked`, `half-configured`, trigger-pending, residual configuration, hold, and error state separately. Do not count every status stanza as healthy installed software. The local dpkg database does not establish current repository candidates or a complete trustworthy origin. Update advice and solving belong to a separately tested PackageKit/APT integration with metadata provenance, pinning, architecture, holds, and dependency rules. Do not scrape `apt list`, `apt upgrade`, `apt-cache`, or changelog displays.

## macOS providers

### Apple Installer receipts

Apple's supplied [`pkgutil(1)` manual][pkgutil] warns that receipt files and directories may change and says to **always use `pkgutil`**. Do not hardcode `/var/db/receipts/*.plist`, parse private BOM storage, or bind private Installer/PackageKit frameworks as though they were supported native inventory APIs.

The manual supplies documented property-list interfaces: `--pkgs-plist`, `--pkg-info-plist`, `--export-plist`, and `--file-info-plist`. No supported public replacement library was established in this research. A later adapter should therefore choose an explicit exception for fixed `/usr/sbin/pkgutil` argument vectors and parse only bounded plist results, using actual target-version fixtures. `--file-info-plist` is an on-demand metadata/ownership candidate whose actual keys and coverage need native tests. `--files`, `lsbom`, `--check-signature`, and other presentation output are not approved parsing protocols. Do not infer a structured full file manifest merely from a command's name.

Use receipt identifier plus volume/root identity as the resource scope. Receipt version, install location, and install time are evidence, not proof that every payload file still exists. `--forget` discards receipts without removing installed files; therefore receipt disappearance is not an uninstall guarantee. Receipts neither enumerate all drag-and-drop applications nor implement a general repository/dependency/update manager. Apple OS update discovery and application self-updaters require separate providers. Do not turn `softwareupdate` terminal output into a package API or claim that receipt inventory covers OS servicing.

### Homebrew

Homebrew has a documented structured CLI rather than a supported external native library. Its [query guide][brew-query] specifies `brew info --json=v2 --installed`; additive fields may appear without a schema-version bump, and the schema is defined by upstream code. Its [inventory guide][brew-inventory] gives important semantics:

- Formula installed versions come from each `installed` entry, not `versions.stable`, which describes available software.
- Multiple kegs may remain installed. Record full formula identity, tap, prefix, keg/version, linked state, and native revision information when supplied.
- Installed runtime dependencies describe that installation; current formula dependencies may differ.
- A cask's recorded installed version may not reflect an application that updated itself.
- One prefix does not cover other prefixes. Casks and formulae have different evidence and fields.
- Available formula SPDX SBOM paths belong to particular installed kegs. Missing fields on older versions, missing documents, and cask absence are distinct coverage limits.

Treat `INSTALL_RECEIPT.json` and Caskroom files as provider-owned implementation details unless a particular versioned format is explicitly adopted and tested. Prefer the documented JSON projection. Do not execute formula Ruby, add taps, or import Homebrew internals to read receipts. Public [formula/cask JSON APIs][brew-api] describe available catalog software, not this host's installed inventory.

This is a policy tradeoff even for JSON. Homebrew is mutable code controlled by its installation owner. The [Homebrew manual][brew-man] explicitly warns that even information commands run through `sudo` can execute arbitrary code controlled by the prefix owner. Run only as the authorized account already owning that prefix; never automatically elevate or switch users. Require opt-in for provider execution, a validated absolute executable, fixed approved arguments, and a minimal reviewed environment. Do not collect or transmit the inherited environment.

Set documented no-analytics/no-auto-update controls for collection, reject overrides such as `HOMEBREW_FORCE_API_AUTO_UPDATE`, and test network denial. `HOMEBREW_NO_AUTO_UPDATE` is not a complete no-network sandbox; `HOMEBREW_NO_INSTALL_FROM_API` changes provider behavior and can require large local checkouts. If installed JSON needs unavailable metadata, report the limitation rather than fetch implicitly. Provider-created caches and incidental writes must be disclosed even when package state does not change.

`brew outdated --json=v2` is a separately authorized advice source using identified catalog state. Do not treat its candidate set as a vulnerability verdict or approved transaction. Pinning, retained kegs, HEAD installs, cask `latest`, and self-updating applications prevent a universal version comparison or rollback promise. SBOM reads require separately scoped filesystem permission, size bounds, and protection against symlink/path substitution; inventory must not implicitly grant arbitrary file reads.

## Windows providers

### MSI and native Add/Remove Programs registry inventory

Use [Windows Installer inventory APIs][msi-inventory]: `MsiEnumProductsExW`, `MsiGetProductInfoExW`, and, when requested, patch enumeration/info. Preserve product code, install context, and user SID. Advertised and installed products are different states. Access to other users' installations depends on privileges and context; lack of access must remain visible. Enumeration and properties can change between calls, so bounded buffer growth and disappearing entries require explicit handling.

Use native registry enumeration for Add/Remove Programs records not covered by MSI. Microsoft documents the [Uninstall registration fields][arp]. Read machine and authorized user hives, distinguish registry view, preserve the native subkey identity, and retain native display version/publisher without inventing missing architecture or origin. [Microsoft's registry-view guidance][registry-view] requires separate 32/64-bit passes, explicit view flags on child operations, and no direct dependence on reserved `Wow6432Node` paths. ARM64 view semantics require native tests. Do not load arbitrary users' offline hives or escalate to improve coverage.

MSI, ARP, MSIX, portable software, Windows components, and WinGet overlap but are not identical inventories. Keep MSI/ARP cross-references only when strong native evidence matches; display name/publisher matching is insufficient. ARP `UninstallString`, `ModifyPath`, or update URLs are untrusted data, never authority to run commands or fetch content. Do not expose them by default; they can include sensitive paths or arguments.

Avoid `Win32_Product` entirely for observation. [Microsoft documents][msi-repair] that queries enumerate products and trigger consistency checks that can verify and repair installations. Native MSI inventory APIs avoid choosing that side-effecting WMI path. [MSI component APIs][msi-components] can relate components, client products, and key paths; a key path may be a registry key. They are not proof of a complete arbitrary-file ownership map. ARP supplies no general file manifest or dependency graph. Advertise precise limitations instead of mapping an entire installation directory to one package.

### WinGet COM/WinRT

Prefer the structured `Microsoft.Management.Deployment` API to scraping WinGet tables or launching PowerShell. The [upstream IDL][winget-idl] defines package catalogs, installed versions, available versions, update availability, scope, asynchronous progress, results, and native comparison. Activation and contract-version support must be proven on the actual target. The earlier [COM API design][winget-design] is useful background, but current supported IDL and runtime behavior take precedence.

Use the local installed catalog for inventory. Remote catalog connection may download data. On supported contract versions, `InstalledPackageInformationOnly` documents a mode requiring no external resources, and `PackageCatalogBackgroundUpdateInterval = 0` disables update checks. Feature-detect these controls and validate offline behavior; do not quietly fall back to remote catalogs when absent. Set silent-only authentication on supported calls, not “silent preferred,” which permits interactive fallback. Do not accept source agreements, package agreements, or account prompts on the user's behalf. Return an authorization/availability limitation.

WinGet must remain optional. [Microsoft's installation guidance][winget] says it may be absent and that registration follows first user login asynchronously. App Installer deployment, user registration/profile, COM activation, OS version, token, source policy, and credentials are independent headless/SSH constraints. OpenSSH login does not prove a desktop registration or usable COM server. Upstream [SYSTEM-context reports][winget-system] demonstrate version/context-specific limitations, not a universal claim that all COM usage under SYSTEM either works or fails. Test the intended SSH identity directly. Never repair or install App Installer, bootstrap a PowerShell module, switch tokens, or prompt for UAC as capability discovery.

[`winget export`][winget-export] is documented JSON but is not the preferred inventory fallback: a native API exists, and export omits apps it cannot match to configured sources. Its manifest is designed for import, not complete ownership/dependency evidence. Do not parse `winget list`/`upgrade` tables or turn export warnings into a fabricated complete view.

### Windows Update

Windows Update Agent is a separate OS/product-update provider, not an alternate WinGet inventory. [`IUpdateSearcher`][wua-search] provides search/history and explicit online/server/service selection. Default to local cached information with `Online = false`, do not enable automatic WUA service upgrade, and preserve configured enterprise update policy. Online scan, download, installation, uninstall, EULA acceptance, and service registration are separate actions. A cached search can be stale or unavailable; update history is not a complete installed application or Windows component inventory.

[`IUpdateIdentity`][wua-identity] supplies update ID and revision number. Use those with update-service identity, not a KB title or a made-up package version. Preserve applicability, supersedence, hidden/installed state, and source limitations. [`BeginSearch` and `ISearchJob::RequestAbort`][wua-abort] support asynchronous search and a cancellation request; a successful abort request is not a claim that all work has already stopped. Release COM objects and completion callbacks on a bounded lifetime. [`IUpdateInstaller`][wua-install] has separate install/uninstall APIs, busy state, source prompts, and reboot requirements; this research does not authorize their use. Native CBS/DISM component inventory and MSIX package enumeration remain separate future providers.

## Proposed typed model, not an implemented interface

Keep a small common envelope and explicit provider-specific facts. Do not force all ecosystems into SemVer, one installation scope, or one dependency resolver.

| Proposed concept | Required facts |
| --- | --- |
| Provider instance | Provider family, adapter/API version, native backend, host, database/root/volume or prefix identity, effective visibility scope, and capability limitations |
| Installation reference | Provider-qualified native ID plus scope/user identity and native instance discriminator when one exists; never display name alone |
| Package observation | Native name and state; raw version; optional epoch, upstream version, release/revision, architecture, vendor/publisher, source-package reference, install reason, and presence-qualified timestamps/sizes |
| Provenance | Collection time, installed-database revision evidence, source type, consistency/complete flags, fields unavailable, and coverage exclusions |
| Repository observation | Provider-qualified repository ID, enabled state, sanitized origin, metadata revision/age, configured verification policy, and verified trust evidence when actually available |
| Dependency/ownership evidence | Source package reference, native relation/expression or path, relationship/evidence kind, provider revision, resolution scope, and bounded optional resolved targets |
| Update candidate | Installed reference/revision, target provider/version/repository, policy and advisory provenance, holds/blocks, applicability, metadata age, expected costs, and unknowns |
| Plan/result | Exact requested operation and complete resolved change set, preconditions, policy revision, native transaction reference, phase/outcome, cancellation capability, and verification evidence |

RPM needs NEVRA and database-instance context; parallel installed kernel versions must remain distinct. dpkg needs name/architecture/root and native version/status; an upgrade can update that installation slot. Homebrew needs prefix plus full formula/cask identity and installed keg/version where applicable. MSI needs product code/context/SID, with patches separately represented. ARP needs hive/SID/view/subkey. WinGet catalog ID/package ID may link to, but does not replace, an MSI/ARP/MSIX identity. Windows Update needs service/update ID/revision. Do not include a changing database revision in every package resource ID; that would turn every transaction into replacement of the entire inventory. Where reinstall lifetime cannot be distinguished, report that limit rather than invent a stable instance token.

Use provider-native comparison and solving. [Debian versions][deb-version] contain epoch, upstream version, and Debian revision with special ordering; [RPM versions][rpm-version] use their own EVR rules, including tilde/caret behavior. Preserve raw spelling and optional presence even when omitted epoch compares as zero. A vendor-patched older-looking distribution build can contain a fix absent from a newer upstream release. Cross-provider comparisons require explicit unsupported/unknown results, not lexical or generic SemVer ordering.

Installed origin, current candidate repository, and package vendor are different fields. Dependency declarations, resolved dependencies, bundled components, and runtime-loaded files are different relationships. Preserve raw native expressions alongside any structured interpretation. Optional purl/CPE/SBOM identifiers require a defensible mapping and provenance; name-based guesses are not canonical identifiers.

## Collection, cache, and streaming design

Cache by **provider instance and revision evidence**, not just host and time. Sharing keys also include authorized user/scope/root, fields, selectors, offline/network policy, and sensitivity. Keep installed inventory, repository metadata, advisory results, and resolved plans in different caches. Only compatible requests may share source work; a broader ownership/SBOM request must not enrich another subscriber's records.

Use `rpmdbCookie` where supported. For sources without an atomic revision API, report weaker evidence: observed file identity/change tokens, successful provider completion, notifications, and a broker-local generation. A pathname mtime or registry timestamp is not proof of a coherent global transaction. Bound the amount of work used to compute revision evidence; do not hash an entire large database for every page or watch tick. Validate revision before/after a scan and publish partial/stale results if it changes beyond a bounded reconciliation attempt.

Own one shared native invalidation watcher per authorized provider scope, then debounce and reconcile. PackageKit signals, database-directory notifications, and registry notifications are invalidation hints, not authoritative package deltas. [`RegNotifyChangeKeyValue`][registry-notify] is one-shot, requires rearming, and has documented handle/thread-lifetime caveats. Register before the initial scan, retain a bounded dirty generation during it, and reconcile changes crossing the snapshot boundary. Source overflow, restart, unmount/root change, watch loss, or unsupported notifications require explicit resynchronization. Periodic bounded polling catches changes not represented by signals. Package watches should check cheap revision evidence at a slow provider-appropriate interval, not reopen/solve the database at the runtime's 250 ms minimum. Polling still observes states, not every transaction.

Retain existing bounded snapshots, journals, and explicit partial-enumeration semantics. The current 65,536-record/8 MiB source snapshot caps are not a promise of complete package inventory on every host. Large repositories, dependency expansion, and file manifests can exceed them. List only installed headers by default. Load file lists, digests, dependencies, SBOMs, licenses, and descriptions on demand with independent per-package/total limits. Cap query count, graph depth/edges, native message/object size, bytes, handles, elapsed time, and concurrent provider workers. Use native indexes for exact ownership queries; do not precompute every file-to-package association or hash every installed file.

Paging must not rerun the database scan for every page. Reuse the bounded immutable revision already collected. If a later cursor cannot safely continue across a provider revision, expire it and require resynchronization; do not concatenate pages from different revisions into a supposedly complete snapshot. The current cursor contract is not a reserved snapshot, so stronger package-snapshot claims need an explicit future contract. When source cardinality exceeds the in-memory limits, return explicit incomplete coverage or accept a separately reviewed chunked-source design before claiming completeness. Wire chunking alone does not fix an unbounded native reply or full-table allocation.

Use bounded lock waits and provider concurrency. Do not remove lock files, steal another manager's lock, rebuild/recover databases, trigger repair, or hold write locks for inventory. A busy source produces a busy/stale observation with age, not empty success. Native work that cannot stop on a Go context needs bounded workers and documented cancellation limits; do not accumulate abandoned calls. RPC cancellation can stop delivery without stopping a service-side transaction. Close owned D-Bus sessions, descriptors, registry/native handles, child pipes, COM objects, and callbacks. Never kill a package manager in a critical write phase merely to satisfy a telemetry deadline.

Measure cold inventory, revision-only checks, warm pages, invalidation-to-delta latency, and shared-subscription work on realistic and very large databases. Track CPU, allocations/RSS, I/O, native call/message count, lock occupancy, network bytes, and cancellation latency. No performance estimate in this document is a measured result.

## Authorization, execution consequences, and audit

Package mutation crosses the execution boundary even with typed APIs. [dpkg documents maintainer scripts][dpkg]; [RPM stores scriptlets/triggers and even verification scripts][rpm-tags]; [MSI custom actions][msi-custom] can launch executables, DLLs, or scripts. Providers and packages can change services, boot state, files outside the nominal payload, accounts, and network state. A signed repository establishes a trust chain, not harmless code. Do not allow arbitrary package specs, URLs, local package paths, install overrides, environment fragments, hook options, or raw provider configuration to bypass a typed action allowlist.

Policy must independently permit each provider, scope, operation, package/repository set, network cost, and execution identity. Separate inventory permission from refresh, download, install, upgrade, remove, purge, repair, repository/key changes, and reboot scheduling. Authorization for one requested package must cover solver-added dependencies/removals/vendor changes explicitly. Existing root/admin access is not consent; lack of permission is not a reason to elevate. Never call `sudo`, UAC, an interactive Polkit flow, a credentials dialog, or an automatic helper-install path. A future privileged service would require a separate threat model and deployment choice, not bootstrap camouflage.

Preserve provider signature/checksum policy and explicitly represent verified, unverified, and unknown evidence. [APT's authentication documentation][apt-secure] distinguishes archive trust from per-package signatures and warns that trusted archives can still contain malicious code. Do not disable checks, accept new keys, bypass hash mismatch, change repository trust, or accept agreements automatically. Repository URLs, proxy settings, headers, access tokens, and installer arguments can contain secrets. Record sanitized provider/repository IDs and policy outcomes, not credentials or raw request/response bodies. Local receipts and installed databases are not attestation of an uncompromised host.

Offline means no provider-originated network requests, not merely “no explicit refresh call.” Enforce/test the promise for every enabled adapter. Online refresh authorization should state source set, credential mechanism, metered-network allowance, byte/disk budgets, expiry, and whether cached metadata may be used after failure. Do not contact advisory services, including a public vulnerability API, as an incidental side effect of local inventory. Repo refresh and downloads may write shared caches and affect other users; disclose those effects.

A change plan must bind installed/database revision, exact target versions and sources, complete solver change set, expected privileges, download/disk estimates, scripts/restart implications, policy revision, expiry, and native preconditions. Planning may itself require network/cache authorization. Revalidate just before apply using the provider's own lock/transaction mechanism where available. A changed solution requires a new plan and authorization; do not pretend that a prior dry run reserved the database or that every provider supports atomic compare-and-apply.

Do not retry an unknown mutation outcome automatically. Model requested, queued, downloading, applying, continuing, completed, failed/partial, and unknown states with provider-specific cancellation capability. DNF and the WinGet IDL explicitly limit cancellation after application begins. Cancellation requested, operation stopped, successful rollback, and post-change verification are distinct facts. A compensating downgrade can execute more code, lose data, need unavailable artifacts, or fail. MSI failure rollback, retained Homebrew kegs, and a provider history record do not establish universal application/data rollback. Expose rollback only with provider-specific guarantees and native tests.

The current bootstrap context owns the entire transient connection lifetime. It supplies no durable jobs, package transaction recovery, or persistent audit store. Therefore do not start broker-owned package mutation whose safe lifetime is undefined after disconnect. A future design must either use an existing native service transaction with a recoverable authorized reference and explicit continuation contract, or introduce a separately approved durable operation plane. Neither option permits silently installing a daemon. Until that design is accepted, an operator can use a separately authorized external management/SSH tool; it is outside the broker's bootstrap and must not be presented as a broker `Execute` implementation.

Audit authorization and denial as well as completion: initiating/effective identity, host/provider/scope, policy revision, plan digest, normalized approved targets and full change set, safe native transaction ID, timing/phases, cancellation result, before/after revisions, partial failures, and verification outcome. Retention/export is an explicit deployment policy; the transient broker's bounded event history is not a durable compliance log. Sanitize native errors and provider diagnostics, and disclose dropped diagnostic/audit records rather than growing unbounded buffers.

## Agent investigation and remediation loop

1. **Diagnose:** correlate a process/service symptom with stable process identity and an explicitly requested executable path. Keep namespace/root and observation time.
2. **Inspect:** query installed-provider records and optional ownership evidence for that same root. Distinguish package-record ownership from a replaced executable or a process still running an old binary.
3. **Plan:** consult named cached metadata/advisories or separately authorize refresh. Return exact provider-native candidates, dependency effects, blockers, trust, costs, and coverage limits.
4. **Authorize:** obtain server-policy approval for that complete plan, execution identity, source set, and lifetime. SSH authentication or an agent's judgment alone is insufficient.
5. **Apply:** use an accepted typed provider action or an explicitly separate management tool. Track native transaction state; do not reinterpret transport loss as rollback.
6. **Verify:** collect a fresh provider revision, confirm installed targets and dependency state, reassess advisory evidence, and check the affected service/process. Package success does not prove a service restarted or loaded the new binary. Report required restart/reboot without performing it automatically.

This supports active investigation now through existing telemetry while making the later package contribution precise. Package ownership in a container/root must not be looked up against the host database and presented as a match. Linking package and filesystem features does not grant arbitrary filesystem edits or command execution.

## Phases and acceptance criteria

These are documented future scope and gates, not accepted milestones or implementation promises. Finish the existing core-hardening ledger first.

### Phase 0: preserve constraints during core hardening

Keep the current typed observation/action separation, native bounds, explicit completeness, sensitivity-aware sharing, and SSH-only transient lifecycle. Keep package actions and providers absent from capability claims until real collectors exist. Do not add generic commands, an “any” payload, speculative package schema, dynamic libraries, or new bootstrap dependencies for anticipated use cases. Future provider additions must prove offline behavior, cancellation limitations, source bounds, and lifetime before changing these guarantees.

Acceptance is documentary and architectural: this research clearly separates implemented contracts from proposals; package scope does not become a new release gate for the current core; no default permission is broadened. Any concrete core defect discovered while applying these constraints belongs to the existing hardening owner, not a silent package scaffold.

### Phase 1: Linux offline installed inventory

Start with a tested PackageKit backend where present and a bounded dpkg status-file view where its narrower semantics suffice. A structured `dpkg-query` adapter requires an explicit provider-execution policy decision; RPM fallback requires a separately approved native-library packaging strategy. Missing providers are reported as unsupported, not automatically installed. Add package-native generated records, selectors, SDK support, and provider-qualified capabilities only with the working feature.

Acceptance requires real Debian/Ubuntu and RPM-family hosts on Linux amd64 and arm64 for advertised adapters; native package data must match independently inspected fixtures. Include PackageKit absence, unsupported roles, denied bus, old/new supported API contracts, daemon restart, no-network execution, database changes during collection, malformed/oversized records, locks held by a real package manager, partial scans, held/broken/residual packages, multiarch, epochs, parallel RPM installs, and alternate-root policy. Verify snapshot/watch/resync, slow-reader bounds, cancellation/handle closure, and compatible-subscription sharing. Capture cold/warm/large-database measurements and prove inventory neither repairs nor mutates packages.

### Phase 2: scoped ownership, dependencies, and cached advice

Add on-demand ownership/dependency records and cached candidate/advisory provenance per provider. Add repository inventory separately. Add existing provider-supplied SBOM evidence only with scoped read authorization; do not claim a complete device SBOM. Cached advice must stay offline or advertise that provider/mode as unsupported.

Acceptance covers multiple owners, missing/modified files, symlinks, diversions/alternatives limitations, virtual/alternative dependencies, graph caps, namespace/root mismatch, stale/absent metadata, holds/exclusions, unavailable origins, advisory-source failure, and fixed distribution builds that do not compare as generic SemVer. Confirm no whole-filesystem ownership scan or per-subscriber dependency solve. Native source differences remain visible in the SDK and CLI.

### Phase 3: native macOS and Windows inventory

On macOS, approve or reject the fixed `pkgutil` plist exception and separately opt-in Homebrew JSON execution. On Windows, start with MSI and native ARP registry; add WinGet local COM and WUA cached advice only after target-context proof. No unsupported provider is masked by parsing human command output.

Acceptance requires actual macOS amd64/arm64 and Windows amd64/arm64 environments for each architecture claimed, including real OpenSSH/no-PTY sessions. Test removed/stale Apple receipts, volumes, absent Homebrew, multiple prefixes/kegs, formula/cask differences, self-updated casks, old/additive JSON, and denied network. Test MSI advertised/per-user/per-machine/patch states, restricted/unloaded user hives, 32/64/ARM registry views, registry-notify rearming, and absence of repair side effects. Test WinGet missing/first-login registration, contract versions, source agreement/authentication denial, unavailable desktop interaction, token/profile differences, and no implicit source refresh. Test WUA enterprise service selection, cached-data absence, offline search, supersedence, COM cleanup, and cancellation. Publish coverage and native conformance evidence, not only cross-compilation.

### Phase 4: authorized refresh and transaction planning

Add bounded network/cache refresh and provider-native plan generation with separate permissions and safe audit export. Do not enable package application merely because planning works.

Acceptance requires configured signed repositories, invalid/changed keys, expired/stale metadata, credential redaction, metered/offline policy, byte/disk caps, package-manager contention, solver dependency/removal/vendor changes, plan expiry, changed installed/catalog revisions, and noninteractive failures. Every plan must identify unavailable guarantees and costs. Prove refresh does not install, accept trust changes, switch sources, or bypass enterprise policy.

### Phase 5: explicitly authorized management

Accept an operation-lifetime/audit design first. Then add one provider and operation at a time; installation, upgrade, remove, purge, repair, repository/key changes, and rollback need distinct policy and support claims. Keep the default read-only.

Acceptance uses disposable native hosts with real script/custom-action effects, competing native managers, disconnect at every phase, cancellation before/after commit boundaries, restart/reboot requirements, partial failure, recovery, stale-plan rejection, duplicate requests, audit loss/export, and exact outcome reconciliation. Verify installed state and affected running software independently. A failed or indeterminate change must remain visible after reconnection through the chosen authorized operation mechanism. Privileged and destructive tests require an explicit test environment; an unrun gate remains unaccepted.

[pk-manager]: https://github.com/PackageKit/PackageKit/blob/v1.3.6/src/org.freedesktop.PackageKit.xml
[pk-transaction]: https://github.com/PackageKit/PackageKit/blob/v1.3.6/src/org.freedesktop.PackageKit.Transaction.xml
[pk-upstream]: https://github.com/PackageKit/PackageKit/blob/6b7d5689f6e1b16263634aca693e924dac507514/src/org.freedesktop.packagekit1.Transaction.xml
[rpm-db]: https://rpm.org/docs/4.20.x/api/group__rpmdb.html
[rpm-tags]: https://rpm.org/docs/latest/manual/tags
[rpm-version]: https://rpm.org/docs/latest/man/rpm-version.7
[dnf-query]: https://github.com/rpm-software-management/dnf5/blob/main/include/libdnf5/rpm/package_query.hpp
[dnf-session]: https://github.com/rpm-software-management/dnf5/blob/main/dnf5daemon-server/dbus/interfaces/org.rpm.dnf.v0.SessionManager.xml
[dnf-rpm]: https://github.com/rpm-software-management/dnf5/blob/main/dnf5daemon-server/dbus/interfaces/org.rpm.dnf.v0.rpm.Rpm.xml
[dnf-goal]: https://github.com/rpm-software-management/dnf5/blob/main/dnf5daemon-server/dbus/interfaces/org.rpm.dnf.v0.Goal.xml
[dpkg]: https://manpages.debian.org/unstable/dpkg/dpkg.1.en.html
[deb822]: https://manpages.debian.org/unstable/dpkg-dev/deb822.5.en.html
[libdpkg]: https://www.dpkg.org/doc/libdpkg/
[dpkg-query]: https://manpages.debian.org/unstable/dpkg/dpkg-query.1.en.html
[deb-version]: https://manpages.debian.org/unstable/dpkg-dev/deb-version.7.en.html
[apt-secure]: https://manpages.debian.org/unstable/apt/apt-secure.8.en.html
[pkgutil]: https://keith.github.io/xcode-man-pages/pkgutil.1.html
[brew-query]: https://docs.brew.sh/Querying-Brew
[brew-inventory]: https://docs.brew.sh/Homebrew-Inventory-and-SBOM
[brew-api]: https://formulae.brew.sh/docs/api/
[brew-man]: https://docs.brew.sh/Manpage
[msi-inventory]: https://learn.microsoft.com/en-us/windows/win32/msi/inventory-products-and-patches-
[arp]: https://learn.microsoft.com/en-us/windows/win32/msi/uninstall-registry-key
[registry-view]: https://learn.microsoft.com/en-us/windows/win32/winprog64/accessing-an-alternate-registry-view
[registry-notify]: https://learn.microsoft.com/en-us/windows/win32/api/winreg/nf-winreg-regnotifychangekeyvalue
[msi-repair]: https://learn.microsoft.com/en-us/troubleshoot/windows-server/admin-development/windows-installer-reconfigured-all-applications
[msi-components]: https://learn.microsoft.com/en-us/windows/win32/msi/enumerating-components-
[msi-custom]: https://learn.microsoft.com/en-us/windows/win32/msi/custom-actions
[winget-idl]: https://github.com/microsoft/winget-cli/blob/master/src/Microsoft.Management.Deployment/PackageManager.idl
[winget-design]: https://github.com/microsoft/winget-cli/blob/master/doc/specs/%23888%20-%20Com%20Api.md
[winget]: https://learn.microsoft.com/en-us/windows/package-manager/winget/
[winget-system]: https://github.com/microsoft/winget-cli/issues/3935
[winget-export]: https://learn.microsoft.com/en-us/windows/package-manager/winget/export
[wua-search]: https://learn.microsoft.com/en-us/windows/win32/api/wuapi/nn-wuapi-iupdatesearcher
[wua-identity]: https://learn.microsoft.com/en-us/windows/win32/api/wuapi/nn-wuapi-iupdateidentity
[wua-abort]: https://learn.microsoft.com/en-us/windows/win32/api/wuapi/nf-wuapi-isearchjob-requestabort
[wua-install]: https://learn.microsoft.com/en-us/windows/win32/api/wuapi/nn-wuapi-iupdateinstaller
