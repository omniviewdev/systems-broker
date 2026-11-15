# Native directory observation

Directory observation is a separately granted, invalidation-only server stream. It attaches to **one immediate directory** without listing children or reading content. It does not promise an atomic directory snapshot, complete mutation history, recursive coverage, child-content tracking, or writer attribution.

The [filesystem read contract](filesystem.md) remains unchanged. Metadata history, reconciled child deltas, content streams and conditional edits retain separate delivery gates in the [filesystem plan](plans/filesystem-convergence-edits.md).

## Ownership

- **Broker:** root authority, native permission, held ancestry, native attachment, finite admission, notification draining, loss and teardown.
- **SDK:** exact typed request, application-version acknowledgement, ordered delivery, source validation, cancellation and reusable listing checkpoints.
- **Console/IDE/agents:** explicit subscription choice, navigation, stale presentation and deliberate listing refresh. No frontend filesystem collector or automatic fallback.

Initial architecture review identified two required integration changes: native loss must bypass credit-stalled unsent data, and aggregate watch handles/marks must remain below their ceilings. The implementation uses a stream-owned terminal-abort hook and a shallower observation depth than ordinary reads. Integrated review and native acceptance are recorded separately in the delivery ledger.

## Authority

`filesystem.RootGrant.ObserveMetadata` is independent of `ReadContent`. Both default to false. An ordinary metadata or content grant does not authorize observation. Neither local Home/working-directory convenience roots nor remote profiles acquire new rights implicitly.

Nonempty SDK launch policies use version 1. Legacy version 0 remains readable only without observation authority; unknown policy versions fail closed. Closing the broker session revokes its immutable startup grants.

Console explicit consent:

```sh
./dist/systems-console --local --root workspace="$PWD" --observe-metadata
```

The flag applies only to explicitly supplied roots. It does not imply `--read-content`; it conflicts with filesystem opt-out and is rejected without explicit roots. Saved roots can independently set `observe_metadata`; the add-target form defaults this permission to no. Press `w` in Files to start or stop observation for the current directory. Granting permission does not automatically start a watch.

Brokerctl's `--fs-observe-metadata ID` grants an already configured root. Root discovery reports allowed versus implemented attachment separately. Implemented attachment is not proof that a particular native filesystem or current identity permits watching that directory.

## Typed stream and continuity

`OPERATION_FILESYSTEM_OBSERVE` is a dedicated server stream using existing wire-v1 frames. Its request must select `filesystem.observe`, supply exactly one native target, and require contract version 1. The first successful `Ready` acknowledges that version. Old peers reject the unrecognized operation before native work; absence of an acknowledgement is never interpreted as support. Unary `OPERATION_FILESYSTEM` keeps its original cardinality.

`Batch.instance_id`, `source_generation` and `sequence` are the sole ordering envelope. Every payload repeats the exact immutable root reference and native path. Sequence starts at 1 and advances per published hint, **not per native mutation**. Wall-clock publication time does not establish order.

- **Ready:** attachment identity, backend, effective limits and native blind spots. It establishes neither a baseline nor freshness of previously loaded rows.
- **DirectoryDirty:** invalidate membership and metadata evidence. It asserts no child name, write type, deletion, event count or content change.
- **Terminal error:** native overflow, lost attachment or ambiguous rooted continuity ends the source with `RESYNC_REQUIRED`. Denial, unsupported attachment and resource exhaustion remain distinct failures.

There is no silent reattachment, telemetry WATCH fallback, filesystem polling, history replay or whole-directory reconciliation. Nothing enters telemetry records or retained telemetry history. Unknown version-1 selectors or mixed-domain payloads fail closed.

## Native attachment and loss

Linux uses nonblocking inotify with an eventfd cancellation wake. It attaches through a verified procfs reference to held directory descriptors, independently of content support. Darwin uses kqueue `EVFILT_VNODE` on held directories and a user-event cancellation wake. Neither implementation creates directory iterators or opens every child.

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
| Unpublished dirty storage | One bounded flag plus terminal latch |

These reservations fit below the plan's 128 additional watch handles and marks. Constructor setup uses existing native-worker admission. Two separately charged observation controllers and pumps do not permanently occupy the four unary workers. Per-source revalidation is serialized; an unhealthy filesystem can block it. Cancellation does not release admission, descriptors or buffers before actual completion.

Shutdown revokes admission, wakes and joins native work, closes owned attachments, releases source charges, then closes roots. SDK `Close` cancels the stream idempotently; it does not promise synchronous remote kernel teardown. A rapidly closing source still consumes its slot until teardown actually finishes.

## SDK and explicit refresh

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
