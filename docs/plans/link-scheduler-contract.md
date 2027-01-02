# Link scheduler contract

Status: proposed contract, for review. Nothing in it is implemented. Implementation starts only after this contract is approved and the network baseline is recorded (see [Numbers that wait for the baseline](#9-numbers-that-wait-for-the-baseline)).

## 1. Purpose

The Proxmox VE and Ceph plugins of Omniview often reach their clusters over slow links. On such a link, a large transfer or a burst of background refreshes delays the action that a person waits for. Today nothing in either plugin orders its network work.

`pkg/linksched` is one shared Go package that orders and paces the network work of one plugin process. It puts actions of a person and health reads first, the open page next, background refreshes after that, and large transfers last. It switches its stricter rules on by itself when the link is slow. On a fast link it changes nothing that a person can measure.

This document fixes what the package promises. It is written for a reader who knows Go and Omniview. A separate plan describes the order of the work.

### How to read the marks

- **Decided:** fixed by the maintainers. A change needs a new review.
- **Proposed:** a choice of this document. The reviewer can accept it or change it.
- **Baseline:** a number that the network baseline sets. The value in the text is a first proposal only. Section 9 lists all of them.
- [Open decisions](#10-open-decisions) are questions that the contract cannot answer by itself. Each one has a proposal.

## 2. Terms

| Term | Meaning |
| --- | --- |
| Work | One network call, stream or transfer of the plugin. |
| Class | The priority of a piece of work (section 4). |
| Place | Permission to run one piece of work at a time on a group. A group has a limited number of places. |
| Grant | The place that one piece of work holds, from its start until it reports that it is done. |
| Group | One network path whose work competes for the same link, for example the path to one cluster. The plugin chooses the groups. |
| Key | The target inside a group, for example one node. The scheduler is fair between keys of one class. |
| Resource | An opaque key for one thing a person can see: one guest, one node, one OSD, one log stream. The plugin makes the keys. The scheduler only compares them. |
| View | One visible part of the user interface (a tab, a split pane or a window) and the resources it shows. |
| Link state | `Unknown`, `Normal` or `Constrained`: the scheduler's judgement of one group's link (section 6). |
| Budget | A ceiling that comes from outside the plugin, later from the Omniview host (section 7). |
| Cost | The measured use of the link by finished work: bytes moved plus a fixed amount per call (section 5). |

## 3. Home and independence

- **Decided:** the package lives at `github.com/omniviewdev/systems-broker/pkg/linksched`. Both plugins use this one package. No plugin keeps a copy.
- **Decided:** this module is the home because both plugins already depend on it and pin its signed releases, and the repository is public. The price is that a change of the scheduler needs a release of this module until the package moves to the plugin SDK.
- **Decided:** the core package imports the Go standard library only, and not `net/http`. A test fails on any other import. The same test fails when the words `proxmox`, `ceph`, `ssh`, `http` or `broker` appear in an identifier or a string literal of the core. Comments are not checked.
- **Decided:** the wrappers of section 8 are small packages below the core. They import the core; the core never imports them.
- **Decided:** no other package of this module imports `linksched`, and `linksched` imports no other package of this module. The package can therefore move to the plugin SDK by a change of the import path.
- **Decided:** no global state, no environment variables and no log library. An observer interface reports events. Tests can replace the clock.
- **Proposed:** one plugin process has one `Scheduler`. All its connections share it, and each link is a group.

## 4. Classes

**Decided:** five classes, in this order:

| Class | For |
| --- | --- |
| `Interactive` | An action that a person started and waits for. |
| `Health` | The reads that tell whether a target is healthy. |
| `View` | Work for a resource that a view shows. |
| `Background` | Refreshes that no view waits for. |
| `Bulk` | Large transfers. Last, and paced. |

Rules:

- **Decided:** `Interactive` and `Health` are ahead of the other three classes. Neither of the two can starve the other. **Proposed:** when both wait, they take free places in turn.
- **Decided:** `Background` and `Bulk` have guaranteed minimum shares (section 5). These shares are the only exception to the order: when a class is below its share, its next work goes first.
- **Decided:** work can be raised, but never lowered silently. A page that opens and needs a `Background` read that is already queued or running raises that read. The read is joined, not done twice (section 5).
- **Decided:** the one permitted lowering is by visibility: when a resource leaves every view, waiting work for it moves from `View` to `Background` (section 7). `Interactive` and `Health` work is never lowered.
- **Proposed:** the class follows the kind of work, not who started it. A large transfer that a person started is `Bulk`. The person sees its progress.

## 5. Behaviour

### Order and fairness

- **Decided:** the scheduler is work-conserving. When no work of a higher class waits, any class can use the whole link.
- **Decided:** `Background` has a guaranteed minimum share of cost over a time window, also under constant load of higher classes. `Bulk` has a smaller share, so that a transfer always ends. Shares count cost, not the number of calls. Baseline: the shares and the window.
- **Proposed:** cost is bytes sent plus bytes received, plus a fixed amount per call for the round trip. Cost is known only when the work is done. The share accounting may therefore run behind by one piece of work.
- **Decided:** the scheduler is fair between keys of one class, by cost. One slow target cannot take all places of its class.
- **Clarified 2027-01:** fairness between keys is start-time fair queuing, per group and class. Each key has a counter of the cost it was served; the cost of a piece is added when the piece is done (of a transfer: with each chunk), and before that its estimate counts, at most what the link moves in one second (256 KiB until that is measured). The class has a level: the counter with which the piece granted last began; it never goes down. When no work of a class waits or runs in a group, its level becomes the highest counter of its keys. When a running piece is raised, its estimate moves to the counter of its key in the new class; what was counted before stays, and everything later counts in the class that it has then. A key that begins to wait, also after a transfer gave its place back, continues with the higher of its own counter and the level. The waiting key with the lowest counter goes first; between equal counters, the one that waits longest. So a key earns nothing by leaving and coming back, a key that used a free link alone pays at most one piece for it later, and no key waits for more than one piece of each other key beyond its share.
- **Clarified 2027-01:** when `Background` and `Bulk` are both below their minimum share, `Background` goes first.
- **Clarified 2027-01:** the minimum share of `Background` is measured against the cost of all classes except `Bulk`, that of `Bulk` against the cost of all classes. What `Bulk` takes is left over by the others and never pushes a visible page back.
- **Clarified 2027-01:** a minimum share does not take the last place of a group, or its only place, before waiting `Interactive` or `Health` work, unless the work of the share has waited for a whole share window. The work of a class has waited since its queue filled or since the class last got a place, whichever is later.

### Places

- **Proposed:** in state `Normal`, a group has as many places as the plugin allows in parallel today. The plugin gives that number in the configuration. The scheduler therefore never lowers the parallelism of a fast link. It only orders work when more work arrives than the plugin already allows.
- **Proposed:** in state `Constrained`, the scheduler lowers the number of places by what it observes (time and bytes of finished work). If a group has two places or more, the classes below `Health` can use all places but one. The last place is the floor for `Interactive` and `Health`. A group with one place has no floor place; `Interactive` and `Health` take that place first when it frees.
- **Clarified 2027-01:** in `Constrained` a group has as many places as the link can keep busy: the bytes that the link carries in one round trip (measured throughput times round-trip time) divided by the average bytes of a finished call, rounded up, at most the number of `Normal` and at least three (or the number of `Normal`, if that is smaller): one for `Interactive` and `Health`, one for a page or a refresh, one for a transfer. With a single place, frequent health reads and an upload take it from each other: measured with two nodes behind one link of 0.9 Mbit/s and 800 ms, an upload that takes 73 s had not ended after 9 minutes. The throughput is the highest of the last 8 samples, the round-trip time is the latest sample, and the average is that of the last 32 finished calls without `Bulk`. Until these values are measured, and when they are older than the age limit of a sample, the number is that of `Normal`. A link that is slow to answer but not full needs all its places: fewer of them make a page slower and give nobody more. It is looked at again with each finished call and each transfer sample, and changes at most once per second.
- **Decided:** a person sets nothing. The scheduler adapts the places and the pace of `Bulk` from what it observes.
- **Clarified 2027-01:** `Bulk` is paced only as far as other classes use the link in the same time: what they leave over is for `Bulk`. An open but silent stream is no use of the link. Once per share window a paced transfer runs above the measured throughput for a short time, first by a quarter, and by more while the samples follow, so that it finds a link that became faster. The samples follow when the link carried at least nine tenths of what was offered to it in the time of the sample. It stops when a sample does not follow, when no sample comes for one second or two round trips, when the round-trip time rises or when other work waits. The transfer then runs a quarter below the measured throughput for as long as the try took, so that the queue it made drains.
- **Clarified 2027-01:** while a queue stands (section 6: the latest round-trip time is more than twice its lowest value and more than 100 ms above it), `Bulk` runs at half the measured throughput, or at half its present pace when nothing is measured yet, and does not try for more. The queue keeps the link busy while it drains, so the transfer loses nothing. The wrappers report the round-trip time of a busy connection about once a second, where the operating system gives it. Measured with three nodes behind one link of 0.9 Mbit/s and 800 ms with a buffer of 512 KB: the slowest page beside an upload takes 2.1 s, without this rule 4.3 s, without the scheduler 10.2 s.
- **Clarified 2027-01:** until a throughput is measured in `Constrained`, a transfer begins at 16 KiB per second and tries for more at once. The time in which it comes back for its next chunk is then the sample, but only beyond the first 64 KiB, which can lie unsent in a buffer. These first 64 KiB are not paced, so that a short transfer does not wait. It doubles at most once per round trip and does not go above the throughput threshold of `Constrained`.

### Work that cannot be interrupted, and chunks

- **Decided:** work that cannot be interrupted, such as a running remote command, is admitted and not interrupted.
- **Decided:** a transfer that can be interrupted asks for budget in chunks. It therefore gives way to higher work within one chunk. Baseline: the size of a chunk. Proposed first value: the bytes that the link moves in 250 ms, at least 4 KiB and at most 256 KiB.
- **Clarified 2027-01:** a transfer that can be interrupted gives its place back between two chunks only to waiting work of a higher class than its present one, and only if the order of this section would give it the place. The minimum share of a lower class takes places only when they are free, never between two chunks. This holds in every state of the link. A lowering by visibility counts from the next grant on, a budget from the next grant or chunk on (section 7). It asks for a place again in its present class, so a raise holds. It holds no place while it waits for its pace or for a paused budget. Its bytes count chunk by chunk, for the shares and for its key, so that a running transfer is never below its share because it is not done yet. In `Constrained`, a transfer that cannot be interrupted holds at most one place, and never the last place below the floor while `Background` is below its minimum share.

### Nested work

A gap in the source: an action can hold a grant and then make calls that go through a wrapper. If the wrapper asked for a second place, the action could wait for itself.

- **Proposed:** a grant can be put into a context. Work that asks for a place under a context that already holds a grant of the same group does not wait. It runs under the held grant, and its cost counts for that grant.
- **Clarified 2027-01:** nested work counts in the class of the grant it runs under, or in its own class when it was raised above that; raising it does not raise the grant. When the grant is done first, the nested work keeps the class that it had then. Work whose caller has canceled holds no place, and counts as running until it reports that it is done.
- **Clarified 2027-01:** `Do` books no call of its own for the cost of a grant when work nested under it booked calls; the nested calls are its cost.
- **Proposed:** a grant of another group is asked for in the normal way. A plugin should not hold a grant of one group while it waits for a place in another. `MaxWait` bounds that wait.
- **Decided:** the safety checks of the plugins stay as strong as today. A change waits for its place before it reads the facts it judges. It never waits between the judgement and the send. Nested work makes this possible: the change holds one `Interactive` grant from its first read to its send.

### Joined work

- **Decided:** two callers that need the same read share one read.
- **Proposed:** the caller gives a join string, made by the adapter, for example from the call and its target. Callers with the same group and join string share one queued or running piece of work and get the same result. A caller that comes after the work has finished starts new work. The scheduler keeps no cache.
- **Proposed:** the shared work runs at the highest class of the callers that still wait for it.
- **Proposed:** the shared work does not depend on the first caller. It runs under its own context. When a caller leaves, the work goes on for the others. When the last caller leaves, the scheduler cancels the work. Work that cannot be interrupted runs to its end, and its result is dropped.
- **Proposed:** when the caller with the highest class leaves, the work falls back to the highest class of the remaining callers. This is not a silent lowering: no caller of the higher class waits any more.

### Deadlines and errors

- **Decided:** waiting in the queue is told apart from running. Work that cannot start in time returns an error of its own, `ErrLinkWait`. It never looks like a failure of the target.
- **Decided:** the time limit of a caller begins when its work starts, unless the caller says otherwise. **Proposed:** the request carries `MaxWait` for the queue and `RunTimeout` for the work. A deadline on the caller's context still bounds the whole call.
- **Proposed:** a caller that cancels its context while it waits gets the context's error. A deadline that passes while the work waits gives a `*WaitError`. It matches both `ErrLinkWait` and `context.DeadlineExceeded` with `errors.Is`.
- **Decided:** a cancel at any point frees the place at once. After `Close`, no goroutine and no place is left. **Proposed:** `Close` ends every waiting request with `ErrClosed`. Running work keeps its grant until it reports that it is done.
- **Proposed:** a grant that is held longer than a limit is reported to the observer. The scheduler cannot take the place back, because it does not own the work. A common cause is an HTTP response body that is never closed. Baseline: the limit. Proposed first value: 5 minutes.

### Fast links

- **Decided:** a fast link is not affected. When no contention is observed, admission adds no waiting and no lower parallelism. Baseline: the limit. Proposed target: less than 1 % added total time, and no added round trip.

## 6. Link state

**Decided:** the scheduler judges each group's link by itself. On a good link the plugin works as today. On a bad link the stricter rules switch on.

```mermaid
stateDiagram-v2
    [*] --> Unknown
    Unknown --> Normal: first samples are good
    Unknown --> Constrained: a signal is bad
    Normal --> Constrained: a signal is bad for a few samples in a row
    Constrained --> Normal: every signal is good for a longer time
```

### Signals

- **Decided:** the scheduler sends no probe traffic of its own. It judges from what the wrappers and adapters report about work that runs anyway. Each signal is a plain number.
- **Decided:** the signals are:
  - the round-trip time, from handshakes, keep-alives and the operating system's view of an open connection; never from the answer time of a request, because that contains the server's work;
  - the rise of the round-trip time over its lowest value, which shows a standing queue;
  - the throughput of transfers that were large enough to tell;
  - lost or broken connections.
- **Decided:** latency alone does not decide. A satellite link can be slow to answer and wide; a phone link can be quick and narrow. A group is `Constrained` when any one of these holds:
  - the round-trip time is high (baseline; first proposal: above 250 ms);
  - the measured throughput is low (baseline; first proposal: below 2 Mbit/s);
  - a queue stands (baseline; proposed first rule: the round-trip time is more than twice its lowest value, and more than 100 ms above it).
- **Decided:** the state goes in quickly and out slowly. It goes in after a few bad samples in a row (baseline; proposed: 3). It goes out only after a longer good time (baseline; first proposal: 60 s). The thresholds for going out are better than those for going in (baseline; proposed: 200 ms and 3 Mbit/s). The state therefore does not flap.
- **Clarified 2027-01:** a lost or broken connection counts as one bad sample, with the same number of samples in a row as any other bad sample: one in `Unknown`, the number for going in from `Normal`. A sample that is good or between the thresholds ends the run of lost connections. Good samples after a lost connection lead to `Normal` as after any other bad sample.
- **Clarified 2027-01:** a group leaves `Constrained` when each signal that was bad has good samples again and no sample was bad or between the thresholds for the whole good time; a silence longer than the age limit of a sample starts that time again. The lowest round-trip time is the lowest of the last 10 minutes. A sample that is older than the age limit when it arrives is ignored.

### Age of samples

A connection that stays open for a long time gives no new handshake. **Decided:**

1. Where the operating system keeps a round-trip time for an open TCP connection (Linux, macOS), the wrappers read it. This needs no traffic.
2. Elsewhere, the lowest time to first byte in a window is an upper bound only. A low value proves a quick link. A high value proves nothing.
3. SSH keep-alives count where they exist.

- **Decided:** samples expire (baseline; first proposal: after 2 minutes without traffic). After that the last known state stays and is marked as old. Silence never makes a link `Normal`. The next traffic measures again before `Bulk` runs at full speed.
- **Clarified 2027-01:** only a sample that judges a signal renews the age. A high time to first byte proves nothing and renews nothing.

### What each state does

- **Decided:** `Unknown` comes before the first sample. The handshake gives the first round-trip time before a large transfer starts. Until the throughput is known, `Bulk` starts gently and grows. **Proposed:** otherwise `Unknown` behaves like `Normal`.
- **Decided:** in `Normal`, the plugin polls as today. Only the order of the classes holds when work waits. There is no pacing and no longer interval.
- **Decided:** in `Constrained`:
  - `Bulk` is paced;
  - the scheduler lowers the number of places;
  - the scheduler gives the adapter a stretch factor for `Background` intervals (baseline; proposed bound: at most 4).
- **Proposed:** only `Background` intervals stretch. `View` and `Health` keep their intervals.
- **Decided:** `Health` keeps its interval as long as the link carries it. **Proposed:** a `Health` read that is due while the last one for the same key still waits or runs joins it. Health reads never pile up.
- **Decided:** a safety rule of a plugin that needs fresh data is never relaxed. The action waits or refuses, as today. Pages keep saying how old their data is.
- **Decided:** the state of a group and its changes are public. A plugin can then show "Slow link: background refresh reduced", and the benchmark can check the switch. A person cannot force a state in this version.
- **Decided:** this judgement of the plugin holds while no budget comes from outside (section 7).

## 7. Outside signals: views and budgets

### Views: the unit is the visible resource

- **Decided:** the unit of priority is the visible resource, not the plugin and not the page. Every request names the resources it is for.
- **Decided:** a plugin can have several views at once: visible tabs, split panes and windows. The visible set is the union of their resources. A view that is not renewed ends when its time to live runs out, for example when a window crashed.
- **Decided:** work for a visible resource is `View`. The same work for a resource that no view shows is `Background`, with its minimum share. **Proposed:** the adapter asks for `View` or `Background`, and the scheduler sets the class from the visibility of the resources. The scheduler does not judge `Interactive`, `Health` and `Bulk` by visibility. A request without resources keeps the class it asked for.
- **Decided:** inside `View`, work for a resource in the front view goes before other visible work, by weight and not absolutely. "Focus" means only this: which of the plugin's own views is in front.
- **Decided:** a change of the views is judged again at once. Scrolling to other rows raises their waiting work and lowers the work for rows that left the screen.
- **Proposed** (a gap in the source, a view that flaps): raising is immediate; lowering waits a short time (baseline; proposed: 2 s). A resource that returns in that time is not lowered. Scrolling back and forth therefore does not reorder the queue at every step.
- **Decided:** a call that serves many resources, such as one list for a whole table, has the class of its most visible resource. **Proposed:** its whole cost counts for that class. The hidden rows ride along at no extra call.
- **Decided:** the adapter may split such a call only where the target offers cheaper narrow calls, and only when the baseline shows a gain. On a good link a plugin never makes more calls than before.
- **Decided:** two views that need the same resource share one read (joined work, section 5).
- **Decided:** today, the plugin's own pages tell their backend which rows and panes are visible. They use a small action of the plugin, sent after a short pause. Streams and watches that open and close count too. Neither the plugin SDK nor the Omniview IDE changes. Later the host supplies the views in the same form.
- **Proposed** (a gap in the source: "sent only on a change" and "ends when not renewed" do not fit together): a page sends its view on a change and renews it at a third of its time to live without a change. The renewal is a local call, not network traffic.
- **Proposed:** the plugin's pages and its adapter make resource keys by one shared rule, so that a key from a page matches the key of a request.
- **Decided:** the number of views, the number of resources and the size of a key are bounded. Above a bound, the adapter falls back to the page as the unit. **Proposed:** `SetView` returns `ErrLimit` above a bound. Proposed bounds: 64 views, 1024 resources per view, 256 bytes per key.

Example: one container and the pods on the screen are visible. Only the traffic for those pods and that container goes first. All other traffic of the plugin is `Background`, with its minimum share.

### Budgets: the host decides, the plugin enforces

- **Decided:** later, the Omniview host will know what is in focus and in view across all plugins. It will calculate a budget for each plugin and pass it down. The scheduler in the plugin obeys. The budget is the main signal from outside.
- **Decided:** a budget holds bytes per second, places and per-class limits for one plugin and link, and a time until which it holds. When it expires, or the host is silent, the plugin's own judgement (section 6) holds again.
- **Decided:** a plugin never learns what other plugins show, not even indirectly. A budget has no names, counts or reasons. A budget that drops is just a number.
- **Decided:** a budget is a ceiling. It may be zero for `Bulk`. It cannot take the floor that `Interactive` and `Health` need.
- **Proposed** (a gap in the source, the floor): the floor is one place for `Interactive` and `Health` together, and their bytes are never paced. A budget smaller than the floor does not stop them. The plugin then uses more than its budget, and the report says by how much. The host must count on this.
- **Proposed** (a gap in the source, a budget that drops while work holds grants): a new budget applies to new grants and to the next chunk of a running transfer. Running work that cannot be interrupted ends normally. The plugin goes over a lower budget for at most the length of the work that already runs, and the report shows it.
- **Clarified 2027-01:** while a budget holds, the report shows the bytes of all work that the budget did not let go (`Interactive`, `Health`, and work that already ran when the budget was set) above the rate times the time since the budget was set. A paused budget has the rate 0.
- **Decided:** in this work, budgets exist as an interface with defaults that change nothing, and as tests with fakes. No host part is built. Neither the plugin SDK nor the IDE changes.

## 8. Interface

**Proposed:** the names below are a sketch. The implementation may refine names. It may not change the ideas without a new review.

### Core

Function and method bodies are left out of the sketch.

```go
// Package linksched orders and paces the network work of one plugin process.
// It imports the standard library only.
package linksched

import (
	"context"
	"errors"
	"time"
)

// Class is the priority of a piece of work. A lower value goes first.
// The zero value is not a class.
type Class uint8

const (
	ClassInteractive Class = iota + 1 // an action that a person started and waits for
	ClassHealth                       // a read that tells whether a target is healthy
	ClassView                         // work for a resource that a view shows
	ClassBackground                   // a refresh that no view waits for
	ClassBulk                         // a large transfer; last and paced
)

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

// LinkState is the scheduler's judgement of the link of one group.
type LinkState uint8

const (
	StateUnknown LinkState = iota
	StateNormal
	StateConstrained
)

// State is the public state of one group.
type State struct {
	Link    LinkState
	Since   time.Time
	Old     bool    // no fresh sample; the last known state holds
	Stretch float64 // factor for background intervals; 1 in StateNormal
	Budget  bool    // a budget from outside holds now
}

// SampleKind says what a sample measured.
type SampleKind uint8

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
	At    time.Time
	Time  time.Duration // the round trip, or the length of the transfer
	Bytes int64         // the bytes of a transfer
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

// Observer receives events. Its methods must not block.
type Observer interface {
	StateChanged(g Group, s State)
	GrantHeldLong(g Group, c Class, held time.Duration)
}

// Config configures a Scheduler.
type Config struct {
	// Places returns the places of a group in StateNormal: the parallelism the plugin allows today.
	Places   func(Group) int
	Clock    Clock    // nil means the system clock
	Observer Observer // nil means no events
}

// Errors.
var (
	ErrLinkWait       = errors.New("linksched: waited for the link")
	ErrClosed         = errors.New("linksched: scheduler closed")
	ErrInvalidRequest = errors.New("linksched: invalid request")
	ErrLimit          = errors.New("linksched: limit of views or resources reached")
)

// WaitError reports work that could not start in time.
type WaitError struct {
	Class  Class
	Group  Group
	Waited time.Duration
	Cause  error // context.DeadlineExceeded, or nil when MaxWait ended the wait
}

func (e *WaitError) Error() string        { return "linksched: waited for the link for " + e.Waited.String() }
func (e *WaitError) Is(target error) bool { return target == ErrLinkWait }
func (e *WaitError) Unwrap() error        { return e.Cause }

// Scheduler orders the work of one plugin process. Its methods are safe for concurrent use.
type Scheduler struct {
	// Fields are not part of the contract.
}

// New returns a scheduler. It starts no goroutine until work arrives.
func New(cfg Config) (*Scheduler, error)

// Acquire waits for a place and returns its grant. Under a context that holds
// a grant of the same group, it returns at once and counts for that grant.
func (s *Scheduler) Acquire(ctx context.Context, r Request) (*Grant, error)

// Observe feeds one sample of a group's link.
func (s *Scheduler) Observe(g Group, smp Sample)

// SetView adds or replaces a view. The view ends after ttl unless it is set again.
func (s *Scheduler) SetView(id ViewID, v View, ttl time.Duration) error

// CloseView ends a view at once.
func (s *Scheduler) CloseView(id ViewID)

// SetBudget sets the budget of a group. A zero Budget removes it.
func (s *Scheduler) SetBudget(g Group, b Budget)

// State returns the state of a group.
func (s *Scheduler) State(g Group) State

// Snapshot returns counts for tests, the benchmark and a later view.
func (s *Scheduler) Snapshot() Snapshot

// Close ends every waiting request with ErrClosed and stops all goroutines.
func (s *Scheduler) Close() error

// Snapshot holds the counts of all groups at one time.
type Snapshot struct {
	At     time.Time
	Groups []GroupSnapshot
}

// GroupSnapshot holds the counts of one group.
type GroupSnapshot struct {
	Group      Group
	State      State
	Places     int
	Waiting    map[Class]int
	Running    map[Class]int
	Cost       map[Class]int64 // cost of finished work since New
	OverBudget int64           // bytes above the budget, from the floor and from running work
}

// Grant is the place that one piece of work holds.
type Grant struct {
	// Fields are not part of the contract.
}

// Context returns the context of the work: the caller's context, RunTimeout from
// the start, and the grant itself for nested work.
func (g *Grant) Context() context.Context

// Class returns the class the work runs in now.
func (g *Grant) Class() Class

// Raise moves the work to a higher class. A lower or equal class is ignored.
func (g *Grant) Raise(c Class)

// Wait asks for budget for the next n bytes of a transfer that can be interrupted.
func (g *Grant) Wait(ctx context.Context, n int64) error

// Done reports the end of the work and frees the place. Calls after the first are ignored.
func (g *Grant) Done(u Usage)

// WithRequest returns a context that carries a request for the wrappers.
func WithRequest(ctx context.Context, r Request) context.Context

// RequestFrom returns the request that ctx carries.
func RequestFrom(ctx context.Context) (Request, bool)

// Do runs fn under a grant. Callers with the same group and join string share
// one queued or running fn and get its result (section 5). A caller of another
// result type does not join.
func Do[T any](ctx context.Context, s *Scheduler, r Request, join string, fn func(context.Context) (T, error)) (T, error)
```

`New` returns an error only for an invalid configuration, for example a nil `Places`. `Acquire` returns `ErrInvalidRequest` for the zero class or an empty group.

### Wrappers

**Decided:** thin wrappers give an author the scheduler almost for free. They hold no scheduling rule of their own.

- `linksched/schedhttp`: an `http.RoundTripper` around any other one.
  - The class and the resources come from the request's context (`WithRequest`), with a default per client.
  - The grant is held until the response body is read to its end or closed.
  - Bodies are metered. `Bulk` bodies are paced.
  - It reports the connect and TLS times, and the round-trip time of the open connection, as samples.
  - Upgrades, such as WebSocket, pass and are metered as streams.
  - It changes no header, retry, redirect, HTTP/2 setting or reuse of connections.
- `linksched/schedstream`: `io.Reader`, `io.Writer` and `net.Conn` for streams and transfers.
- `linksched/schedssh`: remote commands and sessions, over a small interface, so that it needs no particular SSH library. If it needs `golang.org/x/crypto`, only this package imports it.
- **Proposed:** the wrappers may use `golang.org/x/sys`, which this module already uses, to read the round-trip time that the operating system keeps for an open connection.

## 9. Numbers that wait for the baseline

The baseline measures both plugins, unchanged, on simulated links. The values below are first proposals. The implementation sets the final values from the baseline, as parameters, and records them in its own pull request. This contract is not edited for them, and setting them needs no new approval.

The bound of each value is its meaning: a value must keep every promise of sections 4 to 7. For example, a minimum share above zero, a good time to go out that is longer than the time to go in, and a fast-link limit that the measurement meets. A value outside these bounds is a change in substance and needs a new review.

| Number | First proposal | Section |
| --- | --- | --- |
| Minimum share of `Background` and its window | 20 % of cost over 10 s | 5 |
| Minimum share of `Bulk` | 10 % of cost over 10 s | 5 |
| Fixed cost per call | bytes of one round trip at the measured throughput | 5 |
| Chunk size of a paced transfer | 250 ms of link, 4 KiB to 256 KiB | 5 |
| Report of a grant held long | 5 minutes | 5 |
| Added time on a fast link | below 1 %, no added round trip | 5 |
| Round-trip time for `Constrained`, in and out | above 250 ms; below 200 ms | 6 |
| Throughput for `Constrained`, in and out | below 2 Mbit/s; above 3 Mbit/s | 6 |
| Standing queue | round trip above twice its lowest value and 100 ms above it | 6 |
| Bad samples in a row to go in | 3 | 6 |
| Good time to go out | 60 s | 6 |
| Upper bound of the stretch factor | 4 | 6 |
| Age at which samples expire | 2 minutes without traffic | 6 |
| Delay before a resource that left the view is lowered | 2 s | 7 |
| Bounds of views, resources and keys | 64, 1024, 256 bytes | 7 |

## 10. Open decisions

Each question needs an answer before implementation starts. Each has a proposal.

1. **A zero budget against a transfer that must end.** Section 5 promises that a `Bulk` transfer always ends. Section 7 lets a budget pause `Bulk`. Both cannot hold. Proposal: a budget may pause `Bulk` and `Background`. A budget always has an end time, so a pause ends too. Time paused does not count against the time limits of the transfer.
2. **Throttled uploads and the upload's own time limits.** The upload of the broker to a node is `Bulk`. It goes through the writer wrapper, given to `pkg/nodebroker` as a plain `func(io.Writer) io.Writer`, so that `nodebroker` does not know the scheduler. The upload fails when no byte arrives on the node for 30 s, and after 15 minutes in all. A paced or paused upload could hit these limits by the scheduler's choice. At 0.9 Mbit/s, a 10 % share moves a 6 MB broker in about 9 minutes. Proposal: the wrapped writer also offers a method that returns the time it was held back, and `nodebroker` leaves that time out of both limits. This touches the kept-broker and upload work beside this one.
3. **The floor.** Proposal: one place for `Interactive` and `Health` together, shared in turn, with bytes never paced (section 7). The alternative is one place for each class. It costs one more place of parallelism on a slow link.
4. **Leaving joined work.** Proposal: the shared work goes on while one caller waits, is cancelled when the last leaves, and falls to the highest class still waiting (section 5).
5. **Naming the link between host and plugin.** A budget is for "this plugin and link", but the host does not know the plugin's groups. Proposal: decide this in the later SDK and IDE step. Until then `SetBudget` takes a group, and only tests call it.

## 11. Proof

- **Decided:** unit and property tests with a simulated clock: the order, the minimum shares, no starvation, no lost place, raising and joining, cancel, and an unaffected fast link. Every test also runs under the race detector.
- **Decided:** a fuzz test drives random schedules and compares the scheduler with an independent judge written from this contract.
- **Decided:** the core's import and word test of section 3.
- **Decided:** each plugin's adapter has a table from each network call to its class and resources. A test fails when a network call of the plugin has no entry. The table holds no scheduling rule.
- **Decided:** a private benchmark tool measures both plugins before and after, on simulated links. The profiles include a fast LAN, which must not get slower, and a slow link of 800 ms round trip and 0.9 Mbit/s. One profile changes during the run (good, bad, good). It checks that the state switches, that it does not flap, and that both a satellite-like link and a narrow quick link are recognised.
- **Decided:** two reviewers who did not write the code try to break it: one reads the code, one runs it.
