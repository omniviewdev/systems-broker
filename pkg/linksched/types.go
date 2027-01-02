package linksched

import (
	"context"
	"errors"
	"strconv"
	"time"
)

// Class is the priority of a piece of work. A lower value goes first.
// The zero value is not a class.
type Class uint8

// The classes, in order.
const (
	ClassInteractive Class = iota + 1 // an action that a person started and waits for
	ClassHealth                       // a read that tells whether a target is healthy
	ClassView                         // work for a resource that a view shows
	ClassBackground                   // a refresh that no view waits for
	ClassBulk                         // a large transfer; last and paced
)

// numClasses is the length of arrays indexed by Class.
const numClasses = int(ClassBulk) + 1

func (c Class) String() string {
	switch c {
	case ClassInteractive:
		return "Interactive"
	case ClassHealth:
		return "Health"
	case ClassView:
		return "View"
	case ClassBackground:
		return "Background"
	case ClassBulk:
		return "Bulk"
	}
	return "Class(" + strconv.Itoa(int(c)) + ")"
}

func (c Class) valid() bool { return c >= ClassInteractive && c <= ClassBulk }

// floorClass reports whether c belongs to the floor: Interactive and Health.
// Their bytes are never paced and no budget takes their place.
func (c Class) floorClass() bool { return c == ClassInteractive || c == ClassHealth }

// Group names one network path. The plugin chooses the names; the scheduler only compares them.
type Group string

// Key names the target inside a group. The scheduler is fair between keys of one class.
type Key string

// Resource is an opaque key of one thing that a person can see.
type Resource string

// ViewID names one view: a tab, a split pane or a window.
type ViewID string

// Request describes one piece of work.
type Request struct {
	Class Class
	Group Group
	Key   Key
	// Resources are the things this work is for. With ClassView or ClassBackground,
	// the scheduler sets the class from their visibility.
	Resources []Resource
	// EstimatedBytes is the expected size of the work, or 0 if unknown.
	EstimatedBytes int64
	// MaxWait bounds the time in the queue. Zero means until the context ends.
	MaxWait time.Duration
	// RunTimeout, if not zero, bounds the work from its start.
	RunTimeout time.Duration
}

// Usage is what a piece of work used, measured when it ends.
type Usage struct {
	BytesSent     int64
	BytesReceived int64
	Duration      time.Duration // from the start of the work to its end
	FirstByte     time.Duration // from the start to the first byte received; 0 if unknown
}

// View is the set of resources that one view shows.
type View struct {
	Resources []Resource
	Front     bool // the view is the plugin's view in front
}

// Limit is a ceiling. A zero field sets no ceiling; Paused stops the work.
type Limit struct {
	BytesPerSecond int64
	Places         int
	Paused         bool
}

// Budget is a ceiling from outside for one group. Its zero value changes nothing.
type Budget struct {
	Until time.Time // the budget holds until this time
	Total Limit
	// PerClass limits ClassView, ClassBackground and ClassBulk.
	// Entries for ClassInteractive and ClassHealth are ignored: their floor stays.
	PerClass map[Class]Limit
}

func (b *Budget) zero() bool {
	return b.Until.IsZero() && b.Total == (Limit{}) && len(b.PerClass) == 0
}

// LinkState is the scheduler's judgement of the link of one group.
type LinkState uint8

// The link states.
const (
	StateUnknown LinkState = iota
	StateNormal
	StateConstrained
)

func (s LinkState) String() string {
	switch s {
	case StateUnknown:
		return "Unknown"
	case StateNormal:
		return "Normal"
	case StateConstrained:
		return "Constrained"
	}
	return "LinkState(" + strconv.Itoa(int(s)) + ")"
}

// State is the public state of one group.
type State struct {
	Link    LinkState
	Since   time.Time
	Old     bool    // no fresh sample; the last known state holds
	Stretch float64 // factor for background intervals; 1 unless Constrained
	Budget  bool    // a budget from outside holds now
}

// SampleKind says what a sample measured.
type SampleKind uint8

// The kinds of samples.
const (
	// SampleRoundTrip comes from a handshake, a keep-alive or the operating system's view of a connection.
	SampleRoundTrip SampleKind = iota + 1
	// SampleFirstByte is the lowest time to first byte in a window; an upper bound of the round trip only.
	SampleFirstByte
	// SampleTransfer is a transfer large enough to tell the throughput.
	SampleTransfer
	// SampleConnectionLost is a lost or broken connection.
	SampleConnectionLost
)

// Sample is one measurement of work that ran anyway.
type Sample struct {
	Kind  SampleKind
	At    time.Time // zero, or a time after the clock's now, means now
	Time  time.Duration
	Bytes int64
}

// Clock is the time source. Tests replace it.
type Clock interface {
	Now() time.Time
	NewTimer(d time.Duration) Timer
}

// Timer is a timer of a Clock.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// FaultObserver is an [Observer] that is also told of a fault of the scheduler itself: a step of
// a grant that its life does not allow. It is reported once; the counts may be wrong from then on.
type FaultObserver interface {
	Observer
	Fault(err error)
}

// Observer receives events. Its methods must not block. The scheduler calls
// them after it released its lock, one at a time and in order, so a method
// may call the scheduler; a panic in a method is recovered and dropped.
type Observer interface {
	// StateChanged reports a change of the link state, of State.Old or of State.Budget of a group.
	StateChanged(g Group, s State)
	// GrantHeldLong reports a grant that is held longer than the limit.
	GrantHeldLong(g Group, c Class, held time.Duration)
}

// Errors.
var (
	// ErrLinkWait marks work that could not start in time.
	ErrLinkWait = errors.New("linksched: waited for the link")
	// ErrClosed ends a request that waited when the scheduler was closed, or came after.
	ErrClosed = errors.New("linksched: scheduler closed")
	// ErrInvalidRequest refuses a request with the zero class, an empty group or an oversize name.
	ErrInvalidRequest = errors.New("linksched: invalid request")
	// ErrLimit refuses a view above the bounds of views, resources or key size.
	ErrLimit = errors.New("linksched: limit of views or resources reached")
)

// WaitError reports work that could not start in time.
type WaitError struct {
	Class  Class
	Group  Group
	Waited time.Duration
	Cause  error // [context.DeadlineExceeded], or nil when MaxWait ended the wait
}

func (e *WaitError) Error() string {
	return "linksched: waited for the link for " + e.Waited.String()
}

// Is matches ErrLinkWait.
func (e *WaitError) Is(target error) bool { return target == ErrLinkWait }

// Unwrap returns the cause, so that [errors.Is] finds [context.DeadlineExceeded].
func (e *WaitError) Unwrap() error { return e.Cause }

// Snapshot holds the counts of all groups at one time.
type Snapshot struct {
	At     time.Time
	Groups []GroupSnapshot // ordered by group name
}

// GroupSnapshot holds the counts of one group.
type GroupSnapshot struct {
	Group Group
	State State
	// Places is the number of places that the link state gives the group.
	Places  int
	Waiting map[Class]int
	// Running counts granted work that is not done, also work whose context ended: it holds no
	// place any more but runs until Done. Nested work is not counted.
	Running    map[Class]int
	Cost       map[Class]int64 // cost of finished work since New
	OverBudget int64           // bytes above the budget, from the floor and from running work
}

// Request carried in a context for the wrappers.
type requestKey struct{}

// WithRequest returns a context that carries a request for the wrappers.
func WithRequest(ctx context.Context, r Request) context.Context { //nolint:gocritic // the signature is the contract's
	return context.WithValue(ctx, requestKey{}, r)
}

// RequestFrom returns the request that ctx carries.
func RequestFrom(ctx context.Context) (Request, bool) {
	r, ok := ctx.Value(requestKey{}).(Request)
	return r, ok
}
