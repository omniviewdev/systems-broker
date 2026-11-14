# Transient event history

`internal/history.Journal` retains events in memory for one ordered stream in one
broker instance. Create separate journals to give probes independent budgets and
sequence spaces. The broker does not create permanent history files or depend on
SQLite. Nothing here reconstructs activity before collection started.

## Limits and ownership

```go
journal := history.New(history.Limits{
    MaxRecords: 4096,
    MaxBytes:   16 << 20,
    MaxAge:     5 * time.Minute,
})
defer journal.Close()
```

Each nonpositive limit selects its bounded default: 4096 batches, 16 MiB of
protobuf wire bytes, and five minutes. `MaxRecords` counts retained `Batch`
messages, not individual telemetry records inside a batch. `MaxBytes` includes
all encoded batch fields and its assigned sequence. It is an encoded-payload
budget, not a claim that protobuf objects, strings, ring storage, mutexes, or
caller-owned copies consume no additional heap. Ring storage grows on demand and
never exceeds `MaxRecords` entries. Closing releases retained messages and ring
storage. Eviction clears references immediately. Count and byte eviction remove
only as much of the oldest prefix as necessary.

Age measures residence since append using the local clock, not collection wall
timestamps. Entries expire at age greater than or equal to `MaxAge`. Append,
replay, and bounds calls purge expired entries; an idle journal needs no cleanup
goroutine. Expired entries can remain allocated while the journal is completely
idle, but cannot exceed the count or byte budget and are never returned by reads.

Methods are concurrency-safe. `Append` clones its input and returns another
owned copy. `Replay` returns independent clones. A consumer can mutate returned
messages, nested records, and unknown fields without changing history. As with
other protobuf APIs, callers must not concurrently mutate an input while
`Append` reads it. Returned copies are owned by consumers and no longer count
against the journal's retention budget.

Append is amortized constant-time ring work plus protobuf sizing and two clones.
Replay indexes the requested sequence directly, then clones at most `limit`
batches. Expiry and pressure eviction cost one operation per removed entry.
The API does not spawn goroutines or perform I/O. Callers bound the batch they
collect and the positive replay limit they authorize; returned page allocations
remain their responsibility. Methods serialize under a mutex, including clones.

## Sequence, loss, and resume

`Append` replaces the supplied sequence with the next sequence, starting at one.
All other fields survive unchanged. In particular, collection start/end times,
source type, sampling interval, metadata limitations, partial status, and lost
event counts remain the collector's evidence. A journal does not infer coverage,
fill gaps, turn sampled sources into event-driven sources, or clear existing
`GAP`/resynchronization flags. An existing source-reported gap is retained and
replayed as an event; consumers must inspect those flags even when journal replay
itself succeeds.

`Replay(after, limit)` returns at most a positive `limit` of batches strictly
after `after`, in order. Zero means the start of this instance, not permission to
skip evicted events. A cursor immediately before the first retained event is
valid. A cursor older than that, a cursor in lost history, or a cursor beyond the
latest assigned sequence returns `history.ErrGap`, with no partial page. A
caught-up cursor returns an empty result. Invalid replay limits and nil append
inputs return explicit errors without consuming a sequence.

An oversized batch returns an error matching both `ErrTooLarge` and `ErrGap`.
It consumes its sequence and clears the retained prefix, so later events cannot
appear contiguous across that loss. The rejected batch is not cloned or retained.
Sequence exhaustion returns an error matching `ErrSequenceExhausted` and
`ErrGap`; the sequence never wraps. Start a new broker instance rather than reset
its sequence counter.

`Bounds()` returns `(firstRetained, latestAssigned, retainedWireBytes)` after age
purging. `firstRetained` is zero when nothing remains; `latestAssigned` still
includes oversized dropped batches. These bounds are point-in-time information,
not a retention lease. `Close()` is idempotent and makes append/replay return
`ErrClosed`; bounds retain the last sequence watermark with zero retained bytes.

A resume token is `(broker instance ID, probe ID, last applied sequence)`, never a
sequence alone. Runtime assigns the instance ID before appending and must reject
an old or mismatched instance ID before calling replay. A journal cannot infer a
broker restart from a sequence number: a new instance might reach the same
number. The runtime must never reuse a journal or instance ID across restarts.
On an instance mismatch or `ErrGap`, report a structured resynchronization error
and establish a fresh snapshot. Do not silently retry from the oldest available
batch and call that continuity. Do not replay across probes' sequence spaces.

## Application-side persistence

Applications may explicitly persist batches received from the client API. This
example uses length-delimited protobuf frames with a bounded frame size; no
database dependency is needed. Store the broker instance ID and probe ID with the
file's application-owned metadata, and reject batches with a different instance.
Use separate files per probe and broker instance. This code is application-side,
not an enabled broker persistence feature.

```go
package eventlog

import (
    "bufio"
    "errors"
    "io"
    "os"

    v1 "github.com/omniviewdev/systems-broker/api/v1"
    "google.golang.org/protobuf/encoding/protodelim"
    "google.golang.org/protobuf/proto"
)

const maxFrame = 16 << 20

// Append stores one complete Batch, including coverage and loss information.
// The application serializes calls and owns the file's retention policy.
func Append(file *os.File, instanceID string, batch *v1.Batch) error {
    if batch == nil || instanceID == "" || batch.InstanceId != instanceID {
        return errors.New("event log instance mismatch")
    }
    if proto.Size(batch) > maxFrame {
        return errors.New("event log frame exceeds limit")
    }
    if _, err := protodelim.MarshalTo(file, batch); err != nil {
        return err
    }
    return file.Sync() // Choose durability explicitly; batching sync is optional.
}

// Read streams one bounded frame at a time; apply must not discard gap flags.
func Read(file *os.File, instanceID string, apply func(*v1.Batch) error) error {
    reader := bufio.NewReader(file)
    decoder := protodelim.UnmarshalOptions{MaxSize: maxFrame}
    for {
        batch := new(v1.Batch)
        err := decoder.UnmarshalFrom(reader, batch)
        if errors.Is(err, io.EOF) {
            return nil
        }
        if err != nil {
            return err // Includes truncated frames; never skip damaged data.
        }
        if instanceID == "" || batch.InstanceId != instanceID {
            return errors.New("event log instance mismatch")
        }
        if err := apply(batch); err != nil {
            return err
        }
    }
}
```

Create the file with restrictive permissions, for example
`os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)`, at an
application-controlled path. The application must enforce directory permissions,
rotation, disk quotas, and retention for sensitive telemetry. A failed write or
sync leaves durability uncertain; do not advance a durable resume cursor until
the write is confirmed. A crash can leave a truncated final frame: surface that
failure and resynchronize rather than claiming the tail was saved. Persist and
check sequence progression as well as source gap flags when applying records.
Protobuf JSON via `protojson.Marshal` is another application-owned format; use
explicit framing and bounded decode sizes there too.

## Verification

The journal tests cover count/byte/age eviction, wrapped ring growth, paged replay,
future/stale cursors, sequence size boundaries and exhaustion, oversized loss,
coverage and ownership preservation, independent probes, concurrent access, and
close races.

Unit tests stay in package `history` so they can inject a local clock and sequence
watermark for deterministic age and overflow boundaries. Their package-level
`testpackage` exception is limited to that need; no public test hooks are exposed.
Each test owns its journal and injected state, so independent tests run in parallel.
Benchmarks use the external `history_test` package and exercise only the public API.

Integration owners can run:

```sh
GOWORK=off go test -race ./internal/history
GOWORK=off go test ./internal/history -run '^$' -bench 'Benchmark(Append|Replay)' -benchmem
```

Benchmarks measure append with eviction at several batch sizes and replay at
several page sizes with a late cursor. Benchmark output is evidence only when
those commands have actually run; this document claims no measured throughput.
