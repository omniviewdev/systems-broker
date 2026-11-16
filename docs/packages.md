# Package inventory

The `packages` probe reads native Linux dpkg/APK installed entries or Darwin Homebrew installation metadata for SDK, IDE, agent, and TUI consumers. It returns typed observations without running package-manager commands. Dpkg retains residual configuration and broken states; APK preserves native installed/broken evidence; Homebrew reports installed formula kegs and casks.

This is a scoped installation-metadata view, not a whole-host software inventory, SBOM, repository search, vulnerability assessment, payload-integrity check, or package transaction API. Contract examples below are separate from the recorded native observations at the end of this page.

Available-software browsing and managed updates use the separate `packages.management` domain. Nothing in this inventory contract grants public-catalog access, native queries, or package writes. See [package browsing and managed Homebrew updates](package-management.md) for that API, explicit owner setup, and approval boundaries.

## Provider and scope

Linux selects dpkg at `/var/lib/dpkg/status` when that path exists. Only its absence permits selection of the APK root-layer installed database at `/lib/apk/db/installed`; denial, malformed input, symlinks, unexpected type, or other errors never trigger an alternate-provider fallback. Dpkg uses provider `dpkg`, scope `system`, and source `linux:dpkg-status`. APK uses provider `apk`, scope `system:layer:0`, and source `linux:apk-installed`. Other APK layers are not enumerated. Darwin defaults to direct Homebrew metadata with provider `homebrew` and source `darwin:homebrew-installed-metadata`. Other default platforms remain unsupported. RPM and Windows package inventory are not enabled.

Operator-only `internal/platform/packages.Options{DatabasePath: ...}` selects a supported offline installed database. An empty `Provider` preserves the explicit file's dpkg interpretation; `Provider: "apk"` selects APK text explicitly, and `"dpkg"` selects dpkg explicitly. Other values fail before collection. This is an internal embedding/test option, not an SDK option, request field, filesystem grant, or client-controlled path RPC. An explicit file never enables format guessing or fallback and does not inventory its observer platform's native packages.

An explicit file uses `database:` followed by the hexadecimal SHA-256 of its absolute configured path as scope. Metadata source is `dpkg:configured-status-file` or `apk:configured-installed-file`. The scope identifies a configured database location, not its contents or a transaction. Moving the fixture changes its scope; the path itself is not returned as that scope.

Dpkg reads only its status file, without merging pending update fragments. APK reads only the selected installed database, without solving world constraints, loading repositories, or enumerating another layer. Containers, unmanaged software, and installed payload contents remain outside coverage. Native permission is required; no provider elevates privileges.

## Typed records

Each `Record.installed_package` contains an `InstalledPackage` from [`packages.proto`](../api/proto/broker/v1/packages.proto):

| Field | Meaning |
| --- | --- |
| `provider` | Native inventory provider: `dpkg`, `apk`, or `homebrew`. |
| `scope` | Selected database/layer scope or the unchanged legacy Homebrew `prefix:<absolute-prefix>` scope. |
| `native_id` | Dpkg name plus architecture; APK installed name; Homebrew `formula/<name>/<keg-version>` or `cask/<token>`. |
| `name` | Native package name; Homebrew may retain a receipt-qualified tap name. |
| optional `version` | Raw native version, including Debian epoch/revision or Homebrew keg revision and cask `latest`. |
| optional `architecture` | Raw native architecture label; Homebrew only supplies receipt evidence, never host-derived substitution. |
| `state` | Native dpkg installation state, APK installed/broken evidence, or Homebrew installed-metadata state. |
| `desired_state` | Dpkg requested selection state; unavailable for APK and Homebrew. |
| `error_state` | Native dpkg/APK error evidence where supplied; unavailable for Homebrew. |
| optional `description` | Bounded, opt-in deb822 or already-structured installed cask enrichment. |
| `provider_revision` | Opaque weak observation bytes; not a transaction token or content digest. |
| `native_kind` | Cheap native classification: `deb`, `apk`, `formula`, or `cask`; empty means unavailable. |
| optional `metadata` | Bounded installed-native evidence, collected only when selected. |
| `provider_instance_id` | Opaque exact join to `Record.package_provider`; not a path, grant, or package identity replacement. |

`Record.id` is `<provider>/<scope>/<native_id>`. Dpkg multiarch rows remain distinct. APK uses the installed name within its selected root/layer; replacing a version updates that installation row rather than inventing another slot. Homebrew preserves every formula keg and the existing cask identity. Prefixes remain distinct scopes. Provider joins add no changes to these existing record IDs, native IDs, or legacy scopes. Use returned IDs rather than reconstructing them from display text, and retain host identity separately.

Optional presence matters. A missing version, architecture, description, or metadata fact is not an empty native value. In Go, inspect the optional pointer when presence matters; a generated getter alone collapses absence to an empty string, false, or zero. The schema name `InstalledPackage` does not mean every returned entry has installed payload. Preserve unknown future `native_kind` values; neither classification nor metadata grants authority.

### Preserve native versions, architectures, and states

Keep a version such as `2:1.4.0-3ubuntu2` intact. Do not strip the epoch, convert the value to a number, apply semantic-version ordering, or treat lexical ordering as dpkg ordering. This inventory supplies no version comparator or update-candidate advice. Keep architecture labels intact and do not collapse multiarch rows by package name.

The parser requires exactly three native `Status` components:

| Component | Returned field | Accepted native labels |
| --- | --- | --- |
| Selection | `desired_state` | `unknown`, `install`, `hold`, `deinstall`, `purge` |
| Error | `error_state` | `ok`, `reinstreq` |
| Installation | `state` | `not-installed`, `config-files`, `half-installed`, `unpacked`, `half-configured`, `triggers-awaited`, `triggers-pending`, `installed` |

For example, `install ok installed` becomes `desired_state=install`, `error_state=ok`, and `state=installed`. `deinstall ok config-files` is a residual-configuration entry, not installed payload. `install reinstreq half-installed` preserves both the error flag and broken installation state. Do not flatten these examples into one boolean or silently discard non-`installed` rows. A TUI may offer an installed-only display filter, but must label that filter and retain the full observation model.

Deb822 continuation lines are parsed as native fields, not terminal output. Description continuations retain line structure; a continuation consisting of a single dot represents a blank description line. Extra indentation and other dots remain literal.

### Opt-in native metadata

`fields=["metadata"]` or `fields=["installed_package.metadata"]` selects `InstalledPackage.metadata`. Description remains independently selected. Ordinary inventory does not allocate or emit this message, and selecting metadata does not change row IDs, native versions, architecture presence, or weak provider revisions. A selected message may still be absent when no usable native evidence exists.

| Optional metadata field | Installed evidence and applicability |
| --- | --- |
| `homepage` | Dpkg `Homepage`, APK `U`, or selected structured installed cask JSON. Formula homepages are unavailable. |
| `source_name` | Explicit dpkg `Source` or APK `o` origin/source-package name, never inferred from the binary name or a repository mirror. |
| `source_version` | Explicit parenthesized dpkg `Source` version, never inferred from the binary version. |
| `maintainer` | Dpkg `Maintainer` or APK `m`. |
| `section` | Dpkg `Section`. |
| `installed_size_bytes` | Checked dpkg `Installed-Size` KiB conversion, or APK `I` bytes. Both are database estimates, not measured disk usage; explicit zero remains present. |
| `installed_on_request` | Boolean recorded in an installed Homebrew receipt. False remains present; missing or null stays absent. |
| `installed_as_dependency` | Boolean recorded in an installed Homebrew receipt, with the same presence rules. |
| `installed_at_unix_seconds` | Integral, signed 64-bit JSON number recorded as receipt `time`; zero remains present. No timestamp is inferred from paths or file times. |
| `source_tap` | Receipt `source.tap`, or `tap` in structured installed cask JSON. Contradictory installed sources do not select a winner. |
| `package_manager_version` | Installed receipt `homebrew_version`, not the current Homebrew binary version. |
| `license` | Native APK `L` declaration; not verified licensing or a normalized SPDX conclusion. |
| `build_at_unix_seconds` | Recorded APK `t`; distinct from installation or observation time. |
| `source_commit` | Recorded APK `c`, not an observed current repository revision. |
| `broken_files`, `broken_scripts`, `broken_xattrs` | APK installed-state flags under the supported native format; explicit false and absent evidence retain distinct meaning. |

Dpkg `Source` accepts a native source name and an optional parenthesized scalar version. `Source: example` supplies no source version, even when the binary has a version. Malformed selected `Source`, empty selected scalar fields, noninteger `Installed-Size`, or overflowing KiB conversion returns `DATA_GAP`; malformed evidence never becomes an invented value. Unselected metadata stays subject to the existing input, field, and paragraph bounds without being buffered as enrichment.

Homebrew metadata comes only from the same installed receipts and selected installed cask JSON already read for inventory. The collector does not read formula definitions, extra metadata sidecars, or current catalogues. In particular, receipt `source.versions.stable` is not the installed keg version. Structured cask metadata can supply a homepage and tap without a receipt; legacy Ruby markers supply neither. Invalid optional facts are omitted with explicit partial limitations while independent installation evidence remains available. A cask receipt whose explicit version differs from the newest installed definition supplies no receipt facts.

Metadata strings are never silently truncated or coerced. A selected string must fit 4096 bytes and preserve valid Unicode without control bytes; malformed UTF-16 escapes do not become replacement characters. Strings are native data, not approved URLs, executable text, repository advice, or permission to act.

The [APK installed-format contract](packages-apk.md) records exact field/framing support, root-layer coverage, broken-flag semantics, checksum evidence, unsupported formats and pinned APK 2.x/3.x sources. Tool, installed database, package, index, and ABI versions are separate facts. The reader advertises no native comparison, satisfier, candidate or transaction support.


### Darwin Homebrew metadata

Prefix discovery checks `/opt/homebrew`, `/usr/local`, an absolute `HOMEBREW_PREFIX`, and absolute PATH entries containing a regular executable `brew`. Discovery resolves prefix/PATH symlinks and deduplicates canonical prefixes; it never executes the discovered file. Empty or relative PATH entries do not select the working directory. Metadata traversal then opens children relative to held directories and rejects symlinks and special files.

Formula records require `Cellar/<name>/<version>/INSTALL_RECEIPT.json`. Every readable installed keg remains distinct, including revision suffixes; the collector does not collapse to the newest or linked keg. Casks use the newest timestamped installed definition under `Caskroom/<token>/.metadata`, not a fallback to an older definition when newest metadata is incomplete. Installed JSON can be minimal; a legacy Ruby definition is only a regular-file installation marker and is never read as executable code or evaluated. Optional cask receipts can supply architecture and tap facts; mismatched receipt versions make those facts unavailable.

`state=installed` proves installation metadata is present, not that payload files still exist, launch, or work. Receipt architecture describes installation evidence, not inspected binaries. Descriptions are opt-in and come only from already-structured installed cask metadata; formula Ruby and legacy cask Ruby are not parsed for enrichment. The inventory collector performs no Ruby evaluation, subprocess, network request, update check, tap change, repair, or elevation.

## Requests and selectors

The inventory descriptor revision is `3`, independent of wire version. `LIST`, `GET`, and polling `WATCH` remain unchanged; there is no inventory `EXECUTE` or `HISTORY`. Generic capability checks now use bounded provider discovery, not a full installed/enriched inventory scan. The separate `packages.providers` probe exposes provider-instance and field-support evidence.

| Request | Selectors and behavior |
| --- | --- |
| `LIST` | `probe="packages"`; optional `limit` and opaque `cursor` page through record IDs. |
| `GET` | `probe="packages"`, `id=<returned Record.id>`; returns one current database entry or `NOT_FOUND`. It does not inspect package payloads or repositories. |
| `WATCH` | `probe="packages"`; optional `interval_ms` requests polling cadence. Use the SDK subscription API. |
| Description enrichment | `fields=["description"]` or `fields=["installed_package.description"]` on the request. |
| Native metadata enrichment | `fields=["metadata"]` or `fields=["installed_package.metadata"]` on the request. |

Description and metadata remain independently opt-in. Base selectors include `provider`, `scope`, `native_id`, `name`, `version`, `architecture`, `state`, `desired_state`, `error_state`, `provider_revision`, `native_kind`, and `provider_instance_id`; they do not turn `fields` into a projection. Metadata selects its aggregate message, not arbitrary subfields. Other selectors fail. At most 16 field selectors are accepted, with the runtime's 64-byte selector bound.

Package filters are not supported: nonempty PID, port, protocol, address, state, or namespace filters are rejected. Apply package-name or state display filtering in the consumer. Action, filesystem, and service-control payloads are incompatible with package collection. There is no selector for a database path, refresh, download, repair, update, install, removal, or elevation.

The generic runtime defaults to 256 records per `LIST` page, accepts at most 4096 requested records per page, and bounds each encoded response frame to 512 KiB. A page may therefore contain fewer records than requested. Follow `next_cursor` with the same query selectors; the cursor is opaque and query-scoped, not a reserved snapshot. Even when `enumeration_complete=true`, one page is not the entire inventory. Multiple pages can span database changes.

Polling defaults to one second, with a default server minimum of 250 ms. A nonzero interval below the configured server minimum is rejected. The request interval cap is 60,000 ms. Generic request timeouts are capped at 300,000 ms; they do not raise the provider's five-second collection budget. See [protocol](protocol.md) and [runtime](runtime.md) for shared framing, collection, replay, and resource rules.

## SDK use

`(*client.Client).Packages(ctx)` sends one `packages` `LIST` request with no enrichment. It returns one bounded `*v1.Batch`, not an assembled inventory. It does not probe capabilities, retry, or discover another provider. An old broker's `NOT_FOUND` with message `unknown probe` is mapped to structured `UNSUPPORTED`. Other errors remain distinct. The helper checks the result domain, required package identities, record count, and encoded size.

`(*client.Client).InspectPackage(ctx, recordID)` sends one `packages` `GET` with exactly `fields=["description","metadata"]`. Pass a returned record ID, not reconstructed display text. It shares the inventory helper's result-domain, required-identity, record-count, and 8 MiB encoded-size validation, then requires one matching record without a continuation cursor. Empty IDs are rejected before RPC. Unknown native kinds and optional metadata are preserved without treating them as authority. It does not retry, discover providers, assemble results, or fall back when an older broker rejects selectors; that rejection remains an explicit error.

`(*client.Client).PackageProviders(ctx)` makes one explicit, bounded `packages.providers` LIST, preserving typed provider records and status. It does not assemble inventory or retry native discovery. Provider support, read status, field support, accepted selectors, format contract, unknown engine version, and limits remain separate. Discovery reads bounded native prefixes/headers instead of traversing installed packages. Homebrew provider records use opaque hashed prefix scopes, while installed records retain legacy scopes and join through `provider_instance_id`. No engine version is inferred from a receipt, package version, or file path.

The following function uses an already connected client. It passes each page, including metadata and continuation information, to its consumer. It does not claim an atomic combined snapshot:

```go
package packageview

import (
    "context"

    v1 "github.com/omniviewdev/systems-broker/api/v1"
    "github.com/omniviewdev/systems-broker/pkg/client"
)

func ReadPages(ctx context.Context, c *client.Client, accept func(*v1.Batch) error) error {
    page, err := c.Packages(ctx)
    for err == nil {
        if err := accept(page); err != nil {
            return err
        }
        if page.GetNextCursor() == "" {
            return nil
        }
        page, err = c.Call(ctx, &v1.Request{
            Probe:     "packages",
            Operation: v1.Operation_LIST,
            Cursor:    page.GetNextCursor(),
        })
    }
    return err
}
```

Keep the returned `InstalledPackage` values intact rather than reducing them to names and booleans. For example, a consumer can use `record.GetInstalledPackage()` and test `entry.Version != nil` before reading `*entry.Version`. Preserve the batch metadata alongside displayed rows.

Use `InspectPackage` only for the selected row, not a per-row enrichment scan:

```go
func InspectSelected(ctx context.Context, c *client.Client, recordID string) (*v1.Batch, error) {
    return c.InspectPackage(ctx, recordID)
}
```

Use `Call` with `fields=["description"]` when only description is wanted, or with `fields=["metadata"]` when only native metadata is wanted. Those selectors remain independent.

Use `Watch` and `Recv` for polling. The `apply` callback below must process event kinds and snapshot boundaries, not replace inventory with every individual frame:

```go
func WatchPackages(ctx context.Context, c *client.Client, apply func(*v1.Batch) error) error {
    sub, err := c.Watch(ctx, &v1.Request{
        Probe:      "packages",
        Operation:  v1.Operation_WATCH,
        IntervalMs: 1000,
    })
    if err != nil {
        return err
    }
    defer sub.Close()
    for {
        batch, err := sub.Recv(ctx)
        if err != nil {
            return err
        }
        if err := apply(batch); err != nil {
            return err
        }
    }
}
```

The SDK can connect locally with `client.Local(ctx, brokerPath, &client.LocalOptions{})` or remotely with `client.Remote`. Those transport choices do not change provider coverage or give RPC callers control of `DatabasePath`.

## Revisions, races, and safe UI updates

For dpkg, `provider_revision` is a 32-byte hash of before/after held-file and pathname metadata evidence. Homebrew uses a 32-byte hash of observed native metadata evidence per prefix. Neither is a content digest, lock, generation token for mutation, or proof of an immutable snapshot. A matching revision does not prove unchanged contents, and polling cannot report every transition.

Dpkg collection holds an open file and compares native identity, size, time, and other available metadata before and after reading. It also checks the pathname before and after reading. Changed or unavailable evidence, replacement, or a byte-count mismatch marks records partial, sets `sync_state=PARTIAL`, and sets `metadata.enumeration_complete=false`. Parseable held-file records remain evidence, not a complete replacement. A malformed dpkg read returns an error rather than a successfully empty inventory.

An empty dpkg file or file with no complete package entries returns `DATA_GAP`. Missing, unreadable, malformed, oversized, canceled, or raced data must never become a false “no packages installed” view. A later missing database is an error, not proof that all rows disappeared. Homebrew compares held-file metadata, traversed paths, and the prefix pathname; unavailable or changed membership evidence marks enumeration incomplete. Damaged or unreadable entries can be omitted only with explicit partial limitations. A found, genuinely empty Homebrew tree differs from a missing provider, which returns `NOT_FOUND`.

For a TUI:

- Show provider, scope, observation time, native state components, and coverage limitations. A package row proves a database entry, not verified installed files.
- Distinguish a failed request from a successful page and an incomplete observation from a complete enumeration. Keep the last good view visibly stale when a new read fails.
- Treat optional `enumeration_complete` presence as significant: absent is unknown, not true. Read `partial`, `sync_state`, and limitations together. A truncated description can make fields partial while enumeration remains complete.
- Never infer removals from one page, an unfinished snapshot, or incomplete enumeration. The runtime retains unseen prior rows for an incomplete polling collection rather than manufacturing removal deltas.
- For watch snapshots, stage `SNAPSHOT_START` and snapshot chunks, then install only at the matching `SNAPSHOT_END`. Apply later typed deltas by returned record ID. Runtime snapshot chunks contain at most 128 records and remain subject to the frame budget.
- Scope sequence handling to broker `instance_id` and `source_generation`. On a gap or `RESYNC_REQUIRED`, request a fresh snapshot rather than continuing an unproven view.

Complete enumeration proves coverage of this database observation only. Even a valid runtime removal means the database entry was no longer observed within that scope, not that every associated file was removed or that the whole host is free of that software.

## Bounds and cancellation

Dpkg collection enforces these limits before publishing an inventory:

| Resource | Bound |
| --- | --- |
| Input status data | 64 MiB |
| Package entries | 65,536 |
| Encoded record output | Less than 8 MiB: an 8 MiB budget reserves 4096 bytes for the response envelope |
| Line | 64 KiB |
| Field value | 1 MiB, including unselected fields, with tighter native-field bounds below |
| Package paragraph | 2 MiB |
| Fields per paragraph | 256 |
| Field name | 128 bytes |
| Package name / architecture | 255 bytes each |
| Version | 4096 bytes |
| Three-part status | 128 bytes |
| Returned description | 16 KiB per entry, truncated at a UTF-8 boundary |
| Selected metadata string | 4096 bytes; oversized strings are rejected or omitted explicitly, never truncated |
| Selected dpkg `Source` wrapper | 4354 bytes, including a 255-byte name and 4096-byte version |
| Concurrent collections per probe instance | One admitted collection |
| Collection budget | Five seconds, including admission wait, or the earlier parent deadline |

An over-limit input, native field, entry count, or encoded inventory returns `RESOURCE_EXHAUSTED`; it is not a silently truncated record list. Selected metadata contributes to the same encoded-output budget. Opt-in description truncation is the exception: it returns bounded text with partial metadata and a limitation, without declaring enumeration incomplete solely for that reason. Description and metadata omission by default are documented in limitations.

Input must be valid UTF-8 without invalid control bytes. Malformed deb822 headers, duplicate fields, invalid native names or states, missing required `Package` or three-part `Status`, and duplicate provider-qualified package identities return `DATA_GAP`. Version and architecture remain optional. The database must be a regular file, not a directory, symlink, or device. Native file opens and subsequent checks also guard against substituted special files.

The provider checks context cancellation while waiting for its single collection slot, between bounded reads, and around native metadata inspection. It owns no persistent file, subprocess, cache, or goroutine after collection. Cancellation cannot preempt a blocking native filesystem call. Shared runtime collections also have independent bounded scheduling, snapshot, subscription, and retention budgets; the provider caps do not disable them.

Homebrew shares the five-second context/admission budget, 65,536-record cap, 64 MiB total input cap, less-than-8-MiB encoded output cap, and 16 KiB description cap. Additional limits are 1 MiB per JSON metadata file, 131,072 traversed directory entries, 16 discovered prefixes, 128 PATH entries, 64 KiB of PATH text, and 4,096 bytes per discovered path. Formula versions retain the 4,096-byte native version bound; receipt architectures retain the 255-byte bound.

Selected Homebrew enrichment additionally allows at most 32 nested JSON levels, 256 total object fields, and 128 bytes per field name. Unknown fields are ignored, but duplicate keys anywhere in selected evidence omit that file's enrichment with a partial limitation. This avoids last-key-wins fabrication without changing cheap default decoding. Receipt times use at most 128 numeric bytes and an exponent magnitude at most 128; integral decimal or exponent notation is checked exactly without float rounding. Fractional, nonnumeric, or out-of-int64 values remain absent with a partial limitation. Invalid metadata facts and contradictory taps do not by themselves make installation membership incomplete.

Homebrew resource bounds and malformed or unreadable metadata can yield an explicitly partial inventory with incomplete enumeration, rather than silently claiming complete coverage. Discovery and per-entry limitations remain visible even when some records succeed. Description-only omissions or truncation need not make membership incomplete. Native filesystem calls remain non-preemptible; no timeout wrapper creates an unbounded background scan.

## Errors and capability reporting

| Condition | Status |
| --- | --- |
| Unsupported default platform, or unavailable selected Linux installed database | `UNSUPPORTED` |
| No discovered Homebrew installation | `NOT_FOUND`; no installation is attempted |
| Unsupported native regular-file backend for an offline file | `UNSUPPORTED` |
| Missing explicitly configured offline database | `NOT_FOUND` |
| Native access denial | `PERMISSION_DENIED`; no elevation is attempted |
| Invalid selector or non-regular database path | `INVALID_ARGUMENT` |
| Malformed, truncated, or empty dpkg database | `DATA_GAP` |
| Dpkg input, parsing, entry, or output bound exceeded | `RESOURCE_EXHAUSTED` |
| Homebrew damaged/unreadable entries or resource limit with retained evidence | Explicit partial limitations and incomplete enumeration where membership is uncertain |
| Context cancellation / deadline | `CANCELLED` / `DEADLINE_EXCEEDED` |

Do not present unsupported coverage as a permission problem, or access denial as an empty inventory. Other native I/O failures can return `INTERNAL` without exposing the configured path. `GET` can independently return `NOT_FOUND` when a requested record is absent.

Capability reporting performs bounded provider discovery, not a full installed-entry scan or an assertion from the operating-system name alone. It maps unsupported coverage to capability `UNSUPPORTED_OS`, access denial to `CAP_PERMISSION_DENIED`, resource exhaustion to `RESOURCE_LIMIT`, and other discovery failures to `FAILED`; partial discovery can be `DEGRADED`. An available inventory capability establishes bounded metadata access, not complete parsing of every installed entry, an engine version, or native execution authority. Read per-provider evidence and collection limitations together.

## Separate browsing and update authority

The `packages` and `packages.providers` probes remain command-free and offline. Their record IDs, metadata, weak revisions, and provider joins are evidence, never approval tokens. Reading installation metadata alone must not make a UI offer an operational install, update, or remove action.

The separate `packages.management` unary API supports explicitly refreshed official Homebrew formula/cask HTTPS catalogs, cache-only browsing/search, native update observations, exact formula proposals, and durable job receipts. Public metadata is not an installation, solver result, installability guarantee, or native update candidate. Catalog refresh uploads no installed inventory; HTTPS-origin verification is not signature verification.

`packagecontrol.Policy` grants `AllowCatalogue`, `AllowQueries`, and `AllowUpgrades` independently, with an operator-selected `OwnerSocket` for native work. The zero policy denies all new authority. Normal startup creates no package listener, starts no executor or owner, and installs no service. Local mode, SSH login, filesystem grants, inventory access, and an owner socket alone grant no native execution roles. Native work requires the separately started same-artifact `package-owner` and intersected Broker/owner policy.

Native queries and formula execution require the reviewed Darwin Homebrew control profile described in [owner setup and compatibility](package-management.md#owner-setup-and-native-compatibility). Unknown or modified profiles remain inspection-only even when `--expected-code-digest` matches. A receipt's manager version is not the current engine version. Native structured observations supply update facts; neither SDK nor UI compares raw versions lexically or as SemVer. Casks remain information-only. Dpkg/APK remain installed/offline evidence providers, with no accepted execution adapter; RPM and Windows package managers are not enabled.

Formula approval authorizes the disclosed **native current-policy effect envelope**, not a frozen solver, dependency, or version changeset. Trusted code can build sources, repair dependencies, run scripts, and change network/cache state; provider controls are not a sandbox. Submission certainty, native exit, requested-target verification, and continuing-effect uncertainty remain separate. There is no automatic retry or rollback, and native write cancellation is unsupported. The [package-management guide](package-management.md) defines the full contract and exclusions.

## Recorded native acceptance

The reviewed Linux arm64 working tree read **663 actual installed-package records across three LIST pages** through strict-trust non-root SSH. The fixture's installed `dpkg` version was `1.22.6ubuntu6.6`, architecture `arm64`; every page retained complete native enumeration evidence and the final cursor was empty. The same scenario exercised independent systemd authority and successful owned-session cleanup. See [recorded management acceptance](evidence/console-management-native-arm64.json).

The newer Darwin arm64 working tree directly read **426 installed formula kegs and 13 casks: 439 records**, without invoking Homebrew or Ruby. This real local fixture establishes installed-metadata collection only, not payload integrity, every prefix, other architectures, native Windows behavior, or mutations. Its one observed collection time is not a benchmark; see [performance methodology](performance.md#current-local-profiling-method).

The SDK's `Packages` convenience method returns one page, not an assembled inventory. Follow `NextCursor` using the same LIST selectors before describing the loaded rows as the complete response. This one Ubuntu fixture does not establish other package providers, architectures, distributions, native Windows behavior, or package mutation support.

The separate [native public-catalog record](evidence/package-catalogue-native.json) covers real official HTTPS downloads, bounded paging, and cache-only search on Darwin arm64. It establishes neither owner execution nor native formula-upgrade/recovery acceptance. Use the [delivery ledger](implementation-progress.md) for current acceptance status; inventory observations and implemented lifecycle contracts do not replace that evidence.
