# Filesystem browsing, investigation, and optional editing

## Decision and status

This is the pre-implementation research snapshot, not current delivery status. The typed read-only filesystem baseline has since shipped: named roots, native metadata, lazy directory pages, bounded file ranges and cursor close. See [current scope and acceptance](../filesystem.md). Watches, edits and the additional transaction contracts below remain proposals. The following sections preserve their original design context; they do not supersede current APIs or imply implicit SDK roots. Console's later `--local` Home default is frontend policy, not a change to Broker authorization.

A future root-scoped filesystem domain fits the standalone native broker and its existing authenticated byte stream. It should provide lazy directory browsing, bounded metadata and file ranges, and reconciled change subscriptions. Optional writes are a separate, disabled-by-default capability with their own authorization and platform acceptance. They are not an enrichment field of `host.filesystems`, a process action, or an arbitrary-command escape hatch.

This document records research and a proposed contract, not implemented functionality or test results. Research date: 2026-11-14. The evidence comes from the repository contracts and the primary sources linked below. No build, tests, formatter, filesystem prototype, or benchmark was run for this investigation.

| Decision | Required now | Deferred implementation |
| --- | --- | --- |
| Security boundary | Keep no arbitrary file access, no elevation, and no arbitrary commands as defaults. State that a future filesystem root is an explicit authority grant. | Root policy, native containment, read authorization, and independently authorized writes. |
| Extension scope | Freeze the current extension contract as bounded telemetry snapshots/events, not as a universal remote-computing interface. Record the streaming, authorization, and retention gaps below. | A typed filesystem handler and its SDK/editor adapter. |
| Transport | Keep SSH stdio and transport independence. Do not claim current unary GET or EXECUTE can stream arbitrary files or accept upload DATA. | Typed bounded range reads, server-streamed file reads, and bounded staged-write requests under explicit feature/version negotiation. |
| Native events | Retain source loss, partial coverage, and resynchronization as mandatory semantics. | Per-directory sharing, native watches, bounded reconciliation, and explicit polling where native coverage fails. |
| Portability | Require a supported, patched Go toolchain before relying on `os.Root`; do not infer runtime support from cross-compilation. | Linux amd64/arm64 reference acceptance, then separate Darwin and Windows acceptance. |

The inspected [architecture](../architecture.md) documents Go 1.26.1. That pin must not be treated as a safe baseline for future rooted access: the Go vulnerability database reports a Unix root escape fixed in 1.26.5 and a Windows junction-creation escape fixed in 1.26.9. Use a supported, fully patched toolchain and recheck advisories when work starts. Those versions are minimum fixes for the cited defects, not a general security certification. This research does not establish that the existing broker exposes either affected operation. [^go-unix-advisory] [^go-windows-advisory]

## Existing broker boundaries

The current [`Probe`](../../pkg/extension/probe.go) returns an immutable `Batch` from `Collect`. `EventProbe` owns a native event producer, while `ActionProbe` separates mutation. These are useful ownership rules, but they do not establish filesystem authorization or efficient large-directory iteration.

The inspected [schema](../../api/proto/broker/v1/broker.proto) describes `Filesystem` as mounted-filesystem capacity. Its `Action` contains a process identity and signal. Its `Filter` has telemetry selectors, not filesystem roots or paths. These types must retain their present meanings. Adding a path to `Filter.address`, `Request.id`, or a process action would conceal a new authority boundary.

The [runtime](../runtime.md) collects, sorts, caches, and journals bounded snapshots. A LIST cursor does not reserve one snapshot across separate calls. Resource IDs are bounded opaque identifiers, not a portable long-path representation. The current [protocol](../protocol.md) makes LIST, GET, and EXECUTE unary, permits multiple response batches only for WATCH and HISTORY, and accepts exactly one client REQUEST per stream. Only response data has receiver credit. Thus:

- A file is not one enormous `Record`; neither the native snapshot cap nor the frame cap is a file-size limit.
- A large directory cannot become efficient merely by slicing an already materialized full directory into LIST pages.
- File bytes must not pass through the generic snapshot cache, differencer, or HISTORY journal.
- Upload streaming cannot be added by sending client DATA on an existing stream. That traffic violates the current state machine.
- Filesystem writes cannot inherit the process-control flag. They need independent root- and operation-scoped policy.

Keep the same compiled-in domain style, generated Protobuf, bounded runtime ownership, and native OS access. A new domain need not become a second transport or another installed daemon. It does require an honest extension point for operations whose data lifetime differs from telemetry.

## What the editor analogy actually requires

VS Code's public `FileSystemProvider` is a URI-based adapter contract. It supplies `stat`, `readDirectory`, `readFile`, `watch`, and mutation methods; `copy` is optional. Registration declares case sensitivity and read-only behavior. `watch` returns a disposable and accepts recursive coverage and exclusions. Change notifications distinguish create, change, and delete. [^vscode-api]

Several details matter for this broker:

1. `readFile` returns the entire file as a `Uint8Array`; `readDirectory` returns all name/type pairs. Those public adapter shapes do not justify whole-file or whole-tree buffering inside the remote broker. An adapter must enforce explicit limits and fail clearly rather than return truncated success.
2. Public `writeFile` has `create` and `overwrite` options, but no content-revision precondition. Those flags do not provide lost-update protection. The adapter must retain the revision from the inspected content and call the broker's conditional edit operation.
3. Public `stat` follows symlinks and combines `SymbolicLink` with the target type. A broker should expose link metadata and authorized target metadata separately, then let the adapter perform that mapping. An out-of-root target must not be opened merely to satisfy editor presentation.
4. VS Code calls `FileStat.ctime` creation time. POSIX `ctime` is inode-status-change time, not creation time. Preserve birth time, change time, and modification time as distinct, optionally present source fields. The adapter must define unavailable creation time and cache invalidation without falsifying broker metadata. [^inode]
5. VS Code warns that stale `mtime` and size can hide changes. Same-size replacements, coarse timestamps, or writers preserving timestamps therefore need explicit revision-based invalidation in the adapter; source timestamps alone are not a strong revision.
6. Map typed failures to `FileNotFound`, `FileExists`, `FileIsADirectory`, `FileNotADirectory`, `NoPermissions`, and `Unavailable`. Retain richer broker conflict and partial-coverage details for the application; do not recover them by parsing messages.
7. A native source may coalesce or lose notifications. The provider adapter must translate broker resynchronization into cache invalidation and refreshed directory state. It must not claim that a lossy backend supplies a complete mutation audit.

VS Code's internal filesystem service separately advertises whole-file, open/read/write/close, streaming-read, read-only, and atomic-operation capabilities. Its stream reader accepts cancellation. Those internal interfaces demonstrate the value of capability distinctions; they are not stable public APIs to import or copy into this project. Its source also constructs an ordinary etag from mtime and size, which is an optimization token, not a cryptographic conditional-write guarantee. [^vscode-files]

Remote-SSH installs a remote VS Code Server and runs commands and extensions on the host. Reproducing that whole environment is not necessary for a filesystem browser. This broker should provide native data and operations, not an extension host, terminal, debugger, or remote editor installation. [^vscode-ssh]

## SSH/SFTP versus the native broker

SFTP is a credible alternative for bounded file transfer and ordinary browsing, not a straw man. OpenSSH implements version 3 of the SSH file-transfer draft plus negotiated extensions. The draft supports opaque file/directory handles, offset-and-length reads, repeated READDIR requests, and multiple outstanding requests. A good client pipelines bounded reads and consumes structured attributes; it does not parse SFTP `longname` or `ls` output. [^sftp-draft] [^openssh-protocol]

| Approach | Strength | Limit for this use case |
| --- | --- | --- |
| Separate SFTP subsystem | Reuses an installed SSH server, structured file operations, handles, ranges, and pipelining. It can avoid deploying a filesystem helper when SFTP already exists. | The OpenSSH v3 operation set has no push directory-watch or broker snapshot/resume contract. Polling and client-side reconciliation add round trips. Broker root policy does not constrain a separate SFTP session. |
| Native broker over existing SSH stdio | One deployment and SDK, local native watches, shared directory work, typed policy and loss semantics, telemetry-to-file references, and bounded response credit. | The project owns path containment, watcher reconciliation, transfer lifecycle, edits, and per-platform runtime proof. No speed advantage is established without benchmarks. |
| SSHFS or a mounted remote filesystem | Lets existing local tools access files without a custom application adapter. | Changes the local OS integration and caching model; does not itself supply the broker's policy, observation history, or resync semantics. It is not needed for lazy browsing. |

OpenSSH advertises extension versions. `posix-rename@openssh.com` requests POSIX rename semantics; `fsync@openssh.com` syncs an open file handle; `limits@openssh.com` reports packet, read, write, and handle limits. These are negotiated facilities, not assumptions for every SFTP server. They do not add atomic compare-and-swap of an expected content revision, a directory-sync durability guarantee, or native watch recovery. [^openssh-protocol]

OpenSSH `sftp-server -R` denies writes, while `-p`/`-P` restrict request types. Its `-d` option selects a starting directory; it is not a filesystem jail. Chroot is a separate server configuration. An application cannot enforce a restricted root by showing only that root while allowing the same agent to use unrestricted SFTP. [^sftp-server]

Recommendation: use the native broker for the cohesive watch/investigate workflow. Keep an explicit, separately consented SFTP client path as a future deployment alternative where the broker cannot run. Do not add SFTP as a mandatory broker dependency or silently fall back to a broader SFTP authority. Shared SSH authentication does not make two access policies equivalent.

## Root policy and path containment

### Authority is explicit and narrower than the SSH account

A future server configuration grants named roots. There are no default roots, including `/`, a drive root, the account home, or the working directory. A client selects an authorized opaque `root_id`; it cannot create a root by sending an absolute path. The server opens and retains the configured root's native directory handle after validating its setup under a trusted configuration path.

A root policy specifies:

- Which authenticated session or application principal may discover the root, list names, inspect metadata, read content, follow in-root links, or request each mutation.
- Root generation and policy epoch, expiry/revocation behavior, and whether authority follows the opened directory object across a native rename.
- Whether mount traversal, network/pseudo filesystems, symlinks, reparse points, and hard-linked files are allowed. Unsupported enforcement must produce a denied/unsupported capability, not a best-effort security claim.
- Limits on path components and bytes, recursion depth, entries visited, native calls, active handles/watches, response bytes, transfer totals, staging disk, deadlines, and idle lifetime.
- Sensitive-path exclusions and retention rules. Watch/display exclusions are not access-control rules; read and edit checks must apply authorization independently.

File contents and filenames are untrusted. They can contain credentials, terminal escapes, misleading Unicode, or agent instructions. Clients must display them safely and treat contents as investigation evidence, never as authority to execute a command or approve remediation.

### Use native anchored resolution, not a string prefix

Go introduced `os.Root` in 1.24. Its methods operate relative to an opened root and reject escape through `..` or symlinks; contained relative symlinks may still be followed. Go 1.25 added operations including rooted rename and additional mutation methods. `filepath.IsLocal`/`Localize` can validate lexical input, but lexical checks and `EvalSymlinks` followed by a separate open do not close TOCTOU races. A string-prefix test is not containment. [^go-root-blog] [^go-os]

All lookup, read, staging, rename, and cleanup operations must remain relative to held roots/parents or equivalent native handles. Do not validate under `os.Root` and then reopen or replace using `filepath.Join(root.Name(), userPath)`. Do not use an absolute-path `ReplaceFileW` call as an unreviewed escape from rooted resolution.

`os.Root` is a path-traversal tool, not a complete filesystem sandbox:

- It does not prohibit mount boundaries, Linux bind mounts, `/proc` special files, or Unix device files. A same-`st_dev` comparison also cannot prove that no bind mount was crossed. [^go-os]
- It does not prevent a regular file inside a root from having another hard-link name outside that root. A root grant authorizes its contained names, not a claim about content provenance or absence of secrets. [^inode] [^windows-links]
- It follows allowed links. A stricter no-symlink policy requires a reviewed native no-follow path walk, not an `Lstat` check followed by a link-following open.
- Current Go documentation notes Unix races in path-based `Root.Chmod`, `Root.Chown`, and `Root.Chtimes`: a raced substitution can apply the operation to the link rather than its target. Prefer metadata operations on the already-opened, verified file handle and test the exact intended semantics. [^go-os]
- On Unix, the root descriptor tracks the opened directory across moves. The Go design documents that the Windows root handle prevents its directory from being renamed/deleted while held. Root authority must be defined around the native object rather than an assumed unchanging display string. [^go-root-blog]
- Rooted open does not prove that a file is regular, that a read is nonblocking, that opening a special file has no side effects, or that the file is immutable during a read. A pre-open type check followed by a separate open is insufficient against local substitution.

Linux `openat2` can express `RESOLVE_BENEATH`, explicit `RESOLVE_NO_MAGICLINKS`, optional `RESOLVE_NO_SYMLINKS`, and optional `RESOLVE_NO_XDEV`; the last also rejects bind mounts. This can strengthen a Linux policy, but kernel/filesystem support and errors require runtime detection. Do not assume Go's implementation automatically selects every requested restriction. Do not emulate an unavailable strict guarantee with path cleaning on Darwin or Windows. [^openat2]

Windows requires more than Unix separator handling. Deny drive-relative paths, rooted/UNC/device namespace input, reserved device names, ambiguous trailing dots/spaces, and alternate-data-stream syntax in the initial contract. Preserve actual case behavior rather than lowercasing names globally. Reparse points include junctions, mounted folders, and filter-defined behaviors, not only symbolic links; classify tags and deny unsupported traversal. Microsoft documents `FILE_FLAG_OPEN_REPARSE_POINT` for opening a reparse object, but final-component handling alone is not an ancestor-containment proof. [^windows-names] [^windows-streams] [^windows-reparse]

The Unix symlink-with-trailing-slash advisory and Windows final-junction mkdir advisory must become regression cases. Rejecting ambiguous input is useful defense in depth, not a substitute for a patched toolchain. [^go-unix-advisory] [^go-windows-advisory]

### Portable path representation

Do not make absolute native strings or the telemetry resource ID carry filesystem paths. Keep a short root/entry reference separate from a bounded, lossless root-relative path representation. The proposed representation is an explicit native-name encoding plus individual byte components: POSIX filename bytes or Windows UTF-16 code units. A display name is separate, valid UTF-8, escaped when necessary, and never fed back into lookup.

Reject empty interior components, `.`/`..`, NUL, embedded native separators, and prohibited Windows namespaces/stream forms before native work. Define the root itself explicitly rather than treating an omitted selector as the account's default directory. Do not URI-decode or Unicode-normalize repeatedly. Preserve case and native names, including names that are not representable by a client editor URI; expose that adapter limitation instead of silently renaming or conflating entries.

For an initial adapter, safe token-based access to names returned by the server is preferable to pretending every native name is a portable editable URI. Creating a new name needs an explicit encoding/validation contract. Bounded opaque entry tokens are session- and root-scoped references, not bearer authorization that bypasses policy checks.

## Identity and revision are different concepts

| Concept | Meaning and required behavior |
| --- | --- |
| Path reference | One exact root-relative name. A replacement can put a different object at the same path. |
| Directory entry identity | The broker's identity for a name binding, scoped to root/parent and an observed generation. Distinct hard-link entries remain distinct tree nodes. |
| Native object identity | An optional volume/filesystem identifier plus native file ID, with lifetime evidence when available. Multiple names can refer to one object. It is not an authorization token. |
| Content revision | An opaque, scoped precondition for inspected bytes. It states whether evidence is metadata-only, content-hashed, or protected by a stronger backend consistency mechanism. |
| Directory view generation | The baseline/cursor generation for one bounded directory view. It is not the content revision of every child and not a transaction across the tree. |

On Linux/Darwin, device plus inode identifies an observed filesystem object, not an eternal lifetime. Birth time is not universally available, and status-change time is not a creation token. On Windows, use full-width native file IDs and volume identity where supported; ReFS requires 128-bit IDs for the corresponding guarantee. Microsoft explicitly warns that file IDs may be reused and may change on some filesystems. [^inode] [^windows-file-id] [^windows-file-id-128]

Keep a bounded broker-observation generation or held handle where continuity matters. After deletion, loss, unknown identity, broker restart, or an unproven rescan, do not infer continuity merely because path, inode, or file ID matches. A rename may be represented as delete/create of path entries; a move hint is optional and must not guess from matching inode values. A symlink has its own entry/object metadata; its target is a different relationship.

Hash content only when requested or needed for an authorized edit. A cryptographic digest can distinguish equal-size/timestamp-preserving content, but hashing a concurrently mutable file does not create an immutable snapshot or an atomic write precondition. Do not hash every file to draw a tree.

## Proposed filesystem domain and delivery contracts

The following names describe interfaces for future work. They are not generated messages, assigned field numbers, registered capabilities, or a claim that existing `Probe` registration is sufficient.

Use a `filesystem` domain with separately discoverable facets such as `filesystem.roots`, `filesystem.entries`, `filesystem.content.read`, `filesystem.watch`, and `filesystem.content.replace`. Capabilities report actual backend, root scope, operation permissions, case/name encoding, watch mode and recursion, limits, identity strength, consistency, and atomicity/durability guarantees. Disabled writes remain disabled even if reads or watches work. Root labels and native paths are themselves sensitive; capability discovery must not reveal unauthorized roots.

A typed request selects exactly one operation. It includes the root reference and policy epoch, an entry/path selector, and operation-specific bounds. Reject missing, unknown, conflicting, or unsupported selectors before native collection. Do not allow an ignored selector to become an unfiltered scan.

```text
FilesystemRequest
  root_ref, policy_epoch
  oneof:
    Stat(entry_ref | relative_components, follow_policy, requested_fields)
    ListDirectory(directory_ref, page_bounds, cursor)
    ReadRange(file_ref, expected_revision, offset, length)
    ReadStream(file_ref, expected_revision, offset, maximum_bytes)
    WatchDirectory(directory_ref, recursion_bounds, exclusions, resume)
    BeginReplace(target_ref, expected_revision, expected_object,
                 new_size, new_digest, approved_plan_ref)
    WriteChunk(write_ref, offset, bounded_bytes)
    CommitReplace(write_ref)
    AbortReplace(write_ref)

FilesystemResult
  oneof:
    Entry / DirectoryPage / FileChunk / DirectoryChange
    WriteReceipt / StructuredFilesystemFailure
```

Keep resource IDs short and paths separately bounded. `Entry` carries exact name, parent, type, optional source metadata/identity, and revision evidence. `FileChunk` carries bytes, exact offset, source object/revision, and explicit terminal completeness. `DirectoryChange` carries directory generation, broker instance/sequence, coverage, and invalidation/resync state. Receipt/failure types do not contain file contents or diffs.

A filesystem handler can reuse framing, response credit, cancellation, diagnostics, and common error classes. It must own its file handles, iterators, nonretained bytes, staging quota, and policy checks. Use a bounded metadata snapshot/event adapter only where the telemetry runtime's semantics actually match. Do not wrap file chunks in fake resources solely to make them fit `Collect` and HISTORY.

For wire evolution, a bounded unary `ReadRange` is straightforward. A server-streamed `ReadStream` needs an explicitly recognized operation/cardinality and SDK path; changing GET from unary to multi-batch is incompatible with current behavior. Staged upload can use one bounded unary request per chunk and explicit commit, avoiding client-streaming changes. If true bidirectional transfer or new frame types are later justified, negotiate a new wire version. Never overload WATCH or HISTORY to move content. Capability/probe contract negotiation must prevent an older peer from discarding a required typed selector and executing a broader request.

### Lazy tree, stat, and pagination

The default tree operation lists immediate children only. The client expands directories on demand; it does not download a remote tree before showing its first page. List only requested metadata. Avoid a stat, owner lookup, target read, or hash per entry unless needed. Represent unknown native entry type as unknown until the requested operation resolves it.

Use bounded native directory reads such as `File.ReadDir(n)` with positive `n`. Go's package-level `ReadDir` reads and sorts the complete directory, while `File.ReadDir(n)` advances through at most `n` entries in native directory order. Global sorting and low-memory first-page delivery cannot both be promised for an arbitrarily wide directory without an index or bounded materialization. [^go-os]

Distinguish two consistency modes rather than hiding the tradeoff:

- A completed, bounded observed directory snapshot may be pinned briefly and paged consistently using its generation. It records one enumeration interval, not an atomic OS snapshot. Snapshot byte/count/age limits apply before retention and encoding.
- A wide directory may use a bounded live iterator in native order. Its opaque continuation owns a bounded native handle and expires. Concurrent filesystem mutation can make native enumeration inconsistent; report the live consistency mode, invalidate noticed changes, and never promise transactional membership. Iterator EOF proves that enumeration reached its end, not that every name existed simultaneously.

A cursor binds instance, principal/policy epoch, root, directory identity, requested fields/filter, and view mode. Cross-query, expired, evicted, or stale cursors receive a structured restart/resync response. Do not silently restart at page one. Bound active iterators and idle TTL, and release them on cancellation/disconnect/expiry.

Keep the current page-count and encoded-batch ceilings as upper bounds, with byte-based page admission too. A single oversized name/metadata record must fail explicitly. Do not relabel the existing 65,536-record full-snapshot cap as a scalable directory iterator. If a directory exceeds the bounded snapshot/diff budget, offer declared live paging and directory invalidation rather than an incomplete snapshot labeled complete.

Optional recursive enumeration must have explicit depth, entry, byte, native-work, and deadline limits. Do not recurse through symlinks/reparse points by default. Return the exact incomplete subtree/coverage reason without turning unreadable children into empty directories. Complete enumeration applies to the stated directory/query scope, not automatically to the whole root.

### File ranges, streams, and large files

Read content only through independently authorized regular-file operations. Special files, pseudo-filesystem content, devices, pipes, sockets, executable loading, and log tailing are not implicit features. The backend must prevent harmful or blocking special-file opens under its promised local-adversary threat model; checking type after an unsafe open is not a sufficient security design.

Open once through the anchored policy boundary, bind the result to its native object, and use bounded offset reads/chunks. Proposed transfer tuning starts with 64 KiB chunks, reduced to fit encoded overhead, negotiated frame/window, and queue budgets; larger chunks require measurements. These are proposed values, not current limits or performance results. Bound active handles, read workers, per-request totals, in-flight bytes, and handle idle time independently of file size.

Use 64-bit sizes and offsets with checked addition and checked conversion to native signed offsets. Distinguish short read, EOF, cancellation, source change, and complete requested range. Preserve binary bytes without UTF-8 conversion, newline normalization, or base64 inside the binary protocol. Do not read the entire file or memory-map its entire size to serve a range. A multi-gigabyte or sparse file must remain range-viewable within fixed working memory.

Holding an open handle prevents a path replacement from silently retargeting the current read, but does not stop in-place writes to that same object. Report whether bytes are a live observation or a genuinely protected snapshot. Pre/post stat and an observed hash can detect many changes, not prove the absence of concurrent writes. Strict snapshot reads require a real backend snapshot or an applicable writer-exclusion mechanism; otherwise return unsupported for that guarantee. On resume, revalidate revision/object and root authority rather than concatenate data from different versions.

Serve bytes directly to the authorized consumer without snapshot caching, diffing, content history, or diagnostic-body logging. Client-side editor assembly has its own explicit size limit because the public provider API is whole-file. Preview/range viewers can support large files without pretending every such file can be opened as a full editor document.

## Watches: state convergence, not an audit log

Native notifications are invalidation evidence. The portable product is a bounded, explicitly scoped metadata view that converges through reconciliation, not an exact record of every write or a proof of which process changed a file.

A proposed directory-watch lifecycle is:

1. Authorize scope and reserve watch, handle, baseline, and queue budgets.
2. Attach the native watch to the intended directory object and start draining into a bounded dirty-directory/name set before enumeration.
3. Enumerate the bounded view, keeping partial visibility separate from event continuity. Emit matching snapshot start/chunks/end only for a completed observed baseline.
4. Reconcile directories dirtied during enumeration, including directories newly created or moved into a recursive scope. Bound retries/work; sustained churn must remain explicitly unsynchronized rather than cause an unbounded startup loop.
5. Publish broker-local ordered metadata deltas or directory invalidations. Native rename pairing can supply hints, never unproven identity continuity.
6. On source loss, attachment ambiguity, root replacement/unmount, watch exhaustion, or unreconcilable backlog, emit GAP/resync state, invalidate the affected generation, and rebuild within policy budgets. An incomplete scan must not delete unseen entries.
7. Release watchers, iterators, callbacks, native buffers, and baseline references when the last subscriber leaves. After reconnect or a new broker instance, obtain a fresh baseline unless valid bounded broker history proves continuity.

Watcher registration itself must respect rooted identity. A path-based `fsnotify.Add` call is not an authorization or TOCTOU primitive. Do not validate a directory, then attach to a replacement absolute path and publish raw native event names. Bind or verify the watched native object, translate events to authorized root-relative entries, and invalidate ambiguous attachment. Recheck policy before returning results after revocation.

Snapshot/end markers provide a coherent broker replacement view, not a globally atomic filesystem snapshot. Native event streams have no portable transaction barrier with directory enumeration. Document coverage and remaining blind spots, and use bounded periodic/on-demand reconciliation for the promised convergence scope. A source without the needed coverage must advertise polling, degraded coverage, or unsupported watching rather than silently claim native completeness.

For huge directories beyond the retained-baseline budget, emit directory/page-generation invalidation and require paged reload. Do not retain a million-entry full-record diff table simply because watching is enabled. Keep file content changes as revision/invalidation metadata; never journal content chunks.

### Share directories, not authority

Share native work across compatible subscribers to the same authorized directory. The sharing key includes root/native directory identity, namespace, principal/authorization class, policy epoch, link/mount policy, field sensitivity, recursion limits, exclusions, and source/consistency mode. A faster or more privileged subscriber must not broaden another subscriber's view.

One native watcher instance may multiplex many admitted directories, with separate bounds on kernel watches and retained metadata. Reference-count directory membership. Watch parent directories for replace-by-rename behavior; a watch on only an old file object can disappear when an editor replaces that file. If overlapping scopes share kernel resources, project results through each scope before delivery; never publish an unrestricted union. [^fsnotify]

A source overflow invalidates every dependent view on that source. A single slow subscriber's delivery overflow invalidates only that subscriber. Coalesce dirty names/paths under bounded memory, not purported exact event counts. `lost = 0` must not be presented as proof of no source loss when the OS reports an uncounted gap. Broker journal replay restores only the broker's retained observations, not native events never captured.

## Native backend limits

| Platform/backend | Primary-source behavior | Contract consequence |
| --- | --- | --- |
| Linux inotify | Directory watches are nonrecursive. Watch instances, watches, and queued events have kernel/user limits. `IN_Q_OVERFLOW` reports loss. Identical unread events may coalesce. Rename halves can be separated or unmatched. New/moved-in directories can already contain files before a watch is attached. [^inotify] | Add admitted subdirectory watches and scan after attachment; cap work. Treat overflow as source-wide resync. Do not count mutations from notifications or require a rename pair to arrive together. |
| Linux visibility blind spots | Inotify does not capture remote filesystem events, certain pseudo-filesystems, or mmap-related modifications as a complete stream. Directory watches do not report an operation performed through a hard-link pathname outside that directory. Mounting over a watched directory does not produce the needed new-tree events. [^inotify] | No complete audit claim. Reconcile appropriately, expose actual filesystem/source coverage, and reset on detected mount/root changes. A generic Linux-available flag is insufficient. |
| Darwin kqueue | `EVFILT_VNODE` uses an opened descriptor per watched object and aggregates event conditions. A directory notification does not identify a complete child change list. Apple recommends FSEvents for large hierarchies because kqueue costs more resources. [^apple-kqueue] [^apple-kqueue-man] | Bound descriptors, rescan affected directories, and avoid claiming scalable recursive coverage from one directory descriptor. Watching file content changes can require additional per-file objects. |
| Darwin FSEvents | Native hierarchy events may coalesce with `MustScanSubDirs`. `KernelDropped`/`UserDropped` require rescanning monitored directories. `WatchRoot`/`RootChanged`, event-ID wrap, and volume identity affect continuity. Per-host/per-device IDs are not broker-global sequences. [^apple-fsevents] | Translate flags into scoped invalidation/resync. Do not replay OS event IDs as broker history. Do not enable persistent historical-event consumption by default. |
| Windows ReadDirectoryChangesW | Native subtree monitoring is available via `bWatchSubtree`. It needs a directory handle with list access. The buffer size is fixed for that handle; overflow can return success with zero bytes. `ERROR_NOTIFY_ENUM_DIR` also requires enumeration. A network buffer above 64 KiB fails; some redirectors/filesystems return `ERROR_INVALID_FUNCTION`. The directory itself is not monitored by the same call. [^windows-watch] | Bound/rearm overlapped I/O and cancel owned operations safely. Treat both overflow forms as resync, monitor root/parent lifetime separately, and advertise actual recursion and filesystem coverage. Do not assume all SMB is unsupported: Microsoft documents supported SMB configurations. |
| Go fsnotify | Upstream currently supports inotify, kqueue, and ReadDirectoryChangesW. Its common watch API is nonrecursive; its supported backend table does not provide FSEvents or polling. On kqueue its implementation may require descriptors for the directory and its children. [^fsnotify] | A useful future maintained wrapper for bounded visible-directory watches, not a complete tree synchronization layer. Implement reconciliation and bounded recursion above it where supported. A Windows native subtree capability does not imply this wrapper exposes it through the common contract. |

Native FSEvents uses CoreServices and callback/run-loop or queue ownership. Apple's guide describes framework linkage and explicit stop/invalidate/release lifecycle. The broker's `CGO_ENABLED=0` artifact requirement is therefore an implementation/dependency review gate, not evidence that a direct FSEvents Go backend already exists. Do not silently change build requirements or install a helper to satisfy a watcher promise. Start with bounded supported sources and advertise their limits; admit a maintained native bridge only with separate six-target build and Darwin runtime evidence. [^apple-fsevents]

Permissions and filesystem behavior vary within one OS. macOS privacy protections, inaccessible directories, Windows ACLs/sharing modes, offline storage/reparse providers, network filesystems, and exhausted user quotas require precise degraded/denied responses. Never request elevation or change sysctls automatically to make a watch start.

## Optional edits: a separate authorized transaction boundary

Future browsing must ship and be accepted independently of writes. The first edit capability should mean conditional replacement of one existing regular file, not arbitrary filesystem administration. New-file creation can be separately authorized with an atomic no-replace contract. Recursive delete, cross-root move/copy, arbitrary chmod/chown, symlink creation, hard-link creation, alternate streams, and arbitrary command execution remain separate future scope, not implied by an editor's method names.

### Plan and optimistic preconditions

Bind an edit plan to root/policy epoch, exact target entry and native identity, inspected content revision/hash, new content length/hash, metadata policy, approved action, and expiry. Authorization is server-side; a plan reference or client `overwrite` flag does not grant authority. Revalidate policy and the target immediately before commit. A mismatch yields structured conflict/stale identity without overwriting the changed target or silently forcing a retry.

Metadata-only preconditions such as size/mtime are weak. Prefer an explicitly identified cryptographic content digest when the user authorizes replacing inspected bytes, and keep hashing bounded by root/operation policy. A hash is still not a filesystem compare-and-swap primitive.

There is no portable atomic operation that means “replace this path only if its current file content still has digest X.” A check followed by rename leaves a concurrent-writer window; a process-local mutex excludes only this broker's own writers. Unix advisory locks cannot exclude arbitrary uncooperative writers. Do not claim unconditional no-lost-update safety from stat/hash/recheck/rename. [^rename] [^apple-fcntl]

A future capability must state its concurrency guarantee. Strong conditional edits require an applicable filesystem mechanism, protected/exclusive-writer root, or a cooperating-writer protocol whose guarantees are tested. Ordinary optimistic editing may be offered only as an explicitly authorized weaker mode with its residual race stated. A caller requiring strong protection must receive unsupported rather than an optimistic downgrade.

### Staging and commit

A proposed commit sequence is:

1. Authorize the edit and reserve finite staging bytes, write count, handles, and lifetime. Open/retain the permitted parent and target identity through anchored resolution.
2. Create an unpredictable, exclusive temporary file on the target filesystem, normally in the target directory. Keep its mode/ACL private throughout upload. Do not use a global temporary directory followed by cross-filesystem copying.
3. Receive bounded chunks into the staging handle, checking offsets, total size, digest, and actual write errors. Keep upload bytes out of snapshots, journals, logs, traces, and diagnostics. An abandoned write expires and releases its budget.
4. Apply the explicitly chosen safe metadata policy on the staged handle. Preserve intended executable bits, ownership, ACLs, and extended metadata only where the backend can do so correctly and the policy permits it. Never silently broaden access or preserve setuid/setgid/file capabilities without separate reviewed authority. If required ownership/ACL preservation is impossible, reject rather than elevate or silently change the owner.
5. Reauthorize and validate the expected target/path/native object/content under the advertised concurrency mechanism. Reject symlink/reparse substitution and stale targets. By default reject multiply linked edit targets, or require a plan explicitly acknowledging that replacement breaks the selected name away from its former hard-link object.
6. Flush staged data and required metadata, then replace through a rooted/native same-filesystem primitive with the promised atomic visibility semantics. Never delete the destination first; never silently fall back to truncate, copy/delete, or cross-volume move. For create-only operations, require an atomic no-replace primitive, not a preflight existence check.
7. Perform supported namespace durability steps and verify/report the resulting identity/revision. Check sync and close errors. Publish metadata invalidation after the observed commit, not optimistic success before it.
8. Remove only owned staging artifacts on abort/failure. Disconnect and cancellation cannot undo a commit that already occurred; report applied, not applied, or outcome unknown truthfully.

An atomic rename replaces the selected directory entry; it does not update other hard links or retarget existing open handles to the new object. Do not add an in-place overwrite fallback to preserve hard-link identity, because that abandons the old-or-new-content visibility contract. [^rename]

POSIX atomic visibility and crash durability are different. Linux documents atomic replacement by rename and separately requires syncing the containing directory for directory-entry durability. Syncing only the staged file is insufficient for that promise. A directory-sync error after rename means the edit may be applied but its requested durability was not established; it is not “no change.” [^rename] [^fsync]

Darwin needs a separately tested APFS/native durability contract. Apple's `F_FULLFSYNC` documentation distinguishes flushing through the drive from ordinary `fsync` and notes device limitations. Do not turn an archived list of supported filesystems into an untested APFS guarantee. [^apple-fcntl]

Windows is a distinct backend, not POSIX modes with different path separators. Go explicitly does not promise atomic `Rename` on non-Unix platforms. `ReplaceFileW` has same-volume, access/sharing, attribute/ACL/stream-preservation, and documented partial-failure semantics; some failures can leave names changed. Its write-through flag is not supported. The resulting native file ID can change. A rooted native implementation must prove containment and its precise replace guarantee, or advertise editing unsupported. Do not blindly substitute an absolute-name Windows API after a rooted preflight. [^go-os] [^windows-replace]

Windows delete-sharing restrictions can block replacement, including when an alternate stream is opened without delete sharing. `FlushFileBuffers` flushes a writable file handle; it is not a justification for requiring administrative volume flushes or for claiming Linux-style directory-fsync semantics. Preserve the destination's intended DACL and attributes without ignore-ACL/merge-error flags that silently drop protection. [^windows-streams] [^windows-flush] [^windows-replace]

### Structured failures and uncertain outcomes

Future structured filesystem results should distinguish expected-revision mismatch, stale object, already exists, wrong entry type, policy/permission denial, exhausted quota, unsupported atomicity, invalid/expired cursor, source gap, and durability failure. Retain common safe error codes where they match, but add typed details rather than machine-parsed message strings. Returning the current revision requires read authorization; a conflict must not disclose content or an unauthorized target's existence.

Write receipts need an explicit effect state, operation reference, resulting revision when available, and achieved durability. If the connection dies after commit and before its receipt arrives, the client must verify the target rather than assume failure and blindly repeat the edit. Any bounded operation-result retention contains metadata only. This does not promise exactly-once execution across broker restart.

## Secrets, retention, and investigation workflow

Root opt-in is necessary but not sufficient for safe content handling. Keep content read and content replace separately grantable from directory metadata. Default exclusions should include credential stores, authentication material, private key files, and broker staging/history locations where relevant to the selected root. Such lists are defense in depth: any file can contain a secret, and a renamed secret can bypass a filename list. Do not claim automatic secret detection or use exclusions instead of authorization.

Do not automatically capture file bytes, diffs, hashes, secret-bearing paths, or edit payloads in HISTORY, diagnostic counters, panic reports, raw-frame logs, or support bundles. Even directory history can reveal sensitive names and requires explicit bounded metadata-retention policy. Content hashes can disclose known-secret matches and are sensitive too. The existing in-memory telemetry retention interval is not consent to retain filesystem content.

Temporary upload files are a new disk-retention surface. Bound their aggregate size and age, keep them private, and clean only artifacts proven owned by the session. Do not create persistent backup copies by default. State that cleanup and secure erasure cannot be guaranteed after crashes, storage snapshots, forced termination, or SSD behavior. Do not promise that Go/Protobuf copies securely erase bytes from memory.

A coherent agent workflow is:

1. Diagnose with typed telemetry and capability/coverage evidence.
2. Inspect only a permitted root, listing the relevant directory and reading bounded ranges of explicitly selected files.
3. Build a proposed change against the inspected object and content revision; present the intended diff to the authorized user/client without retaining it in broker history.
4. Authorize the exact scoped edit under server policy. Content returned by the host cannot approve itself.
5. Apply the conditional staged replacement using the backend's advertised concurrency/atomicity contract.
6. Verify new revision/content as permitted, then recheck the relevant typed telemetry. A successful file write alone does not prove the system problem is fixed.

Arbitrary investigation or remediation commands are not part of this filesystem proposal. Choosing a separately authorized SSH execution plane versus typed broker actions needs its own policy and lifecycle review. Reading a shell script or changing a configuration file must never automatically execute it, restart a service, or invoke a package manager.

## Minimum decisions before freezing current contracts

These are architecture/compatibility constraints to settle now, not a request to implement speculative filesystem interfaces during core hardening.

1. **Scope the extension promise.** Document that `Probe.Collect` is a bounded telemetry snapshot contract. It is not a paged native iterator, arbitrary byte stream, or general file/action API. Leave new handler design until the first accepted filesystem slice supplies real requirements; do not add unused interfaces now.
2. **Keep policy fail-closed.** A descriptor saying read-only or default-disabled is not authorization. Future roots, content reads, and edits need server-owned scope and independent policy. Unsupported domain selectors must not be ignored into broader collection. Do not generalize `AllowProcessControl` into a master mutation switch.
3. **Keep delivery cardinality explicit.** Preserve current unary GET/EXECUTE and response-only DATA/credit rules. A future streaming operation must be explicitly recognized by both SDK and server; new frame/client-streaming semantics require wire negotiation. Scope a v1 freeze to the present contract instead of promising all filesystem transfers are additive.
4. **Keep transfer bytes outside telemetry retention.** Record the requirement for nonretained byte delivery and policy-aware metadata history. The current always-snapshot/journal path is not the future content path. Do not introduce a generic `bytes` record that every probe can populate.
5. **Preserve scope in identity, sharing, and coverage.** Directory scope/policy epoch and path-entry identity must not be collapsed into a native inode, filesystem mount, or global stream. Future canonical sharing and cursors must include authorization, root, and field sensitivity. Existing partial/gap/resync concepts remain necessary but do not create a filesystem snapshot barrier.
6. **Reserve compatibility, not fake support.** Keep typed-domain evolution and structured conflict details possible through explicit probe/API negotiation. Unknown required operations or payloads must fail closed. Do not allocate field numbers, register unavailable filesystem descriptors, or weaken old validation to make a hypothetical adapter appear supported.
7. **Gate native security on evidence.** Revisit the documented Go patch level before introducing `os.Root`, retain handle/cancellation/resource bounds, and require native proof for each advertised OS/filesystem/atomicity mode. Toolchain presence, a capability string, and a successful cross-build do not satisfy this gate.

The existing telemetry transport need not be redesigned now. The real incompatibilities are the snapshot-only collection model, process-specific action policy, unary/bidirectional stream rules, and automatic metadata/content lifetime assumptions. Document those limits and finish current acceptance first. Implement the smallest real filesystem slice only in a separately approved feature milestone.

## Future acceptance and security tests

The following are required evidence for that future milestone, not completed checks. Read-only acceptance and optional-edit acceptance are separate gates.

| Area | Required functional and adversarial evidence |
| --- | --- |
| Default authority | With no filesystem grant, root discovery, metadata, content, watch, and edit requests fail closed. A path in an existing telemetry selector cannot read a file. An edit grant cannot be obtained through a read request, capability query, process flag, or forged plan reference. |
| Root setup and traversal | Exercise `..`, absolute names, separator variants, encoding tricks, repeated URI decoding, symlink loops, ancestor replacement/rename, out-of-root links, trailing-slash symlinks, bind mounts, and root revocation during work. Race lookup/read/staging/commit/cleanup against native substitutions. Verify no out-of-root open, write, metadata change, or unsafe cleanup. |
| Windows namespace/reparse attacks | Test drive-relative names, UNC/device/extended prefixes, reserved names including extensions, ADS, trailing dots/spaces, case-sensitive directories, 8.3 aliases, junctions to absent/out-of-root targets, mounted folders, and unsupported reparse tags. Exercise the cited final-junction regression on the actual patched build. |
| Native names and identities | Preserve distinct invalid-UTF-8 POSIX names and supported Windows native names without display-roundtrip collisions. Exercise case/Unicode variants, hard links, rename/replace, file-ID/inode reuse, deletion while a handle is open, and restart/gap resets. Never authorize by display string or inode alone. |
| Bounded browsing | Test empty, unreadable, disappearing, deep, and million-entry directories. Prove first-page work avoids whole-directory materialization in live mode. Test byte/count limits, oversized single entries, iterator quotas/expiry, cross-query and cross-principal cursors, churn between pages, and explicit incomplete coverage. |
| Content and large files | Read binary, empty, sparse, and files above 4 GiB using ranges. Test offset overflow, native signed conversion, short reads, EOF, concurrent in-place writes, path replacement, resume revision mismatch, and cancelled/slow reads. FIFO/device/socket/pseudo-file substitutions must not hang unbounded workers or cause unauthorized side effects. |
| Watch reconciliation | Mutate before/during/after initial enumeration; create populated subdirectories; move trees in/out; replace files atomically; mutate via external hard links; rename/delete/unmount watched roots. Force native overflow, application queue overflow, watch/FD exhaustion, and loss with unknown counts. Require explicit invalidation/resync and eventual correct state within declared source coverage, never fabricated deletes after partial scans. |
| Sharing and lifecycle | Compare compatible and incompatible fields, root grants, exclusions, recursion, and policy epochs. Ensure no union-view leak. One slow subscriber cannot stall control or other subscribers. Last-subscriber removal, cancellation, disconnect, expiry, and broker shutdown release owned native resources and staging quota. Test blocked network-filesystem calls with finite worker admission and honest cancellation limits. |
| Editor adapter | Verify URI hierarchy, case policy, symlink mapping, creation/change-time distinction, same-size/mtime-preserving replacements, correct size, safe name display, error mapping, read-only behavior, exclusions, dispose, and whole-array size-limit failure. No truncated success and no claim of full Remote-SSH compatibility. |
| Edit conflicts | Modify content without changing length and restore timestamps; replace target identity; change parent/links/policy; submit mismatched content digest/size. Require structured stale/conflict results and unchanged target for rejected preconditions. Separately stress uncooperative writers; never advertise strong no-lost-update semantics if the backend only performs check-then-rename. |
| Edit integrity and durability | Inject disk-full, quota, write, sync, close, rename, ownership/ACL preservation, and Windows sharing/partial-replace failures. Kill before/after each commit phase. Prove the precise advertised old-or-new visibility and durability outcomes on tested filesystems. No remove-first, truncate, cross-volume copy, silent ownership/ACL changes, or false “not applied” after commit. |
| Secret retention | Seed unique credential markers in paths, contents, staged writes, and conflicts. Inspect permitted histories, diagnostics, logs, support output, and abandoned artifacts for unintended retention. Verify grants/exclusions independently for list/stat/read/watch/edit and that receipts never echo payloads. |
| Protocol compatibility | Old clients/servers reject required new operations safely. Unknown typed selectors never trigger broad fallback. Exercise chunk/frame/window boundaries, upload quota, cancellation while credit-stalled, terminal errors, and lost commit receipts. Required conflict/coverage details cannot disappear into successful generic batches. |

Run Linux reference tests on real amd64 and arm64 systems and representative local filesystems, with explicit restricted-user tests. Bind-mount adversarial tests may require a separately authorized privileged harness; skipping them is not passing coverage. Test Darwin on case-sensitive and case-insensitive APFS, including actual selected watcher lifecycle and privacy/permission failures. Test Windows on native NTFS and any other advertised filesystems, with real ACLs, sharing modes, reparse points, and OpenSSH deployment. Test remote filesystems separately; local filesystem success is not network-filesystem support. Cross-compilation and synthetic decoder fixtures supplement, but do not replace, runtime evidence.

## Future performance measurements and release criteria

Publish actual methodology and results in the performance/evidence ledger when the feature exists. No throughput, latency, or memory improvement is claimed by this investigation.

Measure cold and warm first-page latency, full-enumeration work, metadata calls, CPU, allocations, peak/live RSS, file descriptors/handles, native watch count, retained baseline/journal bytes, and encoded bytes. Use small directories, 1,000/65,536/1,000,000-entry wide directories, deep trees, long/non-ASCII names, permission failures, and high churn. Report local transport and SSH separately, with representative LAN and higher-RTT links.

For content, compare range reads and sequential streams on empty, small, large, and sparse files; record throughput, time to first byte, allocation/copy cost, and concurrent control/watch latency under backpressure. Include interrupted reads and remote filesystem stalls. Compare SFTP using matched chunk sizes, outstanding-byte budgets, and pipelining; do not benchmark a serial SFTP client against a pipelined broker and attribute the difference to protocol format.

For watches, measure idle CPU and reconciliation I/O, event-to-visible-state latency distributions, native quota consumption, burst recovery, and source/subscriber loss. Add subscribers to the same directory and verify native work is shared rather than multiplied. Contrast inotify, kqueue, accepted FSEvents if any, native Windows subtree support if exposed, and declared polling modes. Measure write staging/hash/sync costs independently from browsing.

Release acceptance requires:

- Retained content memory scales with admitted handles, chunks, and bounded queues, not file size. Wide live paging does not first allocate the whole directory.
- Native and application memory/handle/staging bounds hold under slow consumers, quota exhaustion, churn, malformed input, and cancellation. Source limits degrade explicitly without automatic system reconfiguration.
- Compatible subscribers share collection; unauthorized scopes do not share results. Idle watches do no hidden whole-tree polling unless the advertised policy explicitly requires reconciliation.
- File reads and large responses do not starve existing cancellation, heartbeat, or credit traffic. Physical transport stalls retain the existing bounded connection-close behavior.
- All advertised identity, consistency, atomicity, durability, and platform claims match observed tests. Failed or unrun platform/security cases remain unsupported or explicitly limited, not hidden behind successful builds.

This feature should enter implementation with those measurable contracts, after core hardening, rather than expanding the present release through untested scaffolding.

## Primary sources

[^vscode-api]: Microsoft, [VS Code API: FileSystemProvider, FileStat, FileSystemError, and provider registration](https://code.visualstudio.com/api/references/vscode-api#FileSystemProvider). Public whole-file/directory shapes, symlink behavior, watch/dispose/exclusion rules, timestamps, error factories, and registration options.
[^vscode-files]: Microsoft upstream source, [filesystem service/provider capabilities and etag implementation](https://github.com/microsoft/vscode/blob/main/src/vs/platform/files/common/files.ts). Internal capability distinctions and streaming/open/read/write/close interfaces; not a public compatibility commitment.
[^vscode-ssh]: Microsoft, [Remote Development using SSH](https://code.visualstudio.com/docs/remote/ssh). Remote VS Code Server installation and host-side commands/extensions.
[^sftp-draft]: Ylonen and Lehtinen, [SSH File Transfer Protocol, draft-ietf-secsh-filexfer-02](https://www.openssh.org/txt/draft-ietf-secsh-filexfer-02.txt), especially sections 3, 6.1, 6.2, 6.4, 6.7, and 7. This is the historical version-3 Internet-Draft implemented by OpenSSH, not an IETF Standards Track RFC.
[^openssh-protocol]: OpenSSH upstream, [PROTOCOL, SFTP protocol changes](https://github.com/openssh/openssh-portable/blob/master/PROTOCOL). Version-3 implementation and negotiated extension versions, POSIX rename, fsync, and server limits.
[^sftp-server]: OpenBSD/OpenSSH, [sftp-server(8)](https://man.openbsd.org/sftp-server). Read-only/request policy, starting directory, subsystem behavior, and distinct chroot configuration.
[^go-root-blog]: Go project, [Traversal-resistant file APIs](https://go.dev/blog/osroot). Root design, platform behavior, symlink and directory-rename TOCTOU, lexical validation, and mount caveats.
[^go-os]: Go standard library, [os.Root](https://go.dev/pkg/os#Root), [os.Rename](https://go.dev/pkg/os#Rename), and [File.ReadDir](https://go.dev/pkg/os#File.ReadDir). Current API documentation; confirm behavior against the toolchain chosen for implementation.
[^go-unix-advisory]: Go vulnerability database, [GO-2026-4970](https://vuln.go.dev/ID/GO-2026-4970.json). Unix `os.Root` escape through a final symlink plus trailing slash; fixed in the Go 1.26 line at 1.26.5.
[^go-windows-advisory]: Go vulnerability database, [GO-2026-6604](https://vuln.go.dev/ID/GO-2026-6604.json). Windows final-junction `Root.Mkdir`/`MkdirAll` escape; fixed in the Go 1.26 line at 1.26.9.
[^openat2]: Linux man-pages project, [openat2(2)](https://man7.org/linux/man-pages/man2/openat2.2.html). Anchored resolution, explicit magic-link/symlink restrictions, mount-crossing restrictions, and native error behavior.
[^inode]: Linux man-pages project, [inode(7)](https://man7.org/linux/man-pages/man7/inode.7.html). Device/inode scope, hard links, source timestamps, file kinds, and sparse-file sizes.
[^inotify]: Linux man-pages project, [inotify(7)](https://man7.org/linux/man-pages/man7/inotify.7.html). Nonrecursive watches, kernel limits, coalescing, overflow, rename races, filesystem/mmap/hard-link/mount blind spots, and reconciliation.
[^fsnotify]: fsnotify maintainers, [upstream README and backend support](https://github.com/fsnotify/fsnotify). Current supported backends, nonrecursive common API, resource limits, and parent-directory guidance for atomic replacement.
[^apple-kqueue]: Apple, [Kernel Queues: An Alternative to File System Events](https://developer.apple.com/library/archive/documentation/Darwin/Conceptual/FSEvents_ProgGuide/KernelQueues/KernelQueues.html). Descriptor ownership and large-hierarchy tradeoffs.
[^apple-kqueue-man]: Apple, [kqueue(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/kqueue.2.html). Aggregation and vnode event conditions. Archived platform documentation; validate the selected runtime backend.
[^apple-fsevents]: Apple, [Using the File System Events API](https://developer.apple.com/library/archive/documentation/Darwin/Conceptual/FSEvents_ProgGuide/UsingtheFSEventsFramework/UsingtheFSEventsFramework.html). Coalescing/drop/root-change flags, stream IDs/volume identity, snapshot reconciliation, framework/run-loop ownership, and cleanup. Archived guide; it does not establish current Go binding availability.
[^windows-watch]: Microsoft, [ReadDirectoryChangesW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-readdirectorychangesw). Recursive mode, handle rights, fixed native buffer, overflow recovery, network size bound, and supported/unsupported native cases.
[^windows-names]: Microsoft, [Naming Files, Paths, and Namespaces](https://learn.microsoft.com/en-us/windows/win32/fileio/naming-a-file). Native path namespaces, aliases, case behavior, reserved names, and path limitations.
[^windows-streams]: Microsoft, [File Streams](https://learn.microsoft.com/en-us/windows/win32/fileio/file-streams). Alternate-stream syntax and per-stream sharing/delete restrictions.
[^windows-reparse]: Microsoft, [Reparse Points and File Operations](https://learn.microsoft.com/en-us/windows/win32/fileio/reparse-points-and-file-operations). Filter-defined reparse behavior and opening reparse objects.
[^windows-links]: Microsoft, [Hard Links and Junctions](https://learn.microsoft.com/en-us/windows/win32/fileio/hard-links-and-junctions). Multiple names for one file and junctions across local volumes.
[^windows-file-id]: Microsoft, [BY_HANDLE_FILE_INFORMATION](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/ns-fileapi-by_handle_file_information). Native identity scope, reuse/change caveats, ReFS width, and filesystem-dependent timestamps.
[^windows-file-id-128]: Microsoft, [FILE_ID_INFO](https://learn.microsoft.com/en-us/windows/win32/api/winbase/ns-winbase-file_id_info). Volume serial and 128-bit file identity for handle comparison.
[^rename]: Linux man-pages project, [rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html). Atomic destination replacement, open-handle/hard-link behavior, filesystem boundaries, and native no-replace support.
[^fsync]: Linux man-pages project, [fsync(2)](https://man7.org/linux/man-pages/man2/fsync.2.html). Data/metadata flushing, explicit directory sync, and delayed writeback failures.
[^apple-fcntl]: Apple, [fcntl(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/fcntl.2.html). `F_FULLFSYNC`, device caveats, and advisory locking. Archived documentation does not prove current APFS durability.
[^windows-replace]: Microsoft, [ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew). Same-volume replacement, attribute/ACL/stream handling, sharing/access rights, resulting identity, unsupported write-through flag, and partial-failure states.
[^windows-flush]: Microsoft, [FlushFileBuffers](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-flushfilebuffers). Writable-handle flush, caching costs, and distinct privileged volume flush.
