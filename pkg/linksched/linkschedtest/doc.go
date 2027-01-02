// Package linkschedtest holds test support for the link scheduler
// (docs/plans/link-scheduler-contract.md): a manual [Clock], a deterministic
// [Link], a trace format ([Event]), an independent judge ([Check]) and a
// generator of random valid workloads ([Workload]). It imports the standard
// library only.
//
// The judge is written from the contract, not from the scheduler. It has its
// own copy of the classes, states and errors, with the same values as the
// contract's sketch, and it never imports the core. A test of the core that
// passes a [Clock] to Config.Clock needs a one-line adapter, because the
// core's Clock returns its own Timer type:
//
//	type clock struct{ *linkschedtest.Clock }
//
//	func (c clock) NewTimer(d time.Duration) linksched.Timer { return c.Clock.NewTimer(d) }
//
// # Trace
//
// A driver records input events (what the test did: requests, Done, raises,
// cancels, chunks, views, samples, budgets, Close) and output events (what the
// scheduler answered: grants, joins, errors, state changes, held-long
// reports, snapshots) with a [Recorder]. The driver makes one call at a time
// and lets the scheduler settle before the next, so that the order of the
// trace is the order in which the scheduler saw the calls. Events of one time are judged in the
// order of the trace; "at once" means by the end of that time plus
// Params.Slack. For joined work, the work carries the ID of its first
// caller: its EvGrant and EvDone use that ID, and later callers get an EvJoin.
// The judge checks only at the times of events; a driver that wants a timer
// of the scheduler checked records a snapshot at that time.
//
// # Rules
//
// Every rule of sections 4 to 7 of the contract (sections 2, 3, 3a, 3b and 3c
// of the private v2) maps to one judge rule. A rule that a trace cannot show
// names where it is proved instead.
//
//	Contract rule                                                  Section  Judge rule
//	Five classes, in order                                         4        class-order
//	Interactive and Health ahead; neither starves the other        4        class-order, interactive-health
//	  (Proposed: in turn)                                                   Params.IHMaxRun
//	Shares are the only exception to the order                     4        class-order (share exception)
//	Raised, never lowered silently; raise joins, not twice         4        class, join
//	The one lowering is by visibility; I and H never lowered       4, 7     class
//	(Proposed) class follows the kind of work                      4        adapter table; not in a trace
//	Work-conserving                                                5        work-conserving
//	Background and Bulk minimum shares of cost over a window       5        min-share (Params.MinShare, ShareWindow)
//	(Proposed) cost = bytes + a fixed amount per call              5        Params.Cost, CallCost
//	Fair between keys of one class, by cost                        5        key-fairness (counters of start-time fair queuing)
//	(Proposed) Normal: the places the plugin allows today          5        places (snapshot), work-conserving
//	Constrained: places follow what the link carries (Clarified 2027-01) 5, 6  places (the model in places.go; snapshot places)
//	A person sets nothing; places and Bulk pace adapt              5        benchmark; not in a trace
//	Work that cannot be interrupted is not interrupted             5        core unit test; the judge never ends work
//	Chunks give way within one chunk                               5        chunks (I and H never paced); benchmark
//	(Proposed) nested work of the same group runs at once          5        nested
//	(Proposed) a grant of another group is asked for normally      5        class-order, work-conserving
//	A change waits before its judgement reads                      5        adapter; not in a trace
//	Two callers of one read share it                               5        join
//	(Proposed) join string, highest waiting class, own context,   5        join, class, cancel
//	  cancelled when the last caller leaves, falls back
//	Waiting told apart from running; ErrLinkWait                   5        deadline
//	Time limit begins when the work starts                         5        deadline (EvGrant.Deadline)
//	(Proposed) MaxWait, RunTimeout, *WaitError                     5        deadline (ErrWaitMax, ErrWaitDeadline)
//	A cancel frees the place at once                               5        cancel, work-conserving
//	No goroutine or place after Close; (Proposed) ErrClosed        5        close, snapshot; goroutines: core test
//	(Proposed) a grant held long is reported                       5        held-long (Params.HeldLimit)
//	A fast link is not affected                                    5        fast-link, places (Params.FastLinkWait)
//	No probe traffic                                               6        core test with Link.Moved; not in a trace
//	Signals; latency alone does not decide; thresholds             6        link-state (RTTIn, ThroughputIn, Queue*)
//	In quickly, out slowly, with a gap                             6        link-state (BadInRow, GoodTime, *Out)
//	Samples expire; old state kept; never Normal by silence        6        link-state (SampleMaxAge)
//	Unknown: Bulk starts gently; (Proposed) else like Normal       6        Params.UnknownAsNormal; gentle start: benchmark
//	Normal: polls as today, no pacing                              6        fast-link, places
//	Constrained: Bulk paced, fewer places, stretch at most 4       6        link-state (MaxStretch), places
//	(Proposed) only Background intervals stretch                   6        adapter; not in a trace
//	Health keeps its interval; (Proposed) Health reads join        6        join, when the adapter gives a join string
//	State and its changes are public                               6        link-state, snapshot
//	The judgement holds while no budget comes                      6        budget (State.Budget)
//	The unit is the visible resource; union of views; ttl         7        class, views
//	View or Background by visibility; (Proposed) set by the core   7        class
//	Front view first inside View, by weight                        7        front-view (Params.FrontMaxRun)
//	Judged again at once when views change                         7        class
//	(Proposed) lowering waits for a view that flaps                7        view-flap (Params.LowerDelay)
//	A call for many resources has the class of the most visible    7        class; (Proposed) its cost: min-share
//	Split calls only where cheaper; never more calls               7        benchmark; not in a trace
//	(Proposed) renew at a third of the ttl; one key rule           7        page and adapter; not in a trace
//	Bounds of views, resources and keys; (Proposed) ErrLimit       7        views (MaxViews, MaxResources, MaxKeyBytes)
//	Budget: ceiling of bytes per second, places, per class; ends   7        budget (Params.PaceWindow), places
//	No names, counts or reasons in a budget                        7        the Budget type has none
//	Budget cannot take the floor; (Proposed) one place, never      7        places, chunks, work-conserving
//	  paced, the plugin goes over its budget
//	(Proposed) a new budget applies to new grants and next chunk   7        budget
//	Open decision 1: a budget may pause Bulk and Background        10       budget; min-share skips paused time
//	Invalid request; Snapshot                                      8        invalid-request, snapshot
//
// # Proposed rules
//
// Each rule marked Proposed in the contract can change in the review. Each is
// a field of [Params] or a rule that Params.Off switches off: IHMaxRun, Cost
// and CallCost, Floor, UnknownAsNormal, HeldLimit, LowerDelay and the
// view-flap rule, MaxViews, MaxResources and MaxKeyBytes, PaceWindow, and
// the rules nested, join and held-long. Numbers marked Baseline are fields
// too; [ProposedParams] holds the first proposals of section 9.
//
// The judge adds readings where the contract has no number or is silent:
// FirstGood and FirstBad (the state diagram), FrontMaxRun ("by weight"),
// that bad samples are counted in a row per
// signal, that lost connections may let the state go in but never force it,
// and that an explicit raise holds against visibility. They are fields too.
//
// # Fairness between keys
//
// Fairness between keys is start-time fair queuing, per group and class (Clarified 2027-01). The judge keeps a
// counter for each key, a level for each class, and the time that the wait of each key began, from the trace
// alone, and judges every grant exactly. The estimate of a piece (its estimated bytes and a call) is added to
// the counter of its key at the grant and the true cost at Done. The level is the counter with which the piece
// granted last began, and never goes down. A key that begins to wait, also after a transfer gave its place
// back, continues with the higher of its own counter and the level. The waiting key with the lowest counter
// goes first; between equal counters, the one that waits longest. In View the front view goes first by weight
// (section 7): the key of a front piece is judged among the keys with front work, and a run of grants outside
// the front view longer than Params.FrontMaxRun is excused only when the counters put that key first among all
// waiting keys, and never for work of the key of a front piece. Work nested under a grant adds its cost to the
// key of that grant.
//
// # Places, pace, budgets and the link (Clarified 2027-01)
//
// The judge computes from the trace what the contract leaves to the inputs, and compares every snapshot with it
// (places.go, over.go). In Constrained the places are the throughput times the round trip, divided by the average
// bytes of a finished call that is not Bulk, rounded up, between one and the places of Normal; they change at most
// once a second, and are the places of Normal while a value is not measured or its samples are old. A transfer
// gives its place back between two chunks only to waiting work of a higher class than its present one, and only if
// the order would give it the place; a share of a lower class takes places only when they are free. It holds no
// place while it waits for its pace or a paused budget (EvYield, EvPace, EvAsk, EvRegrant). In Constrained Bulk is paced as far as the others use
// the link. OverBudget counts the bytes of Interactive and Health that a budget would have held back. A group
// leaves Constrained when every signal that was bad has good samples again and nothing was bad or in between for
// the good time; a silence longer than the age of a sample starts that time again. The lowest round trip is that
// of the last ten minutes. A sample may carry its own time (Sample.At): one older than the last known never
// moves the state back, one in the future counts as now. The minimum share of Background is measured against the
// cost of all classes but Bulk, that of Bulk against all classes. Chunk bytes count when the chunk is granted.
// Work nested under a grant adds its cost to the key of that grant.
package linkschedtest
