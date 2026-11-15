# Native directory observation and reconciliation

Directory observation uses a separately granted server stream for **one immediate directory**. Contract version 1 supplies cheap invalidation hints without enumeration. Explicit version 2 adds a bounded, reconciled names/types view. Neither mode promises atomic snapshots, complete mutation history, recursion, child-content tracking, or writer attribution.

Ordinary filesystem reads keep their cardinality and authority. Explicit cursor release now acknowledges an already absent owner idempotently and joins an owner still closing; resume/replay checks remain strict. Metadata history, content streams and conditional edits retain separate gates in the [filesystem plan](plans/filesystem-convergence-edits.md).

## Ownership

- **Broker:** root authority, held ancestry, native attachment/enumeration, finite work, retained membership, name-absence evidence, loss and teardown.
- **SDK:** typed negotiation, ordered delivery, checkpoints, atomic interval reconstruction, shared name order and bounded owned viewports.
- **Console/IDE/agents:** explicit mode, navigation, selected evidence and stale presentation. No frontend filesystem collector, transaction state machine or automatic fallback.

Initial architecture review identified two required integration changes: native loss must bypass credit-stalled unsent data, and aggregate watch handles/marks must remain below their ceilings. The implementation uses a stream-owned terminal-abort hook and a shallower observation depth than ordinary reads. Integrated review and native acceptance are recorded separately in the delivery ledger.

## Authority

`filesystem.RootGrant.ObserveMetadata` is independent of `ReadContent`. Both default to false. An ordinary metadata or content grant does not authorize observation. Neither local Home/working-directory convenience roots nor remote profiles acquire new rights implicitly.

Nonempty SDK launch policies use version 1. Legacy version 0 remains readable only without observation authority; unknown policy versions fail closed. Closing the broker session revokes its immutable startup grants.

Console explicit consent:

```sh
./dist/systems-console --local --root workspace="$PWD" --observe-metadata
```

The flag applies only to explicitly supplied roots. It does not imply `--read-content`; it conflicts with filesystem opt-out and is rejected without explicit roots. Saved roots can independently set `observe_metadata`; the add-target form defaults this permission to no. Press `w` for cheap hints or `W` for explicit bounded Live names. Granting permission never starts a source automatically.

Brokerctl's `--fs-observe-metadata ID` grants an already configured root. Root discovery reports allowed versus implemented attachment separately. Implemented attachment is not proof that a particular native filesystem or current identity permits watching that directory.

## Typed stream and continuity

`OPERATION_FILESYSTEM_OBSERVE` uses existing wire-v1 frames. Requests select `filesystem.observe`, one exact native target and a required application contract. Version 1 rejects reconciliation options. Version 2 requires names/types projection and finite reconciliation options; zero numeric bounds select defaults, nonzero values may lower but never raise ceilings. Ready acknowledges the requested version and effective bounds. Old peers reject unsupported versions; no missing acknowledgement means support. Unary `OPERATION_FILESYSTEM` keeps its cardinality.

`Batch.instance_id`, `source_generation` and `sequence` are the sole ordering envelope. Every payload repeats the exact immutable target. Sequence starts at 1 and advances per published payload, **not per native mutation**. Collection/publication wall clocks do not establish order.

- **Ready:** attachment identity, backend, effective limits and native blind spots. It establishes neither a baseline nor freshness of previously loaded rows.
- **DirectoryDirty:** invalidate membership and metadata evidence. It asserts no child name, write type, deletion, event count or content change.
- **Terminal error:** native overflow, lost attachment or ambiguous rooted continuity ends the source with `RESYNC_REQUIRED`. Denial, unsupported attachment and resource exhaustion remain distinct failures.

There is no silent reattachment, telemetry WATCH fallback, filesystem polling or history replay. Version 1 never enumerates; only an explicitly requested version-2 source reconciles. Nothing enters telemetry records or retained telemetry history. Unknown selectors, versions and mixed-domain payloads fail closed.

## Native attachment and loss

Linux uses nonblocking inotify with an eventfd wake and verified procfs references to held descriptors. Darwin uses kqueue `EVFILT_VNODE` and a user-event wake. Attachment itself creates no directory iterator or persistent child watches. Version 2 opens one independent iterator relative to that exact held leaf, not by resolving the original path again.

The owner retains the granted root and each selected relative ancestor. Directory-only, no-follow lookup preserves exact POSIX bytes. Below-root rename, deletion, revoke or equivalent attachment loss stops the source, including in-root moves: callers must resolve a new selection explicitly. The configured held root may itself be renamed; its deletion or revocation is not ignored. Revalidation compares native directory identity, not the metadata-revision hash, before acknowledgement and dirty publication.

Native delivery and revalidation occur over intervals. They do not create an atomic containment/publication barrier against privileged namespace manipulation or an adversarial filesystem. Existing mount, hard-link, remote/FUSE and kernel trust limitations remain. Linux notifications do not capture every mmap, remote or outside-hard-link write. Darwin directory vnode hints do not establish every child's content changes.

Native pumps drain independently of subscriber delivery. Unpublished dirtiness can coalesce into one flag. Once native loss is latched, the owner clears pending dirtiness and invokes the exact stream's terminal-abort hook. Transport discards unsent hints, cancels blocked emission and sends bounded terminal status without needing DATA credit. Already delivered hints cannot be retracted; consumers retain their valid prefix and then invalidate on terminal loss. Unrelated streams remain independent.

## Budgets and cancellation

| Resource | Initial ceiling |
| --- | --- |
| Observation streams, including closing owners | 2 per session |
| Relative observation depth | 32 components; ordinary reads remain 64 |
| Directory marks | 33 per source, 66 aggregate |
| Reserved watch descriptors, including one revalidation descriptor | 37 per source, 74 aggregate |
| Native event buffer | 64 KiB per source |
| Published result | 64 KiB, reduced by connection response budget |
| Unpublished dirty storage | One coalesced flag, monotonic hint revision and terminal latch |

These reservations fit below the plan's 128 additional watch handles and marks. Constructor setup uses existing native-worker admission. Two separately charged observation controllers and pumps do not permanently occupy the four unary workers. Per-source revalidation is serialized; an unhealthy filesystem can block it. Cancellation does not release admission, descriptors or buffers before actual completion.

Shutdown revokes admission, wakes and joins native work, closes owned attachments, releases source charges, then closes roots. SDK `Close` cancels the stream idempotently; it does not promise synchronous remote kernel teardown. A rapidly closing source still consumes its slot until teardown actually finishes.

## Version-1 SDK and explicit refresh

`Client.FilesystemObserve` returns a `FilesystemObservationSubscription`. `Recv` yields one owned, validated batch at a time. It checks the initial acknowledgement and subsequent exact instance/source/target/sequence. Receive cancellation cancels only that stream. Malformed acknowledgement, source drift, sequence loss and unexpected termination cannot establish active observation. No detached collector or retry is created.

`Checkpoint()` returns an opaque checkpoint only after accepted Ready while the owner is live. `UnchangedSince(checkpoint)` means that the same owner has accepted no later hint or termination. It never proves that no native change occurred. The SDK updates checkpoint state before returning a received batch, so an application message delayed behind a listing response cannot erase known dirty evidence.

Observation lifetime is separate from listing-request epochs:

```mermaid
sequenceDiagram
    participant UI as Console / IDE
    participant SDK
    participant Broker
    UI->>SDK: Explicit observe exact directory
    SDK->>Broker: Operation + required version + target
    Broker-->>SDK: Ready / source / sequence 1
    SDK-->>UI: Attachment acknowledged, no baseline
    Broker-->>SDK: DirectoryDirty / next sequence
    SDK-->>UI: Invalidate retained evidence
    UI->>SDK: Explicit refresh: capture checkpoint
    SDK->>Broker: Existing bounded listing operation
    Broker-->>SDK: Listing observation
    SDK-->>UI: Accept listing; compare checkpoint
    Note over SDK,UI: Later hints keep or restore CHANGED
```

Files retains stale rows after invalidation; it does not invent removals or fetch new metadata/content automatically. It abandons continuations and disables paging until deliberate `r` refresh. Refresh keeps the existing observation alive and only clears known CHANGED when its matching completion still has an unchanged SDK checkpoint. Later hints invalidate it again.

Native order refresh stays paged. Existing Name order deliberately rebuilds its bounded immediate-directory SDK index on explicit refresh, never on watch start or dirty notification. `S` remains the explicit order choice. Index limits do not trigger a hidden native-order fallback or a recursive scan. Observation receive never holds the unary filesystem RPC gate, so reads and cleanup remain usable.

After source loss, `r` can reread names without restoring observation. Restart requires explicit `w`. Partial native coverage remains partial even when the latest listing completed without an accepted intervening hint. Windows observation remains unsupported; cross-builds do not promote its existing experimental filesystem status to native acceptance.

## Explicit bounded reconciliation

`Client.FilesystemReconcile` returns a `FilesystemReconciledDirectory`. `Recv` exposes only Ready, Dirty and complete committed updates. It consumes Start/Entries/End internally. SDK validates source, sequence, exact target, predecessor epoch, unique name operations, removal proofs, counts, coverage and bounds before changing membership. Interrupted transactions retain the previous interval visibly stale. Returned evidence and viewport entries never expose mutable internal protobufs.

`Page(epoch, offset, limit)` materializes an owned, directory-first natural-name viewport for exactly that committed epoch. It returns at most 512 entries and 64 KiB of encoded entries; byte bounds can make a page shorter than requested. `Page(epoch, 0, 0)` reads only epoch/count/stale metadata. No baseline exists before a valid End. A new epoch is a new observation interval, not proof of continuous native freshness.

The Broker attaches and drains before scanning. Each attempt uses an independent held-leaf iterator, bounded native records/API attempts and exact-name lookup. Accepted hints advance a revision checked across collection and worker handoff. A fixed 20 ms native-hint coalescing wait precedes each attempt inside the same cycle budget; it holds no native worker, performs no filesystem polling and never resets indefinitely.

Enumeration EOF alone cannot remove a prior name. Every omitted committed name needs a no-follow lookup beneath the same held parent. Only native `ENOENT` produces `HELD_PARENT_NOFOLLOW_ENOENT` evidence, with its lookup interval. A found binding is retained/upserted; a dangling symlink remains present. Permission errors, unknown failures, incomplete enumeration, duplicates or lost ancestry never become deletions. Absence describes that lookup interval—not object destruction, persistent absence, a move pairing or an atomic snapshot.

| Resource | Reconciliation ceiling |
| --- | --- |
| Committed membership and independent candidate | Each: 2,048 names **and** 512 KiB conservatively charged state |
| Additional bounded work ownership | 256 KiB per source; verified-removal bookkeeping does not raise candidate state limits |
| Reserved state/work, two sources | At most 2.5 MiB, in addition to existing transport/native buffers |
| Reconciliation workers | At most 2 within the existing 4-worker native pool |
| Passes per cycle | 2 sharing one budget |
| Observed native records, including skipped/duplicate records | 8,192 per cycle |
| Child inspections | 4,096 per cycle |
| Native API attempts, including reader retries/revalidation | 16,384 per cycle |
| Elapsed cycle work | 2 seconds, checked between calls; no universal native interruption guarantee |
| Publication | One bounded chunk at a time; at most 128 records and the negotiated 64 KiB ceiling |

Broker and SDK share conservative protobuf/name/key/map-capacity/index accounting. A directory can hit bytes before name count; shrinking membership does not erase retained map-capacity charges. Source, worker, memory and descriptor charges remain until actual completion. The existing 37-descriptor reservation covers one iterator per source, including Darwin's libc-owned duplicate and a revalidation descriptor.

Only complete intervals without accepted scan overlap commit. Finite budget exhaustion reports `RESOURCE_EXHAUSTED`; exhausted dirty passes or lost continuity report `RESYNC_REQUIRED`. Native loss still aborts blocked delivery independently of DATA credit. No automatic fallback, infinite retry or recursive widening follows.

### Console mode boundaries

- `W` starts/stops explicit Live names, capped at 512 entries and 512 KiB state.
- `w` starts/stops cheap hints; from Live it releases reconciliation and retains stale Name-ordered cached rows without scanning.
- `r` restarts a baseline only while Live is active. A stopped source requires explicit `W`; ordinary rereading never silently reattaches it.
- `S` explicitly exits Live into actual Native streaming.
- Commits preserve exact-name selection but never freshen cached metadata or preview bytes. Explicit inspection/reread remains necessary; removing selection wipes its owned bytes.

Root/view/session changes reject late updates and cancel owners. LIMIT and STOPPED retain stale evidence rather than showing an empty successful directory. Native Windows observation remains unsupported. Late native delivery and privileged namespace limitations remain interval boundaries.
