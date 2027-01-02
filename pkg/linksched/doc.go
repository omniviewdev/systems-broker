// Package linksched orders and paces the network work of one plugin process.
// It puts what a person does and waits for first, the reads that tell whether
// a target is healthy next, the open page after that, background refreshes
// below it, and large transfers last. It switches its stricter rules on by
// itself when the link is slow, and adds no waiting on a fast link. The
// contract is docs/plans/link-scheduler-contract.md; this text says how to use
// the package and how it reads the contract where the contract leaves a choice.
//
// The package imports the standard library only. It knows nothing of a
// transport, a protocol or a plugin: the wrappers of the next slice and the
// adapters of the plugins sit above it. It keeps no global state, reads no
// environment, logs nothing, and starts a goroutine only while a deadline
// waits. [Scheduler.Close] stops them all.
//
// # What is a group
//
// A [Group] is one bottleneck: everything that goes over the same slow link is
// one group, also when it goes to several hosts. Two SSH nodes and an API behind
// the same 0.9 Mbit/s line are one group with three keys, the node being the
// [Key]. Groups do not see each other: an upload in one group crushes the pages
// of another group on the same line, with or without the scheduler, and both
// groups judge the link and lower their places on their own. The limits of each
// connection (SSH sessions, API connections) stay in the plugin; the places of
// the group are their sum.
//
// The scheduler keeps state per group, so a name comes from a bounded set (the
// links a plugin knows), never from a request or a user input.
//
// # Concepts
//
// The terms below are used in the rest of this text and in the field docs.
//
//   - A [Key] is a target inside a group; the scheduler is fair between the keys
//     of a class by cost. A [Resource] is an opaque name of something that a
//     person can see. The plugin makes all three.
//   - A place is one unit of parallelism of a group: [Config.Places] gives the
//     number on a good link. Work asks for a place with [Scheduler.Acquire] and
//     gives it back with [Grant.Done]; [Do] does both around a function and
//     joins callers that need the same read.
//   - A [Class] says whose work it is. Interactive (a person waits) and Health
//     (reads that say whether a target is up) form the floor: they always get a
//     place, and a budget never holds them back.
//   - Cost is what a piece of work used: its bytes and its time, as reported in
//     [Usage]. The level of a class is the counter that a key starts from when
//     it comes back after an idle time.
//   - The share window ([Tuning.ShareWindow]) is the time over which shares
//     between classes and the pace of Bulk are counted.
//   - Pace: a transfer in Constrained gets its chunks at the rate that the other
//     classes leave of the link. The probe lets it run above the estimate for a
//     short time, to find a link that became faster.
//
// # Plain call
//
// An action of a person is Interactive. The grant is held until Done, and Done
// reports what the call moved, so that the scheduler can share the link by cost:
//
//	g, err := s.Acquire(ctx, linksched.Request{Class: linksched.ClassInteractive, Group: "cluster-a", Key: "node-1"})
//	if err != nil {
//		return err // ErrLinkWait, ErrClosed, or the error of ctx
//	}
//	resp, err := call(g.Context())
//	g.Done(linksched.Usage{BytesSent: req.Size, BytesReceived: resp.Size})
//
// A deadline that ends while the work waits gives a [*WaitError], which matches ErrLinkWait and
// wraps [context.DeadlineExceeded]. A context that has already ended when Acquire is called gives
// its plain error, ctx.Err(), without a WaitError: the work never waited for the link.
//
// Every grant gets one Done, on the error path too. A grant whose Done is
// forgotten holds its place and keeps its class busy until [Tuning.HeldLimit]
// reports it.
//
// # Visible resource
//
// A page tells the scheduler what it shows with [Scheduler.SetView] and renews
// it at a third of the time to live. Work for a shown resource is View work;
// the same work for a hidden resource is Background work. The adapter asks for
// either class and lists the resources:
//
//	_ = s.SetView("tab-1", linksched.View{Resources: []linksched.Resource{"guest-100"}}, time.Minute)
//	g, err := s.Acquire(ctx, linksched.Request{
//		Class: linksched.ClassBackground, Group: "cluster-a", Key: "node-1",
//		Resources: []linksched.Resource{"guest-100"},
//	})
//
// # Large transfer
//
// A transfer is Bulk. It holds one grant for the whole transfer, asks for
// budget in chunks with [Grant.Wait] and gets the size of the next chunk from
// [Grant.ChunkSize]. On a good link Wait returns at once:
//
//	g, err := s.Acquire(ctx, linksched.Request{Class: linksched.ClassBulk, Group: "cluster-a", Key: "node-1"})
//	if err != nil {
//		return err
//	}
//	var sent int64
//	defer func() { g.Done(linksched.Usage{BytesSent: sent}) }()
//	for sent < total {
//		n := min(g.ChunkSize(), total-sent)
//		if err := g.Wait(ctx, n); err != nil {
//			return err // ErrDone after Done; ErrClosed; or the error of ctx
//		}
//		m, err := send(n)
//		sent += m
//		if err != nil {
//			return err
//		}
//	}
//
// When the context given to Wait ends, the grant gives its place back for good:
// the transfer may still run, but it no longer holds a place, and other work can
// take it. A wrapper that wants a timeout per chunk therefore stops the transfer
// when Wait fails, rather than going on.
//
// # Budget from outside
//
// Later the host sets a budget for a plugin. Until then only tests do. A budget
// is a ceiling with an end: bytes per second, places, and limits for the three
// classes below Health. It never takes the floor of Interactive and Health:
//
//	s.SetBudget("cluster-a", linksched.Budget{
//		Until:    time.Now().Add(30 * time.Second),
//		PerClass: map[linksched.Class]linksched.Limit{linksched.ClassBulk: {Paused: true}},
//	})
//
// # Link state
//
// The scheduler judges the link of each group from samples that the wrappers
// and adapters feed with [Scheduler.Observe]. It sends no probe of its own. The
// state goes in after a few bad samples in a row and out after a good time, so
// that it does not flap. In Constrained the places follow what the link can
// keep busy, Bulk gets what the other classes leave of the link,
// and [State.Stretch] tells the adapter how much to stretch Background
// intervals. Samples expire; the last known state stays, marked old. A
// group goes out of Constrained when each signal that was bad has good samples
// again and no sample was bad or between the thresholds for the whole good time;
// a silence longer than the age limit starts that time again.
//
// A transfer that is paced never fills the link, so its own samples can only
// confirm the estimate. The probe of section 5 lets it run above the estimate
// for a while; it works only if the wrapper reports what the link did: for
// [SampleTransfer], the bytes delivered over the time in which bytes were under
// way, without the waits of [Grant.Wait] and without idle time. A source that
// is slower than the link (a disk, a pipe, a remote that sends slowly) leaves
// the link idle between its pieces: a wrapper that divides the bytes by the
// elapsed time, even without the waits, reports the source as a slow link, and
// the group goes Constrained and stays there until a fast transfer comes.
//
// A wrapper also bounds the bytes that the operating system holds unsent for a transfer, to
// 64 KiB or one chunk (a small send buffer, or TCP_NOTSENT_LOWAT): a transfer gives way between
// two chunks, and a chunk that waits in a socket buffer of megabytes holds the place until it
// has drained. Until a throughput is measured in Constrained, a transfer begins at 16 KiB/s and
// the time in which it comes back for its next chunk is its sample, beyond the first 64 KiB; it
// doubles at most once per round trip and stays below [Tuning.ThroughputIn]. The first 64 KiB of
// each transfer go unpaced then: a short transfer is done before a pace could know more. After
// them, the chunks follow the pace in force (a chunk is what that pace moves in ChunkTime), so that
// a transfer comes back early and the probe can double.
//
// While a round trip shows a standing queue (more than twice its lowest value and more than 100 ms
// above it), Bulk runs at half the measured throughput, or at half its pace if none is measured yet,
// and does not try for more: the queue drains while the link stays busy. A wrapper therefore
// reports the round trip of busy connections, as the operating system gives it, about once a second.
//
// Delivering transfer samples is a duty of the wrapper. Until the first [SampleTransfer] of a group,
// Bulk in Constrained goes at most at [Tuning.ThroughputIn] (2 Mbit/s by default), however fast the
// link is: without a sample, the scheduler cannot know that the link carries more. A wrapper that
// never reports transfers keeps its uploads and downloads at that rate in Constrained.
//
// The pace follows the highest of the last eight transfer samples. One sample that is too high,
// for example bytes counted when they entered a buffer rather than when they left, lets Bulk run
// unpaced until eight good samples have followed it: a wrapper counts bytes the link carried.
//
// # Cost
//
// One Acquire and Done costs about 2 to 3 µs and two allocations. On a fast link
// with free places the scheduler adds no measurable time. When more work arrives
// than there are places, the order has a price: a freed place waits while the
// goroutine that gets it wakes. With 64 callers on 16 places of a 1 Gbit/s link,
// 10,000 short calls took about 8 % longer than with the transport's own queue
// of 16 connections.
//
// # Clock
//
// A custom [Clock] must return times with monotonic readings, as [time.Now]
// does. A wall clock that steps back breaks the share window and the pace.
//
// # Memory
//
// What the scheduler keeps is bounded by the work that runs or waits and by the time of a
// share window:
//
//   - A key is kept while it has work, or while its counter is above the level of its class
//     and the class has work. When no work of a class waits or runs in a group, its level
//     becomes the highest counter of its keys and every key goes: all begin equal.
//   - The share accounts keep the pieces of work of the last share window.
//   - A group without work, without a budget and still Unknown is dropped, with its keys and
//     timers, once its samples are as old as the age limit, or that long after its last work.
//     A group with a judged state keeps it, marked old (section 6): these are the links. With one
//     group per link this is small (about 13 KB a group); it grows only with the number of names.
//   - Views are bounded by [Tuning.MaxViews] and [Tuning.MaxResources].
//
// # Readings of the contract
//
// Where the contract leaves a choice, the package reads it as follows. The
// package linkschedtest checks recorded traces against the contract and these
// readings.
//
//   - The front view goes first inside View by weight: [Tuning.FrontWeight]
//     grants to its work for one to the rest. Fairness between keys has the last
//     word: a key that is far ahead waits, also in the front view.
//   - Running work is not lowered by visibility. New work for a resource that
//     left every view less than [Tuning.LowerDelay] ago counts as View.
//   - [Scheduler.Snapshot] does not count nested work; joined callers count as
//     one piece of work.
//   - Joined work whose last caller left ends after its context was cancelled and
//     then frees its place. [Do] books its own duration and one call, unless
//     nested work booked calls. Callers share the result and must not change it;
//     a panic in shared work is a panic in each caller. An adapter for a safety
//     check gives an empty join string, so that it never joins a running read.
//   - Between two chunks a transfer gives its place back only when the order
//     would give the free place to waiting work of a higher class, itself counted
//     as waiting in its present class; it asks again in that class. The minimum
//     share of a lower class takes only free places.
//   - After Close no nested work starts, a chunk goes if it needs no wait, and a
//     chunk that would have to wait returns ErrClosed. The time limits of running
//     work still hold.
//   - The expiry of samples sends a state notice with Old set. A group never
//     judged good does not go Normal after a bad sample.
//
// The numbers of section 9 are fields of [Tuning] with their first values.
// Where the baseline speaks for another value, the contract's value stays; the
// implementation report of the slice carries the proposal.
package linksched
