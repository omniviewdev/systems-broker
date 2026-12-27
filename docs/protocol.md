# Broker wire protocol, version 1

`internal/protocol` runs over an owned `io.ReadWriteCloser`. It does not depend on SSH, sockets, terminals, or operating-system collectors. A transport must support one concurrent reader and writer, and `Close` must interrupt blocked I/O. SSH stdio is one possible transport; diagnostics must never enter the protocol byte stream. This layer does not authenticate or encrypt peers.

## Framing

All integers use network byte order. Every frame contains:

| Offset | Bytes | Meaning |
| --- | --- | --- |
| 0 | 4 | Unsigned remaining length |
| 4 | 4 | Unsigned logical stream ID |
| 8 | 1 | Frame type |
| 9 | 1 | Flags |
| 10 | variable | Payload |

The remaining length includes the six bytes after the length prefix and the complete payload. It excludes the four-byte prefix. Its minimum is 6. The default negotiated maximum is 1,048,576; the hard maximum is 8,388,608. A decoder reads and validates the length before allocating a payload. It validates type, flags, stream class, and fixed payload lengths before reading that payload. Partial reads and writes are supported. Truncation is a transport failure, not an implicit END.

All version 1 flags are zero. Unknown types, nonzero flags, invalid stream IDs, and illegal state transitions terminate the connection. There is no fragmentation or compression. A batch that exceeds the frame, initial-window, or pending-byte limit fails with `RESOURCE_EXHAUSTED`; a producer must paginate or emit smaller batches.

## Frame types

Numeric values are stable within wire version 1.

| Value | Type | Stream | Payload |
| --- | --- | --- | --- |
| 1 | HELLO | 0 | `broker.v1.Hello` |
| 2 | WELCOME | 0 | `broker.v1.Welcome` |
| 3 | REQUEST | nonzero odd | `broker.v1.Request` |
| 4 | RESPONSE | nonzero odd | First `broker.v1.Batch` |
| 5 | DATA | nonzero odd | Subsequent `broker.v1.Batch` |
| 6 | END | nonzero odd | Empty |
| 7 | CANCEL | nonzero odd | Empty |
| 8 | WINDOW_UPDATE | nonzero odd | Unsigned 64-bit payload-byte increment |
| 9 | PING | 0 | Eight opaque bytes |
| 10 | PONG | 0 | Exact eight-byte PING payload |
| 11 | ERROR | 0 or nonzero odd | `broker.v1.Error` |
| 12 | GOAWAY | 0 | `broker.v1.Error`; empty means OK |

HELLO, WELCOME, ERROR, and GOAWAY payloads are limited to 4,090 bytes. PING, PONG, and WINDOW_UPDATE payloads must be exactly eight bytes. ERROR requires a known, non-OK status. GOAWAY permits OK. There is no server-initiated operation stream in version 1.

## Negotiation and compatibility

The client writes exactly one HELLO before reading WELCOME. The server reads HELLO before writing WELCOME. Bootstrap frames use a fixed 4,096-byte remaining-length limit, independent of the advertised operational limit. This permits negotiating even the minimum operational limit of six bytes. Such a limit cannot carry useful nonempty requests or heartbeats.

This implementation advertises minimum and maximum wire version 1. The server accepts a HELLO range containing version 1 and selects version 1. A disjoint range receives control-stream ERROR with `INCOMPATIBLE_VERSION`, followed by disconnect. The selected maximum frame and initial window are the minimum of the two peers' configured values. The client rejects a WELCOME that increases its advertised limits, selects another version, supplies a zero window, or omits the server instance ID. An instance ID contains at most 256 UTF-8 bytes; the server creates a cryptographically random ID when none is configured.

HELLO or WELCOME after negotiation is invalid. Unknown Protobuf fields are accepted; batch and request decoding discards fields unknown to this implementation. Field numbers and frame type numbers must never be reused. Additive Protobuf fields may evolve within version 1, but new frame types or flag semantics require explicit wire-version negotiation. Wire version, API package `broker.v1`, implementation identity `systems-broker/wire-1`, probe versions, and broker instance identity are separate concepts.

Hand-encoded version 1 HELLO and WELCOME fixtures test compatibility independently of the current generated encoder. No compatibility with another wire version is claimed.

## Stream state and ownership

The client allocates 1, 3, 5, and so on, without reuse. The complete unsigned 32-bit odd range is available. Identifier exhaustion requires reconnecting. REQUEST frames appear in increasing identifier order, including when callers marshal requests concurrently. Gaps from a cancelled unsent request are allowed. The server rejects reuse and decreasing identifiers. Stream 0 is exclusively connection control.

The server accepts one REQUEST per stream. LIST, GET, EXECUTE, OPERATION_FILESYSTEM, and OPERATION_SERVICE_CONTROL are unary: exactly one RESPONSE followed by END, or ERROR. A handler emitting no unary response produces a client-visible INTERNAL failure. A second unary batch is an INTERNAL handler failure. WATCH and HISTORY allow one RESPONSE, zero or more DATA frames, and END. They may also end without a batch. DATA before RESPONSE is invalid. ERROR replaces END and may follow previously emitted batches. No further response frame may follow a terminal frame.

`Client.Call` accepts the unary operations above and waits for the terminal status before returning its batch. `Client.Watch` accepts WATCH and HISTORY. `Stream.Recv` preserves wire order and application-provided sequence values. `Stream.RecvBatch` and SDK `Subscription.RecvBatch` wait for the first batch, then drain at most eight already queued batches in order without waiting to fill the slice. All queued batches precede a later terminal error or EOF. `Recv` and `RecvBatch` share a serialized receiver; cancelling a receive context cancels that stream. This layer does not invent sequence numbers, infer application gaps, merge records, drop events, or retry subscriptions.

Cancellation discards that stream's unread and unsent batches explicitly. It never silently converts loss into successful completion. A client cancellation sends CANCEL if REQUEST already entered the writer. An unsent REQUEST is removed without sending CANCEL. The server cancels the handler, drops unsent data, and acknowledges with END; an already-sent terminal frame also acknowledges cancellation. The client retains a cancelled stream slot until that terminal acknowledgment, preventing unbounded cancellation tombstones. In-flight response frames remain subject to credit and ordering checks but are discarded after local cancellation. After a terminal acknowledgment, later response frames are invalid.

Late client CANCEL or positive WINDOW_UPDATE for an already closed server stream is harmless and ignored. This permits races with a server terminal frame. Controls for identifiers greater than any accepted REQUEST are invalid. Server handler slots are not reused until both the handler has returned and its terminal frame has entered the writer. A handler ignoring cancellation therefore cannot create unbounded concurrent handlers by repeatedly opening and cancelling streams.

## Receiver-driven flow control

Credit counts only encoded Protobuf payload bytes in RESPONSE and DATA. It excludes the ten-byte physical frame header. REQUEST is one bounded frame and does not consume response credit. END, CANCEL, WINDOW_UPDATE, connection controls, and structured errors do not consume response credit.

The HELLO initial window advertises the client's receive capacity per response stream; WELCOME selects a value no greater than either peer's configured window. The default window is 1,048,576 payload bytes; the configured maximum is 8,388,608. Each response stream begins with that credit. A batch must fit the selected initial window. A sender debits payload bytes before writing a response frame and never writes a frame lacking credit.

The sender also limits each stream to eight unacknowledged RESPONSE/DATA frames, independently of byte credit and the outgoing queue. A FIFO retains each sent frame's remaining payload-byte charge. WINDOW_UPDATE may partially acknowledge a frame or coalesce several frames; only a fully acknowledged frame releases its slot. A stalled stream therefore cannot overflow an eight-batch receiver through arbitrarily many small frames while it still has byte credit. Other streams and controls remain eligible.

An otherwise empty Batch is encoded with an explicit `sequence=0` field, occupying two payload bytes. Its typed value remains unchanged, but byte-based acknowledgment can release its frame slot. This is ordinary Protobuf encoding within unchanged wire version 1, not a new frame, flag, or frame-count credit extension.

The receiver returns credit only when `Recv` or `RecvBatch` removes batches from its inbox. It coalesces consumed byte counts into WINDOW_UPDATE. The sender rejects zero updates and increments exceeding outstanding bytes. Comparing an increment with `window - availableCredit`, rather than adding unchecked integers, prevents overflow. Closing, cancelling, or finishing a stream does not replenish unused credit.

No semantic event is coalesced, dropped, or replayed by the wire core. If a receiver cannot enqueue a frame within its inbox or connection byte budget, it cancels that stream and returns `RESOURCE_EXHAUSTED`. Already acknowledged application consumption is never reported as unread. Replay and resynchronization belong to HISTORY and runtime semantics.

## Resource bounds and scheduling

Options may reduce limits but cannot raise these hard bounds:

- 32 active streams or handlers per connection.
- Eight queued outgoing data/request frames and eight queued incoming batches per stream.
- 8 MiB of pending encoded payload accounting per connection, including active request payloads and client receive-window reservations.
- A 64 KiB control reserve inside that budget; ordinary data and request payload accounting is limited to 8 MiB minus 64 KiB.
- A 64-entry connection control queue, plus bounded per-stream terminal, cancellation, and coalesced-credit state.

The pending-byte budget is not a total process heap promise. One bounded decoder frame, Protobuf object overhead, caller-owned batches, and executing handler state are additional memory. Encoding reserves pending capacity before allocating a queued payload. Active request bytes retain their reservation until the handler returns. An emission that cannot fit even after queued data drains fails explicitly rather than waiting on its own active request reservation.

Before admitting any client operation, the connection reserves its full negotiated receive window plus encoded request bytes against the ordinary-data budget. Incoming payload bytes consume that reservation rather than being charged twice. The reservation remains owned until terminal delivery and inbox drain, or explicit cancellation cleanup. This can limit admission before the 32-stream cap: with default 1 MiB windows and small requests, seven concurrent unconsumed operations fit, not eight. Excess admission returns `RESOURCE_EXHAUSTED` before sending REQUEST. A configured 8 MiB window exceeds the ordinary-data budget after the control reserve and cannot admit an operation. Consumers must drain or finish operations; the SDK does not silently shrink windows, retry, or discard batches to admit more.

One reader never waits for an application to consume a batch. One writer schedules eligible data streams round-robin. A credit-stalled stream is skipped. Reserved controls, stream cancellation, and consumed-byte updates are independent of data queues and credit. Connection controls alternate with ready per-stream controls, so a continuous PING/PONG queue cannot starve credit, cancellation, or terminal frames. GOAWAY remains urgent. The writer permits at most eight consecutive control selections before trying eligible data, so ordinary data also makes progress under control traffic. END and ordinary handler errors preserve preceding queued data; cancellation and request deadline expiry can bypass discarded unsent data.

A physical transport write cannot be preempted between frame bytes without corrupting framing. Control priority therefore cannot rescue a transport whose peer stops reading entirely. Heartbeat expiry or the bounded close grace period closes the transport and interrupts that write.

## Contexts, heartbeats, and shutdown

The context passed to Dial or Serve owns the connection lifetime, not just negotiation. Negotiation also has a timeout equal to the configured heartbeat timeout. Cancelling a request's context cancels only that operation. A caller deadline is propagated as a rounded-up millisecond request timeout when it is shorter than an existing timeout. A deadline beyond the 300,000 ms request limit is cut to that limit, so a long host deadline never makes a request exceed limits; the broker then ends the request at the limit. The server applies `Request.timeout_ms` to the handler context and retains that deadline after the handler returns until a terminal frame enters the writer. Queued responses therefore cannot pin a completed handler's stream beyond its request deadline. Cancelling a Recv context cancels its stream. Close and stream Close are idempotent.

Heartbeat defaults are a 15-second interval and 45-second timeout. If only one positive duration is set, the other is derived using a three-to-one timeout-to-interval ratio. Timeout must exceed interval. At most one PING is outstanding. PONG must match its token; unsolicited or mismatched PONG is invalid. Missing incoming traffic or an outstanding heartbeat past timeout terminates the transport, including a blocked writer. Application traffic does not excuse a missing PONG indefinitely.

Local connection Close sends GOAWAY when possible, cancels active handlers and streams, and closes the transport after sending that frame or after a 250-millisecond grace period. GOAWAY is a session termination notice, not a promise to drain active operations. The receiver rejects future operations and terminates its active session explicitly. END is the mechanism for graceful individual stream completion.

A transport disconnect wakes all blocked calls and emitters. Already decoded inbox batches remain readable before a later transport error. A stream that already received END retains successful completion even if the transport then disconnects. A handler must honor cancellation; Go cannot forcibly terminate an arbitrary handler goroutine. Serve cancels but does not indefinitely join an uncooperative handler.

## Error safety and validation

Handler errors of type `extension.Error` or `protocol.Error` carry safe status messages. Context cancellation and deadlines retain their standard meaning, including `errors.Is` on received statuses. Other errors become INTERNAL with `handler failed`; panic payloads are not exposed. Outgoing safe messages are limited to 512 UTF-8 bytes and shortened further when needed to fit the negotiated frame. A remaining-length limit below eight bytes cannot represent a non-OK status; such a failure disconnects instead. Malformed request Protobuf receives per-stream INVALID_ARGUMENT. Malformed batches, credit violations, and framing/state violations terminate the connection. There is no generic remote-command interpretation in this package.

Local framing and state violations use `protocol.FrameError`; structured operation statuses remain `protocol.Error`. Encoded sizes are bounded before narrowing to unsigned wire lengths or byte credit. Deadline propagation clones a request only when it shortens the transmitted timeout, leaving caller-owned requests unchanged.

Tests cover partial I/O, all twelve frame types, malformed and oversized frames, unknown types and flags, independent negotiation fixtures, concurrent unary requests, streaming HISTORY, stream quotas, queue exhaustion, credit overflow and control progress, cancellation, deadlines, disconnects, heartbeats, and blocked-write shutdown. Decoder fuzzing is bounded to 4,096-byte frames. Framing, generated Protobuf encoding/decoding, and full `net.Pipe` unary round trips have benchmarks. Test and benchmark results must be recorded by the integration owner; this document makes no performance or completed-runtime-validation claim.

## Read-only filesystem domain

`OPERATION_FILESYSTEM` is operation number 5. Its request selects probe `filesystem` and carries exactly one typed `FilesystemRequest` in `Request.filesystem` (field 15). Results use `Batch.filesystem` (field 14), with a matching typed unary result and broker instance ID. Filesystem requests reject legacy telemetry selectors rather than silently ignoring them. Unknown or missing operation payloads fail closed. The SDK rejects wrong or missing result variants and reports older peers as unsupported; it does not substitute a telemetry query.

Root discovery, stat, lazy directory pages, bounded regular-file ranges, and explicit continuation close are separate operations. Startup grants—not request paths, SSH credentials, or deployment directories—create authority. Native path components remain bytes with an explicit POSIX-byte or Windows-UTF16LE encoding. Display names are escaped text, never lookup keys.

The transport supplies each handler a response budget bounded by negotiated frame size, initial response credit, and pending-data limits. The filesystem runtime reserves its envelope before native work. Results respect encoded-byte limits independently of entry and file-range limits; requests are never silently shortened. File contents bypass telemetry cache, diffing, and history.

See [filesystem authority, lifecycle, native limitations, and acceptance](filesystem.md) and the [schema](../api/proto/broker/v1/filesystem.proto). This domain does not add client DATA frames, filesystem WATCH, file upload, or arbitrary execution.

## Native service-control and package domains

`OPERATION_SERVICE_CONTROL` is operation number 6. Probe `service.control` carries exactly one typed `ServiceControlRequest` in `Request.service_control` (field 16); its matching unary response uses `Batch.service_control` (field 15). Inspection and execution do not accept unrelated telemetry or filesystem selectors. Responses carry broker-instance identity and fresh native manager generation. See the [service-control contract](service-control.md) and [schema](../api/proto/broker/v1/service_control.proto).

`OPERATION_COLLECTION_POLICY` is operation number 14. Probe `collection.policy` carries exactly one `broker.policy.v1alpha1.CollectionPolicyRequest` (validate, load, unload or list) in `Request.collection_policy` (field 26) and no telemetry selectors; the unary response uses `Batch.collection_policy` (field 28), with the capability records of the policy's probes in `Batch.records` and at most 512 KiB in total. Records of a loaded policy's probes (`policy.<name>.<type>`) carry their deterministic protobuf encoding in `Record.payload` (field 30); `Descriptor.record_type` (field 16) names the message in the load result's schema and `Descriptor.policy` (field 17) the policy's name, version, digest and handle. A broker without the operation answers `unknown operation`, which the SDK reports as `UNSUPPORTED`. An older client never meets a payload record, because only a load in the same session creates those probes; it sees the new capability descriptors with unknown fields. See [collection policies](collection-policies.md).

Before invoking an `EXECUTE` or service-control handler, transport admission atomically reserves a full effective unary response allowance and output slot, including retained request bytes and concurrent output charges. Capacity pressure rejects the request before handler execution. The reservation transfers to actual encoded output or releases on finish, cancellation, abort, discard, and shutdown. Native mutation still needs its own runtime evidence allowance; neither credit reservation nor cancellation implies rollback or known native completion.

Package inventory remains an ordinary `packages` LIST/GET/polling-WATCH probe, not a mutation opcode. `Record.installed_package` is field 15 and preserves provider-qualified identity, native states, optional version/architecture/description, and weak revision evidence. A LIST response can be one page even when native enumeration evidence is complete: follow `NextCursor` before claiming the entire response is loaded. See the [package contract](packages.md) and [schema](../api/proto/broker/v1/packages.proto).
