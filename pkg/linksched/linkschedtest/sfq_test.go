package linkschedtest //nolint:testpackage // the tests are written in the names of the judge, as the drivers of the core are, and read better so

import (
	"testing"
	"time"
)

// The fairness between keys is start-time fair queuing (Clarified 2027-01). One place, a call costs 4096.
// Each test has a trace that is right and one that is wrong and stays red.

func TestSFQLowestCounterGoesFirst(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Key a is served once and has the counter of one call; key b has never been served.
	head := evs(
		rq(0, 1, View, key("a")),
		gr(0, 1, View),
		rq(100, 2, View, key("a")),
		rq(100, 3, View, key("b")),
		dn(1000, 1, 0),
	)
	clean(
		t,
		"the key with the lower counter",
		cat(head, evs(gr(1000, 3, View), dn(2000, 3, 0), gr(2000, 2, View), dn(3000, 2, 0))),
		p,
	)
	breaks(
		t,
		"the key kept waiting",
		cat(head, evs(gr(1000, 2, View), dn(2000, 2, 0), gr(2000, 3, View), dn(3000, 3, 0))),
		p,
		RuleKeys,
	)
}

func TestSFQEqualCountersTheLongestWaitGoesFirst(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(
		rq(0, 9, View, key("z")),
		gr(0, 9, View),
		rq(100, 1, View, key("x")),
		rq(200, 2, View, key("y")),
		dn(1000, 9, 0),
	)
	clean(
		t,
		"the key that waited longer",
		cat(head, evs(gr(1000, 1, View), dn(2000, 1, 0), gr(2000, 2, View), dn(3000, 2, 0))),
		p,
	)
	breaks(
		t,
		"a wrong tie",
		cat(head, evs(gr(1000, 2, View), dn(2000, 2, 0), gr(2000, 1, View), dn(3000, 1, 0))),
		p,
		RuleKeys,
	)
}

// A key that begins to wait continues with the higher of its own counter and the level: it earns nothing by
// leaving and coming back.
func TestSFQReturningKeyHasNoCredit(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Key c is served three times alone: the level rises to 8192. Key d begins to wait at 3 s, key a, which was
	// never served, at 3.5 s: both continue at the level, and d waited longer.
	head := evs(rq(0, 1, View, key("c")), gr(0, 1, View), rq(10, 2, View, key("c")), dn(1000, 1, 0), gr(1000, 2, View),
		rq(1010, 3, View, key("c")), dn(2000, 2, 0), gr(2000, 3, View), dn(3000, 3, 0),
		rq(3000, 7, Interactive, key("i")), gr(3000, 7, Interactive),
		rq(3000, 4, View, key("d")), rq(3500, 5, View, key("a")), dn(3600, 7, 0))
	clean(
		t,
		"equal counters, the longer wait first",
		cat(head, evs(gr(3600, 4, View), dn(4000, 4, 0), gr(4000, 5, View), dn(5000, 5, 0))),
		p,
	)
	breaks(
		t,
		"the returning key goes first with its old counter",
		cat(head, evs(gr(3600, 5, View), dn(4500, 5, 0), gr(4500, 4, View), dn(5500, 4, 0))),
		p,
		RuleKeys,
	)
}

// The estimate counts at the grant and the true cost at Done, so that a piece that cost less than it was
// estimated gives back what it did not use.
func TestSFQTheCostCountsAtDone(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Key c is served a piece of 50000 bytes. Key a is granted a piece estimated at 100000 that costs 10:
	// after Done its counter is below that of c, so a goes first again.
	head := evs(
		rq(0, 9, View, key("c")),
		gr(0, 9, View),
		rq(10, 1, View, key("a"), est(100000)),
		rq(10, 3, View, key("a")),
		rq(20, 2, View, key("c")),
		dn(1000, 9, 50000),
		gr(1000, 1, View),
		dn(2000, 1, 10),
	)
	clean(
		t,
		"the refund counts",
		cat(head, evs(gr(2000, 3, View), dn(3000, 3, 0), gr(3000, 2, View), dn(4000, 2, 0))),
		p,
	)
	breaks(
		t,
		"the estimate is kept",
		cat(head, evs(gr(2000, 2, View), dn(3000, 2, 0), gr(3000, 3, View), dn(4000, 3, 0))),
		p,
		RuleKeys,
	)
}

// A transfer that gave its place back begins to wait again, with the higher of its counter and the level.
func TestSFQAYieldedTransferWaitsAgain(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.MinShare = nil
	head := evs(
		rq(0, 1, Bulk, key("t")),
		gr(0, 1, Bulk),
		rq(50, 2, View, key("v")),
		rq(60, 3, Bulk, key("u")),
		ck(100, 4096),
		yd(),
		gr(100, 2, View),
		ak(),
		dn(300, 2, 0),
	)
	clean(
		t,
		"the key with the lower counter first",
		cat(head, evs(gr(300, 3, Bulk), dn(400, 3, 0), rg(400), ckg(400), dn(500, 1, 4096))),
		p,
	)
	breaks(
		t,
		"the transfer before it",
		cat(head, evs(rg(300), ckg(300), dn(400, 1, 4096), gr(400, 3, Bulk), dn(500, 3, 0))),
		p,
		RuleKeys,
	)
}

// In View the front view goes first by weight; a run outside it is excused only when the counters put the key
// first among all waiting keys.
func TestSFQFrontRunIsExcusedByTheCounters(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	views := evs(vset(0, "vf", true, time.Minute, "rf"), vset(0, "vb", false, time.Minute, "rb"))
	build := func(frontFirst bool, order ...ID) []Event {
		tr := cat(views, evs(rq(0, 9, Interactive, key("i")), gr(0, 9, Interactive)))
		if frontFirst { // the front key waits from 40 ms, before the others
			tr = append(tr, rq(40, 4, View, key("k4"), res("rf")))
		}
		tr = append(tr, rq(100, 2, View, key("k2"), res("rb")), rq(100, 3, View, key("k3"), res("rb")))
		if !frontFirst {
			tr = append(tr, rq(100, 4, View, key("k4"), res("rf")))
		}
		tr = append(tr, dn(1000, 9, 0))
		for i, id := range order {
			at := 1000 * (i + 1)
			tr = append(tr, gr(at, id, View), dn(at+1000, id, 0))
		}
		return tr
	}
	// All counters equal; the front key waits as long as the others: k2, k3 and k4 by their wait. Two grants outside
	// the front view are in order of the counters, so the run is excused.
	clean(t, "the counters put the others first", build(false, 2, 3, 4), p)
	// The front key has waited longest: the counters put it first, so two grants outside the front are no excuse.
	breaks(t, "the counters put the front first", build(true, 2, 3, 4), p, RuleFront)
}

// Do books no call of its own when nested work booked calls: those are its cost.
func TestSFQDoBooksNoCallBesideNestedCalls(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Key a runs a Do and a nested call: one call booked, the counter of key b after one piece of 4096. Then both
	// keys begin to wait again with equal counters, key a first.
	head := evs(
		rq(0, 8, View, key("b")),
		gr(0, 8, View),
		rq(0, 1, View, key("a"), sameRead()),
		dn(1000, 8, 0),
		gr(1000, 1, View),
		rq(1100, 9, View, key("a"), nested()),
		gr(1100, 9, View),
		dn(1200, 9, 0),
		dn(2000, 1, 0),
		rq(2000, 7, Interactive, key("i")),
		gr(2000, 7, Interactive),
		rq(2100, 2, View, key("a")),
		rq(2200, 3, View, key("b")),
		dn(2300, 7, 0),
	)
	clean(t, "one call booked", cat(head, evs(gr(2300, 2, View), dn(3000, 2, 0), gr(3000, 3, View), dn(4000, 3, 0))), p)
	breaks(
		t,
		"two calls booked",
		cat(head, evs(gr(2300, 3, View), dn(3000, 3, 0), gr(3000, 2, View), dn(4000, 2, 0))),
		p,
		RuleKeys,
	)
}
