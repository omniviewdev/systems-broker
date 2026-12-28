# Read-only filesystem operations

## Scope and acceptance

Implemented: explicit root grants, native metadata, lazy directory pages, bounded regular-file ranges and separately granted native directory invalidation. Linux arm64 and macOS arm64 have scoped runtime evidence. Windows reads remain **experimental**: the native filesystem tests run and pass in hosted CI on Windows amd64 and arm64, but Windows file browsing has not been used on a normal desktop yet. Windows observation is unsupported. Edits, command execution and package operations are not hidden filesystem-read features.

Mounted-filesystem capacity remains `host.filesystems`. Browsing and file bytes use the separate typed `FilesystemRequest` / `FilesystemResult` domain and `OPERATION_FILESYSTEM`. They bypass telemetry collection, sorting, snapshot caches, differencing, and history.

Native directory invalidation uses the separate, independently granted [observation contract](filesystem-observation.md). It does not change unary read cardinality, add implicit grants, enumerate a baseline or make directory pages into atomic snapshots. Observation loss stops its source; explicit consumer refresh and restart remain distinct.

## Authority and native names

The operator grants named roots when launching the broker. There are no default roots—not home, the working directory, a drive, or `/`. A browsing grant permits names and metadata; content reads need independent `ReadContent` authorization. SSH authentication and deployment/cache directories never create those grants.

Requests select a root ID and its broker-session generation, then exact relative components. Root discovery never reveals the configured absolute paths. Native names are POSIX bytes or Windows UTF-16LE, separately from escaped display names. Display text is never interpreted as a lookup path. Unsupported native names remain visible rather than being silently renamed or dropped.

This contract does not follow symbolic links or Windows reparse points. Metadata describes the link itself. Traversal rejects dot/dotdot, separators, NUL, and Windows namespace/stream/device ambiguities. Operations use held native directories, not string-prefix checks or a validated absolute path reopened later.

A grant authorizes contained names, not content provenance. Hard links can have names outside a root, and filesystem mounts can expose other data. An opened native object may retain authority across renames; a cursor must not silently switch to a replacement directory at the original pathname. This is not an OS sandbox or a defense against hostile kernels, filesystem providers, or privileged mount/device manipulation.

## macOS compatibility choice

VS Code supports ordinary macOS filesystems using POSIX `O_RDONLY | O_NONBLOCK`, then checking the opened handle with `fstat` and rejecting nonregular files. The broker follows that compatible approach for authorized Darwin reads, adding held-parent lookup, no-follow policy, nonblocking/no-controlling-terminal flags, and regular-file validation.

This avoids FIFO peer waits and refuses nonregular content, but does not promise an atomic regular-file-only open or zero device-open effects during hostile local replacement. Requiring `nodev` would exclude ordinary APFS volumes; no such silent restriction or private entitlement is introduced. Read-only means no requested mutation, not absence of access-time updates or native filesystem effects.

Primary source: [VS Code `DiskFileSystemProvider.openFileForRead`](https://github.com/microsoft/vscode/blob/main/src/vs/platform/files/node/diskFileSystemProvider.ts#L373-L394).

Linux uses inert `O_PATH` acquisition and verified descriptor promotion on tested older kernels, with trusted procfs and ordinary-data-filesystem checks. Windows uses handle-relative native opens, raw UTF-16 names, reparse rejection, and full-width native identities. Their actual platform acceptance remains a separate runtime gate.

## Bounded directory and file lifetimes

Directory pages use native order without loading or sorting the complete directory. Each continuation owns a bounded live iterator and binds its root, session generation, path, and query. Continuations expire, can be closed explicitly, and are released on EOF, cancellation, terminal error, or disconnect. Replayed, expired, and cross-query references require a restart; the server never silently begins page one again.

Explicit release is idempotent after authorization of the exact root generation: an absent owner needs no disposal. A still-retained expiring/closing owner joins actual native completion; concurrent closes share that completion and its error. Resume/replay/query checks remain strict, and a known cursor cannot be released through another root. This keeps ordinary refresh after idle expiry from becoming a false cleanup failure without masking native close errors.

Concurrent changes may cause missing, repeated, or stale native enumeration observations. EOF means that iterator reached its end, not that all entries existed simultaneously. Optional per-entry metadata makes native work explicit; individual inspection failures must remain distinct from omitted metadata or an empty directory.

File ranges use one verified held regular-file handle and a bounded buffer, independent of file size. Offsets, lengths, encoded response budgets, native workers, and handles are bounded separately. File bytes remain uninterpreted and never enter telemetry history or diagnostic bodies. Metadata revisions detect some changes; they are not content hashes, immutable snapshots, or atomic edit preconditions.

Filesystem calls can block inside the kernel or a trusted remote/FUSE provider. Caller cancellation must not free admission quota while native work continues. Worker and handle ownership remains charged until actual completion; no universal syscall-interruption guarantee is advertised.

## Delivery gates

Acceptance requires actual SDK and CLI behavior, local and real-SSH root-policy propagation, native containment and special-file cases, lossless names, cursor expiry/replay/concurrency, range boundaries and sparse/binary files, encoded-byte and resource bounds, cancellation, golden Go lint, Protobuf formatting/lint, and measured wide-directory/range workloads. Native Windows execution must not be inferred from cross-compilation or earlier telemetry-only CI.

## SDK and CLI

`client.Local` now takes `client.LocalOptions`; pass an empty value to retain no filesystem grants. Local and `bootstrap.Options` SSH launches accept `[]filesystem.RootGrant`. Policy is bounded encoded startup data, not shell syntax or a remote path lookup RPC.

| Operation | SDK method | Result |
| --- | --- | --- |
| Discover grants and negotiated limits | `FilesystemRoots` | Root references, native encoding, separate content policy/support, effective bounds |
| Inspect a contained object or link itself | `FilesystemStat` | Native entry with explicit metadata presence |
| Read one live directory page | `FilesystemList` | Entries, rotating continuation, native EOF |
| Read an exact bounded range | `FilesystemRead` | Raw bytes, requested offset/length, observed EOF, before/after evidence |
| Release a continuation | `FilesystemClose` | Explicit close result |
| Observe one separately granted immediate directory | `FilesystemObserve` | Version-acknowledged Ready, ordered dirty hints and explicit terminal loss; no child enumeration or content |
| Reconcile an explicitly admitted immediate directory | `FilesystemReconcile` | Version-2 Ready, atomic committed SDK intervals, typed native name-absence proofs and bounded epoch viewports |

Use `brokerctl filesystem roots|stat|list|read`. `--fs-root ID=PATH` grants a broker-native directory; repeat it for multiple roots. `--fs-read-content ID` independently grants file bytes. `--root ID` only selects an existing grant. Relative Unicode names use `--path`; `--components-json` preserves native components as base64 for names Unicode cannot express. `read --raw` writes exact bytes without a header or added newline; JSON uses Protobuf byte encoding. Human output remains escaped.

### SDK directory ownership

`client.NewFilesystemDirectory(sessionCtx, api, request)` validates and clones one bounded exact initial query without an RPC. `api` implements `FilesystemDirectoryClient`; `*client.Client` already does. The initial cursor must be empty. The owner retains only the query and current rotating cursor, never pages, directory trees, or file content. It does not add grants or discover roots.

`Next(ctx)` returns one native-order page, including the final possibly empty EOF page once. Later calls return `io.EOF` without another RPC, even if that later caller context is canceled. EOF is not a snapshot guarantee. Overlapping `Next` calls fail with `RESOURCE_EXHAUSTED` rather than entering a wait queue; that rejection does not change the admitted operation. Cancellation before admission issues no RPC and leaves the owner usable.

Once admitted, `Next` uses the still-live session context, not the caller's view context. Caller cancellation, `Abandon`, or a list error makes the owner terminal. The admitted call recovers the returned rotating token and completes necessary cleanup before returning; it does not close the consumed previous token when a replacement or EOF was returned. If a failure returns no page, it attempts to dispose the previous token. Operation and cleanup errors remain inspectable through `errors.Is` and `errors.As`. Subsequent `Next` calls on an abandoned owner return `context.Canceled`.

Call `Abandon()` synchronously on navigation to prevent further admission; it performs no RPC and starts no goroutine. Then call `Close(ctx)` while the session remains live. An admitted `Next`, or the first idle `Close`, performs cleanup with the session context. An initiating `Close` waits for actual cleanup completion even when its caller context is canceled. A joining `Close` may stop waiting when its own context is canceled, but does not cancel cleanup, release ownership, or replace the stored cleanup result. Concurrent and repeated completed `Close` calls observe that same cleanup result without duplicate RPCs. `Close` reports cleanup errors; `Next` reports its operation error together with any cleanup error.

Keep pane-wide RPC admission outside this owner when coordinating directory pages, previews, and cleanup. Do not reacquire that external gate inside an admitted `Next` cleanup. Keep the session context live until ownership ends: session termination can prevent recovery or explicit disposal, leaving broker session teardown or cursor expiry responsible for native release. Native calls have no universal interruption guarantee. Do not independently resume or close a cursor returned by this managed owner.

### Bounded global name order

`client.NewFilesystemSortedDirectory(sessionCtx, api, request, client.FilesystemSortBounds{})` provides an optional derived name index over **one immediate directory**. Its first `Next(ctx)` consumes the complete native iterator through `FilesystemDirectory` before returning any sorted names. Known directories come first; names use precomputed Unicode simple-folded natural comparison keys, so `item2` precedes `item10`. Exact native bytes break case, numeric-spelling, or display collisions; repeated identical native observations retain their enumeration order. Valid native Unicode names determine comparison keys; names that cannot be decoded losslessly use the broker's escaped display text. Display names never become lookup paths. Sorting performs no per-entry stat or content read and does not expand root or content grants.

The SDK returns `FilesystemSortedPage`, **not** `FilesystemListResult`: `First`, `Total`, `IndexBytes`, and `EndOfIndex` describe the derived index, without a fabricated broker continuation. Derived pages contain independently cloned entries, respect the requested entry limit, and retain the native 64 KiB encoded-entry page budget. Empty directories return one empty final derived page, then `io.EOF`. Completing enumeration is not an atomic snapshot: concurrent changes may still produce repeated, missing, or stale observations.

Hard limits are 65,536 observations, an 8 MiB conservatively charged retained index, and 10 seconds of index-construction work. `FilesystemSortBounds` may lower but never raise these limits; zero fields select the defaults. The byte charge includes reserved record capacity, cloned entry overhead and payload, and comparison keys. The byte limit can therefore stop an index before the entry limit. One separately bounded in-flight native page, temporary name conversion, and caller-owned derived pages remain additional overhead; these limits are not a process-RSS guarantee. Sorting uses in-place heapsort without a second index or comparator allocations. Deadline checks cover enumeration, key construction boundaries, and sorting. An already admitted native RPC still must drain before its latest token can be recovered and released.

Cancellation, native errors, or any index limit abandon the index, discard partial names, and join cleanup using the live session context. Limit failures report `RESOURCE_EXHAUSTED` and explicitly suggest native order; they never return a sorted prefix or silently fall back. Use `Abandon` and `Close` as for the native owner. `NewFilesystemDirectory` remains the streaming native-order API and does not allocate this index.

Console Files defaults to **Name** order. `S` explicitly toggles **Name / Native** and restarts only the current immediate directory. The header separates loaded-window coverage from total indexed observations; index limits visibly offer `S Native`. Native mode streams real native pages without completing an index first. Console still retains at most four pages / 512 rows / 1 MiB of presentation rows, 64 native-target history entries, and one bounded explicit file preview, independently of the optional SDK name index. Filters match only currently loaded rows. Selection and history use exact raw names, not display or sort keys.



### SDK selected preview ownership

`client.NewFilesystemPreview(sessionCtx, api, request)` validates and clones one exact bounded range request before work. It grants no access, performs no implicit stat, and opens no persistent native file. Each owner covers one unary read; separate ranges retain their existing independent-handle and weak revision semantics.

`Fetch(ctx)` admits one call using the live session context. Concurrent calls fail rather than queue. Cancellation before admission issues no read and permits another attempt; after admission, the call must drain its actual terminal result before ownership ends. Caller cancellation or abandonment wipes eventual content instead of delivering it to a later selection. Completion retains bytes even while the application's completion message remains undelivered.

`Take()` transfers retained content exactly once, without copying the range. The returned `FilesystemPreviewContent` owns its result until `content.Close()`, which wipes bytes and invalidates previously borrowed result pointers. `content.Result()` is a read-only borrowed view, not a clone: consumers must serialize it with `Close` and must not retain or use it after closing. Closing the original preview after transfer does not invalidate the transferred content.

`Abandon()` immediately prevents admission/transfer and wipes pending content; it starts no work and does not cancel an admitted native call. `Close(ctx)` abandons and joins actual admitted completion. A canceled joining caller may stop waiting, but the original work retains ownership until completion; another close can join later. Native/caller errors belong to `Fetch`; close reports an interrupted join. No cleanup goroutine is detached.

Console delegates undelivered preview bytes and one-time transfer to this SDK owner. Its pane-wide RPC gate, selection/session/request epochs, content-grant checks, explicit 32 KiB ranges, text/hex presentation and delivered-content cleanup remain consumer concerns. Selection stat remains the existing bounded unary primitive: it gains no persistent handle or fictional ownership layer.

## Recorded acceptance

- Native Linux arm64 and Darwin arm64 filesystem regression tests pass with the race detector.
- Runtime, SDK, and CLI race checks cover strict typed dispatch, no implicit roots, cross-domain selector rejection, negotiated response bounds, and connection survival after an oversized range.
- An authenticated non-root Linux OpenSSH deployment passed binary ranges, metadata-only content denial, link containment, traversal denial, and a root pathname containing literal shell syntax.
- The actual Darwin CLI displayed native entry types and link metadata, denied a metadata-only content read, and returned exact bytes `ff 0a 1b 78` without transformation.
- Golden Go lint reports zero issues for the changed Darwin/Linux surfaces and the Windows surface including `windows_live`. Protobuf formatting, lint, and generation pass.
- Hosted CI runs the native filesystem tests on Windows amd64 (`windows-2025`) and arm64 (`windows-11-arm`) and on Intel macOS (`macos-15-intel`). On Windows they found unreadable directories, which were fixed; the tests now pass. Windows capability reasons still expose the experimental status: Windows file browsing has not been used on a normal desktop yet.
- Independent native, service, consumer, and directory-parser reviews found three actionable gaps: lost Unix directory types, NT root reopening, and Intel Darwin's `$INODE64` libc symbols. All were fixed.
- Additional architecture execution attempts failed before tests: Darwin amd64 reported `bad CPU type in executable`; Docker amd64 reported `exec format error`. No emulation or native acceptance is claimed from those attempts.

The workloads below use Go 1.27.4, native-order pages of 128 entries, and no per-entry metadata. Two additional regular files are included in each count. Timers exclude fixture creation and service startup; heap sampling adds measurement overhead.

| OS / architecture | Entries | Pages | First page (µs) | Full listing (µs) | Sampled Go heap growth (bytes) |
| --- | ---: | ---: | ---: | ---: | ---: |
| macOS / arm64 | 10,002 | 79 | 265 | 9,360 | 2,768,432 |
| macOS / arm64 | 100,002 | 782 | 315 | 153,683 | 3,072,296 |
| Linux / arm64, Docker | 100,002 | 782 | 143 | 56,097 | 2,940,832 |

Both 100,002-entry runs also verified short binary reads and a 64-byte request near the end of a sparse 1 TiB file, with 33 returned zero bytes and observed EOF. These are individual local measurements, not latency guarantees, peak RSS, native-allocation bounds, or proof for untested architectures. See the [machine-readable evidence](evidence/filesystem-readonly-arm64.json).
