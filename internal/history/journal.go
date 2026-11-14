// Package history holds bounded, transient event journals for one broker instance.
package history

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	DefaultMaxRecords = 4096
	DefaultMaxBytes   = 16 << 20
	DefaultMaxAge     = 5 * time.Minute
)

const (
	sequenceFieldNumber = 5
	initialRingCapacity = 8
	ringGrowthFactor    = 2
)

var (
	// ErrGap means replay cannot prove continuity. Establish a new snapshot.
	ErrGap               = errors.New("history gap: resynchronization required")
	ErrClosed            = errors.New("history journal closed")
	ErrTooLarge          = errors.New("history batch exceeds byte limit")
	ErrSequenceExhausted = errors.New("history sequence exhausted")
	ErrInvalidBatch      = errors.New("history batch is nil")
	ErrInvalidLimit      = errors.New("history replay limit must be positive")
)

// Limits bounds retained batches, their protobuf wire bytes, and their residence
// time. Nonpositive fields select the corresponding bounded default. MaxRecords
// counts batches, not the individual telemetry records inside each batch.
type Limits struct {
	MaxRecords int
	MaxBytes   int
	MaxAge     time.Duration
}

type entry struct {
	batch    *v1.Batch
	bytes    int
	appended time.Time
}

// Journal is safe for concurrent use. It owns all retained messages and never
// exposes them. A Journal belongs to exactly one broker instance and one ordered
// stream (normally one probe). Its zero value is not usable; use New.
type Journal struct {
	mu     sync.Mutex
	limits Limits
	ring   []entry
	head   int
	count  int
	bytes  int
	last   uint64
	closed bool
	now    func() time.Time
}

func New(limits Limits) *Journal {
	if limits.MaxRecords <= 0 {
		limits.MaxRecords = DefaultMaxRecords
	}
	if limits.MaxBytes <= 0 {
		limits.MaxBytes = DefaultMaxBytes
	}
	if limits.MaxAge <= 0 {
		limits.MaxAge = DefaultMaxAge
	}
	return &Journal{limits: limits, now: time.Now}
}

// Append assigns the next sequence, retaining an owned clone and returning a
// separate clone. The input must not be concurrently modified during this call.
// All other fields, including coverage, instance ID, loss, and unknown protobuf
// fields, are preserved. Runtime sets and checks the broker instance ID.
//
// An oversized batch consumes a sequence and clears the retained prefix: callers
// receive both ErrTooLarge and ErrGap, never apparent continuity across the loss.
// Exhaustion never wraps a sequence and requires a new broker instance.
func (j *Journal) Append(batch *v1.Batch) (*v1.Batch, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, ErrClosed
	}
	if batch == nil {
		return nil, ErrInvalidBatch
	}
	now := j.now()
	j.purge(now)
	if j.last == ^uint64(0) {
		return nil, fmt.Errorf("%w: %w", ErrGap, ErrSequenceExhausted)
	}
	next := j.last + 1
	// Calculate the assigned sequence's wire size without cloning an input that
	// cannot fit. No caller-owned fields are changed, even on rejected appends.
	size := proto.Size(batch)
	if sequence := batch.GetSequence(); sequence != 0 {
		size -= protowire.SizeTag(sequenceFieldNumber) + protowire.SizeVarint(sequence)
	}
	size += protowire.SizeTag(sequenceFieldNumber) + protowire.SizeVarint(next)
	j.last = next
	if size > j.limits.MaxBytes {
		j.clear()
		return nil, fmt.Errorf("%w: %w (%d > %d bytes)", ErrGap, ErrTooLarge, size, j.limits.MaxBytes)
	}

	for j.count > 0 && (j.count == j.limits.MaxRecords || j.bytes > j.limits.MaxBytes-size) {
		j.evict()
	}
	if j.count == len(j.ring) {
		j.grow()
	}
	owned := proto.CloneOf(batch)
	owned.Sequence = next
	index := (j.head + j.count) % len(j.ring)
	j.ring[index] = entry{batch: owned, bytes: size, appended: now}
	j.count++
	j.bytes += size
	return proto.CloneOf(owned), nil
}

// Replay returns at most limit owned copies strictly after after, in sequence
// order. A positive limit is required. An evicted cursor, lost batch, or cursor
// beyond this journal's latest sequence returns ErrGap without partial results.
// after == 0 means the start of this instance, not "skip missing history".
func (j *Journal) Replay(after uint64, limit int) ([]*v1.Batch, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil, ErrClosed
	}
	j.purge(j.now())
	if limit <= 0 {
		return nil, ErrInvalidLimit
	}
	if after > j.last {
		return nil, ErrGap
	}
	if after == j.last {
		return nil, nil
	}
	if j.count == 0 || after < j.ring[j.head].batch.GetSequence()-1 {
		return nil, ErrGap
	}

	// Retained entries always form a contiguous suffix. Direct indexing avoids
	// scanning older entries when clients page through large retained histories.
	offset64 := after + 1 - j.ring[j.head].batch.GetSequence()
	if offset64 > math.MaxInt {
		return nil, ErrGap
	}
	offset := int(offset64)
	n := min(limit, j.count-offset)
	result := make([]*v1.Batch, n)
	for i := range result {
		result[i] = proto.CloneOf(j.ring[(j.head+offset+i)%len(j.ring)].batch)
	}
	return result, nil
}

// Bounds purges expired entries and reports the first retained sequence (zero
// when empty), latest assigned sequence (including a rejected oversized batch),
// and retained protobuf wire bytes. These are point-in-time, not a replay lease.
func (j *Journal) Bounds() (uint64, uint64, int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.closed {
		j.purge(j.now())
	}
	var first uint64
	if j.count > 0 {
		first = j.ring[j.head].batch.GetSequence()
	}
	return first, j.last, j.bytes
}

// Close is idempotent, releases all retained messages and ring storage, and
// rejects further appends and replays. The sequence watermark remains observable.
func (j *Journal) Close() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.closed = true
	j.clear()
	j.ring = nil
}

func (j *Journal) purge(now time.Time) {
	for j.count > 0 && now.Sub(j.ring[j.head].appended) >= j.limits.MaxAge {
		j.evict()
	}
}

func (j *Journal) evict() {
	j.bytes -= j.ring[j.head].bytes
	j.ring[j.head] = entry{}
	j.head = (j.head + 1) % len(j.ring)
	j.count--
	if j.count == 0 {
		j.head = 0
	}
}

func (j *Journal) clear() {
	for j.count > 0 {
		j.evict()
	}
}

func (j *Journal) grow() {
	capacity := min(initialRingCapacity, j.limits.MaxRecords)
	if len(j.ring) > 0 {
		capacity = j.limits.MaxRecords
		if len(j.ring) <= j.limits.MaxRecords/ringGrowthFactor {
			capacity = len(j.ring) * ringGrowthFactor
		}
	}
	ring := make([]entry, capacity)
	if j.count > 0 {
		n := copy(ring, j.ring[j.head:])
		copy(ring[n:], j.ring[:j.head])
	}
	j.ring = ring
	j.head = 0
}
