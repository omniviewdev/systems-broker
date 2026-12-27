# Runtime

The runtime coordinates native probes without depending on the wire transport. `New`, `Options`, `Handle`, `Close`, and `InstanceID` form its session API. Each runtime has a random 128-bit instance ID and independent in-memory journals. Closing a runtime cancels native work and waits for polling workers, native event teardown, and admitted process actions.

## Limits

Zero-valued runtime options select these defaults:

| Resource | Default | Accepted override |
| --- | --- | --- |
| Shared collector groups | 16 | 1–128 |
| Watch subscriptions across all groups | 32 | 1–256 |
| Cached snapshots plus shared pending polling-publication bytes | 32 MiB | At least 1 KiB |
| Minimum polling interval | 250 ms | At least 50 ms |
| Native collection/action deadline | 5 seconds | At least 1 ms |
| Journal batches per group | 1024 | See [history](history.md) |
| Journal protobuf bytes per group | 512 KiB | See [history](history.md) |
| Journal age | 1 minute | See [history](history.md) |

A single scheduler wakes every 25 ms and admits at most four concurrent polling collections. It does not create a polling goroutine or timer per subscriber. Native event groups instead own one shared `Run` invocation each; their count remains bounded by the group limit. Four independent slots bound process actions.

Additional fixed limits apply regardless of options:

- One native/reconciled polling snapshot: 65,536 records and 8 MiB of protobuf bytes.
- One emitted batch: 512 KiB, including metadata, instance ID, source generation, sequence, records, and any continuation cursor.
- One snapshot or journal-delta chunk: 128 records. LIST pages default to 256 records and allow at most 4096.
- Probe ID, resume instance ID, and source generation: 128 bytes each. Resource ID: 1024 bytes. Cursor: 2048 bytes.
- Enrichment selection: 16 fields, at most 64 bytes each.
- Request timeout: 300,000 ms. Explicit polling interval: at most 60,000 ms and not below server policy. Native lifecycle batching instead allows up to 512 records and a 10–1000 ms latency; zero selects the native defaults of 128 records and 100 ms. Polling minimums do not reject native batching latencies.
- Filter strings: address 128 bytes, protocol 16 bytes, state 64 bytes, namespace 256 bytes. Ports cannot exceed 65,535.
- Action identity strings: host and boot IDs 128 bytes each, namespace 256 bytes.
- Polling subscriber notification queue: one sequence/error notification, not a copy of the snapshot or a per-reader delta queue. Native event subscriber queue: eight batches.

Text selectors must be valid UTF-8. Snapshot admission accounts for the complete common envelope and reserves room for a maximum-size cursor, event kind, and sequence. Metadata alone cannot bypass the frame limit. Native event validation includes the broker-assigned instance ID, source generation, and actual next journal sequence before append. Snapshot byte accounting sums each record's protobuf field size once, rather than repeatedly sizing an expanding batch.

The snapshot-byte option accounts for the latest successful cached snapshot in each group, including a baseline retained after a failed collection, plus shared pending polling-publication protobuf bytes. A group's pending publication suffix is independently bounded by the existing 8 MiB source limit and 65,536 frames. Those bytes count once per group, not once per reader. It is not a hard Go heap bound: one claimed frame per active emitter, stable snapshots still being emitted, journals, transport queues, and probe-owned native buffers also retain data.

## Collection sharing and lifecycle

The base canonical query includes probe, filter presence/content, enrichment fields, and unknown request fields. Enrichment order and duplicate fields do not create distinct groups. Operation, GET identity, page size/cursor, polling delivery interval, timeout, action, and resume token do not affect polling collection sharing. Native event source keys additionally include the requested batch `Limit` and `IntervalMs`, which reach `EventProbe.Run` unchanged for native validation and batching. Canonicalization clones the request and preserves protobuf field presence.

Compatible unary calls and watches share native work. Cancelling one caller does not cancel work still referenced by another caller. The final reference cancels in-flight collection. A caller joining during cancelled polling teardown waits for a fresh collection rather than inheriting the cancelled result.

An idle unary read refreshes a missing, failed, or older-than-minimum-interval snapshot before replying. Subscriber sampling intervals remain independent; the fastest active interval drives shared polling. The default watch interval is one second, raised to the server minimum when necessary. A slow subscriber never blocks collection or another subscriber.

Unreferenced groups expire after one minute. Reaching the group limit first evicts the least recently used idle, non-running group. If every group remains active, new distinct queries fail with `RESOURCE_EXHAUSTED`. Every new group receives a nonreused opaque `source_generation` within the runtime. Eviction discards history and that generation; recreating an identical query gets a different generation even if sequence numbers restart. The broker instance ID does not change.

## Snapshots, coverage, and replay

A polling watch registers against one completed immutable snapshot. It emits `SNAPSHOT_START`, bounded `SNAPSHOT` chunks, then `SNAPSHOT_END`, all with the same broker instance, source generation, and sequence. Concurrent collection cannot change that snapshot's records or boundary. Consumers should install a replacement view only after the matching end marker.

Later observations produce sorted CREATE, UPDATE, and identity-only DELETE batches. Changes to partial visibility, synchronization state, enumeration completeness (including optional presence), or limitations produce a sequenced empty UPDATE when records themselves are unchanged. Observation and collection timestamps alone do not manufacture updates. Every reader receives the same originally assigned batches and sequences, not independently generated differences.

Active polling delivery is independent of the bounded resume journal. Each group owns one shared bounded suffix of immutable publication frames, and each active reader has a scalar sequence cursor. A reader claims one frame at a time without holding the runtime lock while emitting. Consumed prefixes are released immediately; no blocked emitter pins the entire publication. The suffix can span collection boundaries until scheduled delivery is due, without changing subscriber intervals or scheduler timing. A logical publication larger than the history ring therefore remains deliverable to an actively draining subscriber. Even an individual valid frame larger than a custom journal byte limit can be delivered actively; journal rejection still consumes its sequence and correctly makes an older resume token a gap.

The source/global byte and frame bounds are enforced before publication. If an unread suffix would prevent bounded admission, the lowest-cursor cohort fails with `RESYNC_REQUIRED`, its newly unpinned prefix is reclaimed, and admission is retried before any further-ahead reader is expired. Healthy cursors do not stall, and an ahead reader remains active when removing an older cohort frees enough space. A publication that cannot fit the existing source/global budgets fails explicitly with `RESOURCE_EXHAUSTED`. HISTORY and initial resume catch-up still use only the journal and never borrow active-reader retention to revive an expired token. Missing or discontinuous replay returns `RESYNC_REQUIRED`; no automatic snapshot, retry, or partial replay disguises the gap.

If either metadata or synchronization state marks a native snapshot partial, runtime marks both partial. Unless `metadata.enumeration_complete` proves complete enumeration or the source individually proves an old lifetime absent, missing prior records remain in the next snapshot and baseline. Metadata reports this retention. Absent enumeration completeness stays conservative. A complete scan, including a field-partial scan with proven complete enumeration, can confirm all removals. This distinction prevents field-level caveats from retaining removed resources forever. A failed collection preserves the last successful baseline for later reconciliation; the failure remains visible to callers and capability inventory.

An optional `extension.MembershipProbe` can confirm individual removals during incomplete enumeration. The scheduler captures the immutable prior snapshot under its lock. After positive native records are indexed, only absent prior rows become proof candidates. Confirmation runs outside the runtime lock in that same bounded worker and existing collection context; it adds neither deadlines nor per-row goroutines. A returned candidate ID proves that its old lifetime is gone or definitely outside the same query. Unreadable, permission-denied, identity-uncertain, and limit-truncated candidates remain retained unless independently proven absent.

Validated returned IDs remain authoritative even alongside a confirmation error: unrelated uncertainty must not hide a known exit. Unproved rows remain retained, positive observations still publish, and a fixed safe metadata limitation reports the error without leaking native details. A scope-wide native failure must return no proof IDs. Any unrelated, currently observed, or oversized proof set is rejected in full and reported through a safe limitation. Last-reference or runtime-shutdown cancellation still abandons the collection. Resulting DELETEs and coverage changes use the existing source generation and exact journal sequence order.

LIST sorts stable resource IDs and returns a query-scoped continuation cursor. GET scans for the requested stable ID. Cursors do not reserve a snapshot across separate LIST calls: a later page can reflect a later completed collection. Use watch snapshot boundaries when an atomic replacement view is required.

HISTORY never starts native collection. It returns bounded owned journal copies for an existing generation. Resume and HISTORY require the matching broker instance ID, source generation, and sequence; missing, evicted, or mismatched generations return `RESYNC_REQUIRED`, including a sequence-zero token. The token is scoped to one canonical source, not to all probes or the operating system. HISTORY resolves the source by generation and base query, so its `Limit` controls replay batches rather than changing native event batch options. A fresh event-only watch starts at its registration boundary without manufacturing a polling snapshot. Its replay/live registration and event append share one lock, preventing duplicate delivery across that boundary.

The last event subscriber cancels the shared source. A new subscriber waits until the old `Run` returns and releases native resources before starting a new invocation. Source generation and journal sequence assignment continue across source restarts while the group remains retained.

Polling notification overflow or expiration of a bounded active-delivery cursor returns `RESYNC_REQUIRED`; native event queue overflow returns `DATA_GAP`. Journal expiry or eviction still requires resynchronization for an expired resume/HISTORY token, but does not invalidate a live reader whose next frames remain in the shared pending publication. Polling reports only observed differences and cannot capture resources born and removed between scans.

## Native log feeds

Native logs are off by default. Launch with `--allow-logs`, or set `AllowLogs` in SDK launch options. This grant includes message content visible to the broker's OS account. Messages can contain secrets. The broker does not elevate, change logging configuration, or accept a log path or arbitrary predicate.

Collection policies read nothing by default. Launch with `--collection-grants` (SDK: `CollectionGrants`) to name the local sources, owners and data classes a session's policies may read; `read_sensitive` needs the user's opt-in for each connection. Loaded policies add probes named `policy.<name>.<type>` and leave the session when they are unloaded or the session ends. See [collection policies](collection-policies.md).

`LogSources` reports bounded, potentially incomplete discovery. `LogHistory` reads a requested wall-clock window on demand, up to 15 minutes and 200 entries, subject to the response byte limit. Linux can match one exact systemd service; macOS history is target-wide because a launchd label does not identify a unified log subsystem. An empty result does not prove that no events occurred. Retention and permissions can hide events, and a truncated result means a read limit was reached.

`LogSubscribe` follows a discovered or history source, or the platform default when its ID is empty. Use `LIVE` to open a separate reader after history; no cursor connects the two. Default Linux journal subscriptions include a best-effort tail of up to 100 recent entries. Kernel, service-unit, and macOS subscriptions start live. `Started` means the reader launched after preflight, not that the stream crossed a native tail boundary. Replay and resume are unavailable.

A session admits up to four subscriptions. Each has a five-minute default lease and a fifteen-minute maximum. The broker preserves delivery order and applies transport backpressure rather than buffering an unbounded feed. Cancel or close the subscription to release its reader. Lease expiry, native denial, and detected stream interruption have typed status codes. Native log content never enters telemetry snapshots or `HISTORY`.

## Policy and health

Process actions are denied by default. Only explicit server `AllowProcessControl` policy permits EXECUTE against the `processes` probe, and the request must contain a process reference. Native code must still validate the stable identity and permissions. A client cannot grant itself authority. The action deadline is the earlier of caller/request timeout and server collection timeout; runtime shutdown cancels and waits for admitted actions.

`capabilities` exposes compiled-in native capability information plus the separate `process.control` policy record. A failed collection degrades an otherwise available capability using only its safe status code, not native error details. Successful collection or native event publication clears that degradation. Intentional cancellation does not degrade health. Built-in capability, diagnostics, and process-control IDs are reserved against registration collisions.

`diagnostics` reports collection counts/duration/errors, active handlers and probes, queue depth, journal bytes, encoded response bytes, and runtime memory statistics. If the native processes probe can read the broker's own process, RSS and CPU counters retain explicit optional presence. Unavailable self metrics remain absent rather than becoming measured zero.
