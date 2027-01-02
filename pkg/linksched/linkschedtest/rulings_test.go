package linkschedtest //nolint:testpackage // the tests are written in the names of the judge, as the drivers of the core are, and read better so

import (
	"testing"
	"time"
)

// Traces for the rulings on the contract where the judge and the scheduler
// disagreed. Each ruling has a trace that is wrong and stays red, and a trace
// that the ruling makes right.

// A share that is starved must not hide behind one large piece of another
// class: the accounting runs behind by one piece (section 5), and a piece that
// is under way lowers a share by its share only.
func TestStarvedShareHiddenByOnePiece(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	trace := func(withBulk bool) []Event {
		tr := evs(rq(0, 1, View), gr(0, 1, View), rq(1, 500, Bulk, key("b")))
		for id := ID(2); id <= 120; id++ {
			tr = append(tr, rq(1, id, View))
		}
		at := 0
		for id := ID(1); id <= 120; id++ {
			bytes := int64(1000)
			if id == 60 {
				bytes = 400000 // one large piece
			}
			if withBulk && id == 30 {
				tr = append(tr, gr(at, 500, Bulk), dn(at+100, 500, 100000))
				at += 100
			}
			if id > 1 {
				tr = append(tr, gr(at, id, View))
			}
			tr = append(tr, dn(at+100, id, bytes))
			at += 100
		}
		return tr
	}
	breaks(t, "Bulk starved for 10 s beside one large piece", trace(false), p, RuleShare)
	clean(t, "Bulk served", trace(true), p)
}

// A transfer that gives its place back between two chunks (Clarified 2027-01) holds no place until it gets
// one again, waits as Bulk, and is granted again like any other work.
func TestYieldIsAWaiterWithoutAPlace(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	p.MinShare = nil // no share: the order of the classes alone decides
	constrained := cat(measured(1), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(50, 2, View), ck(100, 4096)))
	ends := evs(dn(300, 2, 10), rg(300), ckg(300), dn(400, 1, 4096))
	clean(t, "gives way to View", cat(constrained, evs(yd(), gr(100, 2, View)), ends), p)

	breaks(
		t,
		"regranted before the View work waiting",
		cat(constrained, evs(yd(), rg(100), ckg(100), dn(400, 1, 4096), gr(400, 2, View), dn(500, 2, 10))),
		p,
		RuleOrder,
	)
	breaks(
		t,
		"regranted while the place is taken",
		cat(constrained, evs(yd(), gr(100, 2, View), rg(150), ckg(150), dn(300, 2, 10), dn(400, 1, 4096))),
		p,
		RulePlaces,
	)
	breaks(
		t,
		"the free place is left empty",
		cat(constrained, evs(yd(), gr(100, 2, View), ak(), dn(300, 2, 10), dn(5000, 1, 4096))),
		p,
		RuleConserving,
	)

	// In every state of the link, not only Constrained, while View or Background work waits that a free
	// place would let start.
	p1 := ProposedParams(1)
	p1.MinShare = nil
	normal := evs(
		rtt(0, 50*time.Millisecond),
		st(0, Normal, 1),
		rq(0, 1, Bulk),
		gr(0, 1, Bulk),
		rq(50, 2, View),
		ck(100, 4096),
	)
	clean(
		t,
		"gives way in Normal",
		cat(normal, evs(yd(), gr(100, 2, View), dn(200, 2, 10), rg(200), ckg(200), dn(300, 1, 4096))),
		p1,
	)
	breaks(
		t,
		"does not give way in Normal",
		cat(normal, evs(ckg(100), dn(300, 1, 4096), gr(300, 2, View), dn(400, 2, 10))),
		p1,
		RuleChunks,
	)
	paused := budget(pausedView())
	blocked := evs(paused, rq(0, 1, Bulk), gr(0, 1, Bulk), rq(50, 2, View), ck(100, 4096))
	clean(t, "keeps the place when the budget keeps View out", cat(blocked, evs(ckg(100), dn(200, 1, 4096))), p1)
	breaks(
		t,
		"gives way to work that cannot start",
		cat(blocked, evs(yd(), rg(100), ckg(100), dn(200, 1, 4096))),
		p1,
		RuleChunks,
	)
	idle := cat(measured(1), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), ck(100, 4096)))
	breaks(
		t,
		"gives way while nothing waits",
		cat(idle, evs(yd(), rg(100), ckg(100), dn(200, 1, 4096))),
		p,
		RuleChunks,
	)

	// The snapshot counts it as a waiter, not as running.
	snapOf := func(waiting, running map[Class]int) Event {
		return Event{At: ms(100), Kind: EvSnapshot, Group: "g", Snapshot: Snapshot{
			Places: 1, Waiting: waiting, Running: running, State: State{Link: Constrained}}}
	}
	at100 := evs(yd(), gr(100, 2, View), ak())
	clean(t, "counted as waiting", cat(constrained, at100, evs(snapOf(only(Bulk), only(View)))), p)
	breaks(
		t,
		"counted as running",
		cat(
			constrained,
			at100,
			evs(snapOf(nil, map[Class]int{View: 1, Bulk: 1, Interactive: 0, Health: 0, Background: 0})),
		),
		p,
		RuleSnapshot,
	)

	// Close and Done end the wait without a place to free.
	clean(t, "Close while it waits", cat(constrained, at100, evs(closeEv(200))), p)
	clean(t, "Done while it waits", cat(constrained, at100, evs(dn(200, 1, 4096), dn(300, 2, 10))), p)

	// A raise while it waits moves it to the queue of the higher class: it goes before View work.
	c2 := cat(measured(1), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(50, 2, View), rq(60, 3, View), ck(100, 4096)))
	raise := evs(rs(150, 1, Interactive), dn(300, 2, 10))
	back := Event{At: ms(300), Kind: EvRegrant, ID: 1, Class: Interactive}
	clean(
		t,
		"raised while it waits",
		cat(c2, at100, raise, evs(back, ckg(300), dn(400, 1, 4096), gr(400, 3, View), dn(500, 3, 10))),
		p,
	)
	breaks(
		t,
		"raised, but View goes first",
		cat(c2, at100, raise, evs(gr(300, 3, View), back, ckg(300), dn(400, 1, 4096), dn(500, 3, 10))),
		p,
		RuleOrder,
	)
}

// A lost connection is a bad sample of its own signal, with the number of bad samples in a row of any other
// bad sample: one in Unknown, the number for going in from Normal. A sample that is good or between the
// thresholds ends the run of lost connections (Clarified 2027-01).
func TestLostConnectionCountsLikeAnyBadSample(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(t, "Unknown, one is enough", evs(lost(0), st(0, Constrained, 2)), p)
	breaks(t, "Unknown, one is ignored", evs(lost(0)), p, RuleState)

	normal := evs(rtt(0, 50*time.Millisecond), st(0, Normal, 1))
	clean(
		t,
		"Normal, three in a row",
		cat(normal, evs(lost(1000), lost(2000), lost(3000), st(3000, Constrained, 2))),
		p,
	)
	breaks(t, "Normal, three in a row are ignored", cat(normal, evs(lost(1000), lost(2000), lost(3000))), p, RuleState)
	breaks(t, "Normal, one is enough", cat(normal, evs(lost(1000), st(1000, Constrained, 2))), p, RuleState)
	good := rtt(2500, 50*time.Millisecond)
	breaks(
		t,
		"a good sample ends the run",
		cat(normal, evs(lost(1000), lost(2000), good, lost(3000), st(3000, Constrained, 2))),
		p,
		RuleState,
	)
	neutral := rtt(2500, 220*time.Millisecond) // between the thresholds of going in and out
	breaks(
		t,
		"a sample between the thresholds ends it too",
		cat(normal, evs(lost(1000), lost(2000), neutral, lost(3000), st(3000, Constrained, 2))),
		p,
		RuleState,
	)
	clean(
		t,
		"the run goes on without such a sample",
		cat(normal, evs(lost(1000), lost(2000), lost(3000), st(3000, Constrained, 2))),
		p,
	)
}

// When Background and Bulk are both below their share, Background goes first (Clarified 2027-01).
func TestBackgroundBeforeBulkBelowShare(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, Background), rq(0, 3, Bulk), dn(1000, 1, 100000))
	clean(
		t,
		"Background first",
		cat(head, evs(gr(1000, 2, Background), dn(2000, 2, 10), gr(2000, 3, Bulk), dn(3000, 3, 10))),
		p,
	)
	breaks(
		t,
		"Bulk first",
		cat(head, evs(gr(1000, 3, Bulk), dn(2000, 3, 10), gr(2000, 2, Background), dn(3000, 2, 10))),
		p,
		RuleOrder,
	)
}

// The places in Constrained follow what the link carries: round trips of bytes that the average call is, between
// one and the places of Normal, and the number changes at most once a second (Clarified 2027-01).
func TestConstrainedPlacesFollowTheLink(t *testing.T) {
	t.Parallel()
	p := ProposedParams(4)
	in := measured(2)
	// big is a finished call that raises the average, and so lowers the number.
	big := func(at int) []Event {
		return evs(rq(at, 901, Interactive), gr(at, 901, Interactive), dn(at, 901, 100000))
	}
	clean(t, "two", cat(in, evs(snap(100, 2, nil, Constrained))), p)
	breaks(t, "three", cat(in, evs(snap(100, 3, nil, Constrained))), p, RulePlaces)
	breaks(t, "one", cat(in, evs(snap(100, 1, nil, Constrained))), p, RulePlaces)
	breaks(t, "none", cat(in, evs(snap(100, 0, nil, Constrained))), p, RulePlaces)
	clean(
		t,
		"lower after a second",
		cat(in, big(2000), evs(snap(2000, 1, nil, Constrained))),
		p,
	)
	breaks(
		t,
		"not lowered after a second",
		cat(in, big(2000), evs(snap(2100, 2, nil, Constrained))),
		p,
		RulePlaces,
	)
	clean(t, "not yet inside a second", cat(in, big(500), evs(snap(600, 2, nil, Constrained))), p)
	breaks(t, "too early", cat(in, big(500), evs(snap(600, 1, nil, Constrained))), p, RulePlaces)
	clean(
		t,
		"the highest of the last samples counts",
		cat(in, big(2000), evs(xfer(3000, 50000000), snap(3100, 4, nil, Constrained))),
		p,
	)
	clean(
		t,
		"Normal's number when the samples are old",
		cat(
			in,
			evs(
				rq(200000, 50, Interactive),
				gr(200000, 50, Interactive),
				dn(200000, 50, 1000),
				snap(200000, 4, nil, Constrained),
			),
		),
		p,
	)
	use := func(n int) []Event {
		tr := make([]Event, 0, 2*n)
		for id := ID(1); id <= ID(n); id++ {
			tr = append(tr, rq(100, id, Interactive), gr(100, id, Interactive))
		}
		return tr
	}
	clean(t, "two places in use", cat(in, use(2)), p)
	breaks(t, "three places in use", cat(in, use(3)), p, RulePlaces)
}

// shareRun makes a run of pieces of work, one after the other on one place, 100 ms each, all asked for at the
// start: piece i is of class cls(i) with bytes(i). Only violations of the minimum share are returned.
func shareRun(t *testing.T, n int, cls func(i int) Class, bytes func(i int) int64) []Violation {
	t.Helper()
	tr := make([]Event, 0, 4*n)
	for i := range n {
		tr = append(tr, rq(0, ID(i+1), cls(i)))
	}
	for i := range n {
		at := 100 * i
		if i > 0 {
			tr = append(tr, dn(at, ID(i), bytes(i-1)))
		}
		tr = append(tr, gr(at, ID(i+1), cls(i)))
	}
	tr = append(tr, dn(100*n, ID(n), bytes(n-1)))
	var out []Violation
	for _, v := range Check(tr, exactly(ProposedParams(1))) {
		if v.Rule == RuleShare {
			out = append(out, v)
		}
	}
	return out
}

// The minimum share of Background is measured against the cost of all classes except Bulk, that of Bulk against
// the cost of all classes: what Bulk takes is left over by the others and never pushes a visible page back
// (Clarified 2027-01).
func TestShareBases(t *testing.T) {
	t.Parallel()
	const n = 400
	// Every tenth piece is Background, every tenth but one is Bulk; the rest is View.
	mix := func(bg, bulk int64) ([]Class, func(i int) int64) {
		cls := make([]Class, n)
		for i := range cls {
			cls[i] = View
			switch i % 10 {
			case 0:
				cls[i] = Background
			case 5:
				cls[i] = Bulk
			}
		}
		return cls, func(i int) int64 {
			if cls[i] == Background {
				return bg
			}
			if cls[i] == Bulk {
				return bulk
			}
			return 10000
		}
	}
	run := func(bg, bulk int64) []Violation {
		cls, by := mix(bg, bulk)
		return shareRun(t, n, func(i int) Class { return cls[i] }, by)
	}
	// 8 View pieces of 14096 per cycle: Background needs 20 % of what View and Background move, Bulk 10 % of all.
	// Background 38000 bytes is 27 % of the cost of View and Background, but only 12 % of all classes
	// beside a Bulk piece of 400000 bytes: the old base would call it starved.
	if v := run(38000, 400000); len(v) != 0 {
		t.Errorf("Background measured without Bulk: want no violation, got %v", v)
	}
	// Background 15000 bytes is 12 % of View and Background: starved, however much Bulk takes.
	if v := run(15000, 400000); len(v) == 0 {
		t.Error("Background below its share of the cost without Bulk: want a violation")
	}
	// Bulk 400000 bytes beside the rest is far above 10 % of all; 3000 bytes is 1 %.
	if v := run(38000, 3000); len(v) == 0 {
		t.Error("Bulk below its share of the cost of all classes: want a violation")
	}
}

func pace(at int) Event { return Event{At: ms(at), Kind: EvPace, ID: 1} }

// A transfer gives its place back for work of any class above Bulk that waits, and holds no place while it
// waits for its pace or for a paused budget (Clarified 2027-01).
func TestTransferYieldsToAllClassesAndHoldsNoPlaceWhilePaced(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.MinShare = nil
	for _, c := range []Class{Interactive, Health} {
		wait := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(50, 2, c), ck(100, 4096))
		clean(
			t,
			c.String()+" goes first",
			cat(wait, evs(yd(), gr(100, 2, c), dn(200, 2, 10), rg(200), ckg(200), dn(300, 1, 4096))),
			p,
		)
		breaks(
			t,
			c.String()+" kept waiting",
			cat(wait, evs(ckg(100), dn(300, 1, 4096), gr(300, 2, c), dn(400, 2, 10))),
			p,
			RuleChunks,
		)
	}
	paced := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), ck(100, 4096))
	clean(t, "sleeps without a place", cat(paced, evs(yd(), pace(100), rg(3000), ckg(3000), dn(3100, 1, 4096))), p)
	breaks(t, "sleeps with its place", cat(paced, evs(ckg(3000), dn(3100, 1, 4096))), p, RuleChunks)
	breaks(
		t,
		"a place given back for nothing",
		cat(paced, evs(yd(), rg(100), ckg(100), dn(3100, 1, 4096))),
		p,
		RuleChunks,
	)
	breaks(
		t,
		"waits with the place after sleeping",
		cat(paced, evs(yd(), pace(100), ckg(3000), dn(3100, 1, 4096))),
		p,
		RuleChunks,
	)
}

// While a budget holds, OverBudget shows the bytes of all work that the budget did not let go (Interactive,
// Health, and work that already ran when the budget was set) above the rate times the time since it was set; a
// paused budget has rate 0 (Clarified 2027-01).
func TestOverBudgetFromTheTrace(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	snapOver := func(at int, running map[Class]int, over int64) Event {
		e := snap(at, 2, running, Unknown)
		e.Snapshot.OverBudget = over
		return e
	}
	pause := budget(Budget{Until: time.Minute, Total: Limit{Paused: true}})
	run := evs(pause, rq(0, 1, Health), gr(0, 1, Health), dn(100, 1, 1000))
	clean(t, "bytes of the floor while paused", cat(run, evs(snapOver(200, nil, 1000))), p)
	breaks(t, "not counted", cat(run, evs(snapOver(200, nil, 0))), p, RuleBudget)
	breaks(t, "counted twice", cat(run, evs(snapOver(200, nil, 2000))), p, RuleBudget)

	// A lump of 10 MB under a budget of 1000 B/s is far above the rate: it reports what is left of it.
	slow := evs(budget(Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 1000}}),
		rq(0, 1, Interactive), gr(0, 1, Interactive), dn(1000, 1, 10_000_000))
	clean(t, "the lump above the rate", cat(slow, evs(snapOver(1100, nil, 10_000_000-1100))), p)
	breaks(t, "the lump reports nothing", cat(slow, evs(snapOver(1100, nil, 0))), p, RuleBudget)
	// A small piece is within the rate and reports nothing.
	small := evs(budget(Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 1000}}),
		rq(0, 1, Interactive), gr(0, 1, Interactive), dn(2000, 1, 1500))
	clean(t, "within the rate", cat(small, evs(snapOver(3000, nil, 0))), p)

	// View work that already ran when a pause was set is not let go, and outlives the pause.
	view := evs(rq(0, 1, View), gr(0, 1, View), pause, dn(500, 1, 3000))
	clean(t, "running work that outlives a pause", cat(view, evs(snapOver(600, nil, 3000))), p)
	breaks(t, "running work that reports nothing", cat(view, evs(snapOver(600, nil, 0))), p, RuleBudget)
	// View work that starts under the budget is held back by it, and counts for nothing.
	started := evs(
		budget(Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 1000}}),
		rq(10, 1, View),
		gr(10, 1, View),
		dn(500, 1, 3000),
	)
	clean(t, "work that the budget let go", cat(started, evs(snapOver(600, nil, 0))), p)
}

// A group leaves Constrained when each signal that was bad has good samples again and nothing was bad or in
// between for the whole good time; a silence longer than the age of a sample starts that time again.
func TestLeavingConstrained(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	badBoth := evs(rtt(0, 500*time.Millisecond), xfer(0, 100), st(0, Constrained, 2))
	goodRTT := func(at int) Event { return rtt(at, 50*time.Millisecond) }
	leave := func(at int) Event { return st(at, Normal, 1) }
	clean(
		t,
		"every signal good again",
		cat(badBoth, evs(goodRTT(1000), xfer(30000, 100000000), goodRTT(60000), leave(60000))),
		p,
	)
	breaks(
		t,
		"the transfer signal never good again",
		cat(badBoth, evs(goodRTT(1000), goodRTT(30000), goodRTT(60000), leave(60000))),
		p,
		RuleState,
	)
	breaks(
		t,
		"before the good time",
		cat(badBoth, evs(goodRTT(1000), xfer(30000, 100000000), goodRTT(59000), leave(59000))),
		p,
		RuleState,
	)
	// A sample that is not good starts the good time again, and takes the good sample of the signal that it judges
	// only: the throughput keeps its good sample through a burst of high round trips.
	burst := cat(badBoth, evs(goodRTT(1000), xfer(30000, 100000000), rtt(31000, 500*time.Millisecond), goodRTT(35000)))
	clean(t, "a burst of bad round trips", cat(burst, evs(goodRTT(91000), leave(91000))), p)
	breaks(t, "left before the good time after the burst", cat(burst, evs(goodRTT(89000), leave(89000))), p, RuleState)
	// The round trips are at least 120 ms, so that 210 ms is between the thresholds and no standing queue.
	middling := cat(
		badBoth,
		evs(rtt(1000, 120*time.Millisecond), xfer(30000, 100000000), rtt(31000, 210*time.Millisecond)),
	)
	breaks(
		t,
		"the round trip between the thresholds has no good sample again",
		cat(middling, evs(xfer(35000, 100000000), xfer(91000, 100000000), leave(91000))),
		p,
		RuleState,
	)
	clean(
		t,
		"good again after the middling one",
		cat(middling, evs(rtt(35000, 120*time.Millisecond), rtt(95000, 120*time.Millisecond), leave(95000))),
		p,
	)
	rttOnly := evs(rtt(0, 500*time.Millisecond), st(0, Constrained, 2))
	clean(
		t,
		"a silence restarts the good time",
		cat(rttOnly, evs(goodRTT(30000), goodRTT(200000), goodRTT(230000), goodRTT(260000), leave(260000))),
		p,
	)
	breaks(
		t,
		"left after the silence",
		cat(rttOnly, evs(goodRTT(30000), goodRTT(200000), leave(200000))),
		p,
		RuleState,
	)
}

// In Constrained Bulk is paced as far as the other classes use the link, chunk by chunk: a chunk that goes sets the
// time of the next at the measured throughput times the factor of the probe, less what the others moved in the
// window that ends at the chunk (Clarified 2027-01).
func TestBulkPacedInConstrainedWhileOthersUseTheLink(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	// The link carries 3000 B/s; the probe is at a quarter more (3750) less the 100 B/s that the others moved.
	others := cat(measured(2), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive)))
	first := evs(ck(100, 20000), ckg(100))
	breaks(t, "the second chunk goes at once", cat(others, first, evs(ck(200, 20000), ckg(200))), p, RuleChunks)
	breaks(
		t,
		"the second chunk goes before its pace",
		cat(others, first, evs(ck(5000, 20000), ckg(5000))),
		p,
		RuleChunks,
	)
	clean(
		t,
		"the second chunk waits for its pace",
		cat(others, first, evs(ck(200, 20000), yd2(200), pace(200), rg(6000), ckg(6000))),
		p,
	)
	// 30000 bytes at 3650 B/s: the next chunk may go after 8.3 s.
	big := evs(ck(100, 30000), ckg(100))
	breaks(t, "before the pace of a big chunk", cat(others, big, evs(ck(8000, 1000), ckg(8000))), p, RuleChunks)
	clean(t, "after the pace of a big chunk", cat(others, big, evs(ck(8500, 1000), ckg(8500))), p)

	// A probe that runs goes first by a quarter, and doubles after a transfer sample that followed it: the others
	// moved 20000 bytes and the sample carried 22000 of the offer.
	busy := cat(others, evs(dn(90, 2, 20000), rq(95, 3, Interactive), gr(95, 3, Interactive)))
	follow := cat(busy, evs(ck(100, 1000), ckg(100), xfer(150, 22000), ck(720, 5000), ckg(720)))
	clean(t, "doubled after a sample that followed: 5400 B/s", cat(follow, evs(ck(1700, 5000), ckg(1700))), p)
	breaks(t, "doubled: not before 1.65 s", cat(follow, evs(ck(1500, 5000), ckg(1500))), p, RuleChunks)
	noSample := cat(busy, evs(ck(100, 1000), ckg(100), ck(720, 5000), ckg(720)))
	breaks(t, "doubled without a sample", cat(noSample, evs(ck(1700, 5000), ckg(1700))), p, RuleChunks)
	// A sample that carried less than nine tenths of the offer does not follow: the probe ends and drains.
	slow := cat(busy, evs(ck(100, 1000), ckg(100), xfer(150, 10000), ck(720, 5000), ckg(720)))
	breaks(t, "a sample that did not follow", cat(slow, evs(ck(1700, 5000), ckg(1700))), p, RuleChunks)

	alone := cat(measured(2), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), ck(100, 400000), ckg(100), ck(200, 400000), ckg(200)))
	clean(t, "nobody else uses the link", alone, p)
}

func yd2(at int) Event { return Event{At: ms(at), Kind: EvYield, ID: 1} }

// A sample that is already older than the age limit when it arrives is ignored: it changes neither the state
// nor the age mark.
func TestExpiredSampleIsIgnored(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	old := rtt(10000, 50*time.Millisecond)
	old.Sample.HasAt, old.Sample.At = true, -time.Minute*10
	breaks(t, "Normal from an expired sample", evs(old, st(10000, Normal, 1)), p, RuleState)
	fresh := rtt(10000, 50*time.Millisecond)
	clean(t, "Normal from a fresh sample", evs(fresh, st(10000, Normal, 1)), p)
}

// A minimum share does not take the last place of a group, or its only place, before waiting Interactive or
// Health work, unless the work of the share has waited for a whole share window (Clarified 2027-01).
func TestShareDoesNotTakeTheLastPlaceEarly(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, Background), rq(100, 3, Interactive))
	breaks(
		t,
		"the share takes the only place after one second",
		cat(
			head,
			evs(
				dn(1000, 1, 10000),
				gr(1000, 2, Background),
				dn(2000, 2, 10),
				gr(2000, 3, Interactive),
				dn(3000, 3, 10),
			),
		),
		p,
		RuleOrder,
	)
	clean(
		t,
		"the share has waited a whole window",
		cat(
			head,
			evs(
				dn(11000, 1, 10000),
				gr(11000, 2, Background),
				dn(12000, 2, 10),
				gr(12000, 3, Interactive),
				dn(13000, 3, 10),
			),
		),
		p,
	)
	clean(
		t,
		"Interactive first",
		cat(
			head,
			evs(
				dn(1000, 1, 10000),
				gr(1000, 3, Interactive),
				dn(2000, 3, 10),
				gr(2000, 2, Background),
				dn(3000, 2, 10),
			),
		),
		p,
	)
}

// With the last place kept for waiting Interactive work, a share has nothing to claim for one share window, and
// no longer: two windows without a piece of the share are starvation (Clarified 2027-01).
func TestShareStarvedMoreThanOneWindowBehindTheLastPlace(t *testing.T) {
	t.Parallel()
	run := func(bgAt int) []Violation {
		// Interactive pieces of a second each, one after the other on the only place, all asked for at 0;
		// a Background piece is granted at bgAt (milliseconds), where the pieces make room.
		const n = 26
		tr := make([]Event, 0, 3*n)
		tr = append(tr, rq(0, 100, Background))
		for i := ID(1); i <= n; i++ {
			tr = append(tr, rq(0, i, Interactive))
		}
		at, prev := 0, ID(0)
		for i := ID(1); i <= n; i++ {
			if prev != 0 {
				tr = append(tr, dn(at, prev, 10000))
			}
			if at == bgAt {
				tr = append(tr, gr(at, 100, Background), dn(at+1000, 100, 10000))
				at += 1000
			}
			tr = append(tr, gr(at, i, Interactive))
			prev = i
			at += 1000
		}
		tr = append(tr, dn(at, prev, 10000))
		var out []Violation
		for _, v := range Check(tr, exactly(ProposedParams(1))) {
			if v.Rule == RuleShare {
				out = append(out, v)
			}
		}
		return out
	}
	if v := run(10000); len(v) != 0 {
		t.Errorf("a piece after one window: want no violation of the share, got %v", v)
	}
	if v := run(1 << 30); len(v) == 0 {
		t.Error("no piece for 26 s: want a violation of the share")
	}
}

// The bytes of a chunk count when the chunk goes, also for work nested under a grant: for the shares, for the key
// of the grant, and for OverBudget (Clarified 2027-01).
func TestNestedChunksCountAtOnce(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	snapOver := func(at int, over int64) Event {
		e := snap(at, 2, only(Interactive), Unknown)
		e.Snapshot.OverBudget = over
		return e
	}
	chunk := func(at int, n int64) []Event {
		return evs(
			Event{At: ms(at), Kind: EvChunk, ID: 2, Bytes: n},
			Event{At: ms(at), Kind: EvChunkGrant, ID: 2},
		)
	}
	run := cat(
		evs(
			budget(Budget{Until: time.Minute, Total: Limit{Paused: true}}),
			rq(0, 1, Interactive),
			gr(0, 1, Interactive),
			rq(0, 2, Interactive, nested()),
			gr(0, 2, Interactive),
		),
		chunk(100, 5000),
	)
	clean(t, "counted at the chunk", cat(run, evs(snapOver(200, 5000), dn(300, 2, 5000), dn(300, 1, 10))), p)
	breaks(t, "counted at the end", cat(run, evs(snapOver(200, 0))), p, RuleBudget)
}

// A transfer that holds its place between two chunks, without asking, is not interrupted, whatever its class:
// no share is claimed over the stretch (Clarified 2027-01).
func TestShareExcusedByAnyUninterruptedPiece(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	tr := evs(
		rq(0, 1, Health),
		gr(0, 1, Health),
		rq(0, 2, Background),
		dn(40000, 1, 10000),
		gr(40000, 2, Background),
		dn(41000, 2, 10),
	)
	var out []Violation
	for _, v := range Check(tr, exactly(p)) {
		if v.Rule == RuleShare {
			out = append(out, v)
		}
	}
	if len(out) != 0 {
		t.Errorf("a piece that is not interrupted for 40 s: want no violation of the share, got %v", out)
	}
}

// Between two chunks a transfer gives its place back only to waiting work of a higher class than its present one,
// and only if the order would give it the place. The minimum share of a lower class takes places only when they are
// free, never between two chunks (Clarified 2027-01). A raised transfer counts in its present class.
func TestRaisedTransferYieldsOnlyToHigherClasses(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	yieldAt := func(at int) Event { return Event{At: ms(at), Kind: EvYield, ID: 1} }
	askAt := func(at int) Event { return Event{At: ms(at), Kind: EvAsk, ID: 1} }
	regrant := func(at int) Event { return Event{At: ms(at), Kind: EvRegrant, ID: 1, Class: Health} }
	// A Health grant before: the last turn of Interactive and Health was Health's.
	turn := evs(rq(0, 9, Health), gr(0, 9, Health), dn(10, 9, 10000),
		rq(20, 1, Bulk), gr(20, 1, Bulk), rs(20, 1, Health), rq(30, 2, Interactive), ck(100, 4096))
	clean(
		t,
		"yields to Interactive on its turn",
		cat(
			turn,
			evs(
				yieldAt(100),
				gr(100, 2, Interactive),
				askAt(100),
				dn(200, 2, 10),
				regrant(200),
				ckg(200),
				dn(300, 1, 4096),
			),
		),
		p,
	)
	breaks(
		t,
		"keeps the place on Interactive's turn",
		cat(turn, evs(ckg(100), dn(300, 1, 4096), gr(300, 2, Interactive), dn(400, 2, 10))),
		p,
		RuleChunks,
	)

	// Background waits for a whole share window and is below its share: it still never takes a place between chunks.
	head := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rs(0, 1, Health), rq(0, 2, Background))
	late := cat(head, evs(ck(5000, 40000), ckg(5000), ck(12000, 4096)))
	clean(
		t,
		"keeps the only place beyond the window",
		cat(late, evs(ckg(12000), dn(14000, 1, 4096), gr(14000, 2, Background), dn(15000, 2, 10))),
		p,
	)
	breaks(
		t,
		"yields to a lower class",
		cat(
			late,
			evs(
				yieldAt(12000),
				gr(12000, 2, Background),
				askAt(12000),
				dn(13000, 2, 10),
				regrant(13000),
				ckg(13000),
				dn(14000, 1, 4096),
			),
		),
		p,
		RuleChunks,
	)
}

// A transfer counted as waiting in its class goes first when its class is below its minimum share: it owes no
// yield to View work then; above its share it does.
func TestTransferBelowItsShareKeepsItsPlace(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	ask := evs(
		rq(1000, 1, Bulk),
		gr(1000, 1, Bulk),
		rq(1000, 2, View),
		ck(1100, 4096),
		ckg(1100),
		dn(1200, 1, 4096),
		gr(1200, 2, View),
		dn(1300, 2, 10),
	)
	// Counted cost in the window, none of it Bulk: the class is below its share.
	other := evs(rq(0, 3, View), gr(0, 3, View), dn(900, 3, 100000))
	clean(t, "below its share", cat(other, ask), p)
	rich := evs(rq(0, 3, Bulk), gr(0, 3, Bulk), dn(900, 3, 100000))
	breaks(t, "above its share", cat(rich, ask), p, RuleChunks)
}

// Work nested in nested work counts for the grant that holds the place: the key and the class of that grant take
// its chunks (Clarified 2027-01).
func TestNestedInNestedCountsForTheRootGrant(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	chunk := func(at int, id ID, n int64) []Event {
		return evs(Event{At: ms(at), Kind: EvChunk, ID: id, Bytes: n}, Event{At: ms(at), Kind: EvChunkGrant, ID: id})
	}
	run := cat(
		evs(
			budget(Budget{Until: time.Minute, Total: Limit{Paused: true}}),
			rq(0, 1, Interactive),
			gr(0, 1, Interactive),
			rq(0, 2, Interactive, func(e *Event) { e.Parent = 1 }),
			gr(0, 2, Interactive),
			rq(0, 3, Interactive, func(e *Event) { e.Parent = 2 }),
			gr(0, 3, Interactive),
		),
		chunk(100, 3, 5000),
	)
	over := func(n int64) Event {
		e := snap(200, 2, only(Interactive), Unknown)
		e.Snapshot.OverBudget = n
		return e
	}
	clean(
		t,
		"counted once, for the root grant",
		cat(run, evs(over(5000), dn(300, 3, 5000), dn(300, 2, 10), dn(300, 1, 10))),
		p,
	)
	breaks(t, "not counted", cat(run, evs(over(0))), p, RuleBudget)
}

// When no work of a class waits or runs in a group, its level becomes the highest counter of its keys, and the
// keys begin again at that level: a key that used a free link alone pays nothing more than the others when the
// class is busy again (Clarified 2027-01).
func TestIdleClassForgetsItsKeys(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.MinShare = nil
	// Bulk key A takes 100000 bytes alone, then Bulk is idle; Interactive holds the place while A and B ask.
	head := evs(rq(0, 1, Bulk, key("A")), gr(0, 1, Bulk), dn(1000, 1, 100000),
		rq(1500, 9, Interactive), gr(1500, 9, Interactive),
		rq(2000, 2, Bulk, key("A")), rq(2100, 3, Bulk, key("B")), dn(2500, 9, 10))
	clean(
		t,
		"the older key first",
		cat(head, evs(gr(2500, 2, Bulk), dn(3000, 2, 10), gr(3000, 3, Bulk), dn(4000, 3, 10))),
		p,
	)
	breaks(
		t,
		"the key with the lower old counter first",
		cat(head, evs(gr(2500, 3, Bulk), dn(3000, 3, 10), gr(3000, 2, Bulk), dn(4000, 2, 10))),
		p,
		RuleKeys,
	)
}

// A probe ends when it has run silent, and drains below the throughput for as long as it ran (Clarified 2027-01).
func TestProbeEndsAndDrains(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	others := cat(measured(2), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive)))
	// 3000 B/s: the probe ends after a second with no transfer sample, then drains at three quarters (2150 B/s
	// with the others): a chunk of 10000 bytes at 1.5 s gives 6.15 s.
	drain := cat(others, evs(ck(100, 1000), ckg(100), ck(1500, 10000), ckg(1500)))
	breaks(
		t,
		"a chunk in the drain goes before three quarters",
		cat(drain, evs(ck(5500, 1000), ckg(5500))),
		p,
		RuleChunks,
	)
	clean(t, "a chunk in the drain after three quarters", cat(drain, evs(ck(6200, 1000), ckg(6200))), p)
	// A chunk before the probe ends is paced at the probe's quarter more: 10000 bytes at 3650 B/s give 2.7 s.
	probing := cat(others, evs(ck(100, 1000), ckg(100), ck(900, 10000), ckg(900)))
	breaks(t, "before the pace of the probe", cat(probing, evs(ck(3500, 1000), ckg(3500))), p, RuleChunks)
	clean(t, "after the pace of the probe", cat(probing, evs(ck(3700, 1000), ckg(3700))), p)
}

// A start that is not measured is gentle: the first 64 KiB are not paced and no evidence (Clarified 2027-01).
func TestGentleStart(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	start := evs(rtt(0, 500*time.Millisecond), st(0, Constrained, 2),
		rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive))
	// 16 KiB/s guess, a quarter more: 20480 B/s. 150000 bytes after the first 64 KiB give 7.4 s.
	crossing := cat(start, evs(ck(100, 16384), ckg(100), ck(110, 16384), ckg(110), ck(120, 16384), ckg(120),
		ck(130, 16384), ckg(130), ck(140, 150000), ckg(140)))
	breaks(t, "a chunk after the first 64 KiB is paced", cat(crossing, evs(ck(150, 1000), ckg(150))), p, RuleChunks)
	clean(t, "the first 64 KiB add nothing to the pace", cat(crossing, evs(ck(7600, 1000), ckg(7600))), p)
}

// The Done of a grant whose place a cancel freed comes late, when the group has been dropped and made again: it
// frees no place of the new group. There are never two grants on one place.
func TestLateDoneOfCancelledGrantFreesNothing(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(
		rq(0, 1, View),
		gr(0, 1, View),
		cn(100, 1),
		rq(200, 2, View),
		gr(200, 2, View),
		rq(250, 3, View),
		dn(300, 1, 10),
	)
	breaks(
		t,
		"the late Done freed the place of the new grant",
		cat(head, evs(gr(300, 3, View), dn(400, 2, 10), dn(500, 3, 10))),
		p,
		RulePlaces,
	)
	clean(t, "the place frees with the new grant", cat(head, evs(dn(400, 2, 10), gr(400, 3, View), dn(500, 3, 10))), p)
}

// Nested work that ran when the budget was set counts as work that already ran, also when its parent is done.
func TestOverBudgetOfNestedWorkThatOutlivesItsParent(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	snapOver := func(at int, over int64) Event {
		e := snap(at, 2, nil, Unknown)
		e.Snapshot.OverBudget = over
		return e
	}
	tr := evs(
		rq(0, 1, View),
		gr(0, 1, View),
		rq(0, 2, View, nested()),
		gr(0, 2, View),
		dn(100, 1, 10),
		Event{
			At:     ms(200),
			Kind:   EvBudget,
			Group:  "g",
			Budget: Budget{Until: time.Minute, Total: Limit{Paused: true}},
		},
		dn(300, 2, 3362),
	)
	clean(t, "counted by itself", cat(tr, evs(snapOver(400, 3362))), p)
	breaks(t, "not counted", cat(tr, evs(snapOver(400, 0))), p, RuleBudget)
}

// A chunk that crosses the first 64 KiB is paced only for its bytes beyond (Clarified 2027-01).
func TestCrossingChunkIsPacedBeyondTheFirstBytes(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	start := evs(rtt(0, 500*time.Millisecond), st(0, Constrained, 2),
		rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive))
	// 264000 bytes: 64 KiB add nothing and 198464 count; at 20480 B/s the next chunk may go after 9.7 s, not after
	// the 12.9 s that all the bytes would give.
	first := cat(start, evs(ck(100, 264000), ckg(100)))
	breaks(t, "before the pace of the bytes beyond", cat(first, evs(ck(9000, 1000), ckg(9000))), p, RuleChunks)
	clean(t, "paced for the bytes beyond", cat(first, evs(ck(10500, 1000), ckg(10500))), p)
}

// Work whose class is open (a resource that left every view lowers it only after a delay) may wait behind work of
// a lower class if, in any class that it may have, something explains it: here the budget pauses View.
func TestOpenClassIsExplainedByAnyClassInIt(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.MinShare = nil
	pausedView := Event{
		At:     ms(500),
		Kind:   EvBudget,
		Group:  "g",
		Budget: pausedView(),
	}
	tr := evs(vset(0, "v", false, time.Minute, "r1"), rq(10, 9, Background), gr(10, 9, Background),
		rq(20, 1, Background, res("r1")), rq(30, 2, Bulk),
		pausedView, vclose(600, "v"), dn(700, 9, 10))
	clean(t, "Bulk while the page is paused and not yet lowered", cat(tr, evs(gr(700, 2, Bulk), dn(800, 2, 10))), p)
	breaks(t, "Bulk after the page was lowered", cat(tr, evs(gr(3000, 2, Bulk), dn(3100, 2, 10))), p, RuleOrder)
}

// The minimum share of a class takes a place when one is free, never one that a transfer of a higher class keeps
// between its chunks: a window in which no place was freed owes the class nothing (Clarified 2027-01).
func TestShareOwesNothingWhenNoPlaceIsFreed(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	share := func(tr []Event) []Violation {
		var out []Violation
		for _, v := range Check(tr, exactly(p)) {
			if v.Rule == RuleShare {
				out = append(out, v)
			}
		}
		return out
	}
	hold := evs(
		rq(0, 1, View),
		gr(0, 1, View),
		rq(0, 2, Bulk),
		ck(3000, 4096),
		ckg(3000),
		ck(6000, 4096),
		ckg(6000),
		ck(
			9000,
			4096,
		),
		ckg(9000),
		ck(12000, 4096),
		ckg(12000),
		dn(15000, 1, 4096),
		gr(15000, 2, Bulk),
		dn(16000, 2, 10),
	)
	if v := share(hold); len(v) != 0 {
		t.Errorf("a transfer keeps the only place for 15 s: want no violation of the share, got %v", v)
	}
	// The same, but View pieces that end every second and take the place again each time: places were freed.
	tr := evs(rq(0, 2, Bulk))
	for i := ID(10); i < 26; i++ {
		at := int(i-10) * 1000
		tr = append(tr, rq(at, i, View), gr(at, i, View), dn(at+1000, i, 4096))
	}
	tr = append(tr, gr(16000, 2, Bulk), dn(17000, 2, 10))
	if v := share(tr); len(v) == 0 {
		t.Error("places freed every second and never given to Bulk: want a violation of the share")
	}
}

// A transfer that gave its place back and waits for one again is waiting work of its present class: another
// transfer of a lower class that asks for a chunk gives its place to it.
func TestTransferWaitingAgainIsWaitingWork(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	p.MinShare = nil
	ev := func(at int, id ID, k Kind) Event { return Event{At: ms(at), Kind: k, ID: id} }
	head := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 3, Bulk), gr(0, 3, Bulk), rs(0, 1, View), rq(50, 2, Interactive),
		ck(100, 4096), ev(100, 1, EvYield), gr(100, 2, Interactive), ev(100, 1, EvAsk),
		ev(150, 3, EvChunk))
	clean(
		t,
		"the lower transfer gives way to the waiting one",
		cat(
			head,
			evs(
				ev(150, 3, EvYield),
				Event{At: ms(150), Kind: EvRegrant, ID: 1, Class: View},
				ev(150, 1, EvChunkGrant),
				ev(150, 3, EvAsk),
			),
		),
		p,
	)
	breaks(t, "the lower transfer keeps its place", cat(head, evs(ev(150, 3, EvChunkGrant))), p, RuleChunks)
}

// When a running piece is raised, its estimate moves to the counter of its key in the new class; chunks already
// booked stay in the old class, and everything later, also the correction at Done, goes to the class that it has
// then (Clarified 2027-01).
func TestRaisedPieceMovesItsEstimate(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	p.MinShare = nil
	// Background 9 runs throughout. Piece 1 (key A, estimate 100000) is raised to View and ends with a small cost;
	// its estimate left Background with the raise, so key A is not above key B in Background afterwards.
	head := evs(rq(0, 9, Background, key("Z")), gr(0, 9, Background),
		rq(0, 1, Background, key("A"), est(100000)), gr(0, 1, Background), rs(100, 1, View), dn(200, 1, 1000),
		rq(250, 10, Interactive), gr(250, 10, Interactive),
		rq(300, 2, Background, key("A")), rq(400, 3, Background, key("B")), dn(500, 10, 10))
	clean(
		t,
		"the older key first",
		cat(head, evs(gr(500, 2, Background), dn(600, 2, 10), gr(600, 3, Background), dn(700, 3, 10))),
		p,
	)
	breaks(
		t,
		"the key with the estimate left behind",
		cat(head, evs(gr(500, 3, Background), dn(600, 3, 10), gr(600, 2, Background), dn(700, 2, 10))),
		p,
		RuleKeys,
	)
}

// The freed work of a cancel holds no place, but runs until Done, and the snapshot counts it as running.
func TestSnapshotCountsFreedWorkAsRunning(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	tr := evs(rq(0, 1, View), gr(0, 1, View), cn(100, 1))
	clean(
		t,
		"running until Done",
		cat(tr, evs(snap(200, 2, only(View), Unknown), dn(300, 1, 10), snap(400, 2, nil, Unknown))),
		p,
	)
	breaks(t, "not counted", cat(tr, evs(snap(200, 2, nil, Unknown))), p, RuleSnapshot)
}

// Nested work counts in the class of the grant it runs under, or in its own class when it was raised above that;
// raising it does not raise the grant (Clarified 2027-01).
func TestNestedWorkCountsInTheHigherClass(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	p.MinShare = nil
	snapOver := func(at int, over int64) Event {
		e := snap(at, 3, only(Background), Unknown)
		e.Snapshot.OverBudget = over
		return e
	}
	rate := Event{
		At:     ms(0),
		Kind:   EvBudget,
		Group:  "g",
		Budget: Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 1000}},
	}
	chunk := func(at int, n int64) []Event {
		return evs(Event{At: ms(at), Kind: EvChunk, ID: 2, Bytes: n}, Event{At: ms(at), Kind: EvChunkGrant, ID: 2})
	}
	// Root 1 is Background; 2 runs under it and is raised to Interactive: its bytes are Interactive bytes, which
	// the budget did not let go, and the grant stays Background.
	run := cat(
		evs(rate, rq(10, 1, Background), gr(10, 1, Background), rq(20, 2, Background, nested()), gr(20, 2, Background),
			rs(30, 2, Interactive)),
		chunk(50, 5000),
	)
	clean(t, "counted as Interactive bytes", cat(run, evs(snapOver(100, 5000-100))), p)
	breaks(t, "counted as Background bytes", cat(run, evs(snapOver(100, 0))), p, RuleBudget)
	// A nested piece that is not raised counts in the class of its grant: Background bytes that the budget let go.
	plain := cat(
		evs(rate, rq(10, 1, Background), gr(10, 1, Background), rq(20, 2, Background, nested()), gr(20, 2, Background)),
		chunk(50, 5000),
	)
	clean(t, "Background bytes of a piece that is not raised", cat(plain, evs(snapOver(100, 0))), p)
}

// When Background and Bulk are both below their minimum share, Background goes first: a place freed while
// Background waits below its share owes Bulk nothing (Clarified 2027-01).
func TestBulkShareOwesNothingWhileBackgroundGoesFirst(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	share := func(tr []Event) []Violation {
		var out []Violation
		for _, v := range Check(tr, exactly(p)) {
			if v.Rule == RuleShare {
				out = append(out, v)
			}
		}
		return out
	}
	// A Health transfer moves 100000 bytes every second on one place, so that Background stays far below its
	// share; on the other place Background pieces go one each second while Bulk waits below its share too.
	tr := evs(rq(0, 1, Health), gr(0, 1, Health), rq(0, 2, Bulk))
	for i := ID(10); i < 24; i++ {
		tr = append(tr, rq(0, i, Background))
	}
	for s := 1; s <= 13; s++ {
		tr = append(tr, ck(s*1000, 100000), ckg(s*1000))
	}
	at := 0
	for i := ID(10); i < 24; i++ {
		tr = append(tr, gr(at, i, Background), dn(at+1000, i, 100))
		at += 1000
	}
	tr = append(tr, dn(14000, 1, 10))
	if v := share(tr); len(v) != 0 {
		t.Errorf("Background first below its share: want no violation of the Bulk share, got %v", v)
	}
}

// When the samples that the places rest on are older than the age limit, the number is that of Normal at the next
// look, after a finished call (Bulk too) or a transfer sample (Clarified 2027-01).
func TestPlacesBecomeNormalsAtTheNextLook(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	clean(t, "the samples are fresh", cat(measured(1), evs(snap(1000, 1, nil, Constrained))), p)
	look := evs(rq(200000, 50, Bulk), gr(200000, 50, Bulk), dn(200000, 50, 10))
	clean(t, "Normal's number after the look", cat(measured(1), look, evs(snap(200000, 2, nil, Constrained))), p)
	breaks(
		t,
		"the lowered number after the look",
		cat(measured(1), look, evs(snap(200000, 1, nil, Constrained))),
		p,
		RulePlaces,
	)
}

// When the last caller of shared work leaves and the work ends at once, the class is idle as for every end: its
// level becomes the highest counter of its keys and the keys are forgotten (Clarified 2027-01).
func TestIdleClassAfterSharedWorkEndsWithItsLastCaller(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.MinShare = nil
	head := evs(rq(0, 1, Background, key("k0")), gr(0, 1, Background), dn(1000, 1, 10),
		rq(1100, 2, Background, key("k4"), sameRead()), gr(1100, 2, Background),
		cn(1800, 2), fl(1800, 2, ErrCanceled, 0), dn(1800, 2, 10),
		rq(2000, 9, Interactive), gr(2000, 9, Interactive),
		rq(2100, 3, Background, key("k4")), rq(2200, 4, Background, key("k5")), dn(3000, 9, 10))
	clean(
		t,
		"the older key first",
		cat(head, evs(gr(3000, 3, Background), dn(3100, 3, 10), gr(3100, 4, Background), dn(3200, 4, 10))),
		p,
	)
	breaks(
		t,
		"k5 with the lower counter first",
		cat(head, evs(gr(3000, 4, Background), dn(3100, 4, 10), gr(3100, 3, Background), dn(3200, 3, 10))),
		p,
		RuleKeys,
	)
}

// A lost-connection sample that is older than the age limit when it arrives is ignored completely.
func TestOldLostConnectionSampleIsIgnored(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	old := func(at int) Event {
		e := lost(at)
		e.Sample.HasAt, e.Sample.At = true, -10*time.Minute
		return e
	}
	head := evs(rtt(0, 50*time.Millisecond), st(0, Normal, 1))
	breaks(
		t,
		"Constrained from old samples",
		cat(head, evs(old(100), old(200), old(300), st(300, Constrained, 2))),
		p,
		RuleState,
	)
	clean(t, "Constrained from fresh ones", cat(head, evs(lost(100), lost(200), lost(300), st(300, Constrained, 2))), p)
}

// A raise that takes the last running piece out of a class makes the class idle: its charge moved with it
// (Clarified 2027-01).
func TestRaiseMakesTheClassIdle(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	p.MinShare = nil
	// Key k4 has a counter; piece 1 (k6) is the last Background piece that runs, and a raise takes it out.
	head := evs(
		rq(0, 1, Background, key("k6")), gr(0, 1, Background),
		rq(0, 2, Background, key("k4")), gr(0, 2, Background), dn(200, 2, 1000),
		rs(300, 1, View),
		rq(350, 9, Interactive), gr(350, 9, Interactive), rq(360, 8, Interactive), gr(360, 8, Interactive),
		rq(400, 3, Background, key("k4")), rq(500, 4, Background, key("k5")),
	)
	// Background is idle from the raise: k4 and k5 begin at the same level, and the older waits first.
	clean(
		t,
		"the older key first",
		cat(
			head,
			evs(dn(2000, 9, 10), gr(2000, 3, Background), dn(2100, 3, 10), gr(2100, 4, Background), dn(2200, 4, 10)),
		),
		p,
	)
	breaks(
		t,
		"the newer key first",
		cat(
			head,
			evs(dn(2000, 9, 10), gr(2000, 4, Background), dn(2100, 4, 10), gr(2100, 3, Background), dn(2200, 3, 10)),
		),
		p,
		RuleKeys,
	)
}

// Only a sample that judges a signal renews the age of the state: a first byte that is high proves nothing and
// renews nothing; a low one renews (Clarified 2027-01).
func TestFirstByteRenewsTheAgeOnlyWhenLow(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	firstByte := func(at int, d time.Duration) Event {
		return Event{At: ms(at), Kind: EvSample, Group: "g", Sample: Sample{Kind: SampleFirstByte, Time: d}}
	}
	old := func(at int) Event {
		return Event{At: ms(at), Kind: EvState, Group: "g", State: State{Link: Normal, Since: 0, Old: true, Stretch: 1}}
	}
	fresh := func(at int) Event {
		return Event{At: ms(at), Kind: EvState, Group: "g", State: State{Link: Normal, Since: 0, Stretch: 1}}
	}
	head := evs(rtt(0, 50*time.Millisecond), st(0, Normal, 1))
	// A high first byte at 100 s renews nothing: at 130 s the state is old, as it is after 120 s of silence.
	highByte := cat(head, evs(firstByte(100000, 5*time.Second)))
	clean(t, "old after a high first byte", cat(highByte, evs(old(130000))), p)
	breaks(t, "not old after a high first byte", cat(highByte, evs(fresh(130000))), p, RuleState)
	// A low first byte renews: the state is not old at 130 s.
	lowByte := cat(head, evs(firstByte(100000, 20*time.Millisecond)))
	clean(t, "fresh after a low first byte", cat(lowByte, evs(fresh(130000))), p)
}

// A piece that is raised twice takes with it, at the second raise, what it still holds of its estimate: the call
// part and what the chunks have not covered (Clarified 2027-01).
func TestPieceRaisedTwiceMovesItsEstimateAgain(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	p.MinShare = nil
	// Transfer 1 (key A, Background) has moved 5000 bytes when it is raised to View, and then to Health. The call
	// part of its estimate is in View after the first raise and must leave it with the second, whatever the chunks
	// before the first raise were: key A is not above key B in View afterwards. View 12 keeps the class busy.
	head := evs(
		rq(0, 12, View, key("Z")), gr(0, 12, View),
		rq(0, 1, Background, key("A")), gr(0, 1, Background), ck(50, 5000), ckg(50),
		rs(100, 1, View), rs(200, 1, Health), dn(300, 1, 10),
		rq(350, 10, Interactive), gr(350, 10, Interactive), rq(360, 11, Interactive), gr(360, 11, Interactive),
		rq(400, 2, View, key("A")), rq(500, 3, View, key("B")),
	)
	clean(
		t,
		"the older key first",
		cat(head, evs(dn(2000, 10, 10), gr(2000, 2, View), dn(2100, 2, 10), gr(2100, 3, View), dn(2200, 3, 10))),
		p,
	)
	breaks(
		t,
		"key B first",
		cat(head, evs(dn(2000, 10, 10), gr(2000, 3, View), dn(2100, 3, 10), gr(2100, 2, View), dn(2200, 2, 10))),
		p,
		RuleKeys,
	)
}

// A place that is freed while the class is not below its share, in the window that ends with the release, is no
// loss for it, however long it waits after that (Clarified 2027-01).
func TestReleaseOwesNothingToAClassThatWasNotBelowItsShare(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	ev := func(at int, id ID, k Kind, n int64) Event { return Event{At: ms(at), Kind: k, ID: id, Bytes: n} }
	// Ten Background pieces of 200 ms on the only place: Background has far more than its share when the place is
	// freed at 4 s. Then a View transfer keeps the place to 16 s, moving 400000 bytes, while Background 6 waits.
	tr := make([]Event, 0, 64)
	for i := ID(50); i < 60; i++ {
		tr = append(tr, rq(0, i, Background))
	}
	for i := ID(50); i < 60; i++ {
		at := int(i-50) * 200
		tr = append(tr, gr(at, i, Background), dn(at+200, i, 20000))
	}
	tr = append(
		tr,
		rq(1950, 7, View),
		gr(2000, 7, View),
		rq(3000, 6, Background),
		rq(3100, 8, View),
		dn(4000, 7, 10000),
		gr(4000, 8, View),
		ev(
			7000,
			8,
			EvChunk,
			4096,
		),
		ev(7000, 8, EvChunkGrant, 0),
		ev(10000, 8, EvChunk, 4096),
		ev(10000, 8, EvChunkGrant, 0),
		ev(
			13000,
			8,
			EvChunk,
			4096,
		),
		ev(13000, 8, EvChunkGrant, 0),
		dn(16000, 8, 400000),
		gr(16000, 6, Background),
		dn(17000, 6, 10),
	)
	var out []Violation
	for _, v := range Check(tr, exactly(p)) {
		if v.Rule == RuleShare {
			out = append(out, v)
		}
	}
	if len(out) != 0 {
		t.Errorf("Background had its share when the place was freed: want no violation of the share, got %v", out)
	}
}

// Nested cost booked into a class that holds no work of its own leaves the class idle: its level becomes the highest
// counter, and the keys are forgotten (Clarified 2027-01).
func TestNestedBookingIntoAnIdleClass(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	p.MinShare = nil
	// Root 1 (View, key R) holds a place; nested 2 is raised to Interactive and books 40000 to key R in Interactive,
	// a class without work of its own. Keys A and B begin in Interactive afterwards at the same level.
	head := evs(
		rq(
			0,
			1,
			View,
			key("R"),
		),
		gr(0, 1, View),
		rq(10, 2, View, key("N"), nested()),
		gr(10, 2, View),
		rs(20, 2, Interactive),
		dn(100, 2, 36000),
		rq(
			200,
			9,
			Interactive,
			key("Z"),
		),
		gr(200, 9, Interactive),
		rq(210, 8, Interactive, key("Y")),
		gr(210, 8, Interactive),
		rq(300, 3, Interactive, key("R")),
		rq(400, 4, Interactive, key("B")),
	)
	clean(
		t,
		"the older key first",
		cat(
			head,
			evs(dn(2000, 9, 10), gr(2000, 3, Interactive), dn(2100, 3, 10), gr(2100, 4, Interactive), dn(2200, 4, 10)),
		),
		p,
	)
}

// Nested work whose grant is done while it still runs keeps the class that it had at that moment, the higher of
// its grant's class and its own raises; not the class that it asked for (Clarified 2027-01).
func TestNestedWorkKeepsItsClassWhenItsGrantEnds(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	p.MinShare = nil
	ev := func(at int, id ID, k Kind, n int64) Event { return Event{At: ms(at), Kind: k, ID: id, Bytes: n} }
	paused := func(c Class) Event {
		return Event{
			At:     ms(150),
			Kind:   EvBudget,
			Group:  "g",
			Budget: pausedClass(c),
		}
	}
	// A Bulk request under a Health grant runs in Health; after the grant's Done a paused Bulk budget does not stop
	// its chunk.
	health := evs(
		rq(0, 1, Health),
		gr(0, 1, Health),
		rq(10, 2, Bulk, nested()),
		gr(10, 2, Health),
		dn(100, 1, 10),
		paused(Bulk),
		ev(200, 2, EvChunk, 4096),
		ev(200, 2, EvChunkGrant, 0),
	)
	clean(t, "a Health piece after its grant ended", health, p)
	// Under a Background grant, the piece stays Background, and a paused Background budget stops its chunk.
	background := evs(
		rq(0, 1, Background),
		gr(0, 1, Background),
		rq(10, 2, Bulk, nested()),
		gr(10, 2, Background),
		dn(100, 1, 10),
		paused(Background),
		ev(200, 2, EvChunk, 4096),
		ev(200, 2, EvChunkGrant, 0),
	)
	breaks(t, "a Background piece after its grant ended", background, p, RuleBudget)
}

// The work of a class has waited since its queue filled or since the class last got a place, whichever is later:
// the last place stays with Interactive and Health only until then is a whole window (Clarified 2027-01).
func TestClassWaitsSinceItsLastPlace(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Interactive pieces of a second each on the only place, one after the other; Background waits. bg maps the
	// second in which a Background piece gets the place to its id.
	build := func(bg map[int]ID, late ...Event) []Event {
		tr := make([]Event, 0, 120)
		for i := range 30 {
			tr = append(tr, rq(0, ID(100+i), Interactive))
		}
		tr = append(tr, rq(0, 6, Background))
		tr = append(tr, late...)
		next := ID(100)
		for s := range 30 {
			at := s * 1000
			id, ok := bg[s]
			class := Background
			if !ok {
				id, class = next, Interactive
				next++
			}
			tr = append(tr, gr(at, id, class), dn(at+1000, id, 10))
		}
		return tr
	}
	shareOnly := func(tr []Event) []Violation {
		var out []Violation
		for _, v := range Check(tr, exactly(p)) {
			if v.Rule == RuleShare {
				out = append(out, v)
			}
		}
		return out
	}
	// Background gets a place after ten seconds and is queued again all the time: its wait began again at its place, and the
	// releases of the next nine seconds to Interactive are excused.
	renewed := build(map[int]ID{10: 6, 20: 7}, rq(500, 7, Background))
	if out := shareOnly(renewed); len(out) != 0 {
		t.Errorf("a class that got a place waited again: want no violation of the share, got %v", out)
	}
	// Twenty seconds without a place: after the first ten the last place is no longer kept from it.
	starved := build(map[int]ID{20: 6})
	if out := shareOnly(starved); len(out) == 0 {
		t.Errorf("a class that waited 20 s without a place: want a violation of the share")
	} else if out[0].Severity != Soft {
		t.Errorf("a finding of the share is %v, want SOFT", out[0].Severity)
	}
}

// The findings of fairness between keys are soft: a finding only when the key that went first is ahead of the other
// by more than one piece, the larger of the last pieces that the two finished, at least the cost of a call.
func TestKeyFairnessMargin(t *testing.T) {
	t.Parallel()
	p := margined(ProposedParams(1))
	// Key a has been served once (4096): the wrong order is within one piece, a tie is no finding either.
	one := evs(
		rq(
			0,
			1,
			View,
			key("a"),
		),
		gr(0, 1, View),
		rq(100, 2, View, key("a")),
		rq(100, 3, View, key("b")),
		dn(1000, 1, 0),
	)
	clean(t, "one piece ahead", cat(one, evs(gr(1000, 2, View), dn(2000, 2, 0), gr(2000, 3, View), dn(3000, 3, 0))), p)
	// Key b waits from the start while key a is served again and again: the second grant of a is one piece ahead,
	// the third two.
	wait := evs(
		rq(0, 9, View, key("z")), gr(0, 9, View), rq(10, 3, View, key("b")), rq(20, 1, View, key("a")),
		rq(30, 2, View, key("a")), rq(40, 4, View, key("a")), dn(1000, 9, 0),
	)
	run := cat(wait, evs(gr(1000, 1, View), dn(2000, 1, 0), gr(2000, 2, View), dn(3000, 2, 0)))
	bLast := evs(gr(3000, 4, View), dn(4000, 4, 0), gr(4000, 3, View), dn(5000, 3, 0))
	clean(
		t,
		"a key that is ahead by one piece",
		cat(run, evs(gr(3000, 3, View), dn(4000, 3, 0), gr(4000, 4, View), dn(5000, 4, 0))),
		p,
	)
	breaks(t, "the third grant of the key ahead", cat(run, bLast), p, RuleKeys)
	clean(
		t,
		"the key that waited goes",
		cat(
			wait,
			evs(gr(1000, 3, View), dn(2000, 3, 0), gr(2000, 1, View), dn(3000, 1, 0), gr(3000, 2, View), dn(4000, 2, 0),
				gr(4000, 4, View), dn(5000, 4, 0)),
		),
		p,
	)
	// The findings say that they are soft.
	for _, v := range Check(cat(run, bLast), p) {
		if v.Rule == RuleKeys && v.Severity != Soft {
			t.Errorf("a finding of the keys is %v, want SOFT", v.Severity)
		}
	}
}

// A chunk that goes early is a finding only by more than one chunk of the pace and a tenth of a share window.
func TestPaceMargin(t *testing.T) {
	t.Parallel()
	p := margined(ProposedParams(2))
	others := cat(measured(2), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive)))
	// 20000 bytes at 3650 B/s: the next chunk may go at 5.58 s. A chunk of 1000 bytes is a quarter of a second of
	// pace, so the margin is the tenth of the window, one second.
	first := cat(others, evs(ck(100, 20000), ckg(100)))
	clean(t, "a chunk early within the margin", cat(first, evs(ck(4700, 1000), ckg(4700))), p)
	breaks(t, "a chunk early beyond the margin", cat(first, evs(ck(4500, 1000), ckg(4500))), p, RuleChunks)
	for _, v := range Check(cat(first, evs(ck(4500, 1000), ckg(4500))), p) {
		if v.Rule == RuleChunks && v.Severity != Soft {
			t.Errorf("a finding of the pace is %v, want SOFT", v.Severity)
		}
	}
}

// A chunk of nested work is judged against the budget in the class of the grant it runs under, also when the grant
// was raised: a Bulk request under a grant raised to Background is Background, and a paused Bulk budget does not
// stop it.
func TestNestedChunkIsJudgedInTheClassOfItsGrant(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	ev := func(at int, id ID, k Kind, n int64) Event { return Event{At: ms(at), Kind: k, ID: id, Bytes: n} }
	paused := func(c Class) Event { return Event{At: ms(150), Kind: EvBudget, Group: "g", Budget: pausedClass(c)} }
	tr := func(c Class) []Event {
		return evs(
			rq(0, 1, Bulk),
			gr(0, 1, Bulk),
			rq(10, 2, Bulk, nested()),
			gr(10, 2, Bulk),
			rs(20, 1, Background),
			paused(c),
			ev(200, 2, EvChunk, 4096),
			ev(200, 2, EvChunkGrant, 0),
		)
	}
	clean(t, "Bulk paused, the piece is Background", tr(Bulk), p)
	breaks(t, "Background paused", tr(Background), p, RuleBudget)
}

// The age of a throughput and of a round trip counts from the time of the sample, not from its arrival: a sample
// that came 109 s old is 121 s old after 12 s and gives Normal's number at the next look (Clarified 2027-01).
func TestPlacesAgeFromTheTimeOfTheSample(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	old := func(e Event, at time.Duration) Event {
		e.Sample.HasAt, e.Sample.At = true, at
		return e
	}
	// Calls of 200000 bytes and a throughput of 82000 B/s at a round trip of 0.5 s give one place while the
	// samples are in force.
	build := func(samples ...Event) []Event {
		return cat(
			evs(rq(0, 900, Interactive), gr(0, 900, Interactive), dn(100, 900, 200000)),
			samples,
			evs(rq(15000, 901, Interactive), gr(15000, 901, Interactive), dn(15258, 901, 200000)),
			evs(
				rq(15300, 3, Interactive),
				gr(15300, 3, Interactive),
				rq(15300, 4, Interactive),
				gr(15300, 4, Interactive),
				dn(16000, 3, 10),
				dn(16000, 4, 10),
			),
		)
	}
	aged := build(old(rtt(3049, 500*time.Millisecond), -105951*time.Millisecond),
		old(xfer(3049, 819758), -105951*time.Millisecond), st(3049, Constrained, 2))
	clean(t, "two places when the samples are older than the limit", aged, p)
	// The round trip is fresh, the throughput is not: its age alone gives Normal's number.
	oldRate := build(
		rtt(3049, 500*time.Millisecond),
		old(xfer(3049, 819758), -105951*time.Millisecond),
		st(3049, Constrained, 2),
	)
	clean(t, "two places when the throughput is older than the limit", oldRate, p)
	fresh := build(rtt(14900, 500*time.Millisecond), xfer(14900, 819758), st(14900, Constrained, 2))
	breaks(t, "one place while the samples are in force", fresh, p, RulePlaces)
}

// Nested work holds no place: its grant is no place that the class got, and the wait of the class goes on.
func TestNestedGrantDoesNotRenewTheWaitOfItsClass(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	shareOnly := func(tr []Event) []Violation {
		var out []Violation
		for _, v := range Check(tr, p) {
			if v.Rule == RuleShare {
				out = append(out, v)
			}
		}
		return out
	}
	// Interactive pieces of a second on the only place, Background 6 waits for 20 s. A Background piece nested
	// under the Interactive piece running at 10 s is granted at once: the wait of Background goes on.
	tr := make([]Event, 0, 120)
	for i := range 30 {
		tr = append(tr, rq(0, ID(100+i), Interactive))
	}
	tr = append(tr, rq(0, 6, Background))
	for s := range 20 {
		at := s * 1000
		id := ID(100 + s)
		tr = append(tr, gr(at, id, Interactive))
		if s == 10 {
			tr = append(
				tr,
				Event{At: ms(at + 100), Kind: EvRequest, ID: 70, Class: Background, Group: "g", Key: "k", Parent: id},
				gr(at+100, 70, Interactive),
				dn(at+200, 70, 10),
			)
		}
		tr = append(tr, dn(at+1000, id, 10))
	}
	tr = append(tr, gr(20000, 6, Background), dn(21000, 6, 10))
	if len(shareOnly(tr)) == 0 {
		t.Errorf(
			"Background waited 20 s, a nested piece of it does not count as a place: want a violation of the share",
		)
	}
}

// Work that ran when an earlier budget was set is not work that ran when the budget that holds was set: nested work
// under a root that was done before the set does not count through that root.
func TestOverBudgetStaleRunAtAnEarlierBudget(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	set := func(at int) Event {
		return Event{
			At:     ms(at),
			Kind:   EvBudget,
			Group:  "g",
			Budget: Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 1}},
		}
	}
	over := func(at int, n int64) Event {
		e := snap(at, 2, nil, Unknown)
		e.Snapshot.OverBudget = n
		return e
	}
	// 1 runs at the first budget and is done before the second; 2 outlived its grant, and 3 is nested in it. The
	// second budget was set when neither 1 nor 3 ran: 3 is not counted.
	tr := evs(
		rq(0, 1, View), gr(0, 1, View), set(100), rq(150, 2, View, nested()), gr(150, 2, View), dn(200, 1, 10),
		set(300), rq(400, 3, View, func(e *Event) { e.Parent = 2 }), gr(400, 3, View), dn(500, 3, 5000),
	)
	clean(t, "3 is not counted", cat(tr, evs(over(600, 0))), p)
	breaks(t, "3 counted through a stale flag", cat(tr, evs(over(600, 5000))), p, RuleBudget)
}

// On a fast link (Normal, Unknown as Normal) with no budget, work that waits while a place is free is a finding, by
// the time: the wait of a request counts only in the periods in which the link was fast and a place was free.
func TestFastLinkWaitIsCountedByTime(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	p.FastLinkWait = 0
	two := evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), gr(0, 2, View))
	breaks(
		t,
		"a Bulk waited 1 ms with a place free",
		cat(two, evs(rq(10, 3, Bulk), gr(11, 3, Bulk), dn(1000, 3, 10))),
		p,
		RuleFastLink,
	)
	clean(t, "a Bulk that goes at once", cat(two, evs(rq(10, 3, Bulk), gr(10, 3, Bulk), dn(1000, 3, 10))), p)
	// All three places are held: the wait of 1 s is not a period with a place free.
	full := evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), gr(0, 2, View), rq(0, 4, View), gr(0, 4, View))
	clean(
		t,
		"waiting while the group is full",
		cat(full, evs(rq(10, 3, Bulk), dn(1000, 4, 10), gr(1000, 3, Bulk), dn(2000, 3, 10))),
		p,
	)
	// The wait before the place became free does not count, but the wait after does.
	late := cat(full, evs(rq(10, 3, Bulk), dn(1000, 4, 10), gr(1500, 3, Bulk), dn(2000, 3, 10)))
	breaks(t, "a place free for 0.5 s", late, p, RuleFastLink)
}

// The report counts only what the budget did not let go (Clarified 2027-01): a limit of one class alone never makes
// the bytes of other classes over the budget; a limit of places counts the bytes of the work that took a place
// above the limit.
func TestOverBudgetCountsOnlyWhatTheBudgetDidNotLetGo(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	set := func(at int, b Budget) Event { return Event{At: ms(at), Kind: EvBudget, Group: "g", Budget: b} }
	over := func(at int, n int64) Event {
		e := snap(at, 2, nil, Unknown)
		e.Snapshot.OverBudget = n
		return e
	}
	// Background is paused: the bytes of Interactive work are not over the budget.
	perClass := evs(set(100, Budget{Until: time.Minute, PerClass: pausedClass(Background).PerClass}),
		rq(150, 1, Interactive), gr(150, 1, Interactive), dn(300, 1, 5000))
	clean(t, "a pause of one class", cat(perClass, evs(over(500, 0))), p)
	breaks(t, "the bytes of Interactive as over", cat(perClass, evs(over(500, 5000))), p, RuleBudget)
	// A limit of one place: the second Interactive piece took a place above it, the first did not.
	places := evs(set(100, Budget{Until: time.Minute, Total: Limit{Places: 1}}),
		rq(150, 1, Interactive), gr(150, 1, Interactive), rq(160, 2, Interactive), gr(160, 2, Interactive),
		dn(300, 1, 4000), dn(400, 2, 3000))
	clean(t, "the piece above the limit", cat(places, evs(over(500, 3000))), p)
	breaks(t, "all the bytes as over", cat(places, evs(over(500, 7000))), p, RuleBudget)
}

// A budget of places alone, set while more work ran than its limit allows: all the bytes of that work from then on
// count; if not more work ran, none of them.
func TestOverBudgetPlacesSetWhileMoreRan(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	set := func(at, places int) Event {
		return Event{
			At:     ms(at),
			Kind:   EvBudget,
			Group:  "g",
			Budget: Budget{Until: time.Minute, Total: Limit{Places: places}},
		}
	}
	over := func(at int, n int64) Event {
		e := snap(at, 2, nil, Unknown)
		e.Snapshot.OverBudget = n
		return e
	}
	head := evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), gr(0, 2, View))
	tr := func(places int) []Event { return cat(head, evs(set(100, places), dn(300, 1, 4000), dn(400, 2, 3000))) }
	clean(t, "two ran, the limit is one: all the bytes count", cat(tr(1), evs(over(500, 7000))), p)
	breaks(t, "two ran, the limit is one: not counted", cat(tr(1), evs(over(500, 0))), p, RuleBudget)
	clean(t, "two ran, the limit is two: none count", cat(tr(2), evs(over(500, 0))), p)
	breaks(t, "two ran, the limit is two: counted", cat(tr(2), evs(over(500, 7000))), p, RuleBudget)
}

// A class with no counted cost in the window is below its share only once its work has waited a whole share
// window (Clarified 2027-01). Background's window holds all classes but Bulk.
func TestShareOfAnEmptyWindow(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Bulk holds the only place for 11 s. Background has waited 10.99 s when it is freed: it goes before View.
	waited := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(10, 6, Background), rq(10900, 7, View), dn(11000, 1, 10))
	clean(t, "Background that waited a window goes first", cat(waited, evs(gr(11000, 6, Background), dn(12000, 6, 10),
		gr(12000, 7, View), dn(13000, 7, 10))), p)
	// Background has waited 10 ms, the window is empty: View goes first.
	fresh := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(10490, 6, Background), rq(10495, 7, View), dn(10500, 1, 10))
	clean(t, "View goes first in an empty window", cat(fresh, evs(gr(10500, 7, View), dn(11500, 7, 10),
		gr(11500, 6, Background), dn(12500, 6, 10))), p)
	breaks(t, "Background first in an empty window", cat(fresh, evs(gr(10500, 6, Background), dn(11500, 6, 10),
		gr(11500, 7, View), dn(12500, 7, 10))), p, RuleOrder)
}

// The wait of a class begins when its work is certain to be in it, also when a view expires or a lowering comes
// between two events: Background work whose view expired at 5 s has waited a whole window at 20 s.
func TestClassWaitBeginsAtTheExpiryOfAView(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	tr := evs(
		vset(0, "v", false, 5*time.Second, "r1"), rq(0, 1, Bulk), gr(0, 1, Bulk), rq(100, 6, Background, res("r1")),
		rq(200, 7, View), dn(20000, 1, 10),
	)
	clean(t, "Background by its share", cat(tr, evs(gr(20000, 6, Background), dn(21000, 6, 10), gr(21000, 7, View),
		dn(22000, 7, 10))), p)
}

// While the latest round trip shows a standing queue, Bulk runs at half the measured throughput (Clarified 2027-01).
func TestStandingQueueHalvesBulk(t *testing.T) {
	t.Parallel()
	p := margined(ProposedParams(2))
	others := cat(measured(2), evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(0, 2, Interactive), gr(0, 2, Interactive)))
	// 20000 bytes go at 3650 B/s without a queue: the next chunk may go after 5.6 s; in a queue at 1400 B/s after 14 s.
	queue := cat(others, evs(rtt(50, 1200*time.Millisecond), ck(100, 20000), ckg(100)))
	calm := cat(others, evs(ck(100, 20000), ckg(100)))
	clean(t, "no queue, after the pace", cat(calm, evs(ck(8000, 1000), ckg(8000))), p)
	breaks(t, "a queue stands, before half the pace", cat(queue, evs(ck(8000, 1000), ckg(8000))), p, RuleChunks)
	clean(t, "a queue stands, after half the pace", cat(queue, evs(ck(15500, 1000), ckg(15500))), p)
	// The queue goes when a round trip shows none.
	over := cat(others, evs(rtt(50, 1200*time.Millisecond), rtt(60, 500*time.Millisecond), ck(100, 20000), ckg(100)))
	clean(t, "the queue is over", cat(over, evs(ck(8000, 1000), ckg(8000))), p)
}

// A join that brings a higher class raises the running work, and a raise moves the rest of the estimate to the key
// in the new class, as Raise does (Clarified 2027-01).
func TestJoinRaiseMovesTheEstimate(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	// Work 2 of key a runs in Background; a View caller of key a joins it at 100 ms and raises it: its 4096 move
	// to the key a in View. In Background the keys a (waiting since 40 ms) and b (since 50 ms) are equal at 0, and
	// a goes first by age; if the charge had stayed, a would hold 4096 and b would go first.
	head := evs(
		rq(0, 2, Background, key("a"), sameRead()), gr(0, 2, Background), rq(40, 6, Background, key("a")),
		rq(50, 5, Background, key("b")), rq(100, 3, View, key("a"), sameRead()), jn(100, 3), dn(1000, 2, 0),
	)
	clean(
		t,
		"the charge moved with the raise",
		cat(head, evs(gr(1000, 6, Background), dn(2000, 6, 0), gr(2000, 5, Background),
			dn(3000, 5, 0))),
		p,
	)
	breaks(t, "the key that kept its charge went after", cat(head, evs(gr(1000, 5, Background), dn(2000, 5, 0),
		gr(2000, 6, Background), dn(3000, 6, 0))), p, RuleKeys)
}
