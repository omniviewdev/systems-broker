# Filesystem convergence, lazy browsing, and conditional edits

Status: rooted reads, shared SDK directory/name-index/preview owners, separately granted native invalidation, and explicit bounded names/types reconciliation are delivered. [Implementation progress](../implementation-progress.md) and the [observation contract](../filesystem-observation.md) record exact scope and acceptance. Metadata history, selected content streams and edits remain proposed. Ownership follows [Native server-management architecture](../server-management-architecture.md).

The original planning baseline was `73bb8dc57233fa9911252942aeff5bc6414cd0b8`. Current contracts and the ledger take precedence over proposal labels below. Delivered observation selects one exact directory, two sources and depth 32. Version 1 is enumeration-free; explicit version 2 reconciles bounded names/types with held-parent absence proofs. Membership mutation, recursive/file watches, history and edits are not advertised.

## 1. Decision

Build three independently shippable layers:

1. Reuse current root-scoped pages, metadata, and bounded ranges for an IDE/Yazi-style browser. Expand directories lazily. Keep native order and request previews explicitly.
2. Add separately granted metadata observation for selected directories. Native notifications invalidate bounded views; reconciliation restores declared state coverage. Events are not a mutation audit.
3. Add independently authorized replacement of one existing regular file through bounded staging. State target/content preconditions, concurrency limits, publication semantics, metadata policy, and achieved durability separately.

Broker owns native evidence, held-root containment, policy checks, native permissions, watch admission, reconciliation, staging, and truthful operation outcomes. SDK owns ordered draining, page/cursor ownership, bounded reconstruction, and reusable consumer helpers. Console and IDE own navigation, local preferences, previews, drafts, confirmations, and presentation. Agents consume the same SDK contracts. Durable desired configuration, approvals, fleet rollout, and retained incident/audit history remain outside the transient Broker.

Do not add a recursive tree snapshot, a frontend filesystem collector, an arbitrary parser, an execution fallback, or an unrestricted file-manager API. Reading a file does not authorize editing it. Saving configuration does not authorize validation execution, service reload, package changes, or storage administration.

## 2. Current implementation: preserve, do not re-propose

The current [filesystem contract](../filesystem.md), [schema](../../api/proto/broker/v1/filesystem.proto), [SDK](../../pkg/client/filesystem.go), and [native interface](../../internal/filesystem/native.go) establish the following baseline.

| Existing surface | Actual contract | Consequence for this plan |
| --- | --- | --- |
| `filesystem.RootGrant` | `ID`, broker-native startup `Path`, independent `ReadContent` and default-off `ObserveMetadata`. At most eight roots. No Broker or SDK default roots. | Existing reads do not acquire observation, edit or retention authority; reconciliation additionally needs explicit mode selection and finite admission. |
| `FilesystemRootRef` | Opaque root ID and broker-session generation. Discovery does not return the configured absolute path. | Keep session identity separate from watch generations, directory epochs, and edit attempts. |
| `FilesystemPath` / `FilesystemTarget` | Exact relative components and explicit POSIX-byte or Windows-UTF16LE encoding. Empty components select the granted root. | Display names, URIs, normalized strings, and absolute paths never become lookup authority. |
| `FilesystemEntry` | Exact native name, escaped display name, native type, metadata presence/status, and `accessible_name`. | An enumerated but prohibited native name remains visible. A failed stat is not an empty directory. |
| `FilesystemMetadata` | Optional size, POSIX mode/UID/GID/link count and native timestamps; opaque identity and metadata revision. | No current ACL, complete access explanation, content digest, or edit CAS is implied. |
| `FilesystemRoots/Stat/List/Read/Close` | Dedicated unary `OPERATION_FILESYSTEM`; one typed result outside telemetry records/history. | Do not change existing cardinality or route content through `client.View` or ordinary telemetry HISTORY. |
| Directory cursor | Live native iterator; rotating, consumed token; same root, generation, path, limit, and metadata choice. | Retain native order, explicit EOF, expiry/replay errors, and held-directory lifetime. Do not implement offset-based random paging by reopening a path. |
| Range read | One verified held regular-file handle for that call, bounded allocation, optional metadata-revision check, before/after evidence. | Multiple current range calls do not share a handle or establish immutable content. `source_changed=false` is not proof of unchanged bytes. |

Current source limits are concrete, not tuning suggestions:

- Roots: eight; decoded launch policy: 12 KiB; encoded launch argument: 16 KiB; configured root path: 4,096 bytes.
- Native request paths: at most 64 components, 1,024 bytes per component, and 16 KiB total. Native filesystems may impose smaller limits.
- Directory pages: default 128 entries, maximum 1,024; native batches: at most 32 entries. Encoded filesystem results: at most 64 KiB, further reduced by transport budget.
- File ranges: at most 64 KiB before encoded metadata/envelope deductions. Positive lengths and checked signed-native offsets are required.
- Cursors: default 32, hard maximum 64; default idle expiry 30 seconds, maximum five minutes.
- Native workers: four. Existing descriptor reservations charge two per root, two per cursor, and six per running native worker. Cancellation does not release charges before actual completion.

These limits come from [policy](../../pkg/filesystem/policy.go), [limits](../../internal/filesystem/limits.go), [validation](../../internal/filesystem/validation.go), [request preparation](../../internal/filesystem/requests.go), [cursors](../../internal/filesystem/cursors.go), [pages](../../internal/filesystem/list.go), and [ranges](../../internal/filesystem/read.go). The service snapshots request components before native work; retain that ownership rule.

`finalizeMetadata` computes a 32-byte SHA-256 digest of native metadata presence, values, timestamps, and identity. It does **not** hash file content. Linux identity currently preserves device/inode evidence. Darwin preserves device/inode/generation evidence. Windows preserves the full volume serial and 128-bit file ID when available; there is no truncated-ID fallback. None is an eternal lifetime identifier or authorization token. [B-META] [B-LINUX] [B-DARWIN] [B-WINDOWS]

Native Linux arm64 and Darwin arm64 read-only execution has recorded acceptance. Windows filesystem support remains explicitly experimental with cross-build/tagged-lint evidence, not native acceptance. Intel Darwin and unexecuted architectures do not gain acceptance from shared code. Previously fixed directory-type, NT root-reopening, and Darwin libc-symbol issues are delivered fixes, not proposed work here.

The current Console already uses 128-entry pages, four retained pages, at most 512 retained rows and 1 MiB of row-accounted retention. It keeps 64 navigation targets without pages/cursors/content, and requests explicit 32 KiB previews. Filtering applies to loaded names. Selection may request stat; selection and resize do not authorize content reads. Its cursor owner disposes abandoned rotations using the live session context. Preserve these features rather than replacing them with a whole-tree model. [C-FILES]

Console-only `--local` policy grants Home content access and a separate working-directory root when needed outside Home. Explicit roots replace that convenience policy. Remote profiles and SDK/Broker defaults remain deny-by-default. No local default gains watch or write authority automatically. [C-LOCAL]

### Root browsing is not host storage topology

`host.filesystems` reports mounted-filesystem capacity. `host.disks` and future mount/device/quota providers describe host storage objects. A filesystem browsing root is an authority boundary around a held directory, not a discovered mount or an entire volume.

Future file → mount → filesystem → block-device relations need native mount/volume identity, namespace, observation interval, and provenance. A path prefix, `st_dev`, mount label, or matching device name does not establish that graph. Linux bind mounts can share device identity while crossing a policy boundary. A browsing grant does not authorize mount enumeration in another namespace, network-share discovery, mounting, formatting, quota changes, recursive space attribution, or cleanup.

## 3. Identity, path, and authority invariants

### 3.1 Preserve native names and held objects

Keep raw POSIX bytes and UTF-16LE code units end to end. Do not normalize Unicode, globally lowercase lookup keys, repeatedly URI-decode, replace invalid UTF-8, or construct native paths from escaped display text. Case folding for a loaded-name search remains presentation-only. Unknown types remain unknown until requested inspection resolves them.

A tree node identifies a name binding: root reference, parent observation identity, and exact native child name. Distinct hard links remain distinct nodes. Native object identity is separate relationship evidence. Revision evidence describes a particular observation and its strength. Directory view epochs describe cached membership, not every child's content revision.

Retain the current no-follow policy for symbolic links and all unsupported Windows reparse traversal. Metadata describes the link/reparse object. This plan does not add link-target content access. Reject dot/dotdot, separators, NUL, Windows device/namespace aliases, alternate streams, and prohibited trailing-dot/space forms as the current validator does. Never discard prohibited names from enumeration silently.

All lookup, watch attachment, read, stage, publish, and cleanup operations must use held root/parent/object handles or a separately proven equivalent. Never validate a path and later reopen an assembled absolute name. A watch wrapper's `Add(path)` is not a containment primitive. An entry token, watch reference, stage reference, or operation receipt is not bearer authority.

Root authority follows the configured held root object across an allowed root rename. Existing cursors continue their opened directory; they never switch to a replacement at the original name. A proposed named watch view suspends on a selected child directory's move or ambiguous attachment. It requires fresh rooted resolution before publishing a new root-relative association. It must not follow a moved-out subtree merely because its native watch remains active. A native-verified in-root move can be a hint, not an automatic transfer of authority.

### 3.2 Preserve actual mount and namespace policy

Current grants authorize contained names and may encounter mounted data. They do not promise `NO_XDEV`, absence of bind mounts, or content provenance. Hard links can expose the same object through names outside the root. Trusted network/FUSE providers can block and have native effects. No root grant creates an OS sandbox against the kernel, privileged mount manipulation, or a hostile filesystem implementation.

Proposed capability fields must describe this existing mode honestly. A new strict no-mount-crossing policy is optional and separately negotiated. Linux `openat2` resolution flags can support a stricter mode on a detected kernel/filesystem; `RESOLVE_NO_XDEV` also rejects bind mounts. The syscall dates from Linux 5.6, but a version string alone is insufficient proof. Do not emulate this guarantee on Darwin or Windows with device comparisons or path cleaning. Fail `unsupported` when a caller requires an unavailable restriction. [OPENAT2]

The initial watch/edit implementation stays in the Broker's native namespace/security context. It adds no arbitrary `setns`, namespace path, silo traversal, or container filesystem escape. Include that scope in provenance and sharing keys. If mount/root continuity cannot be established, mark coverage stale and require revalidation; do not claim that notifications detect every mount-over change.

### 3.3 Separate grants and consent

Extend the bounded startup policy, under explicit policy-version handling, with distinct per-root rights for metadata observation, metadata-history retention, regular-file replacement, optional create-only behavior, and optional before-image retention. Keep all new rights disabled when absent. Preserve the current read-only callers and migrate each actual caller that adopts new rights; add no legacy aliases or broad mutation switch.

Native permission, implementation support, host grant, application approval, and UI confirmation are distinct facts. Discover only authorized roots. Check authority before native lookup, again before delivery where revocation is supported, and immediately before publication. If startup policy is immutable, say so; closing the session is revocation. A future dynamic policy epoch must cancel affected watches/stages and invalidate their tokens rather than silently retarget them.

Filesystem operations consume the shared architecture's verified authorization context. They do not define a second approval service. Any required external approval must bind exact host/root, target, candidate digest, metadata/concurrency/durability policy, permitted effects, expiry, and plan digest. Broker enforces its independent root/action grant even after valid approval. An agent-authored `approved=true`, an editor's overwrite flag, or remote file text never grants authority.

## 4. Proposed typed contracts

Keep the current five unary read operations unchanged. Add dedicated, recognized filesystem operations rather than repurposing telemetry filters or making existing unary calls stream unexpectedly.

| Proposed contract | Required fields and semantics |
| --- | --- |
| `FilesystemCapabilities` | Backend/source/version, root/policy scope, native encoding/case behavior, supported versus granted operations, watch modes, exact coverage/blind spots, identity/revision strength, limits, edit concurrency, atomicity, durability, metadata support, and native-acceptance status/reason. |
| `DirectoryRef` | Existing root reference and exact path, observed native directory identity, observation lifetime, and optional authorization-bound opaque attachment reference. No absolute path. |
| `FilesystemObserveStart` | One root/policy scope; at most 32 exact directory selections; projection; explicit observation mode; finite scan/reconcile/retention budgets; optional source-qualified resume token. Initial default is invalidation-only, nonrecursive, without a full-directory baseline. |
| `FilesystemObserveUpdate` | Owned subscription reference, expected membership epoch, and bounded explicit additions/removals. Serialize membership changes through one source owner. New directories attach independently; unchanged directories retain compatible shared work. No client DATA frames. |
| `FilesystemObservation` | Broker instance, source generation, canonical scope/query digest, membership epoch, ordered sequence, collection/ingestion interval, native coverage, and one typed payload described below. |
| `FilesystemMetadataHistory` | Same authorization/query/source identity, bounded after-sequence/time window, result byte/count limits, and explicit retained range. Replay metadata only, never native audit or content history. |
| `FilesystemReadStream` | Exact target; expected identity/metadata evidence where supplied; signed-safe offset; maximum total bytes; chunk bound; one held regular-file handle; explicit EOF, bound-reached, source-change, and termination evidence. Optional, not required for initial browsing. |
| `FilesystemInspectContent` | Separately granted bounded content observation/digest over one held regular file, with algorithm, byte count, metadata interval, identity, and consistency strength. A digest of mutable bytes is evidence, not a native CAS token. |
| `FilesystemEditPlan` | Exact existing regular-file target and parent identity; inspected object/content evidence; candidate length/digest; metadata policy; required concurrency/publication/durability; backup policy; authorization reference; expiry and finite budgets. |
| `FilesystemStageBegin/Chunk/Seal` | Owned stage reference, immutable plan digest, sequential offset, bounded raw bytes, expected total length/digest, actual accepted offset, and sealed-candidate evidence. Seal forbids further chunks. |
| `FilesystemEditCommit/Abort/Status` | Exact owned plan/stage/attempt reference. Commit is submitted at most once per admitted attempt. Abort means cleanup of unpublished owned work, not undo. Status returns bounded session-local evidence or an explicit expired/unknown result. |
| `FilesystemEditReceipt` | Admission/submission/publication/effect states, resulting native identity/revision when observed, achieved durability, metadata outcome, backup reference/expiry when authorized, native safe failure, verification evidence, and remaining uncertainty. |

Observation payloads are a closed typed union:

- `Ready`: attached directories, source/membership epochs, effective mode, actual limits, and initial freshness/coverage.
- `SnapshotStart/Entries/SnapshotEnd`: only for an explicitly admitted bounded reconciled-directory baseline. Start/end bracket one enumeration interval; they do not assert an atomic OS snapshot.
- `EntryUpsert` and `EntryRemoved`: reconciled native observations, with exact names, identity/revision evidence when available, and a deletion proof origin. A mere missed row in a partial enumeration cannot generate removal.
- `NamesDirty` or `DirectoryDirty`: bounded invalidation hints; they do not assert which write occurred or how many changes occurred.
- `ScopeChanged`: ordered membership change with a new epoch and coverage for added directories.
- `Gap`: source, delivery, journal-expiry, policy, attachment, mount, or reconciliation loss; count known/unknown; affected scope; last valid sequence; required recovery.
- `CoverageChanged`: denied, unsupported, stale, partial, polling, limit-reached, or unavailable state without inventing an empty directory.

A native rename cookie or reliable native pairing can be an optional move hint. Never infer continuity from a matching inode/file ID after loss. No cross-source total sequence, writer attribution, or complete event count is promised.

Use existing safe status codes where applicable, with proposed typed filesystem details for `revision_conflict`, `target_replaced`, `candidate_changed`, `already_exists`, `wrong_type`, `policy_denied`, `permission_denied`, `quota_exhausted`, `scope_limit_reached`, `resync_required`, `unsupported_guarantee`, `durability_not_established`, and `outcome_unknown`. Clients must not parse prose to classify conflicts. Denials must not disclose an unauthorized target's existence, path, revision, digest, or content.

### Wire compatibility

`OPERATION_FILESYSTEM` remains unary. Proposed observation, metadata-history, and optional read-stream operations need distinct recognized operation/cardinality handling in protocol, runtime, and SDK. Existing v1 RESPONSE/DATA/END framing can carry server streams after both peers explicitly negotiate the domain feature. New frame types, client streaming, or flag semantics require a new wire version.

Staging can use one bounded unary REQUEST per chunk. Do not send client DATA on a v1 operation, encode bytes in a telemetry record, overload WATCH to upload, or treat an old peer's discarded fields as successful negotiation. Unknown required operations/selectors must fail closed before native work. Retain separate policy, descriptor, API, wire, source, and broker-instance versions. [B-PROTOCOL]

The v1 limits remain: eight outstanding payload frames per stream and byte credit independently; eight incoming/outgoing queued batches; 32 active streams/handlers; 8 MiB connection pending accounting with a 64 KiB control reserve. Default initial response credit is 1 MiB; configured maximum is 8 MiB. Default maximum remaining frame length is 1 MiB, hard maximum 8 MiB, including its six-byte stream/type/flag portion. A batch must fit negotiated payload, initial credit, and pending-data admission. Default reservations permit seven small-request, unconsumed 1 MiB-window operations, not eight. Filesystem feature limits are further ceilings, never a reason to raise transport bounds.

## 5. Lazy browsing and preview behavior

### 5.1 Directory work follows expansion, not root size

On connection, discover grants only. On directory expansion, request one current native-order page with metadata omitted unless explicitly needed. Return that page before requesting later pages. Opening one directory must not enumerate sibling subtrees, hash content, resolve owners, inspect link targets, sort all names, or build an ownership index.

Keep separate presentation states for unexpanded, loading, partially loaded, EOF-observed, stale, denied, and unavailable. EOF means the live iterator reached its end. Concurrent mutation can still produce missing/repeated observations. An incomplete or evicted client page window is not the complete directory.

Filtering and optional sorting act on loaded rows unless the caller explicitly invokes a future bounded search/index operation. Label this distinction. Native-order pagination remains the server default. No stable random page number, global lexicographic order, or seek-to-name is invented. After invalidation, close an owned continuation and restart explicitly; do not silently rewind it. An independently authorized exact stat can preserve a selected item while reloading, but it does not locate that item in the new iterator.

SDK may retain a small adjacent-page prefetch and bounded expanded-directory cache. It must not prefetch indefinitely because a filter found no loaded match. Every cursor has one owner. Abandoned page rotations must consume/dispose the returned continuation before releasing admission. GUI view/session/request epochs reject late results. A new selection never borrows the previous target's cursor or preview ownership.

### 5.2 Metadata and content remain separate

Selected-item stat can fill a details panel. Preview is an explicit user action by default. An IDE may offer an opt-in automatic preview preference for an already content-authorized root, with debouncing, one in-flight selected read, and a finite range budget. That preference grants no new host authority and does not apply to agents automatically.

Retain raw binary bytes; decoding, text/hex mode, line wrapping, and syntax coloring belong to consumers. Bound decoder expansion and rendered lines separately. Do not execute preview helpers, archive extractors, image converters, shell plugins, MIME handlers, or arbitrary file parsers. Treat filenames and file contents as inert untrusted evidence, including terminal escapes and agent instructions.

Current ranges suffice for ordinary previews. A future read stream helps larger explicit transfers by holding one verified native file and avoiding reopen-per-chunk work. It does not become log tailing or an immutable snapshot. A hard file-size limit must not prevent a small range from a large sparse file. Conversely, an editor's whole-document API needs its own explicit size limit; never return truncated success to satisfy it.

Preserve birth, status-change, and modification timestamps separately. POSIX ctime is not creation time. A size/mtime etag is only an optimization, not content integrity. A public VS Code `FileSystemProvider` may require full directory arrays or whole-file buffers; the adapter must refuse oversized whole-object calls truthfully and expose a paged/range-native workspace surface for large data. It must not force Broker to materialize a directory or tree. [VSCODE]

## 6. Root-scoped watches and reconciliation

### 6.1 Default mode: invalidation without enumeration

An admitted invalidation-only watch attaches to selected held directories, drains native input, and emits `Ready` without scanning their complete membership. The consumer then requests ordinary lazy pages. Add optional negotiated directory/observation evidence to pages when the caller binds them to a watch. This evidence must not change existing cursor order, lifetime, or EOF meaning.

A page carries its observed directory identity, watch/source epoch where requested, enumeration interval, and whether known invalidation overlapped it. The SDK cannot declare a page permanently fresh merely because no event was received before RESPONSE. Native delivery can lag and has blind spots. It applies later invalidation and revalidates before sensitive operations.

Watch only expanded/visible directories and selected open files initially. Collapsing a subtree releases its references. Watching a root does not imply recursive directory registration. Parent watches detect replace-by-rename; watching only an old file object misses the new name binding. A directory-only backend may not detect every in-place child-content write. It must advertise that distinction and optionally watch selected file handles under a separate bounded file-watch allowance.

### 6.2 Optional bounded reconciled directory mode

Delivered scope: contract version 2, names/types projection, held-leaf enumeration and typed per-name no-follow `ENOENT` evidence; SDK atomically reconstructs committed intervals. Source and SDK share state/capacity charges. Two finite passes share the entire cycle budget; fixed native-hint coalescing is not filesystem polling. Bounds terminate with `RESOURCE_EXHAUSTED`; continuity/churn loss remains `RESYNC_REQUIRED`. There is no fallback or in-stream recovery. See the [exact delivered contract](../filesystem-observation.md#explicit-bounded-reconciliation); additional modes and policies below remain proposals.


A caller may explicitly request a retained baseline for a small immediate directory. Reserve its count, memory, native-call, and elapsed-work budget before starting. Attach/drain native notifications first, enumerate with current bounded native batches, then reconcile dirty names/directories. Start/end markers describe the observed interval and coverage.

Use a finite dirty set and bounded retries. Sustained churn can prevent a synchronized baseline. Return `partial/unsynchronized` or `scope_limit_reached`, not an endless startup loop or an incomplete success snapshot. A caller may explicitly permit fallback to invalidation-only; otherwise exceeding the baseline budget fails that requested mode. Do not silently change consistency semantics.

A completed pass is not a native filesystem transaction barrier. Notifications can arrive late or coalesce. State freshness as the last successful reconciliation interval and coverage, not proof that every state between events was seen.

### 6.3 Recovery after gaps

1. Emit an ordered gap or terminate the affected stream with resynchronization required. Preserve known last-valid sequence and unknown loss counts.
2. Invalidate the affected view epoch. A source overflow affects every dependent view on that source. Subscriber delivery exhaustion affects only that subscriber.
3. Stop applying old-generation deltas as current evidence. Keep old rows visibly stale if useful; do not delete unseen names.
4. Reauthorize and revalidate selected held roots/directories. A replacement pathname is not continuation of the old object.
5. Rebuild only explicitly admitted scopes. Reconcile small retained directory baselines within their budgets. For wide directories, invalidate pages and let the consumer restart native-order listing on demand.
6. Emit new baseline/coverage evidence after successful recovery. Preserve partial and denied subscopes. If the requested scope cannot fit, remain degraded rather than scheduling an implicit full-root scan.

A root-wide native gap does not authorize recursive enumeration of the root. Recovery from FSEvents `MustScanSubDirs` means all affected admitted descendants are stale; an actual recursive scan requires an explicit recursive job/grant and finite limits. A million-entry directory can remain usable through pages even when complete retained reconciliation is unavailable.

Convergence is conditional on a reachable source, an admitted scope, and a successful reconciliation interval. Native-only hints cannot establish continuous freshness for mmap writes, remote changes, unsupported providers, or mount-over blind spots. Offer explicitly selected bounded polling/on-demand reconciliation where useful. Never silently substitute polling after native denial, claim native coverage for it, or scan recursively by default. A freshness deadline that cannot be met changes coverage to stale/unknown.

### 6.4 Share work, never authority

Canonical sharing keys include authenticated host/session context, held-root generation and identity, exact native directory identity/lifetime, native namespace/security context, authorization-equivalence class, policy epoch, no-follow/mount policy, sensitivity/projection, observation mode, selected-file coverage, recursion/scan limits, exclusions, reconciliation/freshness policy, and retention class.

Two lexical paths or root IDs are not sufficient proof of equivalent authority. Native inode/file-ID reuse cannot reuse a collector after continuity is lost. A metadata-only subscriber must not receive sensitive enrichment or staged-content activity requested by another principal. If exclusions differ, do not share a union result and trust the frontend to filter it.

Reference-count compatible directory memberships. One native source may multiplex admitted directories in an authorization partition. Sharing a kernel source across partitions is optional only after proving pre-publication filtering and overflow isolation. The first implementation should prefer distinct source partitions over a clever global union.

Native callbacks/pumps record bounded dirty evidence; they do not run stat, hash files, block on a subscriber, or allocate one goroutine per event. Coalescing dirty names before publication is allowed and explicitly means invalidation, not event counting. After publication, preserve every semantic batch in order or report loss. A slow subscriber cannot force healthy subscribers to stop native draining.

### 6.5 Bounded metadata history

History is opt-in, session-local metadata retention. Bind its tokens to broker instance, source generation, root/policy scope, membership/query digest, fields, and retention authorization. Expiry, revocation, membership changes, or missing sequence ranges require resynchronization. Replaying Broker observations cannot reconstruct native events never captured.

Keep event names/paths sensitive. Content, diffs, preview bytes, stage chunks, and content digests are excluded by default. File bytes never enter ordinary telemetry history. Default disk history is zero. Durable incident recording and cross-reconnect archives belong to an explicitly consented SDK/application recorder, with schema, encryption, redaction, quotas, and retention outside this plan's transient watch service.

## 7. Platform capability matrix and native gates

The read baseline and first Linux/Darwin invalidation-only subset are implemented as documented in the current contracts. Extended watch modes, FSEvents/fanotify/Windows observation and edit rows below remain proposals. Native facility documentation alone does not establish Broker runtime support.

| Platform / native facility | Truthful coverage and version constraints | Planned use and release gate |
| --- | --- | --- |
| Linux read-only baseline | Held `openat`/`O_PATH` no-follow traversal; regular content promotion through verified procfs; ordinary-data-filesystem checks. Network/FUSE support can still block. Native arm64 evidence exists. | Reuse unchanged. Do not claim new mount confinement or zero native effects from read-only access. |
| Linux inotify | Inotify dates from 2.6.13. Directory watches are nonrecursive. Kernel/user limits bound instances, marks, and queued events. Identical unread events coalesce; rename halves can be separated/unmatched; `IN_Q_OVERFLOW` loses source-wide continuity. New/moved-in directories can change before registration. No complete mmap, remote-filesystem, outside-hard-link-path, or mount-over coverage. | First Linux backend for explicit directories. Prove attachment to the intended held object; a checked absolute pathname is insufficient. Treat ignored/unmount/identity ambiguity as invalidation. Probe actual filesystem behavior; never raise sysctls or elevate. [INOTIFY] |
| Linux fanotify | Enabled since 2.6.37 and kernel-configuration dependent. Directory-entry events/FID support arrived in 5.1; directory FID/name reporting in 5.9. Target-FID support has upstream 5.17 and documented stable backports. Unprivileged groups are limited since 5.13 and selected backports, including 5.10.220: FID-only, inode marks, no mount/filesystem marks or permission classes. File-handle support, privilege, flags, and filesystem features vary. Directory marks are not automatically recursive. Mount/filesystem marks broaden collection and still do not make a complete audit. | Not a default or prerequisite. Consider only a measured, separately authorized metadata backend after inotify. Never enable permission mediation, unlimited queues/marks, filesystem-wide collection, or file-content access to draw a tree. Close any returned FDs/pidfds and charge them. File handles and event PIDs do not grant rooted access or durable process attribution. [FANOTIFY] [FANOTIFY-INIT] |
| Darwin read-only baseline | Held no-follow parent traversal; nonblocking ordinary regular-file open plus held-handle validation. APFS does not require `nodev`. The documented hostile device-substitution residual remains. Native arm64 evidence exists; Intel native execution remains unverified. | Reuse current compatibility choice. Do not turn this plan into a new read-only acceptance waiver or promise an atomic regular-file-only open. |
| Darwin kqueue / `EVFILT_VNODE` | One opened descriptor per watched object plus event-queue ownership; aggregated vnode conditions. A directory event is not a complete child diff and does not establish all child-content changes. Per-file watches can multiply descriptors. | Initial bounded visible-directory/selected-file option, with directory reconciliation and explicit content-coverage limits. Do not open every child to emulate a recursive tree. Verify cancellation, descriptor pressure, rename/revoke behavior, and actual APFS behavior on each advertised architecture. [KQUEUE] |
| Darwin FSEvents | Hierarchy notifications coalesce. `MustScanSubDirs`, `KernelDropped`, `UserDropped`, `RootChanged`, wrapped IDs, and changed volume identity require scoped invalidation. Native event IDs are not Broker sequences. Persistent OS history is not Broker replay. Framework availability or archived guide examples do not prove a current no-cgo binding. | Optional scale backend only after dependency/build/lifecycle review. Preserve `CGO_ENABLED=0` artifacts unless a separate approved change says otherwise. Prove held-root attachment/rename handling, native-name round trips, callback ownership, stop/invalidate/release, and framework/native memory limits. If a returned path cannot preserve exact POSIX names, use it only as a dirty hint and enumerate raw names, or refuse that coverage. Do not use lossy path text for lookup. [FSEVENTS] |
| Windows read-only baseline | Handle-relative component opens; raw UTF-16LE; reparse/offline/virtual/recall restrictions; full-width identity. `FILE_OPEN_NO_RECALL` is not proof against filter I/O/blocking. | Current experimental status remains. Actual Windows read-only native proof is a prerequisite for promoting any Windows filesystem capability beyond its existing experimental declaration. |
| Windows `ReadDirectoryChangesW` | Requires `FILE_LIST_DIRECTORY`; `bWatchSubtree` supplies native subtree mode, not default product recursion. The native buffer is fixed per handle. Overflow can succeed with zero bytes; `ERROR_NOTIFY_ENUM_DIR` also requires enumeration. Network buffers above 64 KiB fail. Some redirectors/filesystems return `ERROR_INVALID_FUNCTION`; documented SMB 3/ReFS configurations can support the API. The watched directory itself is not reported by this call. | Prove NT handle-relative attachment, root/parent lifetime, raw nested UTF-16 names, aligned-buffer parsing, rearming, owned overlapped I/O, and cancellation completion before freeing buffers/handles. Native subtree mode requires an explicit scope/coverage grant. NTFS, ReFS, SMB, ACL/share modes, filters, and architecture/version claims require separate native cases. Cross-builds cannot release it. [WINDOWS-WATCH] |
| Unsupported/remote provider | Native notification semantics can differ within one OS. A readable directory need not support watching, reliable identities, atomic replacement, or requested durability. | Return unsupported/degraded coverage or explicitly selected bounded polling. No helper installation, privilege escalation, SFTP policy bypass, or shell fallback. |

Do not add fsnotify merely to imply portable semantics. Its common API is nonrecursive and does not itself supply FSEvents, durable replay, rooted attachment, or reconciliation. If a maintained wrapper is chosen later, review exact backend allocations and descriptor costs. Native requirements above still apply. [FSNOTIFY]

Editing has a separate capability matrix:

| Backend | Publication / durability possibilities | Initial limitation |
| --- | --- | --- |
| Linux local accepted filesystem | Same-filesystem rooted rename can provide old-or-new name visibility. File sync and parent-directory sync are separate durability steps. `RENAME_NOREPLACE` is version/filesystem-dependent and applies to create-only, not digest CAS. | No portable atomic “replace only if current content digest is X.” Strong conditional mode requires a proven exclusive/cooperating writer mechanism. NFS errors can leave rename outcome unknown. [RENAME] [FSYNC] |
| Darwin accepted APFS/native backend | Rooted same-filesystem replacement and supported sync operations can be specified and tested. `F_FULLFSYNC` and `fsync` are different durability requests with device limits. | Do not infer APFS crash durability from an archived guide or Linux behavior. Strong precondition enforcement needs its own writer/namespace proof. [DARWIN-FCNTL] |
| Windows | `ReplaceFileW` documents same-volume requirements, DACL/attribute/stream handling, sharing restrictions, replacement-file identity, unsupported write-through flag, and partial-failure name changes. `FlushFileBuffers` is not Linux directory fsync. | Editing remains unsupported until a reviewed native handle-relative publication design proves containment and stated semantics. Do not use absolute-path `ReplaceFileW` after a rooted precheck. Do not ignore ACL/merge errors. No POSIX atomicity claim follows from Go `Rename`. [WINDOWS-REPLACE] [WINDOWS-FLUSH] |
| Network/FUSE/unproven filesystem | Read access says nothing about conditional publication, sync completion, crash recovery, or syscall interruptibility. | Refuse any required guarantee not established for that backend. No truncate/copy/delete fallback. |

## 8. Explicit resource, allocation, and concurrency ownership

The delivered invalidation-only limits are in the [observation contract](../filesystem-observation.md). The broader ceilings below remain proposals, not measured throughput claims or current allocations. Operators may lower limits. Each allocation/handle needs a named owner and must be charged before creation. Encoded accounting alone is not a total heap/RSS bound.

| Resource | Proposed initial bound | Ownership / exhaustion behavior |
| --- | --- | --- |
| Observation streams | Default two, hard maximum four per Broker session, additionally constrained by current transport reservation/admission. | Each stream owns one logical subscription. Do not consume all connection slots for visible rows or promise all four when connection byte reservation rejects admission. |
| Explicit directory selections | At most 32 per scope; 64 distinct held watch directories per session; 256 total logical directory references. | Canonical directory owners share compatible registrations. Membership updates contain at most 16 additions/removals and fit a 64 KiB encoded request budget. Reject oversized requests before native work. |
| Native sources / marks / handles | At most four native source partitions, 128 native marks, 32 selected-file watches, and 128 additional watch descriptors/handles. Total filesystem-owned descriptors/handles, including reads/cursors/stages, at most 512. | Count source, parent-sentinel, event/completion, and backend helper handles. A backend requiring more resources cannot evade the count through a wrapper. Keep existing read/cursor charges and add new charges explicitly. |
| Native event buffers | At most 64 KiB per active native read/Windows directory buffer; at most 4 MiB aggregate notification-buffer reservations. | Buffers live until actual native read/callback/overlapped completion ends. Windows handle lifetime fixes its buffer size. Framework/kernel allocations need separate measured headroom and native quotas. |
| Dirty evidence | At most 1,024 names or 256 KiB per source, whichever comes first; directory flags bounded by the admitted directory set. | Above the bound, replace pending name detail with a directory invalidation and invalidate its detailed view epoch. This occurs before publication and explicitly loses detail, not silently published events. |
| Reconciled baseline | At most 2,048 entries or 512 KiB charged memory per directory; 8 MiB aggregate. | Charge native names, struct/index capacity, metadata, and conservative per-entry overhead, not only protobuf size. Above the bound, fail the requested mode or use explicitly allowed invalidation-only mode. No whole-directory spill file. |
| Reconciliation | At most two concurrent reconciliation workers within the current four-native-worker admission model; bounded work slices of at most 4,096 native inspections and two seconds before yielding/degrading. | Keep capacity for interactive reads/inspection and serialize commits separately. A deadline is not a syscall-interruption promise. Blocked work retains its worker/handle charge. No unbounded retry or pending job queue. |
| Domain publication | At most four pending batches or 128 KiB per subscriber before transport, plus the existing wire queues. Payload batches at most 64 KiB and within negotiated limits. | Never block native draining on a subscriber. On exhaustion, mark that subscriber's continuity lost and send resync/terminal evidence through the bounded control path. No disk spool. |
| Metadata replay | Disabled by default. Opt-in at most 128 batches, 256 KiB, or 30 seconds per canonical scope; 1 MiB aggregate. | Evict whole ordered batches and report retained range. Never retain content/diffs/digests by accident. |
| SDK browser cache | Suggested default at most eight directories and 4 MiB charged page/name memory; caller-selectable smaller budgets. | Page owners evict/cancel explicitly. Existing Console keeps its stricter four-page/512-row/1 MiB active window. No unbounded cache keyed by every visited URI. |
| Preview / editor assembly | Existing Console preview remains 32 KiB. Suggested SDK preview cache at most four ranges/128 KiB. A whole editor document defaults to at most 8 MiB. | Caller owns assembly and decoded/rendered expansion. Large files remain range-viewable; whole-object adapters fail rather than truncate. |
| Edit admission | At most two stages and one publishing commit per session; at most 8 MiB inspected/candidate bytes per file, 32 KiB upload chunks, and 32 MiB total charged stage/before-image disk bytes. | Stage quotas include candidate, retained before-image, owned scratch, and known orphan slots. Chunk admission also respects encoded request/frame limits. Reject before allocating or accepting excess bytes. |
| Stage/plan/result lifetime | Stage idle expiry 60 seconds, hard lifetime five minutes; plan expiry at most five minutes. At most 64 metadata-only receipts or 256 KiB, retained at most five minutes. | Disconnect aborts unpublished work when possible. Receipt loss/restart does not establish no effect. An unavailable/expired status result remains unknown. |
| Before images | Disabled by default. At most one per admitted edit, at most 8 MiB each, at most 16 MiB aggregate and five minutes within the total disk ceiling. | No unbounded version history, automatic persistent backup, or implicit content export. Required protected backup must succeed before publication. |

The watch driver uses one bounded pump per native source, not one goroutine per directory/event. One scheduler owns dirty sets, membership epochs, baseline replacement, and publication sequences. It hands bounded native work to admitted workers. Do not hold its global mutex while calling a potentially blocked filesystem, syncing, or waiting for client credit.

Commit serialization covers the exact held parent/name and stage state. A process-local lock excludes only this Broker's writers. Cross-Broker exclusion needs an applicable native/cooperating ownership mechanism; an SDK mutex or lease is insufficient. Do not call this fencing or global exactly-once behavior.

For stage disk bounds across crashes/restarts, require an explicitly authorized private same-filesystem staging namespace with finite owned slots and cross-Broker exclusion, or an equivalent enforced native quota. Count occupied orphan slots; refuse new admission when ownership/recovery cannot be established. Do not create unlimited new random files after every restart. Cleanup may inspect exact owned slot/manifest identities, but may not recursively sweep a directory or delete files by prefix alone. A local artifact-ownership manifest is not a durable fleet transaction ledger. If the backend cannot enforce the requested persistent disk ceiling, advertise that limitation and refuse callers requiring it.

Reuse native buffers and bounded work arrays within their exclusive owner. Avoid retaining complete request protobufs in workers, cloning full trees per event, formatting display strings in native hot paths unnecessarily, allocating a channel per row, or hashing all children. Immutable SDK ownership still matters: do not expose mutable shared protobuf pointers as a claimed zero-copy improvement.

Cancellation releases subscriptions promptly, but actual native resources remain charged until work/completions stop. Closing the last subscriber releases canonical registrations only after callbacks and pending I/O can no longer reference their storage. If shutdown cannot interrupt an unhealthy filesystem, retain the known limitation and bounded outstanding work rather than admitting replacements.

## 9. Conditional editing and configuration staging

### 9.1 First edit scope

The first write capability replaces one existing regular file. It does not include recursive delete, recursive chmod/chown, in-place overwrite, directory moves, cross-root copy, archive extraction, symlink/hard-link creation, alternate streams, device/pseudo-file writes, or arbitrary configuration parsing.

Create-only may ship later under separate authority and an atomic no-replace capability. Selected unlink/quarantine and metadata repair are separate future typed operations. They do not follow automatically from an IDE's `delete`, `rename`, or `writeFile` methods.

### 9.2 Preconditions and strength

An edit plan binds:

- Authenticated target/actor, root/session/policy, exact native components and held parent identity.
- Expected existing regular-file native identity, link policy, inspected metadata revision, and a bounded authorized content digest with algorithm/byte count/observation interval.
- Exact candidate length/digest and immutable sealed-stage identity.
- Required concurrency, atomic visibility, durability, metadata handling, backup/retention, validation evidence, expiry, cost, and verification predicates.
- The common verified authorization/approval context, without allowing content or client intent to grant rights.

At begin and immediately before commit, reauthorize and inspect the target through held parents. Reject replacement identity, wrong type, symlink/reparse substitution, changed expected content, stale plan, and invalid metadata policy. Revalidate a selected hard-link target; default replacement rejects multiple links unless a separately explicit policy acknowledges breaking only this name away from the shared object.

Define two advertised concurrency modes:

1. **Protected/cooperating conditional replacement:** a tested mechanism excludes relevant target-content and namespace writers throughout precondition verification and publication. Scope and participants must be explicit. Required protected staging/parent ownership must also hold.
2. **Optimistic, Broker-serialized replacement:** verify identity/content and then publish under this Broker's local lock. External noncooperating writers can still race between verification and rename. Allow only when host policy and exact approval explicitly accept that residual risk. Never present this mode as no-lost-update CAS.

There is no portable atomic “replace this path only if its current bytes hash to X.” A content hash can describe a mixed live read under concurrent mutation. Native identity does not freeze bytes. Advisory locks do not bind uncooperative writers. A caller requiring the stronger mode must receive unsupported rather than an automatic downgrade. Critical manager-owned/network/authentication configuration should require its owner-specific protected path, not generic optimistic editing. [RENAME] [DARWIN-FCNTL]

### 9.3 Stage, seal, publish

1. **Plan/admit:** validate bounds, support, grants, native privilege, approval, and expected target. Reserve workers, handles, disk slots, receipt capacity, and stage expiry before accepting bytes. Return effective chunk/total bounds; never silently shorten a submitted chunk.
2. **Create private stage:** use an exclusive, unpredictable candidate within an authorized same-filesystem private staging namespace. Hold native parent/stage handles. Keep permissions/DACL private. Do not use an arbitrary global temporary path, follow a request link, or copy across volumes at commit.
3. **Upload:** accept strictly sequential bounded chunks. Check offset arithmetic, maximum total length, actual write/close errors, and cancellation. A duplicate or out-of-order chunk is not silently accepted. The SDK must not retry an unknown chunk response blindly; reconcile the acknowledged offset/status or abort unpublished work explicitly.
4. **Seal:** verify exact length and digest through the held candidate. Freeze further writes. Bind any validator output to this sealed candidate, parser/provider version, dependency manifest, and plan. Prevent candidate-name substitution at publication; if the native source-handle/name mechanism cannot prove this, refuse that backend/parent rather than publishing unverified bytes.
5. **Prepare metadata/backup:** apply only the approved metadata policy through verified handles. Obtain any required protected before-image under its own content-retention grant and finite budget. Fail before publication if required preservation or backup cannot be established.
6. **Revalidate/lock:** acquire exact target/native ownership scope, recheck authority/expiry and target/content evidence under the advertised concurrency mechanism. No automatic forced overwrite or broadened target follows a conflict.
7. **Publish once:** flush staged data and required metadata, then use the accepted rooted same-filesystem native replacement primitive. Never delete the destination first. Never fall back to truncate, copy/delete, or cross-volume move. Publication begins the possible-effect boundary; cancellation after that point is not proof of abort.
8. **Finish durability/verify:** perform supported namespace durability steps; check sync and close failures. Inspect resulting identity/revision/content as authorized. Emit native metadata invalidation after observed publication. Return publication, durability, metadata, and verification separately.
9. **Release:** remove only exact owned unpublished artifacts and expired permitted backups. Check cleanup failures and retain occupied resource charges/slots as appropriate. Do not remove a published target as cleanup.

On POSIX, atomic rename changes the selected name binding. Existing open handles and other hard links continue referring to the old object. Do not preserve hard-link behavior by silently switching to in-place writes.

### 9.4 Metadata policy

The plan declares each required property as preserve, explicitly set, intentionally reset, or unsupported: owner/group, ordinary mode/executable bits, ACL/DACL and inheritance, labels, approved xattrs, file flags, creation-time treatment, compression/encryption/streams where applicable. Current metadata messages do not already collect all these fields; selected native metadata inspection is a prerequisite, not an inferred preservation claim.

Do not silently broaden access, copy unrelated sensitive xattrs, preserve setuid/setgid/file capabilities, strip mandatory labels, clear quarantine/provenance flags, or ignore DACL merge failures. Such changes need separate reviewed policy or must be refused. Replacement generally changes native object identity and timestamps; report the resulting evidence instead of manufacturing continuity. If native privilege cannot preserve required metadata, fail rather than elevate or quietly change ownership.

### 9.5 Visibility, durability, and uncertain outcomes

Separate `not_submitted`, `staged`, `commit_started`, `published`, and `publication_unknown`. Report verification and achieved durability independently. A native failure can occur after namespace effects. For example, an NFS rename error need not mean no rename occurred; Windows documents partial replacement-name changes. A directory-sync error after successful rename means the edit may be visible while requested crash durability was not established.

Durability requests should distinguish no explicit flush, staged-data/metadata flush, supported namespace flush, and a stronger platform/device flush where proven. The receipt reports the achieved level and exact unsupported/failure reason. Do not label POSIX atomic visibility as crash durability or use administrative volume flushes as an implicit Windows requirement.

If the connection dies after possible publication, SDK returns unknown outcome with the attempt/plan reference when available. It must not auto-retry commit or infer failure from missing status. Query same-instance bounded receipts and re-inspect exact target/native identity/content under authority. A matching current digest alone does not prove which actor wrote it. Broker restart, lost receipts, changed identity, or uncertain native errors can leave the historical effect unknown even after current state is known.

`Abort` and request cancellation are idempotent against owned unpublished staging state. They cannot undo an already published file. A status/abort race must return the strongest observed effect state, not overwrite a known publication with cancelled. No exactly-once guarantee survives Broker restart without a separate durable native owner, which this plan does not add.

### 9.6 Backups and restore

Before images are separately granted sensitive content retention, not an automatic convenience. No default persistent backup or diff history is created. Under optimistic concurrency, a copied before-image may only represent observed bytes, not the exact externally raced object replaced later; advertise that distinction. A caller requiring a protected recoverable before-image needs the stronger ownership mechanism or receives unsupported.

Restore is a new approved conditional replacement against this attempt's still-current resulting identity/content. It must not overwrite another repair. A restored file does not reverse service side effects, certificate revocation, package scripts, external writes, or lost application data. Retention expiry removes the offered restore capability; it does not create permission to reconstruct old secrets elsewhere.

Private stages/backups can survive crashes, storage snapshots, or forced termination. Bound and disclose their lifetime/ownership recovery. Do not promise secure erasure from SSDs, snapshots, Go heaps, protobuf copies, or crash dumps.

### 9.7 Configuration validation is an extension boundary

Raw conditional replacement is not “manage every configuration format.” A future domain adapter may produce exact candidate bytes or validate a sealed stage only for a declared parser/provider/version and finite include/dependency scope. It must preserve lossless unsupported syntax or refuse the operation; do not add a universal parse-and-rewrite engine.

A validator can load includes/plugins, execute code, access secrets, contact a network, or modify state. A fixed `--check` executable is not implicitly safe. Use a separately accepted native parser or separately authorized tool plane under the [command investigation boundary](../research/command-investigation.md). No shell command, module apply hook, or arbitrary executable becomes part of filesystem authority.

Bind validation evidence to the sealed candidate and relevant included-file/provider revisions. Revalidate those dependencies before publication where required. A successful parser check does not prove active service configuration, successful reload, endpoint health, or fleet correctness. Reload/restart is an independent typed service action with its own authority and outcome. The filesystem plan supplies receipts and references; service/application owners supply semantic validation and active-state verification.

### 9.8 Privacy and safe failures

File payloads, previews, diffs, secret-bearing paths, hashes, and validation excerpts must not enter telemetry history, diagnostics, panic messages, raw-frame support logs, or ordinary action receipts. Root labels and filenames can also be sensitive. Record bounded actor/target-reference/plan/phase/native-status/verification metadata under explicit audit policy; durable audit belongs to its external owner.

A conflict may return current revision/identity only when the caller has matching inspection authority. Never include current bytes or an unauthorized existence oracle. Treat permission changes, sharing violations, quota exhaustion, unsupported metadata, stale candidates, and durability failures as distinct typed causes. GUI can offer inspect/replan; agents must stop and obtain a fresh decision rather than escalating authority or selecting a command fallback.

## 10. SDK, Console, IDE, and agent surfaces

### SDK

Add a typed `DirectoryIterator` convenience layer over the current single-page API, with explicit `Next`, `Close`, and restart-required behavior. It must expose one page at a time, preserve native names/order, and never silently assemble the whole inventory. Migrate Console's native cursor lifecycle into this shared ownership helper only after matching its abandoned-rotation/disposal guarantees; presentation state remains in Console.

Add proposed `DirectoryObservation`/`DirectoryView` helpers for ordered typed metadata batches. One receiver owns each subscription; `RecvBatch` drains at most eight available frames. Apply every batch, gap, and boundary in order. Offer bounded changed-directory/changed-row notifications and on-demand viewport materialization. Do not call complete `View.Snapshot` or clone/sort the whole tree after each event, selection, resize, or keystroke.

Keep page buffers immutable while shared. Reuse local indexes/visible-row storage under a clear owner; copy only bounded values that outlive their source. Do not return shared mutable protobuf pointers or an unbounded callback retaining native buffers. Content assembly/decoding has explicit caller memory limits.

Add proposed staged-edit helpers with immutable plans, checked chunks, explicit seal/commit/status/abort, phase-aware errors, and no hidden retry. Preserve native names that cannot map to editor URIs through opaque root/path selections. Keep limited URI mapping an adapter error, not an automatic rename or normalization.

### Console

Retain existing bounded page window, loaded-name filtering, explicit content preview, raw lookup names, navigation epochs, and local-only convenience grants. Add watch freshness/coverage badges, source gaps, invalidate/reload controls, and per-directory watch status. Keep local selection/filter changes local; a selected stat can remain a bounded debounced request, not a tree refresh.

A future edit view shows exact target, old evidence strength, candidate size, concurrency risk, metadata changes, backup expiry, and durability. Confirmation cannot bypass missing host grant/native permission. Unknown publication gets an unknown-state/reinspect flow, not a retry button that resends automatically. Read-only browsing must remain usable when writes/watches are denied.

### IDE and GUI bridge

Use the same SDK root/path/iterator/watch/edit ownership. Virtualize expanded rows and bridge ordered bounded updates into row/directory invalidations. Frame rendering can aggregate repaint work, but it must apply all semantic events before repaint. Do not serialize a complete tree or protobuf snapshot through the GUI bridge for every keypress or remote event.

A public editor provider may support only bounded whole-object opens, alongside a native paged/range viewer for large directories/files. Native filename/URI incompatibility, no-follow semantics, conflicts, and unavailable atomicity remain visible. Drafts and optional local undo belong to the GUI with explicit sensitive-content retention, not Broker history.

### Agents and remote consumers

Expose bounded tools such as list-one-page, inspect-exact-target, read-one-range, subscribe-selected-directories, preview-edit-plan, stage, commit-once, and inspect-receipt. Each tool result retains root/source/epoch/coverage and native uncertainty. No agent “list root” request expands to a recursive scan or implied content read.

On reconnect, rediscover roots/generations, renegotiate capabilities, and invalidate old cursor/stage/watch references. Resume only when the same live Broker/source/query/authorization and retained range prove continuity. Otherwise request a fresh bounded baseline. Remote loss after commit follows unknown-outcome reconciliation; it never replays mutation automatically.

## 11. Research feature-ID allocation

The supplied catalogues contain 134 `OPS.AGENT` and 274 `WM.SYS` records. This plan maps **60 agent IDs and 37 Webmin IDs: 97 relevant integration/boundary touchpoints**. Mapping is not a claim that all 97 features ship here. It distinguishes direct filesystem contracts, shared contributions, and explicit external ownership. The remaining 74 agent and 237 Webmin records remain with their named domain waves below. All 408 supplied records therefore have a scope disposition without claiming filesystem parity for unrelated operations.

### Agent catalogue: 60 touchpoints

Ranges below are inclusive stable `OPS.AGENT.NNN` IDs. Source record definitions and primary URLs remain in [agent research](../research/agent-investigation-remediation.md) and its [JSONL](../research/agent-investigation-remediation.jsonl).

| IDs | Count | Disposition |
| --- | ---: | --- |
| `OPS.AGENT.001`–`003` | 3 | Direct shared contribution: capabilities, evidence envelope, field presence/coverage. Extend filesystem-specific declarations; do not imply implementation of every other domain. |
| `OPS.AGENT.004`–`006` | 3 | SDK/agent-operations evidence wave owns bundles, query planning, and clock calibration. Filesystem supplies bounded references and collection intervals, not a cross-host query engine or clock collector. |
| `OPS.AGENT.007`–`009` | 3 | Direct shared contribution: separate cursor families, explicit loss, blocked-native resource ownership, and observer-cost diagnostics. |
| `OPS.AGENT.010`–`011` | 2 | Application/orchestrator recording and SDK evidence-graph wave own durable capture and temporal joins. Filesystem supplies source-qualified metadata, never automatic content capture. |
| `OPS.AGENT.012`–`014` | 3 | Direct constraints: native namespace scope, least-data grants/budgets, inert untrusted names/content. No new namespace-entry capability. |
| `OPS.AGENT.036`–`042` | 7 | Agent-operations host-storage/resource evidence wave owns capacity/inodes, mount/block graph, disk/delay/I/O attribution, deleted-open objects, and quotas. Root browsing only supplies selected file references. |
| `OPS.AGENT.043` | 1 | Explicitly separate storage-attribution wave: a bounded recursive usage job is not default navigation, a watch baseline, or proposed implementation in this plan. |
| `OPS.AGENT.044`–`046` | 3 | Host-storage/log evidence and native storage-operation waves own read-only/error transitions, health, and separately activated device refresh. No SMART/fsck/repair implied. |
| `OPS.AGENT.047` | 1 | Later filesystem-cleanup operation wave owns exact conditional unlink/quarantine. No recursive delete or removal authority ships with replacement. |
| `OPS.AGENT.048`, `OPS.AGENT.134` | 2 | Resource-control and host-storage waves own I/O-limit relief and RAID/rebuild evidence. Browsing is not their backend. |
| `OPS.AGENT.085`–`087` | 3 | Package-evidence and package-transaction plans own package/file/service claims, deployment history, and provider recovery. Filesystem supplies held-object/content evidence only when explicitly selected. |
| `OPS.AGENT.088`–`089` | 2 | Direct filesystem scope: drift evidence and conditional staged replacement. Desired-state retention remains external; active loaded configuration remains provider evidence. |
| `OPS.AGENT.090` | 1 | Shared sealed-stage contract; service/application configuration wave owns exact parser/version, approved validator, independent reload, and semantic verification. |
| `OPS.AGENT.091`–`092` | 2 | Certificate/trust and secret-provider waves own public certificate interpretation, key pairing, store activation, rotation, and rollback. Generic file replacement is not certificate management. |
| `OPS.AGENT.093`–`096` | 4 | Identity/access/security evidence and action waves own full ACL/label/token explanation, denial logs, secret metadata, and conditional permission repair. Preserve current mode/owner evidence; do not add those broader operations implicitly. |
| `OPS.AGENT.111`–`115` | 5 | Direct action-safety contribution: immutable file plan, independent host authorization, verified approval binding, explicit native preconditions, and exact lock scope. Local serialization is not global exclusion. |
| `OPS.AGENT.116`–`117` | 2 | Orchestrator/provider durable-action wave owns enforceable fencing and durable idempotency receipts. Filesystem rejects unsupported requirements and offers bounded same-instance status only. |
| `OPS.AGENT.118`–`122` | 5 | Direct lifecycle contribution: publication versus effect, phase-aware cancellation, unknown-result reconciliation, conditional restore, and secret-safe audit metadata. Durable audit storage remains external. |
| `OPS.AGENT.123`–`124` | 2 | Durable native action ownership and separately authorized execution remain agent-operations/orchestrator/tool-plane responsibilities. A transient file stage is not a daemon or command executor. |
| `OPS.AGENT.125`–`126` | 2 | Direct consumer scope: typed bounded SDK filesystem helpers and incremental Console/IDE presentation without full-view cloning. |
| `OPS.AGENT.127`–`129` | 3 | Application/orchestrator incident-capture, canary, and offline-evidence waves own presets, fleet verification, archives, and replay. Filesystem contributes explicit scope and receipts. |
| `OPS.AGENT.130` | 1 | Direct native acceptance and measured-cost gate for every advertised filesystem backend. |

Of these 60 IDs, **24 are direct filesystem/shared-contract contributions**: `001`–`003`, `007`–`009`, `012`–`014`, `088`–`089`, `111`–`115`, `118`–`122`, `125`–`126`, and `130`. The other 36 are explicit integration or out-of-scope boundaries, not deferred hidden filesystem features.

The remaining 74 agent records are `015`–`035`, `049`–`084`, `097`–`110`, and `131`–`133`. Agent-operations resource/network/service/log evidence and action waves, package inventory, workload/cloud providers, and the fleet orchestrator own them under the top-level architecture. Their content is not interpreted as a new filesystem grant.

Relevant incident walkthroughs are 4 (capacity/quota/deleted-open), 8 (selected public certificate), 11 (package regression), 12 (config drift/bad reload), 13 (access denial), 14 (secret reference), and 19 (Darwin launch plist). This plan supplies bounded file evidence/staging, not the whole remedy for those seven scenarios. DNS walkthrough 7 explicitly requires manager-owned resolver repair, not blind `resolv.conf` replacement. Walkthrough 22's lost-response principle applies to file publication without making service restart part of filesystem scope.

### Webmin catalogue: 37 touchpoints

The following exact ID groups use brace notation only to compact existing stable IDs. Their definitions, pinned Webmin `42d340c8210d7db97d44f7d31b607758cead2552` source, native references, and version caveats remain in [Webmin system/network research](../research/webmin-system-network.md) and its [JSONL](../research/webmin-system-network.jsonl).

| Stable IDs | Count | Disposition |
| --- | ---: | --- |
| `WM.SYS.PLAN.{PROVIDER_CAPABILITIES,RESOURCE_RELATIONS,SOURCE_GENERATIONS,CONFIG_TRANSACTIONS}` | 4 | Shared capability/identity/continuity/staging contribution. File transactions do not implement every typed provider transaction. |
| `WM.SYS.PLAN.{OPERATION_RECEIPTS,SECRET_REFERENCES}` | 2 | File phase/status and secret-safe evidence contribution; durable receipts, credential stores, and secret-input channels remain external/native provider responsibilities. |
| `WM.SYS.PLAN.DESTRUCTIVE_STORAGE_PLANS` | 1 | Explicit host-storage operation wave boundary. No format/resize/repair/mount action follows a browsing root. |
| `WM.SYS.MOUNT.{VIEW,CONFIGURE,MUTATE}` | 3 | Host-storage/mount provider owns active/persistent mounts, swap, remote exports, and lifecycle. A future exact config candidate can use staging, but root browsing is not mount topology or safe-apply authority. |
| `WM.SYS.QUOTA.{VIEW,OBSERVE,CONFIGURE,MUTATE}` | 4 | Host-storage quota and scheduling waves own native user/group/project/qgroup semantics and rescans. Filesystem staging quotas are admission budgets, not native disk-quota administration. |
| `WM.SYS.FSDUMP.{VIEW,OBSERVE,CONFIGURE,MUTATE}` | 4 | Backup/provider/orchestrator wave owns archives, scheduling, destinations, verification, tape, and restore. Bounded edit before-images are not filesystem backup or arbitrary archive extraction. |
| `WM.SYS.LOGVIEWER.{VIEW,OBSERVE,CONFIGURE}` | 3 | Agent-operations log domain owns journal/log search/follow/rotation/compression and source policy. File previews/watch metadata are not a journal decoder or lossless log tail. |
| `WM.SYS.CLUSTER_COPY.{VIEW,OBSERVE,CONFIGURE,MUTATE}` | 4 | Fleet orchestrator owns frozen target sets, schedules, distribution and per-target reports. Single-file staging may be a per-host primitive; recursive copy, hooks, and fleet atomicity are excluded. |
| `WM.SYS.WEBMINLOG.{VIEW,CONFIGURE,MUTATE}` | 3 | Application audit/history wave owns retained actor/action search and annotations. This plan offers bounded metadata receipts and conditional file restore only; no universal action rollback or copied before-image history. |
| `WM.SYS.BACKUP_CONFIG.{VIEW,OBSERVE,CONFIGURE,MUTATE}` | 4 | Configuration/backup/orchestrator wave owns module manifests, archives, destination credentials, scheduling and apply hooks. A separately retained exact before-image can support one file restore, not module-level recovery. |
| `WM.SYS.{SYSTEMD,CRON,SSHD,NET,LOGROTATE}.CONFIGURE` | 5 | Domain-specific service/scheduling/network/application configuration owners may consume sealed-stage replacement. Their grammars, includes, validators, effective state, safety checkpoints and reloads remain independently typed and authorized. No automatic parser parity is claimed. |

The remaining 237 Webmin records belong to the architecture's native provider management waves: service/scheduling/logs, identity/access, packages, network/security, storage/hardware, application providers, and fleet/orchestrator control. This includes other `*.CONFIGURE` records: a file staging primitive does not imply safe domain parsing or complete feature coverage. Hardware partitions/LVM/RAID/iSCSI/SMART remain host-storage topology/operation work, not a recursive browser. The supplied 274-record catalogue is not a claim that Webmin's separate file-manager modules were enumerated here; any companion-catalogue IDs need their own explicit mapping rather than invented IDs.

Primary product-level anchors include [Disk and Network Filesystems](https://webmin.com/docs/modules/disk-and-network-filesystems/), [Cluster Copy Files](https://webmin.com/docs/modules/cluster-copy-files/), [Webmin Actions Log](https://webmin.com/docs/modules/webmin-actions-log/), and [Backup Configuration Files](https://webmin.com/docs/modules/backup-configuration-files/). Reuse requirements and safe workflows, not reference implementation code/assets or arbitrary apply hooks.

## 12. Migration and implementation phases

| Phase | Bounded implementation slice | Exit decision / prerequisite |
| --- | --- | --- |
| 0. Freeze delivered baseline | Preserve current root/path/entry/cursor/range interfaces, grants, native order, actual source fixes, and platform status. Add no speculative capability flag. | Existing read-only acceptance remains authoritative. New work has independent tests/evidence; current Linux/Darwin delivery is not re-proposed. |
| 1. Shared lazy consumer ownership | Add explicit SDK iterator/page/preview ownership helpers; migrate Console's corresponding native-resource logic; add bounded GUI/agent consumption contracts. Keep presentation defaults local. | Actual Console navigation/abandoned rotations and large directories retain bounds. Read-only remote users need no new grant, backend, scan, or complete tree. |
| 2. Explicit metadata observation | Add negotiated typed observation dispatch, independent watch policy, finite source/handle/queue ownership, and initial Linux inotify plus separately accepted Darwin kqueue scope. Start with invalidation-only selected directories and optional selected-file watches. | Native held-object attachment and adversary tests pass per backend. No recursive default; unsupported content/event coverage remains explicit. |
| 3. Reconciliation and bounded replay | Add optional small-directory baselines, directory/source epochs, gap recovery, membership changes, and opt-in metadata-only history. Add SDK incremental views and Console/IDE gap/freshness UI. | Wide directories still use native-order pages; partial reconciliation cannot delete unseen names; slow subscribers stay isolated. Replay never claims native completeness. |
| 3a. Optional platform scale backends | Evaluate FSEvents bridge and native Windows notifications independently; fanotify remains optional and measured. | Build/dependency/licensing and native runtime gates hold. Windows read-only proof precedes Windows promotion. Do not hold Linux/Darwin read-only consumers hostage to optional parity. |
| 4. Selected content evidence | Add optional one-handle read streams and bounded authorized digest evidence when real editor/agent workloads justify them. | Byte/range/EOF/consistency contracts, sensitive retention, native resource ownership, and sparse-file behavior are proven. A hash remains non-CAS evidence. |
| 5. Conditional regular-file replacement | Add independent startup grants, immutable plans, finite private staging, seal/commit/abort/status, phase-aware receipts, exact metadata policy, and optional bounded before-images. Start with a tested Linux filesystem and declared concurrency mode; accept Darwin separately. | Native candidate/target containment and writer-race guarantees match capability. Required protected modes fail closed. Windows edits remain unsupported until their distinct native publication proof. |
| 6. End-to-end config consumer | Wire SDK, Console, IDE and agent exact-byte editing to the same lifecycle. Integrate one independently accepted domain adapter only when that owner's grammar/validator/reload contract exists. | Unknown commit outcomes never retry; validation/reload stay separate; active service/application verification uses the owning domain. No generic config parser, recursive delete, or fleet controller is added. |

Every phase changes discovery and documentation only when actual support lands. Negotiate new features before use, migrate all adopting callers, and remove displaced duplicate native-resource logic. An old peer must return unsupported rather than execute a broader read/action. Do not leave frontend collectors, alternative cursor conventions, compatibility aliases, or silent fallbacks.

## 13. Future native acceptance and performance proof

No checks or workloads were run for this plan. The implementation owner must record deterministic contract tests, real native scenarios, and measured results before advertising each backend/guarantee. Cross-builds alone are insufficient.

### 13.1 Native race and adversary acceptance

| Area | Required future scenarios |
| --- | --- |
| Root/name containment | Root rename/replacement; nested ancestor rename; moved-out selected directory; symlink/junction/reparse substitution at every component; mount/bind-mount changes; unmount/remount; prohibited Windows namespaces/streams/device names; invalid POSIX UTF-8; unpaired UTF-16 units; maximum path/component limits. Never resolve through display text. |
| Existing reads/cursors | Independent directory offsets; native unknown types; metadata failures; cursor expiry/consumption/replay/cross-query/busy races; disconnect/cancel during token rotation; a replacement directory cannot retarget a held cursor. Preserve delivered Linux/Darwin behavior. |
| Native watches | Attach-versus-replace race; rename halves/unmatched cookies; descriptor reuse/stale callbacks; replace-by-rename editors; changed selected file versus parent-only coverage; inaccessible children; source overflow; watch exhaustion; mmap/outside-hard-link/remote-provider blind spots; rapid move-in populated directories when explicit recursive coverage is tested. |
| Darwin | kqueue aggregation/revoke/descriptor pressure; APFS case-sensitive and insensitive volumes; FSEvents drop/root-change/wrap/volume-change flags if implemented; raw-name handling; lifecycle cleanup and no-cgo artifact requirements; actual advertised architectures. No private framework/SPI fallback. |
| Windows | First establish real read-only native containment/name/identity evidence. Then test NTFS/ReFS/SMB where claimed, overlapped rearm/cancel completion, zero-byte and `ERROR_NOTIFY_ENUM_DIR` loss, root lifetime, nested UTF-16 parsing, DACL/share-denied/recall/filter behavior, and full-width identity. Keep unexecuted cases unsupported/experimental. |
| Reconciliation | Changes during enumeration, delayed notifications, sustained churn, entry/memory/deadline exhaustion, huge directories, denied subtrees, source gaps versus one slow subscriber, membership changes, history eviction and new Broker instance. Partial scans cannot remove unseen entries or produce false complete snapshots. |
| Sharing isolation | Same authorized scope with one/eight consumers shares native registrations. Different principal/policy/projection/root/namespace/retention/exclusion scopes cannot leak names, content, staging activity, revisions, or denial details. Revoked consumers cannot continue via old tokens. |
| Staging | Oversized/out-of-order/duplicate chunks; offset overflow; short writes; disk quota/ENOSPC/EDQUOT; private candidate exposure; candidate-name substitution; stage expiry/disconnect/seal races; occupied crash slots; wrong-owner cleanup; concurrent Broker instances; every failure closes only owned handles/artifacts. |
| Commit races | Target in-place rewrite, same-size/timestamp-preserving change, path replacement, hard-link changes, symlink/reparse substitution, parent/stage rename, external writer after precondition, two concurrent commits, expired approval, and policy revocation. Protected mode excludes what it claims; optimistic mode never masquerades as CAS. |
| Metadata/durability | Required owner/mode/ACL/labels/xattrs/flags failures; setuid/capability handling; Windows streams/DACL merge/share cases; file-sync success then rename/parent-sync/close failure; native partial name changes; NFS uncertain errors; crash/power-loss methodology where a crash-durability claim is made. |
| Outcome/restore | Disconnect before submission, during native publication, after rename before receipt, and after known publication before sync. Status loss/restart remains unknown. Abort cannot erase known publication. Restore conflicts with a concurrent repair and never replays automatically. |
| Privacy | Binary secrets/escape sequences/instruction-like content; denied revision/existence oracles; content/digest/paths absent from histories, diagnostics, support output, panic bodies and receipts except separately authorized retention. Drafts/backups obey declared limits and expire. |
| Real consumers | Local Console Home/working-directory behavior, metadata-only grants, non-root local and real SSH browsing, remote native names, GUI virtualization, stale request epochs, agent bounded tool results, and unsupported old peers. Every advertised edit is exercised through actual SDK and consumer, not only a handler fixture. |

### 13.2 Workloads and proof obligations

Use owned native fixtures, not scans of an operator's Home or whole host. Measure Linux and Darwin separately on every advertised architecture; execute Windows only after its prerequisite environment exists. Record OS/kernel/filesystem/provider/version, privileges, hardware, build/toolchain, transport RTT, limits, cold/warm state, and measurement overhead.

Required workloads:

- Immediate directories with 1,000, 10,000, 100,000, and 1,000,000 entries; mixed types, long/raw names, unknown types and denied metadata; depth near the 64-component limit.
- Trees with few expanded directories inside many unexpanded descendants. Opening one leaf must not enumerate unrelated descendants.
- First page, successive native pages, bounded page eviction/restart, loaded-name filtering, rapid selection/resize, and multiple consumers. Include empty and continuously changing directories.
- Explicit 32/64 KiB ranges, optional streams, binary files, exact-EOF boundaries, multi-gigabyte files, and sparse 1 TiB files. Whole-editor limits and range viewing must differ correctly.
- Idle watches; one-file edits; replace-by-rename saves; bursts beyond dirty/event queues; source/subscriber loss; recovery; one/eight equivalent consumers; incompatible authorization partitions; watcher/native handle exhaustion.
- Local transport and real SSH on low/high RTT links; a deliberately slow reader and physical transport stall. Large file traffic must retain bounded cancellation/heartbeat/control progress within the existing transport's limits.
- Native calls blocked by an unhealthy permitted remote/FUSE provider. Repeated cancellation must not exceed four admitted native workers or leak/replace charged handles.
- Stage/upload/hash/sync/publish costs independently, at small sizes and the 8 MiB default edit ceiling; backup on/off; metadata complexity; conflict storms; cancellation and uncertain publication.

Record p50/p95/p99 first-page and event-to-visible-state latency, time to first content byte, bytes transferred, native calls/stat count, CPU, allocations/copies, live/peak Go heap and RSS, native/framework/kernel buffer costs, handles/marks, retained page/baseline/journal memory, stage/before-image disk occupancy, and control latency. Go heap growth alone is not a native-memory or peak-RSS bound.

Release gates are structural and measurable:

1. First-page work and retained memory depend on page size, bounded native lookahead, and path depth, not complete directory/tree cardinality. Listing without metadata performs no per-child stat/hash/owner lookup.
2. A million-entry directory can return its first page without complete materialization, global sorting, or a temporary on-disk index. Existing recorded 100,002-entry read-only measurements remain historical observations, not new watch/edit performance claims.
3. Watch count and reconciliation work for equivalent consumers do not multiply per consumer. Incompatible authority never shares results. Hidden/collapsed directories release references.
4. Normal typing/filtering does not issue tree snapshots, full-directory reloads, content reads, or GUI bridge serialization of the whole tree. Apply every received semantic batch before aggregating repaint work.
5. Slow consumers, churn, malformed inputs, cancellation, and blocked native calls stay within each declared byte/count/handle/worker/disk bound. Loss, stale state, exhausted quota, and incomplete recovery remain explicit.
6. No stage, preview, hash, or before-image is retained outside its declared owner/lifetime. Crash/orphan accounting cannot create unlimited replacement staging slots.
7. Atomicity, writer exclusion, metadata preservation, durability, cancellation, and platform claims match native observations exactly. A failed/unrun guarantee stays unavailable; it is not waived because the API compiles.
8. Publish measurements and regressions against the same-source read-only baseline. Do not claim an old-source speedup, Console FPS improvement, zero-copy path, or SFTP advantage without a matched workload and comparable pipeline/byte budgets.

## 14. Source ledger

Current source and contracts:

- [B-META]: [Metadata revision construction](../../internal/filesystem/metadata.go).
- [B-LINUX]: [Linux native reads and identity](../../internal/filesystem/native_linux.go), [Unix held-parent traversal](../../internal/filesystem/native_unix.go).
- [B-DARWIN]: [Darwin native reads and identity](../../internal/filesystem/native_darwin.go), [native directory iteration](../../internal/filesystem/dir_darwin.go).
- [B-WINDOWS]: [Windows handle-relative opens, directory parsing, full native identity, and experimental reason](../../internal/filesystem/native_windows.go).
- [B-PROTOCOL]: [Protocol cardinality, credit, frame-count and pending-byte bounds](../protocol.md), [dedicated runtime dispatch](../../internal/runtime/filesystem.go), [domain validation](../../internal/runtime/limits.go).
- [C-FILES]: Console source inspected at `systems-console/internal/panes/files/{types,browse,cursor,detail,preview,rows,navigation}.go`. It owns current native-resource disposal, finite loaded pages, and explicit previews; these are not hypothetical future fixes.
- [C-LOCAL]: Console source inspected at `systems-console/cmd/systems-console/local.go`; local convenience roots do not change Broker/SDK remote defaults.
- [Earlier filesystem design snapshot](../research/filesystem-investigation.md) and [command design snapshot](../research/command-investigation.md), read alongside [current filesystem delivery](../filesystem.md). Historical proposed types and old toolchain discussion are not current APIs. Repository policy now requires Go 1.27.4 or newer; native design still requires its own runtime/adversary proof.

Primary native/editor references:

- [INOTIFY]: Linux man-pages, [inotify(7)](https://man7.org/linux/man-pages/man7/inotify.7.html): limits, coalescing, nonrecursive registration, rename races, overflow and blind spots.
- [FANOTIFY]: Linux man-pages, [fanotify(7)](https://man7.org/linux/man-pages/man7/fanotify.7.html): groups/marks, event handles, queue limits and coverage.
- [FANOTIFY-INIT]: Linux man-pages, [fanotify_init(2)](https://man7.org/linux/man-pages/man2/fanotify_init.2.html): flag/version/backport and unprivileged-group restrictions.
- [OPENAT2]: Linux man-pages, [openat2(2)](https://man7.org/linux/man-pages/man2/openat2.2.html): anchored resolution and optional no-mount-crossing semantics.
- [KQUEUE]: Apple, [Kernel Queues: An Alternative to File System Events](https://developer.apple.com/library/archive/documentation/Darwin/Conceptual/FSEvents_ProgGuide/KernelQueues/KernelQueues.html): per-object descriptors and hierarchy cost.
- [FSEVENTS]: Apple, [Using the File System Events API](https://developer.apple.com/library/archive/documentation/Darwin/Conceptual/FSEvents_ProgGuide/UsingtheFSEventsFramework/UsingtheFSEventsFramework.html): coalescing/drop/root-change/wrap/volume semantics and lifecycle. Archived documentation is not binding/runtime acceptance.
- [WINDOWS-WATCH]: Microsoft, [ReadDirectoryChangesW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-readdirectorychangesw): native subtree mode, fixed buffers, overflow, unsupported providers and supported SMB cases.
- [FSNOTIFY]: Maintainers, [fsnotify backend documentation](https://github.com/fsnotify/fsnotify): common nonrecursive API, supported backends and resource caveats. No dependency is selected by this plan.
- [RENAME]: Linux man-pages, [rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html): name visibility, hard links/open handles, no-replace support and NFS uncertainty.
- [FSYNC]: Linux man-pages, [fsync(2)](https://man7.org/linux/man-pages/man2/fsync.2.html): separate file and parent-directory durability, delayed I/O/quota failures.
- [DARWIN-FCNTL]: Apple, [fcntl(2)](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/fcntl.2.html): advisory locks and `F_FULLFSYNC` limitations; revalidate on accepted APFS/native versions.
- [WINDOWS-REPLACE]: Microsoft, [ReplaceFileW](https://learn.microsoft.com/en-us/windows/win32/api/winbase/nf-winbase-replacefilew): same-volume requirements, ACL/stream semantics, unsupported write-through and partial failures.
- [WINDOWS-FLUSH]: Microsoft, [FlushFileBuffers](https://learn.microsoft.com/en-us/windows/win32/api/fileapi/nf-fileapi-flushfilebuffers): writable-handle flush and caching/privilege distinctions.
- [VSCODE]: Microsoft, [FileSystemProvider API](https://code.visualstudio.com/api/references/vscode-api#FileSystemProvider): adapter shapes, watch disposal, errors, whole-object limits and timestamp mapping. It is consumer context, not imported implementation or a mandate to reproduce Remote-SSH's server/extension host.
