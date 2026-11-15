# APK installed-text evidence

This adapter reads one already selected native installed text file. It does not execute `apk`, link libapk, read world constraints, load repositories, refresh indexes, inspect scripts, solve dependencies, or perform package transactions. It adds no elevation or executable authority.

## Source contract and formats

The source-checked layouts are the installed text database written by **apk-tools 2.14.13** (`179aba9f22c2e22d45b21bd68e9478fe06d8896a`) and **apk-tools 3.0.9** (`f419028ee18aabcfb405400f899572fb0a949331`). Both use the same unversioned text framing: a single ASCII key, `:`, a UTF-8 value, and LF; a blank line terminates each package. The adapter's format name is `apk-installed-text`. That name is not an observed engine, libapk ABI, `.apk` package, or repository-index version.

Primary sources:

- [2.14.13 database.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/179aba9f22c2e22d45b21bd68e9478fe06d8896a/src/database.c): `apk_db_index_read`, `apk_db_write_fdb`, `apk_db_read_state`, and `apk_db_create` define installed framing, state flags, the native pathname, and empty database creation.
- [2.14.13 package.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/179aba9f22c2e22d45b21bd68e9478fe06d8896a/src/package.c): `apk_pkg_add_info`, `apk_pkg_write_index_header`, and `apk_pkg_get_installed` define field mappings and native installed-name lookup.
- [3.0.9 database.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/database.c): `apk_db_fdb_read`, `apk_db_fdb_write`, `apk_db_read_layer`, `apk_db_layer_name`, and `apk_db_pkg_add` retain text databases and distinguish root and uvol layers.
- [3.0.9 package.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/package.c): `apk_pkgtmpl_add_info`, `apk_pkg_write_index_header`, and `apk_pkg_get_installed` define current text fields and installed identity.
- [3.0.9 package metadata manual](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/doc/apk-package.5.scd): documents primary names, versions, source origin, build time, size estimates, vendor tags, and separate database layers.
- [2.14.13 blob.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/179aba9f22c2e22d45b21bd68e9478fe06d8896a/src/blob.c) and [3.0.9 blob.c](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/blob.c): define legacy hexadecimal, `X1`/`Q1`, and current `X2`/`Q2` digest encodings, including the legacy extended SHA256 form.
- [3.0.9 adb.h](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/adb.h) and [apk_adb.h](https://gitlab.alpinelinux.org/alpine/apk-tools/-/blob/f419028ee18aabcfb405400f899572fb0a949331/src/apk_adb.h): identify the `ADB.` binary container and installed-database schema. Those binary exports are not supported by this text adapter.

The parser is independently written from those format facts. Its two `testdata/apk-*-installed` files are independently authored source-derived data, not copied upstream implementation code or claims of native runtime execution.

### Scope and format limits

The default pathname is `/lib/apk/db/installed`. In apk-tools 3.0.9, `lib/apk/db` is root layer 0 and `lib/apk/db-uvol` is layer 1. APK 2.14.13 reads `lib/apk/db/installed` without the newer layer machinery. A native default scope of `system:layer:0` therefore names only the selected root database; it does not claim that no additional layer exists. The adapter does not inspect, merge, or claim complete host coverage of other layers. An explicit offline file uses the caller's opaque database scope and does not acquire a layer identity from its basename.

Installed text has no header distinguishing it from text APKINDEX records. Native pathname selection or explicit operator configuration establishes installed-file provenance; a matching prefix alone cannot establish it. An `installed.adb` export is not substituted merely because apk-tools is version 3. `ADB.` containers and compressed archives return `UNSUPPORTED`. Unknown native fields or state flags also return `UNSUPPORTED`, including unknown lowercase fields, rather than silently guessing future semantics. The v3 `g:` vendor-tag field is recognized but not projected.

The adapter requires `C`, `P`, and `V` once per record, consistent with the native writer and insertion requirements. An empty `V:` remains an unavailable version. A missing or empty `A:` remains an unavailable architecture. No host architecture or package version is substituted. Native version strings, including `-r` build revisions, are returned unchanged; the adapter neither splits source versions nor implements ordering. Missing record separators, CRLF conversion, unfinished lines, invalid UTF-8/control bytes, duplicate scalar fields, duplicate native package identities, and invalid selected numeric metadata return `DATA_GAP`. A stable zero-byte installed file is valid empty enumeration within its declared scope.

Known dependency, replace, repository-tag, ownership, ACL, hash, and vendor-tag records are consumed with bounded framing. File/ACL/hash ordering and the supported native integer/digest encodings are checked. Their payloads are not returned as dependency, origin, install-reason, ownership, artifact, or integrity evidence.

## Record identity and state

The installed key is the package's primary native name, not a version, architecture slot, virtual provide, or package hash. The record ID is `apk/<scope>/<native-name>`, `native_id` is that exact name, and `native_kind` is `apk`. Native names allow uppercase letters and underscores as well as lowercase letters, digits, `.`, `+`, and `-`; the first byte must be alphanumeric. A version or architecture change keeps the installation identity. Duplicate primary names in one observed database are rejected instead of creating invented multiarch identities.

`state=installed` means an entry in the native installed database, not proof of intact or healthy payload. `error_state` preserves native broken-marker letters `f`, `s`, and `x` in their recorded order. An empty error state means no recorded broken marker. Native `f:S` is the SHA256-160 compatibility feature, **not** a broken marker. `desired_state` stays unavailable. In particular, no manual/automatic reason is inferred from `/etc/apk/world`: world contains constraints and can select virtual providers, not just exact installed names.

## Optional fields

Descriptions require `fields=description` or `installed_package.description`. Metadata requires `fields=metadata` or `installed_package.metadata`. Those selections are independent. Base inventory retains neither descriptions nor metadata; it still preserves native broken-state letters. No unselected optional numeric metadata is interpreted as an authoritative value.

| Native field | Exported evidence | Presence and units |
| --- | --- | --- |
| `T` | `description` | Single-line native text; explicit empty text remains present. |
| `U` | `metadata.homepage` | Native URL text, not a fetched website. |
| `o` | `metadata.source_name` | Source-package name, not a repository, publisher, or historical mirror. |
| `m` | `metadata.maintainer` | Native maintainer text. |
| `I` | `metadata.installed_size_bytes` | Unsigned native byte estimate, not dpkg KiB or measured disk usage. Explicit zero is preserved. |
| `L` | `metadata.license` (12) | Raw license declaration; no SPDX validation or inferred license. |
| `t` | `metadata.build_at_unix_seconds` (13) | Native integral UNIX build time; explicit zero is preserved; values exceeding signed int64 are rejected. Not installation time. |
| `c` | `metadata.source_commit` (14) | Recorded repository commit text; no commit lookup or provenance verification. |
| `f` letters `f/s/x` | `metadata.broken_files` / `broken_scripts` / `broken_xattrs` (15–17) | Recorded native broken bits, not an integrity scan. |

Selected metadata preserves missing string/size/time fields as absent, rather than inventing empty strings or zero. An explicitly empty recorded string remains present. The three selected broken booleans are available even when `f:` is omitted: native installed-package initialization sets those bits false, and the native writer omits the broken flag field when no bits are set. False therefore means **no recorded broken bit**, not verified payload health. `source_version`, installed-on-request/dependency reasons, install time, source tap, and current package-manager version are not inferred.

## Bounds, revisions, and lifetime

The collector reuses the held native regular-file descriptor and both before/after held-file and pathname observations. It does not reopen a changed pathname and discard evidence from the original held file. All records share the weak revision produced from those observations. Replacement, removal, held-file mutation, size disagreement, or unavailable after-evidence marks the observed records partial and enumeration incomplete, rather than asserting package removals. Revisions are weak metadata evidence, not a lock or transaction snapshot.

Limits are 64 MiB input, 64 KiB per line, 65,536 package entries, and less than the 8 MiB snapshot envelope. The existing 4 KiB envelope reserve and per-record revision reserve apply. Native names and architectures are bounded to 255 bytes, versions to 4096 bytes, selected metadata strings to 4096 bytes, and selected descriptions to 16 KiB without splitting UTF-8. Description truncation marks enrichment partial without falsely marking package enumeration incomplete. Ownership lines stream through the reader; the adapter does not retain a file manifest or allocate one object per file.

The outer package collector supplies its existing five-second context and admission gate. Cancellation is checked between bounded reads and evidence observations; a blocking filesystem call cannot be preempted. `collectAPK(ctx, database, enrichment, start)` never closes the supplied descriptor. Its caller must close the held file on successful and failed collection, including unsupported or malformed evidence.

## Integration and native acceptance

Constructor/backend dispatch must select APK explicitly or after the approved native database selection rules. An existing explicit `Options.DatabasePath` remains dpkg unless the operator selects provider `apk`. Main owns native default selection, provider discovery, scope/source setup, `provider_instance_id`, final envelope validation, and descriptor cleanup. Collection dispatch must pass the same opened database into `collectAPK`, not launch a provider command or open an alternate file. The parser does not need an apk-tools engine version.

Source-derived parser and held-file tests do not establish native Alpine support. Native acceptance must read actual cached Alpine root files as an unprivileged process for the v2 and v3 cases available to the integration owner. Exercise real LIST/GET/polling WATCH, independent description/metadata selectors, optional absence/zero values, stable identities and revisions, root-layer-only limitations, cancellation, and descriptor cleanup. Verify that the provider advertises `apk-installed-text` without inventing an observed engine version. Do not install, upgrade, refresh, convert databases, execute scripts, or elevate to obtain this proof.
