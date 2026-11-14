package history //nolint:testpackage // Tests inject private clocks and sequence watermarks for age and overflow.

import (
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func testBatch(id string) *v1.Batch {
	return &v1.Batch{
		InstanceId: "instance-one",
		Kind:       v1.EventKind_UPDATE,
		Records:    []*v1.Record{{Id: id}},
	}
}

func mustAppend(t *testing.T, j *Journal, batch *v1.Batch) *v1.Batch {
	t.Helper()
	out, err := j.Append(batch)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDefaultLimits(t *testing.T) {
	t.Parallel()
	for _, limits := range []Limits{{}, {MaxRecords: -1, MaxBytes: -1, MaxAge: -1}} {
		j := New(limits)
		if j.limits != (Limits{DefaultMaxRecords, DefaultMaxBytes, DefaultMaxAge}) {
			t.Fatalf("unbounded or unexpected defaults: %+v", j.limits)
		}
		if len(j.ring) != 0 {
			t.Fatal("constructor eagerly allocated ring")
		}
	}
}

func TestCountEvictionAndReplay(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxRecords: 3})
	for i := uint64(1); i <= 12; i++ {
		if got := mustAppend(t, j, testBatch("item")).GetSequence(); got != i {
			t.Fatalf("sequence = %d, want %d", got, i)
		}
	}
	first, last, size := j.Bounds()
	if first != 10 || last != 12 || size <= 0 || j.count != 3 {
		t.Fatalf("bounds = %d, %d, %d; count %d", first, last, size, j.count)
	}
	for _, after := range []uint64{0, 8, 13, math.MaxUint64} {
		if result, err := j.Replay(after, 2); !errors.Is(err, ErrGap) || result != nil {
			t.Fatalf("after %d: got %v, %v", after, result, err)
		}
	}
	page, err := j.Replay(9, 2)
	if err != nil || len(page) != 2 || page[0].GetSequence() != 10 || page[1].GetSequence() != 11 {
		t.Fatalf("first page = %v, %v", page, err)
	}
	page, err = j.Replay(11, math.MaxInt)
	if err != nil || len(page) != 1 || page[0].GetSequence() != 12 {
		t.Fatalf("last page = %v, %v", page, err)
	}
	page, err = j.Replay(12, 1)
	if err != nil || len(page) != 0 {
		t.Fatalf("caught up = %v, %v", page, err)
	}
}

func TestRingGrowthAcrossWrappedHead(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxRecords: 33, MaxBytes: 1 << 20})
	clock := time.Unix(100, 0)
	j.now = func() time.Time { return clock }
	for range 8 {
		mustAppend(t, j, testBatch("old"))
	}
	clock = clock.Add(DefaultMaxAge / 2)
	// Move the ring head without emptying it, then grow a wrapped ring.
	for range 3 {
		j.evict()
	}
	for range 28 {
		mustAppend(t, j, testBatch("new"))
	}
	page, err := j.Replay(3, 33)
	if err != nil || len(page) != 33 {
		t.Fatalf("replay = %d, %v", len(page), err)
	}
	for i, batch := range page {
		if batch.GetSequence() != uint64(i+4) {
			t.Fatalf("index %d sequence = %d", i, batch.GetSequence())
		}
	}
	if len(j.ring) > j.limits.MaxRecords {
		t.Fatalf("ring exceeds count limit: %d", len(j.ring))
	}
}

func TestByteEvictionAndExactAccounting(t *testing.T) {
	t.Parallel()
	batch := testBatch(strings.Repeat("x", 64))
	batch.Sequence = 1
	size := proto.Size(batch)
	batch.Sequence = math.MaxUint64 // Caller sequence must not inflate accounting.
	j := New(Limits{MaxRecords: 10, MaxBytes: size * 2})
	for range 3 {
		mustAppend(t, j, batch)
	}
	first, last, retained := j.Bounds()
	if first != 2 || last != 3 || retained != size*2 {
		t.Fatalf("bounds = %d, %d, %d; want 2, 3, %d", first, last, retained, size*2)
	}
	page, err := j.Replay(1, 10)
	if err != nil || len(page) != 2 {
		t.Fatalf("replay = %v, %v", page, err)
	}
	if proto.Size(page[0])+proto.Size(page[1]) != retained {
		t.Fatal("retained bytes differ from encoded bytes")
	}
	if batch.GetSequence() != math.MaxUint64 {
		t.Fatal("append changed caller sequence")
	}
}

func TestSequenceVarintByteBoundary(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxRecords: 1})
	j.last = 126
	first := mustAppend(t, j, &v1.Batch{})
	_, _, size := j.Bounds()
	if first.GetSequence() != 127 || size != proto.Size(first) || size != 2 {
		t.Fatalf("sequence 127 size = %d", size)
	}
	second := mustAppend(t, j, &v1.Batch{Sequence: math.MaxUint64})
	_, _, size = j.Bounds()
	if second.GetSequence() != 128 || size != proto.Size(second) || size != 3 {
		t.Fatalf("sequence 128 size = %d", size)
	}
}

func TestAgeEvictionOnReplay(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxAge: time.Minute})
	clock := time.Unix(100, 0)
	j.now = func() time.Time { return clock }
	// Collection wall time does not control retention: residence time does.
	mustAppend(t, j, &v1.Batch{CollectionStartUnixNano: 1, CollectionEndUnixNano: 2})
	clock = clock.Add(30 * time.Second)
	mustAppend(t, j, testBatch("new"))
	clock = clock.Add(30 * time.Second)
	if _, err := j.Replay(0, 10); !errors.Is(err, ErrGap) {
		t.Fatalf("expired first batch: %v", err)
	}
	page, err := j.Replay(1, 10)
	if err != nil || len(page) != 1 || page[0].GetSequence() != 2 {
		t.Fatalf("unexpired suffix = %v, %v", page, err)
	}
	clock = clock.Add(30 * time.Second)
	if _, replayErr := j.Replay(1, 10); !errors.Is(replayErr, ErrGap) {
		t.Fatalf("expired all batches: %v", replayErr)
	}
	page, err = j.Replay(2, 10)
	if err != nil || len(page) != 0 {
		t.Fatalf("watermark retained after age expiry: %v, %v", page, err)
	}
}

func TestAgeEvictionOnBoundsAndAppend(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"bounds", "append"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			j := New(Limits{MaxAge: time.Second})
			clock := time.Unix(100, 0)
			j.now = func() time.Time { return clock }
			mustAppend(t, j, testBatch("old"))
			clock = clock.Add(time.Second)
			if path == "append" {
				mustAppend(t, j, testBatch("new"))
			}
			first, last, size := j.Bounds()
			if path == "bounds" && (first != 0 || last != 1 || size != 0) {
				t.Fatalf("empty bounds = %d, %d, %d", first, last, size)
			}
			if path == "append" && (first != 2 || last != 2 || j.count != 1) {
				t.Fatalf("append bounds = %d, %d, %d", first, last, size)
			}
		})
	}
}

func TestOwnershipAndCoverage(t *testing.T) {
	t.Parallel()
	j := New(Limits{})
	batch := &v1.Batch{
		Metadata: &v1.Metadata{Source: "native", Partial: true, Limitations: []string{"restricted"}},
		Records: []*v1.Record{{Id: "p1", Value: &v1.Record_Process{Process: &v1.Process{
			Ref: &v1.ProcessRef{Pid: 17, StartToken: 42}, Arguments: []string{"first", "second"},
		}}}},
		NextCursor: "next", Kind: v1.EventKind_GAP, Sequence: 200,
		InstanceId: "instance-one", SyncState: v1.SyncState_GAP_DETECTED, Lost: 7,
		CollectionStartUnixNano: 10, CollectionEndUnixNano: 20, IntervalMs: 100,
		SourceType: "event-driven",
	}
	unknown := protowire.AppendTag(nil, 100, protowire.BytesType)
	unknown = protowire.AppendBytes(unknown, []byte("opaque"))
	batch.ProtoReflect().SetUnknown(unknown)
	expected := proto.CloneOf(batch)
	expected.Sequence = 1
	out := mustAppend(t, j, batch)
	if !proto.Equal(out, expected) || batch.GetSequence() != 200 {
		t.Fatal("append changed coverage or caller-owned sequence")
	}
	batch.GetMetadata().GetLimitations()[0] = "changed input"
	batch.GetRecords()[0].GetProcess().GetRef().Pid = 99
	batch.ProtoReflect().GetUnknown()[len(unknown)-1] = 'X'
	out.GetRecords()[0].GetProcess().GetArguments()[0] = "changed output"
	out.GetMetadata().Source = "changed output"
	out.ProtoReflect().GetUnknown()[len(unknown)-1] = 'Y'
	page, err := j.Replay(0, 1)
	if err != nil || len(page) != 1 || !proto.Equal(page[0], expected) {
		t.Fatalf("journal mutated through append ownership: %v, %v", page, err)
	}
	page[0].GetRecords()[0].Id = "changed replay"
	page[0].GetMetadata().GetLimitations()[0] = "changed replay"
	page[0].ProtoReflect().GetUnknown()[len(unknown)-1] = 'Z'
	again, err := j.Replay(0, 1)
	if err != nil || !proto.Equal(again[0], expected) {
		t.Fatalf("journal mutated through replay ownership: %v, %v", again, err)
	}
}

func TestOversizeConsumesSequenceAndSignalsGap(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxBytes: 64})
	mustAppend(t, j, &v1.Batch{})
	large := testBatch(strings.Repeat("x", 65))
	out, err := j.Append(large)
	if out != nil || !errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrGap) {
		t.Fatalf("oversize = %v, %v", out, err)
	}
	if large.GetSequence() != 0 {
		t.Fatal("rejected append changed caller")
	}
	if first, last, size := j.Bounds(); first != 0 || last != 2 || size != 0 {
		t.Fatalf("oversize bounds = %d, %d, %d", first, last, size)
	}
	for _, after := range []uint64{0, 1} {
		if _, replayErr := j.Replay(after, 1); !errors.Is(replayErr, ErrGap) {
			t.Fatalf("after %d crossed dropped batch: %v", after, replayErr)
		}
	}
	if got := mustAppend(t, j, &v1.Batch{}).GetSequence(); got != 3 {
		t.Fatalf("sequence reused after loss: %d", got)
	}
	if _, replayErr := j.Replay(1, 1); !errors.Is(replayErr, ErrGap) {
		t.Fatalf("replay hid missing sequence 2: %v", replayErr)
	}
	page, err := j.Replay(2, 1)
	if err != nil || len(page) != 1 || page[0].GetSequence() != 3 {
		t.Fatalf("replay after acknowledged gap = %v, %v", page, err)
	}
}

func TestOversizeAssignedSequenceBoundary(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxBytes: 2})
	j.last = 126
	mustAppend(t, j, &v1.Batch{})
	if _, err := j.Append(&v1.Batch{}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("sequence growth bypassed byte limit: %v", err)
	}
	if _, last, size := j.Bounds(); last != 128 || size != 0 {
		t.Fatalf("rejected boundary bounds = %d, %d", last, size)
	}
}

func TestSequenceExhaustion(t *testing.T) {
	t.Parallel()
	j := New(Limits{})
	j.last = math.MaxUint64 - 1
	if got := mustAppend(t, j, &v1.Batch{}).GetSequence(); got != math.MaxUint64 {
		t.Fatalf("last usable sequence = %d", got)
	}
	for range 2 {
		if _, err := j.Append(&v1.Batch{}); !errors.Is(err, ErrSequenceExhausted) || !errors.Is(err, ErrGap) {
			t.Fatalf("exhaustion = %v", err)
		}
	}
	page, err := j.Replay(math.MaxUint64-1, 1)
	if err != nil || len(page) != 1 || page[0].GetSequence() != math.MaxUint64 {
		t.Fatalf("last batch lost at exhaustion: %v, %v", page, err)
	}
	page, err = j.Replay(math.MaxUint64, 1)
	if err != nil || len(page) != 0 {
		t.Fatalf("exhausted caught-up replay = %v, %v", page, err)
	}
}

func TestEmptyInvalidAndClose(t *testing.T) {
	t.Parallel()
	j := New(Limits{})
	if first, last, size := j.Bounds(); first != 0 || last != 0 || size != 0 {
		t.Fatalf("empty bounds = %d, %d, %d", first, last, size)
	}
	if page, err := j.Replay(0, 1); err != nil || len(page) != 0 {
		t.Fatalf("empty replay = %v, %v", page, err)
	}
	if _, err := j.Replay(1, 1); !errors.Is(err, ErrGap) {
		t.Fatalf("future empty cursor = %v", err)
	}
	for _, limit := range []int{0, -1, math.MinInt} {
		if _, err := j.Replay(0, limit); !errors.Is(err, ErrInvalidLimit) {
			t.Fatalf("invalid replay limit %d: %v", limit, err)
		}
	}
	if _, err := j.Append(nil); !errors.Is(err, ErrInvalidBatch) {
		t.Fatalf("nil append = %v", err)
	}
	mustAppend(t, j, &v1.Batch{})
	j.Close()
	j.Close()
	if first, last, size := j.Bounds(); first != 0 || last != 1 || size != 0 {
		t.Fatalf("closed bounds = %d, %d, %d", first, last, size)
	}
	if j.ring != nil {
		t.Fatal("close retained ring storage")
	}
	if _, err := j.Append(&v1.Batch{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed append = %v", err)
	}
	if _, err := j.Replay(0, 1); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed replay = %v", err)
	}
}

func TestConcurrentAppendReplay(t *testing.T) {
	t.Parallel()
	const writers, readers, perWriter = 8, 4, 100
	j := New(Limits{MaxRecords: writers * perWriter, MaxBytes: 1 << 20})
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			<-start
			appendConcurrentBatches(t, j, perWriter)
		})
	}
	for range readers {
		wg.Go(func() {
			<-start
			replayConcurrentBatches(t, j, perWriter)
		})
	}
	close(start)
	wg.Wait()
	page, err := j.Replay(0, writers*perWriter)
	if err != nil || len(page) != writers*perWriter {
		t.Fatalf("final replay = %d, %v", len(page), err)
	}
	for i, batch := range page {
		if batch.GetSequence() != uint64(i+1) || batch.GetRecords()[0].GetId() != "concurrent" {
			t.Fatalf("final sequence %d = %v", i, batch)
		}
	}
}

func appendConcurrentBatches(t *testing.T, j *Journal, count int) {
	t.Helper()
	for range count {
		batch, err := j.Append(testBatch("concurrent"))
		if err != nil {
			t.Errorf("append: %v", err)
			return
		}
		batch.GetRecords()[0].Id = "mutated caller output"
	}
}

func replayConcurrentBatches(t *testing.T, j *Journal, count int) {
	t.Helper()
	var after uint64
	for range count {
		page, err := j.Replay(after, 7)
		if err != nil {
			t.Errorf("replay: %v", err)
			return
		}
		for _, batch := range page {
			if batch.GetSequence() != after+1 || batch.GetRecords()[0].GetId() != "concurrent" {
				t.Errorf("corrupt replay sequence %d after %d", batch.GetSequence(), after)
				return
			}
			after = batch.GetSequence()
			batch.GetRecords()[0].Id = "mutated reader output"
		}
		j.Bounds()
	}
}

func TestConcurrentCloseAndEviction(t *testing.T) {
	t.Parallel()
	j := New(Limits{MaxRecords: 2, MaxBytes: 64})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				_, err := j.Append(testBatch("x"))
				if err != nil && !errors.Is(err, ErrClosed) {
					t.Errorf("append: %v", err)
				}
				_, err = j.Replay(0, 1)
				if err != nil && !errors.Is(err, ErrGap) && !errors.Is(err, ErrClosed) {
					t.Errorf("replay: %v", err)
				}
				j.Bounds()
			}
		})
	}
	wg.Go(j.Close)
	wg.Wait()
	if first, _, size := j.Bounds(); first != 0 || size != 0 {
		t.Fatalf("close failed to clear: %d, %d", first, size)
	}
}

func TestPerProbeJournalsAreIndependent(t *testing.T) {
	t.Parallel()
	processes := New(Limits{MaxRecords: 1})
	sockets := New(Limits{MaxRecords: 10})
	mustAppend(t, processes, testBatch("process-1"))
	mustAppend(t, processes, testBatch("process-2"))
	if got := mustAppend(t, sockets, testBatch("socket-1")).GetSequence(); got != 1 {
		t.Fatalf("probe sequence leaked: %d", got)
	}
	if _, err := processes.Replay(0, 1); !errors.Is(err, ErrGap) {
		t.Fatalf("process eviction = %v", err)
	}
	if page, err := sockets.Replay(0, 1); err != nil || len(page) != 1 {
		t.Fatalf("process eviction leaked to sockets: %v, %v", page, err)
	}
}
