package linkschedtest //nolint:testpackage // the tests are written in the names of the judge, as the drivers of the core are, and read better so

import (
	"fmt"
	"testing"
	"time"
)

// Each rule has at least one trace that keeps it and one that breaks it.
// A trace that keeps a rule must keep every other rule too.

func TestRuleOrder(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, Bulk), gr(0, 1, Bulk), rq(1000, 2, View), rq(1000, 3, Bulk))
	clean(
		t,
		"View before Bulk",
		cat(head, evs(dn(2000, 1, 1000), gr(2000, 2, View), dn(3000, 2, 1000), gr(3000, 3, Bulk), dn(4000, 3, 1000))),
		p,
	)
	breaks(
		t,
		"Bulk above its share before View",
		cat(head, evs(dn(2000, 1, 1000), gr(2000, 3, Bulk), dn(3000, 3, 1000), gr(3000, 2, View), dn(4000, 2, 1000))),
		p,
		RuleOrder,
	)
}

func TestRuleTurns(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, Interactive),
		rq(100, 3, Health),
		rq(100, 4, Interactive),
		dn(1000, 1, 100),
		gr(1000, 2, Interactive),
	)
	clean(
		t,
		"in turn",
		cat(
			head,
			evs(dn(2000, 2, 100), gr(2000, 3, Health), dn(3000, 3, 100), gr(3000, 4, Interactive), dn(4000, 4, 100)),
		),
		p,
	)
	breaks(
		t,
		"Health starved",
		cat(
			head,
			evs(dn(2000, 2, 100), gr(2000, 4, Interactive), dn(3000, 4, 100), gr(3000, 3, Health), dn(4000, 3, 100)),
		),
		p,
		RuleTurns,
	)
}

// shareTrace grants View and Background work one after the other, one second
// each, in the given order. View work moves 10000 bytes, Background work twice
// the cost.
func shareTrace(order []ID) []Event {
	tr := evs(rq(0, 1, View), gr(0, 1, View))
	for id := ID(2); id <= 15; id++ {
		tr = append(tr, rq(0, id, View))
	}
	for id := ID(101); id <= 103; id++ {
		tr = append(tr, rq(0, id, Background))
	}
	prev := ID(1)
	for i, id := range order {
		at := 1000 * (i + 1)
		tr = append(tr, doneShare(at, prev), gr(at, id, classOf(id)))
		prev = id
	}
	return append(tr, doneShare(1000*(len(order)+1), prev))
}

func classOf(id ID) Class {
	if id > 100 {
		return Background
	}
	return View
}

func doneShare(at int, id ID) Event {
	if id > 100 {
		return dn(at, id, 2*(10000+4096)-4096)
	}
	return dn(at, id, 10000)
}

func TestRuleShare(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(
		t,
		"Background gets its share",
		shareTrace([]ID{2, 3, 4, 5, 101, 6, 7, 8, 9, 10, 102, 11, 12, 13, 14, 15, 103}),
		p,
	)
	breaks(
		t,
		"Background starved by View",
		shareTrace([]ID{2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 101, 102, 103}),
		p,
		RuleShare,
	)

	// Shares count cost, not calls: Background gets every third call, but tiny ones.
	tr := evs(rq(0, 1, View), gr(0, 1, View))
	for id := ID(2); id <= 15; id++ {
		tr = append(tr, rq(0, id, View))
	}
	for id := ID(101); id <= 106; id++ {
		tr = append(tr, rq(0, id, Background))
	}
	order := []ID{2, 101, 3, 4, 102, 5, 6, 103, 7, 8, 104, 9, 10, 105, 11, 12, 106}
	prev := ID(1)
	for i, id := range order {
		at := 1000 * (i + 1)
		bytes := int64(200000)
		if prev > 100 {
			bytes = 10
		}
		tr = append(tr, dn(at, prev, bytes), gr(at, id, classOf(id)))
		prev = id
	}
	tr = append(tr, dn(18000, prev, 10))
	breaks(t, "many calls, little cost", tr, p, RuleShare)
}

func TestRuleConserving(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	clean(
		t,
		"both run",
		evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), gr(0, 2, View), dn(1000, 1, 10), dn(1000, 2, 10)),
		p,
	)
	breaks(
		t,
		"free place left empty",
		evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), dn(1000, 1, 10), gr(1000, 2, View), dn(2000, 2, 10)),
		p,
		RuleConserving,
	)
	breaks(
		t,
		"Bulk idle while nothing else waits",
		evs(rq(0, 1, Bulk), rq(0, 2, Bulk), gr(0, 1, Bulk), dn(5000, 1, 10), gr(5000, 2, Bulk), dn(6000, 2, 10)),
		ProposedParams(2),
		RuleConserving,
	)
}

func TestRulePlaces(t *testing.T) {
	t.Parallel()
	p := ProposedParams(3)
	head := cat(measured(2), evs(snap(0, 2, nil, Constrained), rq(100, 1, View), gr(100, 1, View), rq(200, 2, View)))
	clean(
		t,
		"floor kept for Interactive",
		cat(
			head,
			evs(
				rq(300, 3, Interactive),
				gr(300, 3, Interactive),
				dn(1000, 1, 10),
				gr(1000, 2, View),
				dn(2000, 2, 10),
				dn(2000, 3, 10),
			),
		),
		p,
	)
	breaks(t, "floor taken by View", cat(head, evs(gr(200, 2, View), dn(1000, 1, 10), dn(2000, 2, 10))), p, RulePlaces)

	p2 := ProposedParams(2)
	clean(t, "Unknown keeps its places", evs(snap(0, 2, nil, Unknown)), p2)
	breaks(t, "parallelism lowered on a good link", evs(snap(0, 1, nil, Unknown)), p2, RulePlaces)
	breaks(
		t,
		"more places than the plugin allows",
		evs(rq(0, 1, View), gr(0, 1, View), rq(0, 2, View), gr(0, 2, View), rq(0, 3, View), gr(0, 3, View)),
		p2,
		RulePlaces,
	)

	// Constrained keeps no more than the number that the link carries.
	breaks(
		t,
		"Constrained keeps the places of Normal",
		cat(measured(2), evs(snap(100, 3, nil, Constrained))),
		p,
		RulePlaces,
	)
	p1 := ProposedParams(1)
	clean(
		t,
		"one place cannot be lowered",
		evs(rtt(0, 500*time.Millisecond), st(0, Constrained, 2), snap(0, 1, nil, Constrained)),
		p1,
	)
}

func TestRuleChunks(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(
		t,
		"Interactive chunk at once",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), ck(100, 4096), ckg(100), dn(200, 1, 4096)),
		p,
	)
	breaks(
		t,
		"Interactive chunk paced",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), ck(100, 4096), ckg(300), dn(400, 1, 4096)),
		p,
		RuleChunks,
	)
}

func TestRuleNested(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(
		t,
		"nested runs under the grant",
		evs(
			rq(0, 1, Interactive),
			gr(0, 1, Interactive),
			rq(100, 2, View, nested()),
			gr(100, 2, View),
			dn(200, 2, 10),
			dn(300, 1, 10),
		),
		p,
	)
	breaks(
		t,
		"nested waits for itself",
		evs(
			rq(0, 1, Interactive),
			gr(0, 1, Interactive),
			rq(100, 2, View, nested()),
			dn(300, 1, 10),
			gr(300, 2, View),
			dn(400, 2, 10),
		),
		p,
		RuleNested,
	)
	// Under a grant of another group the request waits in the normal way.
	clean(
		t,
		"other group waits",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 9, View, grp("h")), gr(0, 9, View),
			rq(100, 2, View, nested(), grp("h")), dn(300, 9, 10), gr(300, 2, View), dn(400, 2, 10), dn(500, 1, 10)),
		p,
	)
}

func TestRuleJoin(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, View), gr(0, 1, View), rq(100, 2, Background, sameRead()), rq(200, 3, View, sameRead()))
	tail := evs(dn(1000, 1, 10), gr(1000, 2, View), dn(2000, 2, 10))
	clean(
		t,
		"joined, raised, one read",
		cat(
			head,
			evs(jn(200, 3)),
			tail,
			evs(rq(3000, 4, Background, sameRead()), gr(3000, 4, Background), dn(3500, 4, 10)),
		),
		p,
	)
	breaks(
		t,
		"done twice",
		cat(head, evs(dn(1000, 1, 10), gr(1000, 3, View), dn(2000, 3, 10), gr(2000, 2, Background), dn(3000, 2, 10))),
		p,
		RuleJoin,
	)
	breaks(
		t,
		"joined finished work: a cache",
		cat(head, evs(jn(200, 3)), tail, evs(rq(3000, 4, Background, sameRead()), jn(3000, 4))),
		p,
		RuleJoin,
	)
	breaks(
		t,
		"second grant after a raise",
		cat(head, evs(jn(200, 3)), tail[:2], evs(rs(1500, 2, Interactive), gr(1500, 2, Interactive), dn(2000, 2, 10))),
		p,
		RuleJoin,
	)

	// The last caller leaves: the work is cancelled and never runs.
	leave := cat(head, evs(jn(200, 3), cn(500, 2), fl(500, 2, ErrCanceled, 0), cn(600, 3), fl(600, 3, ErrCanceled, 0)))
	clean(t, "work left by all", cat(leave, evs(dn(1000, 1, 10))), p)
	breaks(
		t,
		"work left by all still runs",
		cat(leave, evs(dn(1000, 1, 10), gr(1000, 2, Background), dn(2000, 2, 10))),
		p,
		RuleCancel,
	)
	// The View caller leaves: the work falls back to Background.
	fall := cat(head, evs(jn(200, 3), cn(500, 3), fl(500, 3, ErrCanceled, 0), dn(1000, 1, 10)))
	clean(t, "falls back when the higher caller leaves", cat(fall, evs(gr(1000, 2, Background), dn(2000, 2, 10))), p)
}

func TestRuleDeadline(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(
		t,
		"MaxWait and RunTimeout",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 2, View, maxWait(2*time.Second)),
			fl(2000, 2, ErrWaitMax, 2*time.Second), rq(2500, 3, View, runTimeout(5*time.Second)),
			dn(3000, 1, 10), grd(3000, 3, View, ms(8000)), dn(4000, 3, 10)),
		p,
	)
	breaks(
		t,
		"waited past MaxWait",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 2, View, maxWait(2*time.Second)),
			dn(3000, 1, 10), gr(3000, 2, View), dn(4000, 2, 10)),
		p,
		RuleDeadline,
	)
	breaks(
		t,
		"link-wait error too early",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 2, View, maxWait(2*time.Second)),
			fl(1000, 2, ErrWaitMax, time.Second), dn(3000, 1, 10)),
		p,
		RuleDeadline,
	)
	breaks(
		t,
		"link-wait error for running work",
		evs(rq(0, 1, Interactive, maxWait(time.Second)), gr(0, 1, Interactive),
			fl(2000, 1, ErrWaitMax, 2*time.Second)),
		p,
		RuleDeadline,
	)
	breaks(
		t,
		"run time counted from the request",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(2500, 3, View, runTimeout(5*time.Second)),
			dn(3000, 1, 10), grd(3000, 3, View, ms(7500)), dn(4000, 3, 10)),
		p,
		RuleDeadline,
	)
	breaks(t, "deadline before MaxWait gives the wrong error", evs(
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(
			0,
			2,
			View,
			maxWait(2*time.Second),
			deadline(ms(1000)),
		),
		fl(1000, 2, ErrWaitMax, time.Second),
		dn(3000, 1, 10),
	), p, RuleDeadline)
	clean(t, "caller deadline while waiting", evs(rq(0, 1, Interactive), gr(0, 1, Interactive),
		rq(0, 2, View, deadline(ms(1000))), fl(1000, 2, ErrWaitDeadline, time.Second), dn(3000, 1, 10)), p)
}

func TestRuleCancel(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(100, 2, View), cn(500, 2))
	clean(t, "cancel while waiting and while running", cat(head, evs(fl(500, 2, ErrCanceled, 0), rq(600, 3, View),
		cn(700, 1), gr(700, 3, View), dn(800, 1, 10), dn(900, 3, 10))), p)
	breaks(t, "no error after cancel", cat(head, evs(dn(1000, 1, 10))), p, RuleCancel)
	breaks(
		t,
		"granted after cancel",
		cat(head, evs(fl(500, 2, ErrCanceled, 0), dn(1000, 1, 10), gr(1000, 2, View), dn(2000, 2, 10))),
		p,
		RuleCancel,
	)
	breaks(
		t,
		"cancelled error without cancel",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(100, 2, View), fl(200, 2, ErrCanceled, 0), dn(300, 1, 10)),
		p,
		RuleCancel,
	)
	breaks(t, "place of cancelled work not freed at once", cat(head, evs(fl(500, 2, ErrCanceled, 0), rq(600, 3, View),
		cn(700, 1), dn(800, 1, 10), gr(800, 3, View), dn(900, 3, 10))), p, RuleConserving)
}

func TestRuleClose(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(100, 2, View), closeEv(500))
	clean(
		t,
		"close ends waiting work",
		cat(head, evs(fl(500, 2, ErrClosed, 0), rq(600, 3, View), fl(600, 3, ErrClosed, 0), dn(700, 1, 10),
			snap(800, 1, nil, Unknown))),
		p,
	)
	breaks(t, "waiting work survives close", cat(head, evs(dn(700, 1, 10))), p, RuleClose)
	breaks(
		t,
		"grant after close",
		cat(head, evs(fl(500, 2, ErrClosed, 0), rq(600, 3, View), gr(600, 3, View), dn(700, 3, 10), dn(700, 1, 10))),
		p,
		RuleClose,
	)
	breaks(
		t,
		"place left after close",
		cat(head, evs(fl(500, 2, ErrClosed, 0), dn(700, 1, 10), snap(800, 1, only(Interactive), Unknown))),
		p,
		RuleSnapshot,
	)
}

func TestRuleHeldLong(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(t, "reported", evs(rq(0, 1, Bulk), gr(0, 1, Bulk), held(300000, Bulk, 5*time.Minute), dn(360000, 1, 10)), p)
	breaks(t, "not reported", evs(rq(0, 1, Bulk), gr(0, 1, Bulk), dn(360000, 1, 10)), p, RuleHeldLong)
	breaks(
		t,
		"reported early",
		evs(rq(0, 1, Bulk), gr(0, 1, Bulk), held(60000, Bulk, time.Minute), dn(360000, 1, 10)),
		p,
		RuleHeldLong,
	)
}

func TestRuleFastLink(t *testing.T) {
	t.Parallel()
	p := ProposedParams(4)
	clean(t, "no wait", evs(rq(0, 1, View), gr(0, 1, View), dn(100, 1, 10)), p)
	breaks(t, "admission adds a wait", evs(rq(0, 1, View), gr(100, 1, View), dn(200, 1, 10)), p, RuleFastLink)
	normal := evs(rtt(0, 50*time.Millisecond), st(0, Normal, 1), rq(0, 1, Bulk), gr(0, 1, Bulk), ck(100, 4096))
	clean(t, "Bulk not paced in Normal", cat(normal, evs(ckg(100), dn(200, 1, 4096))), p)
	breaks(t, "Bulk paced in Normal", cat(normal, evs(ckg(500), dn(600, 1, 4096))), p, RuleFastLink)
}

func TestRuleState(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	bad := 500 * time.Millisecond
	good := 100 * time.Millisecond
	in := evs(rtt(0, bad), st(0, Constrained, 2))
	var goods []Event
	for at := 10000; at <= 60000; at += 10000 {
		goods = append(goods, rtt(at, good))
	}
	clean(t, "in quickly, out after the good time", cat(in, goods, evs(st(60000, Normal, 1))), p)
	breaks(t, "out too early", cat(in, goods[:2], evs(st(30000, Normal, 1)), goods[2:]), p, RuleState)
	breaks(t, "stays in", cat(in, goods), p, RuleState)
	breaks(t, "Normal by silence", cat(in, evs(st(200000, Normal, 1))), p, RuleState)
	breaks(t, "Unknown ignores a bad sample", evs(rtt(0, bad)), p, RuleState)

	normal := evs(rtt(0, 50*time.Millisecond), st(0, Normal, 1))
	breaks(t, "in after one bad sample", cat(normal, evs(rtt(1000, bad), st(1000, Constrained, 2))), p, RuleState)
	clean(
		t,
		"in after three bad samples",
		cat(normal, evs(rtt(1000, bad), rtt(2000, bad), rtt(3000, bad), st(3000, Constrained, 2))),
		p,
	)
	breaks(t, "stretch above its bound", evs(rtt(0, bad), st(0, Constrained, 5)), p, RuleState)
	breaks(t, "stretch in Normal", evs(rtt(0, 50*time.Millisecond), st(0, Normal, 2)), p, RuleState)

	// A narrow quick link: low round trip, low throughput.
	narrow := cat(normal, evs(xfer(1000, 1<<20), xfer(2000, 1<<20), xfer(3000, 1<<20)))
	clean(t, "narrow quick link recognised", cat(narrow, evs(st(3000, Constrained, 2))), p)
	breaks(t, "narrow quick link missed", narrow, p, RuleState)
	// A satellite-like link: slow to answer, wide.
	clean(
		t,
		"satellite link recognised",
		evs(rtt(0, 700*time.Millisecond), st(0, Constrained, 2), xfer(1000, 50<<20)),
		p,
	)
	// A low time to first byte proves a quick link; a high one proves nothing.
	fb := func(at int, d time.Duration) Event {
		return Event{At: ms(at), Kind: EvSample, Group: "g", Sample: Sample{Kind: SampleFirstByte, Time: d}}
	}
	clean(t, "high first byte proves nothing", evs(fb(0, 2*time.Second)), p)
	clean(t, "low first byte proves a quick link", evs(fb(0, 30*time.Millisecond), st(0, Normal, 1)), p)
	// A standing queue: round trip twice its lowest and 100 ms above it.
	clean(
		t,
		"standing queue",
		cat(
			normal,
			evs(
				rtt(1000, 180*time.Millisecond),
				rtt(2000, 180*time.Millisecond),
				rtt(3000, 180*time.Millisecond),
				st(3000, Constrained, 2),
			),
		),
		p,
	)

	old := State{Link: Constrained, Since: 0, Stretch: 2, Old: true}
	clean(t, "old samples marked", cat(in, evs(Event{At: ms(200000), Kind: EvState, Group: "g", State: old})), p)
	old.Old = false
	breaks(
		t,
		"old samples not marked",
		cat(in, evs(Event{At: ms(200000), Kind: EvState, Group: "g", State: old})),
		p,
		RuleState,
	)
}

func TestRuleClass(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	vis := evs(
		vset(0, "v1", false, time.Minute, "r1"),
		rq(0, 1, View, res("r1")),
		gr(0, 1, View),
		rq(0, 2, View, res("r9")),
	)
	clean(t, "class by visibility", cat(vis, evs(gr(0, 2, Background), dn(100, 1, 10), dn(100, 2, 10))), p)
	breaks(t, "hidden work as View", cat(vis, evs(gr(0, 2, View), dn(100, 1, 10), dn(100, 2, 10))), p, RuleClass)

	p1 := ProposedParams(1)
	raise := evs(
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, Background),
		rs(200, 2, Health),
		dn(1000, 1, 10),
	)
	clean(t, "raised", cat(raise, evs(gr(1000, 2, Health), dn(2000, 2, 10))), p1)
	breaks(t, "raise ignored", cat(raise, evs(gr(1000, 2, Background), dn(2000, 2, 10))), p1, RuleClass)
	breaks(t, "Interactive lowered", evs(rq(0, 1, Interactive), gr(0, 1, Background), dn(100, 1, 10)), p1, RuleClass)
	breaks(
		t,
		"joined work not raised",
		evs(rq(0, 1, View), gr(0, 1, View), rq(100, 2, Background, sameRead()), rq(200, 3, View, sameRead()),
			jn(200, 3), dn(1000, 1, 10), gr(1000, 2, Background), dn(2000, 2, 10)),
		p1,
		RuleClass,
	)

	// Scrolling: a resource that comes into view raises its waiting work at once.
	scroll := evs(
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, Background, res("r1")),
		vset(500, "v1", false, time.Minute, "r1"),
		dn(1000, 1, 10),
	)
	clean(t, "scrolled into view", cat(scroll, evs(gr(1000, 2, View), dn(2000, 2, 10))), p1)
	breaks(
		t,
		"scrolled into view, not raised",
		cat(scroll, evs(gr(1000, 2, Background), dn(2000, 2, 10))),
		p1,
		RuleClass,
	)
	// A view that is not renewed ends by its time to live.
	ttl := evs(
		vset(0, "v1", false, time.Second, "r1"),
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, View, res("r1")),
		dn(5000, 1, 10),
	)
	clean(t, "view ended by ttl", cat(ttl, evs(gr(5000, 2, Background), dn(6000, 2, 10))), p1)
	breaks(t, "view outlives its ttl", cat(ttl, evs(gr(5000, 2, View), dn(6000, 2, 10))), p1, RuleClass)
}

func TestRuleFlap(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(
		vset(0, "v1", false, time.Minute, "r1"),
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, View, res("r1")),
		vclose(1000, "v1"),
	)
	clean(t, "kept during the delay", cat(head, evs(dn(2000, 1, 10), gr(2000, 2, View), dn(2500, 2, 10))), p)
	breaks(
		t,
		"lowered during the delay",
		cat(head, evs(dn(2000, 1, 10), gr(2000, 2, Background), dn(2500, 2, 10))),
		p,
		RuleFlap,
	)
	clean(t, "lowered after the delay", cat(head, evs(dn(4000, 1, 10), gr(4000, 2, Background), dn(4500, 2, 10))), p)
	breaks(
		t,
		"not lowered after the delay",
		cat(head, evs(dn(4000, 1, 10), gr(4000, 2, View), dn(4500, 2, 10))),
		p,
		RuleClass,
	)
}

func TestRuleFront(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	head := evs(
		vset(0, "vf", true, time.Minute, "rf"),
		vset(0, "vb", false, time.Minute, "rb"),
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, View, res("rb")),
		rq(100, 3, View, res("rb")),
		rq(100, 4, View, res("rf")),
		dn(1000, 1, 10),
	)
	clean(
		t,
		"front by weight",
		cat(
			head,
			evs(
				gr(1000, 2, View),
				dn(2000, 2, 10),
				gr(2000, 4, View),
				dn(3000, 4, 10),
				gr(3000, 3, View),
				dn(4000, 3, 10),
			),
		),
		p,
	)
	breaks(
		t,
		"front starved",
		cat(
			head,
			evs(
				gr(1000, 2, View),
				dn(2000, 2, 10),
				gr(2000, 3, View),
				dn(3000, 3, 10),
				gr(3000, 4, View),
				dn(4000, 4, 10),
			),
		),
		p,
		RuleFront,
	)
}

func TestRuleViews(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	many := make([]string, 1025)
	for i := range many {
		many[i] = fmt.Sprintf("r%d", i)
	}
	big := vset(0, "v2", false, time.Minute, many...)
	clean(t, "bounds kept", evs(vset(0, "v1", false, time.Minute, "r1"), withErr(big, ErrLimit)), p)
	breaks(t, "too many resources accepted", evs(big), p, RuleViews)
	breaks(
		t,
		"view within bounds refused",
		evs(withErr(vset(0, "v1", false, time.Minute, "r1"), ErrLimit)),
		p,
		RuleViews,
	)
	long := vset(0, "v3", false, time.Minute, string(make([]byte, 257)))
	breaks(t, "key too long accepted", evs(long), p, RuleViews)
	views := make([]Event, 0, 65)
	for i := range 65 {
		e := vset(0, fmt.Sprintf("v%d", i), false, time.Minute, "r1")
		if i == 64 {
			e.Err = ErrLimit
		}
		views = append(views, e)
	}
	clean(t, "65th view refused", views, p)
}

func withErr(e Event, k ErrKind) Event { //nolint:gocritic // a helper of the tests, which read better with values
	e.Err = k
	return e
}

func TestRuleBudget(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	pause := budget(pausedBulk(5 * time.Second))
	clean(t, "paused until it expires", evs(pause, rq(100, 1, Bulk), gr(5000, 1, Bulk), dn(6000, 1, 10)), p)
	breaks(t, "paused class granted", evs(pause, rq(100, 1, Bulk), gr(100, 1, Bulk), dn(6000, 1, 10)), p, RuleBudget)
	breaks(
		t,
		"expired budget still obeyed",
		evs(pause, rq(100, 1, Bulk), gr(6000, 1, Bulk), dn(7000, 1, 10)),
		p,
		RuleConserving,
	)

	rate := budget(Budget{Until: time.Minute, Total: Limit{BytesPerSecond: 10000}})
	paced := evs(rate, rq(0, 1, Bulk), gr(0, 1, Bulk))
	fast := paced
	for i := range 3 {
		paced = append(paced, ck(1000*i, 10000), ckg(1000*i))
		fast = append(fast, ck(100*i, 10000), ckg(100*i))
	}
	clean(t, "bytes per second kept", append(paced, dn(3000, 1, 30000)), p)
	breaks(t, "bytes per second exceeded", append(fast, dn(3000, 1, 30000)), p, RuleBudget)
	// Interactive is never paced by a budget.
	clean(
		t,
		"Interactive not paced",
		evs(
			rate,
			rq(0, 1, Interactive),
			gr(0, 1, Interactive),
			ck(0, 50000),
			ckg(0),
			ck(10, 50000),
			ckg(10),
			dn(100, 1, 1),
		),
		p,
	)

	// The floor: a budget of one place does not stop Interactive.
	p2 := ProposedParams(2)
	one := evs(
		budget(Budget{Until: time.Minute, Total: Limit{Places: 1}}),
		rq(0, 1, Background),
		gr(0, 1, Background),
		rq(100, 2, Interactive),
	)
	clean(t, "Interactive above the budget", cat(one, evs(gr(100, 2, Interactive), dn(200, 1, 10), dn(200, 2, 10))), p2)
	breaks(
		t,
		"Interactive stopped by the budget",
		cat(one, evs(dn(200, 1, 10), gr(200, 2, Interactive), dn(300, 2, 10))),
		p2,
		RuleConserving,
	)
	breaks(
		t,
		"Background above the budget",
		cat(
			one,
			evs(
				gr(100, 2, Interactive),
				rq(150, 3, Background),
				gr(150, 3, Background),
				dn(200, 1, 10),
				dn(200, 2, 10),
				dn(200, 3, 10),
			),
		),
		p2,
		RulePlaces,
	)

	flag := State{Link: Normal, Stretch: 1, Budget: true}
	b := budget(Budget{Until: time.Minute, Total: Limit{Places: 1}})
	clean(
		t,
		"state says a budget holds",
		evs(b, rtt(0, 50*time.Millisecond), Event{Kind: EvState, Group: "g", State: flag}),
		p,
	)
	flag.Budget = false
	breaks(
		t,
		"state hides the budget",
		evs(b, rtt(0, 50*time.Millisecond), Event{Kind: EvState, Group: "g", State: flag}),
		p,
		RuleBudget,
	)
}

func TestRuleInvalid(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	clean(
		t,
		"invalid refused",
		evs(rq(0, 1, Class(0)), fl(0, 1, ErrInvalid, 0), rq(0, 2, View, grp("")), fl(0, 2, ErrInvalid, 0)),
		p,
	)
	breaks(t, "invalid accepted", evs(rq(0, 1, Class(0)), dn(100, 1, 10)), p, RuleInvalid)
	breaks(t, "valid refused", evs(rq(0, 1, View), fl(0, 1, ErrInvalid, 0)), p, RuleInvalid)
}

func TestRuleSnapshot(t *testing.T) {
	t.Parallel()
	p := ProposedParams(2)
	head := evs(rq(0, 1, View), gr(0, 1, View), snap(0, 2, only(View), Unknown), dn(100, 1, 10))
	clean(t, "counts match", cat(head, evs(snap(100, 2, nil, Unknown))), p)
	breaks(t, "place lost", cat(head, evs(snap(100, 2, only(View), Unknown))), p, RuleSnapshot)
	breaks(t, "state differs", cat(head, evs(snap(100, 2, nil, Constrained))), p, RuleSnapshot)
}

func TestRuleTrace(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	breaks(t, "time goes back", evs(rq(1000, 1, Interactive), gr(500, 1, Interactive)), p, RuleTrace)
	breaks(
		t,
		"done without grant",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 2, View), dn(100, 2, 10)),
		p,
		RuleTrace,
	)
	breaks(
		t,
		"id used twice",
		evs(rq(0, 1, Interactive), gr(0, 1, Interactive), rq(0, 1, View), dn(100, 1, 10)),
		p,
		RuleTrace,
	)
}

func TestOffSwitchesRule(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	p.Off = off(RuleTurns)
	tr := evs(
		rq(0, 1, Interactive),
		gr(0, 1, Interactive),
		rq(100, 2, Interactive),
		rq(100, 3, Health),
		rq(100, 4, Interactive),
		dn(
			1000,
			1,
			100,
		),
		gr(1000, 2, Interactive),
		dn(2000, 2, 100),
		gr(2000, 4, Interactive),
		dn(3000, 4, 100),
		gr(3000, 3, Health),
		dn(4000, 3, 100),
	)
	clean(t, "rule switched off", tr, p)
}

func TestEveryRuleHasSection(t *testing.T) {
	t.Parallel()
	seen := make(map[Rule]bool)
	for _, r := range Rules() {
		if seen[r] || r.Section() == "?" || r.Section() == "" {
			t.Errorf("rule %s listed twice or without section", r)
		}
		seen[r] = true
	}
}

// Open decision 1: a budget may pause Bulk; paused time does not count against its share.
func TestShareSkipsPausedTime(t *testing.T) {
	t.Parallel()
	p := ProposedParams(1)
	views := func(withBudget bool) []Event {
		var tr []Event
		if withBudget {
			tr = append(tr, budget(pausedBulk(20*time.Second)))
		}
		tr = append(tr, rq(0, 1, View), gr(0, 1, View), rq(0, 100, Bulk))
		for id := ID(2); id <= 30; id++ {
			tr = append(tr, rq(0, id, View))
		}
		for id := ID(1); id < 30; id++ {
			at := 500 * int(id)
			tr = append(tr, dn(at, id, 10000), gr(at, id+1, View))
		}
		return append(tr, dn(15000, 30, 10000))
	}
	clean(t, "Bulk paused by the budget", append(views(true), gr(20000, 100, Bulk), dn(21000, 100, 10)), p)
	breaks(
		t,
		"Bulk starved without a budget",
		append(views(false), gr(15000, 100, Bulk), dn(16000, 100, 10)),
		p,
		RuleShare,
	)
}

// Two events never share an instant in a workload, and the same-instant workload is the same as before.
func TestWorkloadEventsHaveTheirOwnTime(t *testing.T) {
	t.Parallel()
	for seed := uint64(1); seed <= 50; seed++ {
		ev := Workload(seed)
		same := WorkloadSameInstant(seed)
		if len(ev) != len(same) {
			t.Fatalf("seed %d: %d events against %d", seed, len(ev), len(same))
		}
		for i := range ev {
			if i > 0 && ev[i].At <= ev[i-1].At {
				t.Fatalf("seed %d: event %d at %v is not after the one before, at %v", seed, i, ev[i].At, ev[i-1].At)
			}
			if d := ev[i].At - same[i].At; d <= 0 && i == 0 || d < 0 {
				t.Fatalf("seed %d: event %d moved by %v", seed, i, d)
			}
			if ev[i].Kind != same[i].Kind || ev[i].ID != same[i].ID {
				t.Fatalf("seed %d: event %d differs in more than its time", seed, i)
			}
		}
	}
}
