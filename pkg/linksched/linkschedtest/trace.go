package linkschedtest

import (
	"fmt"
	"sync"
	"time"
)

// Class mirrors the classes of the contract (section 4) with the same values.
// The judge has its own copy so that it knows nothing of the core.
type Class uint8

// The classes, in order. A lower value goes first. Zero is not a class.
const (
	Interactive Class = iota + 1
	Health
	View
	Background
	Bulk
)

func (c Class) String() string {
	switch c {
	case Interactive:
		return "Interactive"
	case Health:
		return "Health"
	case View:
		return "View"
	case Background:
		return "Background"
	case Bulk:
		return "Bulk"
	}
	return fmt.Sprintf("Class(%d)", uint8(c))
}

func (c Class) valid() bool { return c >= Interactive && c <= Bulk }

// tier is the rank in the order of section 4: Interactive and Health share the first tier.
func (c Class) tier() int {
	if c == Interactive {
		return 0
	}
	return int(c) - int(Health)
}

// LinkState mirrors the link states of section 6.
type LinkState uint8

// The link states.
const (
	Unknown LinkState = iota
	Normal
	Constrained
)

func (s LinkState) String() string {
	switch s {
	case Unknown:
		return "Unknown"
	case Normal:
		return "Normal"
	case Constrained:
		return "Constrained"
	}
	return fmt.Sprintf("LinkState(%d)", uint8(s))
}

// SampleKind mirrors the sample kinds of section 8.
type SampleKind uint8

// The sample kinds.
const (
	SampleRoundTrip SampleKind = iota + 1
	SampleFirstByte
	SampleTransfer
	SampleConnectionLost
)

// ErrKind names the error that ended a request, by the errors of section 8.
type ErrKind uint8

// The errors a request can end with.
const (
	ErrNone     ErrKind = iota
	ErrCanceled         // the caller's context was cancelled while the request waited
	ErrWaitMax          // MaxWait ended the wait: matches ErrLinkWait
	// ErrWaitDeadline: the caller's deadline passed while the request waited;
	// a *WaitError that matches ErrLinkWait and [context.DeadlineExceeded].
	ErrWaitDeadline
	ErrClosed  // Close ended the request
	ErrInvalid // ErrInvalidRequest
	ErrLimit   // ErrLimit of SetView
)

func (k ErrKind) String() string {
	return [...]string{"none", "canceled", "wait-max", "wait-deadline", "closed", "invalid", "limit"}[k]
}

// Kind is the kind of a trace event. Input events record what the test did;
// output events record what the scheduler answered.
type Kind uint8

// The kinds of events.
const (
	// EvRequest (input): Acquire, or Do with a Join string, was called.
	EvRequest Kind = iota + 1
	// EvGrant (output): a request got its grant. Class is Grant.Class() at that time,
	// or 0 when the driver cannot see it; Deadline is the deadline of Grant.Context().
	EvGrant
	// EvJoin (output): a request joined the queued or running work To.
	EvJoin
	// EvFail (output): a request ended without a grant, with Err; Waited from the WaitError.
	EvFail
	// EvDone (input): Grant.Done with Usage. For joined work, the end of the shared fn.
	EvDone
	// EvRaise (input): Grant.Raise(Class), or a raise of a waiting request.
	EvRaise
	// EvCancel (input): the caller's context was cancelled; for joined work the caller leaves.
	EvCancel
	// EvChunk (input): Grant.Wait(Bytes) was called.
	EvChunk
	// EvChunkGrant (output): that Wait returned nil.
	EvChunkGrant
	// EvViewSet (input and output): SetView; Err is its result (ErrNone or ErrLimit).
	EvViewSet
	// EvViewClose (input): CloseView.
	EvViewClose
	// EvSample (input): Observe.
	EvSample
	// EvBudget (input): SetBudget. A zero Budget removes it.
	EvBudget
	// EvState (output): Observer.StateChanged.
	EvState
	// EvHeldLong (output): Observer.GrantHeldLong.
	EvHeldLong
	// EvSnapshot (output): one GroupSnapshot from Snapshot().
	EvSnapshot
	// EvClose (input): Close.
	EvClose
	// EvYield (output): in Constrained a transfer gave its place back between two chunks, while View or
	// Background work waited. The place is free and the transfer waits for one again, as Bulk, until
	// EvRegrant. EvChunk was recorded before.
	EvYield
	// EvRegrant (output): a transfer that gave its place back got a place again. Class is the class it
	// was granted in, or 0 when the driver cannot see it. The chunk follows as EvChunkGrant.
	EvRegrant
	// EvPace (output): a transfer that gave its place back sleeps for its pace or for a paused budget. It waits
	// for no place until it asks again: EvAsk, or EvRegrant when the place is free at once.
	EvPace
	// EvAsk (output): a transfer that gave its place back asks for one and waits in the queue of its class.
	EvAsk
)

func (k Kind) String() string {
	names := [...]string{
		"",
		"request",
		"grant",
		"join",
		"fail",
		"done",
		"raise",
		"cancel",
		"chunk",
		"chunk-grant",
		"view-set",
		"view-close",
		"sample",
		"budget",
		"state",
		"held-long",
		"snapshot",
		"close",
		"yield",
		"regrant",
		"pace",
		"ask",
	}
	if int(k) < len(names) && k != 0 {
		return names[k]
	}
	return fmt.Sprintf("Kind(%d)", uint8(k))
}

// ID names one request in a trace. The driver chooses it; it must be unique.
type ID uint64

// NoDeadline in Event.Deadline of a grant means that the grant's context has no deadline.
const NoDeadline time.Duration = -1

// Usage mirrors the Usage of section 8.
type Usage struct {
	BytesSent     int64
	BytesReceived int64
	Duration      time.Duration
	FirstByte     time.Duration
}

// Limit mirrors the Limit of section 8.
type Limit struct {
	BytesPerSecond int64
	Places         int
	Paused         bool
}

// Budget mirrors the Budget of section 8, with Until as a time of the trace.
// Its zero value removes a budget.
type Budget struct {
	Until    time.Duration
	Total    Limit
	PerClass map[Class]Limit
}

func (b Budget) zero() bool {
	return b.Until == 0 && b.Total == (Limit{}) && len(b.PerClass) == 0
}

// State mirrors the State of section 8, with Since as a time of the trace.
type State struct {
	Link    LinkState
	Since   time.Duration
	Old     bool
	Stretch float64
	Budget  bool
}

// Sample mirrors the Sample of section 8. Its time is the time of the event.
type Sample struct {
	Kind  SampleKind
	Time  time.Duration
	Bytes int64
	// At is the time of the sample, as a time of the trace, when it differs from the time of the event: a
	// sample that comes late, or one dated in the future. HasAt says that At is set.
	At    time.Duration
	HasAt bool
}

// Snapshot is one GroupSnapshot of section 8.
type Snapshot struct {
	Places  int
	Waiting map[Class]int
	Running map[Class]int
	State   State
	// OverBudget is the bytes above the budget that the group counts, from the floor and from running work.
	OverBudget int64
}

// Plan is a part of a generated workload, not of a recorded trace: it says
// how the driver runs a request once it is granted.
type Plan struct {
	Run   time.Duration // the driver calls Done this long after the grant
	Usage Usage         // what Done reports
	// Chunks, if above zero, makes the work a transfer that calls Wait for
	// Chunks chunks of Usage bytes divided evenly, spread over Run.
	Chunks int
}

// Event is one entry of a trace. At is the time since the start of the trace.
// Which fields matter depends on Kind; the others stay zero.
type Event struct {
	At   time.Duration
	Kind Kind
	ID   ID

	// Request fields (EvRequest).
	Class          Class // also EvGrant, EvRaise, EvHeldLong
	Group          string
	Key            string
	Resources      []string // also EvViewSet
	EstimatedBytes int64
	MaxWait        time.Duration
	RunTimeout     time.Duration
	// Deadline of the caller's context, as a time of the trace; 0 means none.
	// On EvGrant: the deadline of Grant.Context(); 0 means not recorded, NoDeadline none.
	Deadline time.Duration
	Join     string // the join string of Do; empty for Acquire
	Parent   ID     // the request was made under the context of Parent's grant
	Plan     Plan   // only in generated workloads

	To     ID            // EvJoin: the work joined
	Err    ErrKind       // EvFail, EvViewSet
	Waited time.Duration // EvFail with ErrWaitMax or ErrWaitDeadline
	Usage  Usage         // EvDone
	Bytes  int64         // EvChunk

	View  string        // EvViewSet, EvViewClose
	Front bool          // EvViewSet
	TTL   time.Duration // EvViewSet

	Sample   Sample        // EvSample
	Budget   Budget        // EvBudget
	State    State         // EvState
	Held     time.Duration // EvHeldLong
	Snapshot Snapshot      // EvSnapshot
}

func (e Event) String() string {
	return fmt.Sprintf("%v %v id=%d", e.At, e.Kind, e.ID)
}

// Recorder collects a trace while a test drives a scheduler on a [Clock].
// It stamps each event with the time of the clock. Safe for concurrent use.
type Recorder struct {
	clock  *Clock
	mu     sync.Mutex
	events []Event
}

// NewRecorder returns a recorder that stamps events with the time of c.
func NewRecorder(c *Clock) *Recorder { return &Recorder{clock: c} }

// Add appends e with At set to the time of the clock. It reads the clock
// under its own lock, so that the times in the trace never go back.
func (r *Recorder) Add(
	e Event, //nolint:gocritic // the API of the recorder takes an event by value
) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.At = r.clock.Since()
	r.events = append(r.events, e)
}

// Trace returns a copy of the events so far.
func (r *Recorder) Trace() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}
