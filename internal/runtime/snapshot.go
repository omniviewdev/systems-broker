package runtime

import (
	"encoding/base64"
	"slices"
	"sort"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	recordsFieldNumber    = 2
	nextCursorFieldNumber = 3
)

func copyEnvelope(batch *v1.Batch) *v1.Batch {
	out := &v1.Batch{
		Metadata:                   batch.GetMetadata(),
		InstanceId:                 batch.GetInstanceId(),
		SourceGeneration:           batch.GetSourceGeneration(),
		SyncState:                  batch.GetSyncState(),
		Lost:                       batch.GetLost(),
		CollectionStartUnixNano:    batch.GetCollectionStartUnixNano(),
		CollectionEndUnixNano:      batch.GetCollectionEndUnixNano(),
		CollectionStartMonotonicNs: batch.GetCollectionStartMonotonicNs(),
		CollectionEndMonotonicNs:   batch.GetCollectionEndMonotonicNs(),
		IntervalMs:                 batch.GetIntervalMs(),
		SourceType:                 batch.GetSourceType(),
		IoPressure:                 batch.GetIoPressure(),
	}
	if batch != nil {
		out.ProtoReflect().SetUnknown(batch.ProtoReflect().GetUnknown())
	}

	return out
}

func recordWireSize(record *v1.Record) int {
	return protowire.SizeTag(recordsFieldNumber) + protowire.SizeBytes(proto.Size(record))
}

func compareRecordIDs(left, right *v1.Record) int {
	return strings.Compare(left.GetId(), right.GetId())
}

func sortedRecords(records []*v1.Record) []*v1.Record {
	if slices.IsSortedFunc(records, compareRecordIDs) {
		return records
	}
	out := slices.Clone(records)
	slices.SortFunc(out, compareRecordIDs)

	return out
}

func diff(old, current map[string]*v1.Record, envelope *v1.Batch) []*v1.Batch {
	var creates, updates, deletes []*v1.Record
	for id, record := range current {
		previous := old[id]
		switch {
		case previous == nil:
			creates = append(creates, record)
		case !proto.Equal(previous, record):
			updates = append(updates, record)
		}
	}
	for id := range old {
		if current[id] == nil {
			deletes = append(deletes, &v1.Record{Id: id})
		}
	}

	changes := []struct {
		kind    v1.EventKind
		records []*v1.Record
	}{
		{kind: v1.EventKind_CREATE, records: creates},
		{kind: v1.EventKind_UPDATE, records: updates},
		{kind: v1.EventKind_DELETE, records: deletes},
	}
	var out []*v1.Batch
	for _, change := range changes {
		slices.SortFunc(change.records, compareRecordIDs)
		var bounded bool
		out, bounded = appendDeltaChunks(out, change.records, change.kind, envelope)
		if !bounded {
			return []*v1.Batch{snapshotGap(envelope)}
		}
	}

	return out
}

func appendDeltaChunks(
	out []*v1.Batch,
	records []*v1.Record,
	kind v1.EventKind,
	envelope *v1.Batch,
) ([]*v1.Batch, bool) {
	for len(records) > 0 {
		batch := copyEnvelope(envelope)
		batch.Kind = kind
		// Journal.Append assigns a sequence after this chunk is sized.
		budget := maxBatchBytes - proto.Size(batch) - maxSequenceFieldBytes
		end := recordChunkEnd(records, budget)
		if end == 0 {
			return out, false
		}
		batch.Records = records[:end]
		out = append(out, batch)
		records = records[end:]
	}

	return out, true
}

func recordChunkEnd(records []*v1.Record, budget int) int {
	end := 0
	for end < min(len(records), maxChunkRecords) {
		size := recordWireSize(records[end])
		if size > budget {
			break
		}
		budget -= size
		end++
	}

	return end
}

func snapshotGap(envelope *v1.Batch) *v1.Batch {
	gap := copyEnvelope(envelope)
	gap.Kind = v1.EventKind_GAP
	gap.SyncState = v1.SyncState_SYNC_RESYNC_REQUIRED
	gap.Lost = 1
	if proto.Size(gap)+maxSequenceFieldBytes > maxBatchBytes {
		// Do not turn oversized metadata into another oversized error frame.
		gap = &v1.Batch{Kind: v1.EventKind_GAP, SyncState: v1.SyncState_SYNC_RESYNC_REQUIRED, Lost: 1}
		if len(envelope.GetInstanceId()) <= maxInstanceIDBytes {
			gap.InstanceId = envelope.GetInstanceId()
		}
		if len(envelope.GetSourceGeneration()) <= maxSourceGenerationBytes {
			gap.SourceGeneration = envelope.GetSourceGeneration()
		}
	}

	return gap
}

func sendSnapshot(current *snapshot, emit func(*v1.Batch) error) error {
	return sendSnapshotWithin(current, maxBatchBytes, emit)
}

func sendSnapshotWithin(current *snapshot, budget int, emit func(*v1.Batch) error) error {
	end := copyEnvelope(current.batch)
	end.Kind = v1.EventKind_SNAPSHOT_END
	end.Sequence = current.sequence
	if proto.Size(end) > budget {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "snapshot metadata exceeds frame budget")
	}
	start := copyEnvelope(current.batch)
	start.Kind = v1.EventKind_SNAPSHOT_START
	start.Sequence = current.sequence
	if err := emit(start); err != nil {
		return err
	}
	if err := sendSnapshotRecords(current, budget, emit); err != nil {
		return err
	}

	return emit(end)
}

func sendSnapshotRecords(current *snapshot, budget int, emit func(*v1.Batch) error) error {
	records := current.batch.GetRecords()
	for len(records) > 0 {
		batch := copyEnvelope(current.batch)
		batch.Kind = v1.EventKind_SNAPSHOT
		batch.Sequence = current.sequence
		end := recordChunkEnd(records, budget-proto.Size(batch))
		if end == 0 {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "single resource exceeds frame budget")
		}
		batch.Records = records[:end]
		if err := emit(batch); err != nil {
			return err
		}
		records = records[end:]
	}

	return nil
}

func page(batch *v1.Batch, q *v1.Request, key string) (*v1.Batch, error) {
	return pageWithin(batch, q, key, maxBatchBytes)
}

func pageWithin(batch *v1.Batch, q *v1.Request, key string, budget int) (*v1.Batch, error) {
	if q.GetOperation() == v1.Operation_GET {
		return getRecord(batch, q.GetId())
	}
	after, err := cursorAfter(q.GetCursor(), key)
	if err != nil {
		return nil, err
	}
	out := copyEnvelope(batch)
	size := proto.Size(out)
	if size > budget {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "snapshot metadata exceeds frame budget")
	}
	records := sortedRecords(batch.GetRecords())
	start := sort.Search(len(records), func(index int) bool { return records[index].GetId() > after })
	end := start + min(int(defaultLimit(q.GetLimit())), len(records)-start)
	next := start
	for next < end {
		recordBytes := recordWireSize(records[next])
		cursorBytes := 0
		if next+1 < len(records) {
			cursorBytes = cursorWireSize(key, records[next].GetId())
		}
		if size+recordBytes+cursorBytes > budget {
			break
		}
		size += recordBytes
		next++
	}
	if next == start && start < end {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "single resource exceeds frame budget")
	}
	out.Records = records[start:next]
	if next < len(records) && next > start {
		out.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(key + "\n" + records[next-1].GetId()))
	}

	return out, nil
}

func getRecord(batch *v1.Batch, id string) (*v1.Batch, error) {
	for _, record := range batch.GetRecords() {
		if record.GetId() != id {
			continue
		}
		out := copyEnvelope(batch)
		out.Records = []*v1.Record{record}
		if proto.Size(out) > maxBatchBytes {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "single resource exceeds frame budget")
		}

		return out, nil
	}

	return nil, extension.Status(v1.Code_NOT_FOUND, "resource not found")
}

func cursorAfter(cursor, key string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", extension.Status(v1.Code_INVALID_ARGUMENT, "invalid cursor")
	}
	query, after, found := strings.Cut(string(raw), "\n")
	if !found || query != key {
		return "", extension.Status(v1.Code_INVALID_ARGUMENT, "cursor query mismatch")
	}

	return after, nil
}

func cursorWireSize(key, id string) int {
	encodedBytes := base64.RawURLEncoding.EncodedLen(len(key) + len("\n") + len(id))

	return protowire.SizeTag(nextCursorFieldNumber) + protowire.SizeBytes(encodedBytes)
}
