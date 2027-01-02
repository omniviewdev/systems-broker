package linkschedtest

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// Check judges a trace against the contract with the numbers and choices in p,
// and returns every violation it finds, ordered by time. The judge knows the
// contract, not the scheduler: it rebuilds what must hold from the input
// events and compares the output events with it. Events of one time are taken
// in the order of the slice; "at once" means by the end of that time plus
// Params.Slack.
func Check(
	trace []Event,
	p Params, //nolint:gocritic // the signature is the judge's contract with its callers
) []Violation {
	if p.Places == nil {
		return []Violation{{Rule: RuleTrace, Section: RuleTrace.Section(), Msg: "Params.Places is nil"}}
	}
	j := &judge{
		p:       p,
		callers: map[ID]*caller{},
		works:   map[ID]*work{},
		groups:  map[string]*group{},
		views:   map[string]*view{},
		res:     map[string]*resVis{},
		joins:   map[string]*work{},
	}
	j.run(trace)
	slices.SortStableFunc(j.out, func(a, b Violation) int {
		switch {
		case a.At < b.At:
			return -1
		case a.At > b.At:
			return 1
		}
		return 0
	})
	return j.out
}

type endReason uint8

const (
	endNone endReason = iota
	endDone
	endFail
)

// caller is one request: an Acquire, or one caller of Do.
type caller struct {
	id       ID
	ev       Event
	reqAt    time.Duration
	seq      int
	work     *work // its own work, or the joined work
	raised   Class
	invalid  bool
	canceled bool
	ended    endReason
	// expectJoin is the live work that this caller must join.
	expectJoin *work
}

type wstate uint8

const (
	wWaiting wstate = iota
	wRunning
	wEnded
)

// work is one piece of work: what holds a place once granted.
type work struct {
	id      ID
	g       *group
	key     string
	jk      string // group and join string, or empty
	owner   *caller
	members []*caller // callers that still wait for it
	state   wstate
	reqAt   time.Duration
	seq     int
	grantAt time.Duration
	endAt   time.Duration // when it ended or freed its place
	class   Class         // while running
	// startClass is the class the work was granted in: a raise of work that runs does not give back the
	// place that it took from the keys of that class.
	startClass Class
	nested     bool
	yielded    bool   // a transfer that gave its place back between two chunks: no place held, a waiter again
	yw         *work  // while yielded: the waiter that stands for it
	origin     *work  // for that waiter: the transfer
	virtual    bool   // the waiter of a transfer: it has no request of its own
	nused      int    // calls that nested work booked under this work
	segs       []span // the stretches in which it held a place without asking for a chunk
	segFrom    time.Duration
	segOpen    bool
	yields     int  // how often it gave its place back
	needsPace  bool // it gave its place back with no work of a higher class waiting: it must sleep
	yieldNote  string
	regrantAt  time.Duration
	parent     *work
	// provisional: the caller had to join other work; until the end of the
	// instant this work is not counted, so that one violation is reported once.
	provisional  bool
	freed        bool          // its place was freed by a cancel while it runs
	maybeHeld    bool          // joined work cancelled while it runs: the place may still be held
	fastWait     time.Duration // how long it waited while the link was fast and a place was free for its class
	fastSaid     bool          // the wait was reported
	conserving   bool          // a work-conserving obligation exists for it
	heldLong     bool          // reported by GrantHeldLong
	chunk        *chunkAsk
	est          int64  // what it booked to its key so far: the estimate, and the chunks beyond it
	estCap       int64  // the estimate as booked, capped
	chunkBytes   int64  // bytes of the chunks granted
	heldOverGen  int    // the budget (g.budgetGen) of places alone, set while more work ran than its limit allows
	aboveNote    string // what held the places when it took one above the limit, for the reports
	aboveGen     int    // the budget (g.budgetGen) under which it took a place above the limit of places; 0: none
	ranSet       int    // the budget (by g.budgetGen) that was set while it was granted and not done; 0: none
	ck           backlogKey
	chunkAtRaise int64   // the bytes of its chunks when it was raised: they stay booked in the class of the grant
	qClass       Class   // the class it was queued in at the last refresh
	queued       keyWait // when it was queued in that class, also after a yield or a move of class
}

// backlogKey names the waiting work of one key in one class.
type backlogKey struct {
	class Class
	key   string
}

type chunkAsk struct {
	at     time.Duration
	bytes  int64
	yields int // how often the work had given its place back when it asked
}

type piece struct {
	start, end time.Duration
	class      Class
	startClass Class  // the class the piece was granted in
	segs       []span // the stretches in which it held a place without asking for a chunk
	key        string
	cost       int64
	exempt     int64 // bytes of a chunk that are not paced: the first bytes of a transfer while no throughput is measured
	bytes      int64 // the bytes alone, without the fixed cost of a call: what the piece took of the link
	// unit names the transfer and the stretch between two of its grants: its chunks at one instant, and the rest of
	// its cost, are one piece of work for the accounting that runs behind by one piece. Zero for other pieces.
	unit unitKey
}

// unitKey names a transfer and the stretch between two of its grants.
type unitKey struct {
	id ID
	n  int
}

type chunkRec struct {
	at    time.Duration
	seq   int // the place in the trace, for chunks of the instant that a budget was set
	class Class
	bytes int64
}

type span struct{ from, to time.Duration }

type spans struct {
	open bool
	from time.Duration
	list []span
}

func (s *spans) mark(on bool, at time.Duration) {
	switch {
	case on && !s.open:
		s.open, s.from = true, at
	case !on && s.open:
		s.open = false
		s.list = append(s.list, span{s.from, at})
	}
}

type group struct {
	name      string
	base      int
	active    []*work
	reported  State
	hasState  bool
	snapPlace int  // places from the last snapshot in Constrained; 0 unknown
	unlowered bool // the places of Normal in Constrained were reported once already
	budget    Budget
	hasBudget bool
	budgetAt  time.Duration
	budgetSeq int
	pieces    []piece
	chunks    []chunkRec
	ihLast    Class
	ihRun     int
	frontRun  int
	// Fairness between keys, start-time fair queuing (Clarified 2027-01): the counter of each key and class,
	// the level of each class, and the keys that wait now, with the time that their wait began.
	counter   map[backlogKey]int64
	setNote   string                  // what the judge saw when the budget that holds was set, for the reports
	budgetGen int                     // counts the budgets that were set: work that ran at one is not work that ran at the next
	lastCost  map[backlogKey]int64    // the cost of the last piece of a key that finished: the margin of the key fairness
	notes     map[backlogKey][]string // the last bookings to the counter of each key, for the reports
	releases  []release               // the places that were freed
	// The work of a class has waited since its queue filled or since the class last got a place, whichever is later
	// (Clarified 2027-01).
	since   [Bulk + 1]time.Duration
	sinceOn [Bulk + 1]bool
	// The same for work whose class is sure: work of an open class (a view that may still hold it) may be in the
	// queue of a class from the start, or only from the moment that it is certain to be in it.
	sinceSure   [Bulk + 1]time.Duration
	sinceSureOn [Bulk + 1]bool
	levelLog    [Bulk + 1][]string        // the last changes of the level of each class, for the reports
	sinceLog    []string                  // the last changes of since, for the reports
	grantedAs   [Bulk + 1][]time.Duration // the times at which work was granted, by the class it was granted in
	level       [Bulk + 1]int64
	wasBusy     [Bulk + 1]bool // the classes that had work waiting or running
	waiting     map[backlogKey]keyWait
	seenKeys    map[backlogKey]struct{}
	backlog     [Bulk + 1]spans
	paused      [Bulk + 1]spans
	lm          linkModel
	pm          placeModel
	overBytes   int64         // the bytes that the budget that holds did not let go, since it was set
	overNotes   []string      // the last bookings of OverBudget, for the reports
	budgetEnd   time.Duration // when the last budget that held ended or will end
}

type view struct {
	name    string
	res     []string
	front   bool
	expires time.Duration
}

type resVis struct {
	count, front int
	seen         bool
	hiddenAt     time.Duration
	hiddenSeq    int
}

type obligation struct {
	deadline time.Duration
	rule     Rule
	id       ID
	group    string
	msg      string
	ok       func() bool
}

type judge struct {
	p        Params
	out      []Violation
	now      time.Duration
	seq      int
	closed   bool
	callers  map[ID]*caller
	works    map[ID]*work
	groups   map[string]*group
	gorder   []*group
	views    map[string]*view
	res      map[string]*resVis
	joins    map[string]*work
	obls     []*obligation
	instants []time.Duration
}

func (j *judge) violatef(r Rule, id ID, g string, format string, args ...any) {
	if j.p.Off[r] {
		return
	}
	j.out = append(
		j.out,
		Violation{
			Rule:     r,
			Severity: r.Severity(),
			Section:  r.Section(),
			At:       j.now,
			ID:       id,
			Group:    g,
			Msg:      fmt.Sprintf(format, args...),
		},
	)
}

// softf is violatef for a finding of a rule whose finding is soft: it costs at most one chunk.
func (j *judge) softf(r Rule, id ID, g string, format string, args ...any) {
	n := len(j.out)
	j.violatef(r, id, g, format, args...)
	if len(j.out) > n {
		j.out[n].Severity = Soft
	}
}

func (j *judge) oblige(r Rule, id ID, g string, msg string, ok func() bool) {
	if j.p.Off[r] {
		return
	}
	j.obls = append(j.obls, &obligation{deadline: j.now + j.p.Slack, rule: r, id: id, group: g, msg: msg, ok: ok})
}

func (j *judge) obligeAt(d time.Duration, r Rule, id ID, g string, msg string, ok func() bool) {
	if j.p.Off[r] {
		return
	}
	j.obls = append(j.obls, &obligation{deadline: d, rule: r, id: id, group: g, msg: msg, ok: ok})
}

func (j *judge) run(trace []Event) {
	started := false
	for i := range trace {
		e := &trace[i]
		at := e.At
		if at < j.now {
			j.violatef(RuleTrace, e.ID, e.Group, "event %v goes back in time from %v", e.Kind, j.now)
			at = j.now
		}
		if !started || at > j.now {
			if started {
				j.accrueFast(at - j.now)
				j.endInstant(at)
			}
			j.expireViews(at)
			j.now = at
			j.instants = append(j.instants, at)
			started = true
		}
		j.seq++
		j.event(e)
		j.refreshClasses()
	}
	if started {
		j.endInstant(j.now + 1)
	}
	j.finishShares()
}

func (j *judge) group(name string) *group {
	g := j.groups[name]
	if g == nil {
		g = &group{
			name:     name,
			base:     max(j.p.Places(name), 1),
			counter:  map[backlogKey]int64{},
			lastCost: map[backlogKey]int64{},
			notes:    map[backlogKey][]string{},
			waiting:  map[backlogKey]keyWait{},
			seenKeys: map[backlogKey]struct{}{},
		}
		j.groups[name] = g
		j.gorder = append(j.gorder, g)
	}
	return g
}

func (j *judge) event(e *Event) {
	switch e.Kind {
	case EvRequest:
		j.request(e)
	case EvGrant:
		j.grant(e)
	case EvJoin:
		j.join(e)
	case EvFail:
		j.fail(e)
	case EvDone:
		j.done(e)
	case EvRaise:
		j.raise(e)
	case EvCancel:
		j.cancel(e)
	case EvChunk:
		j.chunk(e)
	case EvChunkGrant:
		j.chunkGrant(e)
	case EvViewSet:
		j.viewSet(e)
	case EvViewClose:
		j.viewClose(e)
	case EvSample:
		j.sample(e)
	case EvBudget:
		j.setBudget(e)
	case EvState:
		j.state(e)
	case EvHeldLong:
		j.heldLong(e)
	case EvSnapshot:
		j.snapshot(e)
	case EvYield:
		j.yield(e)
	case EvRegrant:
		j.regrant(e)
	case EvPace:
		j.pace(e)
	case EvAsk:
		j.ask(e)
	case EvClose:
		j.close()
	default:
		j.violatef(RuleTrace, e.ID, e.Group, "unknown event kind %v", e.Kind)
	}
}

// endInstant closes the current time before the trace moves on to next.
func (j *judge) endInstant(next time.Duration) {
	for _, g := range j.gorder {
		if !j.closed {
			j.checkConserving(g)
			// A budget that runs out before the next event frees its places then.
			if until := g.budget.Until; j.budgetActive(g) && until < next {
				saved := j.now
				j.now = until
				j.checkConserving(g)
				j.now = saved
			}
		}
		j.trackBacklog(g)
	}
	keep := j.obls[:0]
	saved := j.now
	for _, o := range j.obls {
		// Nothing happens before next, so the state at the deadline is the
		// state now, except for what depends on time alone, such as a budget
		// that runs out.
		if o.deadline < next {
			j.now = max(saved, o.deadline)
		}
		ok := o.ok()
		j.now = saved
		switch {
		case ok:
		case o.deadline < next:
			j.out = append(
				j.out,
				Violation{
					Rule:     o.rule,
					Severity: o.rule.Severity(),
					Section:  o.rule.Section(),
					At:       o.deadline,
					ID:       o.id,
					Group:    o.group,
					Msg:      o.msg,
				},
			)
		default:
			keep = append(keep, o)
		}
	}
	clear(j.obls[len(keep):])
	j.obls = keep
	for _, g := range j.gorder {
		act := g.active[:0]
		for _, w := range g.active {
			w.provisional = false
			if w.state != wEnded {
				act = append(act, w)
			}
		}
		clear(g.active[len(act):])
		g.active = act
	}
}

// ---- requests and their life ----

func (j *judge) request(e *Event) {
	if e.ID == 0 || j.callers[e.ID] != nil {
		j.violatef(RuleTrace, e.ID, e.Group, "request id is zero or used twice")
		return
	}
	c := &caller{id: e.ID, ev: *e, reqAt: j.now, seq: j.seq}
	j.callers[e.ID] = c
	if !e.Class.valid() || e.Group == "" {
		c.invalid = true
		j.oblige(
			RuleInvalid,
			c.id,
			e.Group,
			"a request with the zero class or an empty group was not refused with ErrInvalidRequest at once",
			func() bool { return c.ended != endNone },
		)
		return
	}
	if j.closed {
		j.oblige(
			RuleClose,
			c.id,
			e.Group,
			"a request after Close did not end with ErrClosed at once",
			func() bool { return c.ended != endNone },
		)
		return
	}
	g := j.group(e.Group)
	w := &work{id: e.ID, g: g, key: e.Key, owner: c, members: []*caller{c}, reqAt: j.now, seq: j.seq}
	c.work = w
	j.works[e.ID] = w
	if e.Parent != 0 {
		if pc := j.callers[e.Parent]; pc != nil && pc.work != nil && pc.work.g == g && pc.work.state == wRunning &&
			!pc.work.freed {
			// Work nested in nested work runs under, and counts for, the grant that holds the place.
			root := pc.work
			if root.nested {
				root = root.parent
			}
			w.nested, w.parent = true, root
			g.active = append(g.active, w)
			j.oblige(
				RuleNested,
				c.id,
				g.name,
				"work under a context that holds a grant of the same group waited instead of running at once",
				func() bool { return w.state != wWaiting },
			)
			return
		}
	}
	if e.Join != "" {
		w.jk = g.name + "\x00" + e.Join
		if lw := j.joins[w.jk]; lw != nil && j.live(lw) {
			c.expectJoin = lw
			w.provisional = true
			j.oblige(
				RuleJoin,
				c.id,
				g.name,
				fmt.Sprintf(
					"a caller with the join string of live work %d did not join it: the work would be done twice",
					lw.id,
				),
				func() bool { return c.work == lw || c.ended != endNone },
			)
		} else {
			j.joins[w.jk] = w
		}
	}
	g.active = append(g.active, w)
	j.deadlineObligations(c)
}

func (j *judge) live(w *work) bool {
	return w.state != wEnded && len(w.members) > 0 && !w.maybeHeld
}

func (j *judge) deadlineObligations(c *caller) {
	e := c.ev
	limit, kind := j.waitLimit(c)
	if kind == ErrNone {
		return
	}
	j.obligeAt(
		limit+j.p.Slack,
		RuleDeadline,
		c.id,
		e.Group,
		fmt.Sprintf("a request still waited after its wait limit %v without a link-wait error", limit-c.reqAt),
		func() bool { return c.ended != endNone || c.work.state != wWaiting },
	)
}

// waitLimit returns the time at which a waiting caller must give up, and the error it gets.
func (j *judge) waitLimit(c *caller) (time.Duration, ErrKind) {
	e := c.ev
	limit, kind := time.Duration(0), ErrNone
	if e.MaxWait > 0 {
		limit, kind = c.reqAt+e.MaxWait, ErrWaitMax
	}
	if e.Deadline > 0 && (kind == ErrNone || e.Deadline < limit) {
		limit, kind = e.Deadline, ErrWaitDeadline
	}
	return limit, kind
}

func (j *judge) join(e *Event) {
	c := j.callers[e.ID]
	lw := j.works[e.To]
	if c == nil || lw == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "join of an unknown request or work %d", e.To)
		return
	}
	g := lw.g.name
	switch {
	case c.ended != endNone:
		j.violatef(RuleJoin, c.id, g, "a request joined work after it had ended")
		return
	case c.expectJoin == nil:
		j.violatef(
			RuleJoin,
			c.id,
			g,
			"a request joined work %d although no live work with its join string existed: the scheduler keeps no cache",
			e.To,
		)
		return
	case c.expectJoin != lw:
		j.violatef(
			RuleJoin,
			c.id,
			g,
			"a request joined work %d, not the live work %d with its join string",
			e.To,
			c.expectJoin.id,
		)
		return
	}
	own := c.work
	if own != lw && own.state == wWaiting {
		own.state, own.endAt = wEnded, j.now
	}
	c.work, c.expectJoin = lw, nil
	lw.members = append(lw.members, c)
	if lw.state == wRunning {
		lo, _, _ := j.callerClass(c)
		j.raiseRunning(lw, lo) // a join that brings a higher class raises the running work
	}
}

func (j *judge) grant(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "grant for an unknown or refused request")
		return
	}
	w := c.work
	g := w.g
	if !j.grantable(c, w) {
		return
	}
	if w.nested {
		j.startWork(w, w.parent.class)
		return
	}
	if j.closed {
		j.violatef(RuleClose, c.id, g.name, "a grant after Close")
	}
	gc := j.grantedClass(c, w, e.Class)
	n := j.counts(g, false)
	j.checkOrder(w, gc, n)
	j.checkTurn(w, gc)
	if r, why := j.admit(g, gc, n, false); r != "" {
		j.violatef(r, c.id, g.name, "granted as %v although %s", gc, why)
	}
	if e.Deadline != 0 && w.jk == "" {
		j.checkGrantDeadline(c, e)
	}
	j.chargeGrant(w, gc)
	j.startWork(w, gc)
	if j.p.HeldLimit > 0 {
		at := j.now + j.p.HeldLimit
		j.obligeAt(
			at+j.p.Slack,
			RuleHeldLong,
			w.id,
			g.name,
			fmt.Sprintf("a grant held for %v was not reported to the observer", j.p.HeldLimit),
			func() bool {
				return w.heldLong || (w.state == wEnded || w.freed) && w.endAt < at
			},
		)
	}
}

// grantable says whether work w of caller c may get a grant now, and reports why not.
func (j *judge) grantable(c *caller, w *work) bool {
	g := w.g
	if c.expectJoin != nil {
		j.violatef(
			RuleJoin,
			c.id,
			g.name,
			"work with the join string of live work %d got its own grant: done twice",
			c.expectJoin.id,
		)
		c.expectJoin = nil
	}
	if w.id != c.id {
		j.violatef(RuleJoin, c.id, g.name, "a caller that joined work %d got a grant of its own", w.id)
		return false
	}
	switch w.state {
	case wRunning:
		j.violatef(RuleJoin, c.id, g.name, "a second grant for the same work")
		return false
	case wEnded:
		j.violatef(RuleCancel, c.id, g.name, "a grant for work that had ended or been left by every caller")
		return false
	case wWaiting:
	}
	if len(w.members) == 0 {
		j.violatef(RuleCancel, c.id, g.name, "a grant for work that every caller had left")
	}
	return true
}

// grantedClass returns the class of a grant, taken from the event if it names a valid one, and checks it.
func (j *judge) grantedClass(c *caller, w *work, recorded Class) Class {
	lo, hi, shi := j.workClass(w)
	name := w.g.name
	switch {
	case recorded == 0:
		return lo // not recorded, for example the shared work of Do
	case !recorded.valid():
		j.violatef(RuleClass, c.id, name, "grant with invalid class %v", recorded)
		return lo
	case recorded < lo || recorded > hi:
		j.violatef(
			RuleClass,
			c.id,
			name,
			"granted as %v, but the contract gives %v..%v (raise, join or visibility)",
			recorded,
			lo,
			hi,
		)
	case recorded > shi:
		j.violatef(
			RuleFlap,
			c.id,
			name,
			"granted as %v although its resource left the views less than %v ago",
			recorded,
			j.p.LowerDelay,
		)
	}
	return recorded
}

// checkGrantDeadline checks the deadline of the context of a grant: the time limit of the work begins when it starts.
func (j *judge) checkGrantDeadline(c *caller, e *Event) {
	want := NoDeadline
	if c.ev.RunTimeout > 0 {
		want = j.now + c.ev.RunTimeout
	}
	if d := c.ev.Deadline; d > 0 && (want == NoDeadline || d < want) {
		want = d
	}
	diff := e.Deadline - want
	if (want == NoDeadline) != (e.Deadline == NoDeadline) || diff > j.p.Slack || diff < -j.p.Slack {
		j.violatef(
			RuleDeadline,
			c.id,
			c.work.g.name,
			"the grant's context has deadline %v, want %v: the time limit begins when the work starts",
			e.Deadline,
			want,
		)
	}
}

func (j *judge) startWork(w *work, c Class) {
	w.state, w.grantAt, w.class, w.startClass, w.provisional = wRunning, j.now, c, c, false
	w.g.grantedAs[c] = append(w.g.grantedAs[c], j.now)
	if g := w.g; !w.nested && j.budgetActive(g) && g.budget.Total.Places > 0 &&
		j.counts(g, false).total > g.budget.Total.Places {
		w.aboveGen = g.budgetGen // it takes a place that the limit of the budget did not give
		w.aboveNote = j.heldNote(g, w)
	}
	if !w.nested { // nested work holds no place: it is no place that the class got
		w.g.since[c], w.g.sinceSure[c] = j.now, j.now
		w.g.sinceNotef("%v: %v granted to id %d (as %v)", j.now, c, w.id, c)
	}
	j.openSeg(w)
}

// openSeg and closeSeg keep the stretches in which work holds a place without asking for a chunk: it cannot
// be interrupted in them (section 5).
func (j *judge) openSeg(w *work) {
	w.segFrom, w.segOpen = j.now, true
}

func (j *judge) closeSeg(w *work) {
	if w.segOpen {
		w.segs = append(w.segs, span{w.segFrom, j.now})
		w.segOpen = false
	}
}

func (j *judge) fail(e *Event) {
	c := j.callers[e.ID]
	if c == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "error for an unknown request")
		return
	}
	g := e.Group
	if c.work != nil {
		g = c.work.g.name
	}
	if c.ended != endNone {
		j.violatef(RuleTrace, c.id, g, "a second end of the same request")
		return
	}
	waiting := c.work != nil && c.work.state == wWaiting
	switch {
	case c.invalid:
		if e.Err != ErrInvalid {
			j.violatef(RuleInvalid, c.id, g, "an invalid request ended with %v, want ErrInvalidRequest", e.Err)
		}
	case e.Err == ErrInvalid:
		j.violatef(RuleInvalid, c.id, g, "a valid request was refused as invalid")
	case e.Err == ErrClosed:
		if !j.closed {
			j.violatef(RuleClose, c.id, g, "ErrClosed before Close")
		}
	case e.Err == ErrCanceled:
		if !c.canceled {
			j.violatef(RuleCancel, c.id, g, "ended as cancelled without a cancel")
		}
	case e.Err == ErrWaitMax || e.Err == ErrWaitDeadline:
		j.checkWaitError(c, e, waiting, g)
	default:
		j.violatef(RuleTrace, c.id, g, "a request ended with %v", e.Err)
	}
	c.ended = endFail
	if c.work != nil {
		j.leave(c)
	}
}

func (j *judge) checkWaitError(c *caller, e *Event, waiting bool, g string) {
	if !waiting {
		j.violatef(RuleDeadline, c.id, g, "a link-wait error for work that runs: a false failure")
		return
	}
	limit, kind := j.waitLimit(c)
	switch {
	case kind == ErrNone:
		j.violatef(RuleDeadline, c.id, g, "a link-wait error without MaxWait or deadline")
	case j.now+j.p.Slack < limit:
		j.violatef(RuleDeadline, c.id, g, "a link-wait error %v before the limit", limit-j.now)
	case e.Err != kind && (c.ev.MaxWait <= 0 || c.ev.Deadline != c.reqAt+c.ev.MaxWait):
		j.violatef(
			RuleDeadline,
			c.id,
			g,
			"ended with %v, want %v: the earlier of MaxWait and the deadline decides",
			e.Err,
			kind,
		)
	}
	if d := e.Waited - (j.now - c.reqAt); d > j.p.Slack || d < -j.p.Slack {
		j.violatef(RuleDeadline, c.id, g, "WaitError.Waited is %v, it waited %v", e.Waited, j.now-c.reqAt)
	}
}

// leave removes a caller from its work. Work that every caller left ends if it waits.
func (j *judge) leave(c *caller) {
	w := c.work
	w.members = slices.DeleteFunc(w.members, func(x *caller) bool { return x == c })
	if len(w.members) > 0 {
		return
	}
	switch {
	case w.state == wWaiting:
		w.state, w.endAt = wEnded, j.now
	case w.state == wRunning && w.jk != "" && !w.maybeHeld:
		// Do cancels the shared work; work that cannot be interrupted runs to its end.
		w.maybeHeld = true
		w.endAt = j.now
	}
}

func (j *judge) done(e *Event) {
	w := j.works[e.ID]
	if w == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "Done for an unknown request")
		return
	}
	switch w.state {
	case wWaiting:
		j.violatef(RuleTrace, e.ID, w.g.name, "Done for work without a grant")
		return
	case wEnded:
		return // calls after the first are ignored
	case wRunning:
	}
	holds := !w.nested && !w.freed && !w.yielded // the place of the work is free at its Done
	if w.yielded {
		j.endYield(w, false) // Done while the transfer waits for a place: it needs none any more
	}
	j.closeSeg(w)
	cost := j.p.cost(e.Usage)
	if w.jk != "" && w.nused > 0 && j.p.Cost == nil {
		// Do books no call of its own when nested work booked calls: those are its cost.
		cost = max(cost-j.p.CallCost, 0)
	}
	if w.nested {
		w.parent.nused++
	}
	cls, key, g := w.class, w.key, w.g
	if w.nested {
		cls, key = j.effClass(w), w.parent.key
	}
	bytes := max(e.Usage.BytesSent, 0) + max(e.Usage.BytesReceived, 0)
	if cls != Bulk { // the class it ends in, the parent's for nested work: a Bulk call raised to Health counts
		j.noteCall(g, bytes)
	} else { // every finished call is a look at the places; the average is of the calls that are not Bulk
		j.refreshPlaces(g)
	}
	j.bookOver(w, max(bytes-w.chunkBytes, 0))
	started := w.startClass
	if w.nested {
		started = w.parent.startClass
	}
	j.bookDone(w, cost, key)
	g.pieces = append(
		g.pieces,
		piece{
			start:      w.grantAt,
			end:        j.now,
			class:      cls,
			startClass: started,
			segs:       w.segs,
			key:        key,
			cost:       max(cost-w.chunkBytes, 0), // the chunks counted when they were granted
			bytes:      max(bytes-w.chunkBytes, 0),
			unit:       w.unit(),
		},
	)
	j.grantEnds(w, holds) // after the cost of the piece is in the window: the place goes on with it counted
	if !w.freed && !w.maybeHeld {
		w.endAt = j.now
	}
	w.state = wEnded
	for _, c := range w.members {
		if c.ended == endNone {
			c.ended = endDone
		}
	}
	w.members = nil
	if w.jk != "" && j.joins[w.jk] == w {
		delete(j.joins, w.jk)
	}
}

func (j *judge) raise(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "raise of an unknown request")
		return
	}
	if c.ended != endNone || !e.Class.valid() {
		return
	}
	if c.raised == 0 || e.Class < c.raised {
		c.raised = e.Class
	}
	if w := c.work; w.state == wRunning {
		j.raiseRunning(w, e.Class)
	}
}

// raiseRunning raises running work to class to, if that is higher than its class: the rest of its estimate moves to
// the key in the new class. A raise by Raise and a raise by a join are the same.
func (j *judge) raiseRunning(w *work, to Class) {
	if to >= w.class {
		return
	}
	j.moveEstimate(w, to)
	w.class = to
	if w.yielded && w.yw != nil { // it waits in the queue of the higher class now
		vc := w.yw.members[0]
		vc.ev.Class, vc.raised = to, 0
	}
}

func (j *judge) cancel(e *Event) {
	c := j.callers[e.ID]
	if c == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "cancel of an unknown request")
		return
	}
	if c.ended != endNone || c.canceled || c.work == nil {
		c.canceled = true
		return
	}
	c.canceled = true
	w := c.work
	if w.state == wWaiting || w.jk != "" {
		j.oblige(
			RuleCancel,
			c.id,
			w.g.name,
			"a caller that cancelled did not get its context's error at once",
			func() bool { return c.ended != endNone },
		)
		j.leave(c)
		return
	}
	if w.yielded {
		j.endYield(w, false) // the wait for a place ends with the error of the context
	}
	j.closeSeg(w)
	if w.state == wRunning && !w.nested && !w.freed {
		if !w.yielded {
			g := w.g
			j.release(g, w)
		}
		w.freed, w.endAt = true, j.now // a cancel frees the place at once
	}
}

func (j *judge) close() {
	if j.closed {
		return
	}
	j.closed = true
	for _, g := range j.gorder {
		for _, w := range slices.Clone(g.active) {
			if w.yielded { // Wait returns ErrClosed; the transfer holds no place and gets none
				j.endYield(w, false)
				continue
			}
			if w.state != wWaiting || w.nested || w.virtual {
				continue
			}
			for _, c := range w.members {
				j.oblige(
					RuleClose,
					c.id,
					g.name,
					"a waiting request did not end with ErrClosed at Close",
					func() bool { return c.ended != endNone },
				)
			}
		}
	}
}

// ---- classes and visibility ----

// callerClass returns the class interval of a caller: lo..hi is what the
// contract allows; strictHi is the lowest class once a view that flaps is
// taken into account.
func (j *judge) callerClass(c *caller) (Class, Class, Class) {
	base := c.ev.Class
	lo, hi, strictHi := base, base, base
	if (base == View || base == Background) && len(c.ev.Resources) > 0 {
		vis, grace, saw := j.visibility(c)
		switch {
		case vis:
			lo, hi, strictHi = View, View, View
		case grace:
			lo, hi, strictHi = View, Background, Background
			if saw {
				strictHi = View
			}
		default:
			lo, hi, strictHi = Background, Background, Background
		}
	}
	if r := c.raised; r != 0 {
		lo, hi, strictHi = min(lo, r), min(hi, r), min(strictHi, r)
	}
	return lo, hi, strictHi
}

func (j *judge) visibility(c *caller) (bool, bool, bool) {
	grace, saw := false, false
	for _, r := range c.ev.Resources {
		rv := j.res[r]
		if rv == nil || !rv.seen {
			continue
		}
		if rv.count > 0 {
			return true, false, false
		}
		if j.p.LowerDelay > 0 && j.now-rv.hiddenAt < j.p.LowerDelay {
			grace = true
			if rv.hiddenSeq > c.seq {
				saw = true
			}
		}
	}
	return false, grace, saw
}

func (j *judge) front(w *work) bool {
	for _, c := range w.members {
		for _, r := range c.ev.Resources {
			if rv := j.res[r]; rv != nil && rv.front > 0 {
				return true
			}
		}
	}
	return false
}

// workClass is the class interval of work: the highest class of the callers that still wait for it.
func (j *judge) workClass(w *work) (Class, Class, Class) {
	ms := w.members
	if len(ms) == 0 {
		ms = []*caller{w.owner}
	}
	lo, hi, strictHi := Bulk, Bulk, Bulk
	for _, c := range ms {
		l, h, s := j.callerClass(c)
		lo, hi, strictHi = min(lo, l), min(hi, h), min(strictHi, s)
	}
	return lo, hi, strictHi
}

// ---- places, budgets and the floor ----

type counts struct {
	total, lower int
	per          [Bulk + 1]int
}

// counts returns the places held in g. With maybe, places that may still be
// held (joined work cancelled while it runs) count too.
func (j *judge) counts(g *group, maybe bool) counts {
	var n counts
	for _, w := range g.active {
		if w.state != wRunning || w.nested || w.freed || w.yielded || (w.maybeHeld && !maybe) {
			continue
		}
		n.total++
		n.per[w.class]++
		if w.class.tier() > 0 {
			n.lower++
		}
	}
	return n
}

type capacity struct {
	hi, lo  int // places by the link state: an upper bound, and a bound known to be free
	budget  *Budget
	floorOn bool
}

func (j *judge) link(g *group) LinkState {
	if !g.hasState {
		return Unknown
	}
	return g.reported.Link
}

func (j *judge) fastState(g *group) bool {
	st := j.link(g)
	return st == Normal || (st == Unknown && j.p.UnknownAsNormal)
}

func (j *judge) capacity(g *group) capacity {
	cp := capacity{hi: g.base, lo: g.base}
	if j.link(g) == Constrained {
		cp.floorOn = true
		// The places follow what the link carries (places.go); the judge knows the number.
		cp.hi, cp.lo = g.base, g.base
		if v := j.placesNow(g); v > 0 {
			cp.hi, cp.lo = v, v
		}
	}
	if j.budgetActive(g) {
		cp.budget = &g.budget
		cp.floorOn = true
	}
	return cp
}

func (j *judge) budgetActive(g *group) bool {
	return g.hasBudget && j.now < g.budget.Until
}

// admit says whether work of class c may take a place in g with n places
// held. It returns the rule that forbids it and why, or "".
func (j *judge) admit(g *group, c Class, n counts, lo bool) (Rule, string) {
	cp := j.capacity(g)
	limit := cp.hi
	if lo {
		limit = cp.lo
	}
	if c.tier() == 0 {
		// The budget never takes the floor of Interactive and Health.
		if n.total >= limit {
			return RulePlaces, fmt.Sprintf("all %d places were held%s", limit, j.placesNote(g))
		}
		return "", ""
	}
	if r, why := j.admitBulk(g, c, n, lo, limit); r != "" {
		return r, why
	}
	if b := cp.budget; b != nil {
		if b.Total.Paused || b.PerClass[c].Paused {
			return RuleBudget, fmt.Sprintf("the budget paused %v", c)
		}
		if pc := b.PerClass[c].Places; pc > 0 && n.per[c] >= pc {
			return RuleBudget, fmt.Sprintf("the budget allows %v %d places", c, pc)
		}
		if b.Total.Places > 0 && b.Total.Places < limit {
			limit = b.Total.Places
		}
	}
	if n.total >= limit {
		return RulePlaces, fmt.Sprintf("all %d places were held%s", limit, j.placesNote(g))
	}
	if cp.floorOn && j.p.Floor > 0 && limit >= 2 && n.lower >= limit-min(j.p.Floor, limit-1) {
		return RulePlaces, "the last place is the floor of Interactive and Health"
	}
	return "", ""
}

// budgetBlocks says whether only the budget keeps class c out.
func (j *judge) budgetBlocks(g *group, c Class, n counts) bool {
	if c.tier() == 0 || !j.budgetActive(g) {
		return false
	}
	b := &g.budget
	if b.Total.Paused || b.PerClass[c].Paused {
		return true
	}
	pc := b.PerClass[c].Places
	return pc > 0 && n.per[c] >= pc
}

func (j *judge) waitingBefore(v, w *work) bool {
	return v != w && v.state == wWaiting && !v.nested && !v.provisional && len(v.members) > 0 &&
		(v.reqAt < j.now || v.seq < w.seq)
}

// ---- order and fairness ----

func (j *judge) checkOrder(w *work, gc Class, n counts) {
	g := w.g
	otherIH := Class(0)
	switch gc {
	case Interactive:
		otherIH = Health
	case Health:
		otherIH = Interactive
	case View, Background, Bulk: // only these two classes take turns
	}
	ihWaits, frontWaits := false, false
	reported := false
	for _, v := range g.active {
		if !j.waitingBefore(v, w) {
			continue
		}
		vlo, vhi, _ := j.workClass(v)
		if !reported && j.mustGoBefore(g, gc, vlo, vhi, n) && !j.shareFirstOver(g, gc, vlo, vhi, n) {
			j.violatef(
				RuleOrder,
				w.id,
				g.name,
				"granted as %v while %d of class %v waited since %v (%s)",
				gc,
				v.id,
				vhi,
				v.reqAt,
				j.orderNote(g, gc, v),
			)
			reported = true
		}
		if otherIH != 0 && vlo == otherIH && vhi == otherIH {
			ihWaits = true
		}
		if gc == View && vlo == View && vhi == View && j.front(v) {
			frontWaits = true
		}
	}
	if otherIH != 0 {
		j.checkTurns(w, gc, otherIH, ihWaits)
	}
	if gc == View {
		j.checkFront(w, frontWaits)
	}
}

// checkTurns counts the grants that Interactive or Health got in a row while the other class waited.
func (j *judge) checkTurns(w *work, gc, otherIH Class, ihWaits bool) {
	g := w.g
	if g.ihLast != gc {
		g.ihLast, g.ihRun = gc, 0
	}
	if ihWaits {
		g.ihRun++
	} else {
		g.ihRun = 0
	}
	if j.p.IHMaxRun > 0 && g.ihRun > j.p.IHMaxRun {
		j.violatef(RuleTurns, w.id, g.name, "%d grants of %v in a row while %v waited", g.ihRun, gc, otherIH)
	}
}

// checkFront counts the View grants in a row that went outside the front view
// while work of the front view waited. The front view goes first by weight, not
// absolutely (section 7); fairness between keys by cost (section 5) is
// decided as well, so a run is allowed to be longer while the key of the
// granted work is behind the key of every waiting front piece in cost.
func (j *judge) checkFront(w *work, frontWaits bool) {
	g := w.g
	if j.front(w) || !frontWaits {
		g.frontRun = 0
		return
	}
	g.frontRun++
	if j.p.FrontMaxRun > 0 && g.frontRun > j.p.FrontMaxRun && !j.lowestOverall(w) {
		j.violatef(
			RuleFront,
			w.id,
			g.name,
			"%d View grants in a row outside the front view while front work waited",
			g.frontRun,
		)
	}
}

// shareException says whether class c is below its minimum share now, so that its work may go first.
func (j *judge) shareException(g *group, c Class) bool {
	return j.belowShare(g, c, float64(j.p.CallCost))
}

// belowShare says whether class c is below its minimum share by more than margin bytes.
func (j *judge) belowShare(g *group, c Class, margin float64) bool {
	share := j.p.MinShare[c]
	if share <= 0 || j.p.ShareWindow <= 0 {
		return false
	}
	cc, tot, _, _ := j.costIn(g, c, j.now-j.p.ShareWindow, j.now)
	// The scheduler counts pieces that run into the window by their share of it, and may differ from the
	// judge by the edge of the window: a margin of one call.
	if tot == 0 { // no counted cost in the window: below its share only once its work has waited a whole window
		if margin < 0 { // a strict test: certain only
			return j.waitedWindowSure(g, c)
		}
		return j.waitedWindow(g, c)
	}
	return cc < share*tot+margin
}

// shareFirst says whether the share exception lets class gc go before waiting work of class vhi. When both
// Background and Bulk are below their minimum share, Background goes first (Clarified 2027-01).
// Work whose class is not sure yet (a view that flaps) does not count as Background.
func (j *judge) shareFirst(g *group, gc, vlo Class) bool {
	if !j.shareException(g, gc) {
		return false
	}
	return gc != Bulk || vlo != Background || !j.belowShare(g, Background, -float64(j.p.CallCost))
}

// shareFirstOver is shareFirst against work of class vhi that waits. A minimum share does not take the last
// place of a group, or its only place, before waiting Interactive or Health work, unless the work of the share
// has waited for a whole share window (Clarified 2027-01).
func (j *judge) shareFirstOver(g *group, gc, vlo, vhi Class, n counts) bool {
	if !j.shareFirst(g, gc, vlo) {
		return false
	}
	return j.lastPlaceFree(g, gc, vhi, n)
}

// lastPlaceFree says whether a share of class gc may take the free place before waiting work of class vhi: not
// the last or only place before Interactive or Health, unless the work of the share has waited a whole window.
func (j *judge) lastPlaceFree(g *group, gc, vhi Class, n counts) bool {
	if vhi.tier() > 0 || n.total+1 < j.capacity(g).hi {
		return true
	}
	return j.waitedWindow(g, gc)
}

// waitedWindow says whether work of class c has waited for a whole share window in g: since its queue filled or
// since the class last got a place, whichever is later (Clarified 2027-01).
func (j *judge) waitedWindow(g *group, c Class) bool {
	return g.sinceOn[c] && j.now-g.since[c] >= j.p.ShareWindow
}

// waitedWindowSure is waitedWindow for work that is certainly in the class: work of an open class does not count
// before the moment that it is certain to be in it.
func (j *judge) waitedWindowSure(g *group, c Class) bool {
	return g.sinceSureOn[c] && j.now-g.sinceSure[c] >= j.p.ShareWindow
}

// backgroundWaits says whether Background work is waiting in g.
func (j *judge) backgroundWaits(g *group) bool {
	for _, v := range g.active {
		if v.state == wWaiting && !v.nested && len(v.members) > 0 {
			if lo, hi, _ := j.workClass(v); lo <= Background && hi >= Background {
				return true
			}
		}
	}
	return false
}

// costIn returns the cost of class c and of all classes in [a, b] (for Background, all but Bulk), each
// piece spread evenly over the time it ran, the largest piece of class c in
// it, and the largest piece of the other classes.
func (j *judge) costIn(g *group, c Class, a, b time.Duration) (float64, float64, int64, int64) {
	var cc, tot float64
	var lastEnd time.Duration
	var lastOwn int64
	big := newLargest(c)
	for _, p := range g.pieces {
		if c == Background && p.class == Bulk {
			continue // Background is measured against all classes but Bulk: what Bulk takes is left over (Clarified 2027-01)
		}
		if p.class == c && p.end < a && p.end >= a-j.p.ShareWindow && p.end >= lastEnd {
			lastEnd, lastOwn = p.end, p.cost // the accounting still counted it: it runs behind by one piece
		}
		if p.end < a || p.start > b {
			continue
		}
		part := float64(p.cost)
		if d := p.end - p.start; d > 0 {
			o := min(p.end, b) - max(p.start, a)
			part = float64(p.cost) * float64(o) / float64(d)
		}
		tot += part
		if p.class == c {
			cc += part
		}
		big.add(&p)
	}
	own, other := big.result()
	return cc, tot, max(own, lastOwn), other
}

// largest finds the largest piece of work of a class and the largest of the other classes. The parts of one piece
// of work (a transfer's chunks at one instant, and the rest of its cost) are one piece.
type largest struct {
	c          Class
	own, other int64
	units      map[unitKey]int64
	class      map[unitKey]Class
}

func newLargest(c Class) *largest {
	return &largest{c: c, units: map[unitKey]int64{}, class: map[unitKey]Class{}}
}

func (l *largest) add(p *piece) {
	if p.unit.id != 0 {
		l.units[p.unit] += p.cost
		l.class[p.unit] = p.class
		return
	}
	l.note(p.class, p.cost)
}

func (l *largest) note(class Class, cost int64) {
	if class == l.c {
		l.own = max(l.own, cost)
	} else {
		l.other = max(l.other, cost)
	}
}

func (l *largest) result() (int64, int64) {
	for u, cost := range l.units {
		l.note(l.class[u], cost)
	}
	return l.own, l.other
}

func (j *judge) checkConserving(g *group) {
	n := j.counts(g, true)
	for _, v := range g.active {
		if v.state != wWaiting || v.nested || v.provisional || len(v.members) == 0 || v.conserving {
			continue
		}
		lo, _, _ := j.workClass(v)
		if r, _ := j.admit(g, lo, n, true); r != "" {
			continue
		}
		v.conserving = true
		j.oblige(
			RuleConserving,
			v.id,
			g.name,
			fmt.Sprintf("work of class %v waited while a place was free", lo),
			func() bool {
				ok := v.state != wWaiting || len(v.members) == 0 || j.closed
				if !ok {
					l, _, _ := j.workClass(v)
					r, _ := j.admit(g, l, j.counts(g, true), true)
					ok = r != ""
				}
				if ok {
					v.conserving = false
				}
				return ok
			},
		)
	}
}

func (j *judge) trackBacklog(g *group) {
	var back, queue [Bulk + 1]bool
	for _, v := range g.active {
		if v.state != wWaiting || v.nested || v.provisional || len(v.members) == 0 {
			continue
		}
		lo, hi, _ := j.workClass(v)
		for c := lo; c <= hi; c++ { // work whose class is open may be in the queue of each class that it may have
			queue[c] = true
		}
		if lo == hi {
			back[lo] = true
		}
	}
	active := j.budgetActive(g)
	g.backlog[Interactive].mark(back[Interactive], j.now)
	g.backlog[Health].mark(back[Health], j.now)
	for c := Interactive; c <= Bulk; c++ {
		if queue[c] && !g.sinceOn[c] {
			g.since[c] = j.now
			g.sinceNotef("%v: queue of %v filled", j.now, c)
		}
		if !queue[c] && g.sinceOn[c] {
			g.sinceNotef("%v: queue of %v empty", j.now, c)
		}
		g.sinceOn[c] = queue[c]
		if back[c] && !g.sinceSureOn[c] {
			g.sinceSure[c] = j.now
		}
		g.sinceSureOn[c] = back[c]
	}
	for _, c := range []Class{Background, Bulk} {
		g.backlog[c].mark(back[c], j.now)
		g.paused[c].mark(active && heldBack(&g.budget, c), j.now)
	}
}

func (j *judge) finishShares() {
	if j.p.ShareWindow <= 0 {
		return
	}
	for _, g := range j.gorder {
		for _, c := range []Class{Background, Bulk} {
			if share := j.p.MinShare[c]; share > 0 {
				j.checkShare(g, c, share)
			}
		}
	}
	if j.p.Off[RuleShare] {
		j.out = slices.DeleteFunc(j.out, func(v Violation) bool { return v.Rule == RuleShare })
	}
}

// toPercent turns a share into the number that a message shows.
const toPercent = 100

// softShare is the margin of the minimum share: a tenth of the total cost of the window.
const softShare = 0.1

func (j *judge) shareMargin() float64 {
	if j.p.exact {
		return 0
	}
	return softShare
}

// checkShare finds, in each time that work of class c waited, the first window of the share in which it got less
// than its minimum share of the cost, and reports it.
func (j *judge) checkShare(g *group, c Class, share float64) {
	win := j.p.ShareWindow
	b := g.backlog[c]
	b.mark(false, j.now)
	p := g.paused[c]
	p.mark(false, j.now)
	var floor []span
	for _, fc := range []Class{Interactive, Health} {
		f := g.backlog[fc]
		f.mark(false, j.now)
		floor = append(floor, f.list...)
	}
	for _, s := range b.list {
		for _, t := range j.instants {
			if t < s.from || t+win > s.to || overlaps(p.list, t, t+win) {
				continue
			}
			// The last or only place is kept for waiting Interactive and Health work, until the work of the
			// share has waited for a whole share window (Clarified 2027-01): no share to claim before that.
			if t < s.from+win && overlaps(floor, t, t+win) {
				continue
			}
			// A share takes a place when one is free, never one that a transfer keeps between two chunks: with no
			// place freed in the window, it owes the class nothing.
			if !freedFor(g, c, t, t+win, win) {
				continue
			}
			cc, tot, ownMax, otherMax := j.costIn(g, c, t, t+win)
			// The accounting runs behind by one piece of work (section 5): the piece of
			// the class that is under way is not all counted, and a piece of another class
			// that is under way grows the total, so that it lowers the share by its share.
			// A person notices a shortfall only beyond a tenth of the total cost of the window (soft margin).
			if tot > 0 && cc+float64(ownMax)+share*float64(otherMax) < share*tot && cc < (share-j.shareMargin())*tot &&
				!j.uninterrupted(g, t, t+win) {
				j.out = append(
					j.out,
					Violation{
						Rule:     RuleShare,
						Severity: Soft,
						Section:  RuleShare.Section(),
						At:       t + win,
						Group:    g.name,
						Msg: fmt.Sprintf(
							"%v waited from %v to %v (backlog since %v) but got %.1f %% of the cost, minimum %.1f %%; places freed in it: %s",
							c,
							t,
							t+win,
							s.from,
							toPercent*cc/tot,
							toPercent*share,
							releaseNote(g, c, t, t+win),
						),
					},
				)
				break
			}
		}
	}
}

func overlaps(list []span, a, b time.Duration) bool {
	for _, s := range list {
		if s.from < b && s.to > a {
			return true
		}
	}
	return false
}

// ---- chunks ----

func (j *judge) chunk(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil || c.work.state != wRunning {
		j.violatef(RuleTrace, e.ID, e.Group, "Wait for a chunk without a running grant")
		return
	}
	w := c.work
	j.closeSeg(w)
	j.openSeg(w)
	w.chunk = &chunkAsk{at: j.now, bytes: e.Bytes, yields: w.yields}
	if w.class == Bulk && !w.nested {
		j.probeChunk(w.g)
	}
	ask := w.chunk
	g := w.g
	if !w.nested && j.othersFirst(g, w, true) { // nested work holds no place of its own
		before := w.yields
		j.oblige(
			RuleChunks,
			w.id,
			g.name,
			"a transfer did not give its place back between two chunks while work that goes before it waited: "+j.yieldDetail(
				g,
				w,
			),
			func() bool { return w.yields > before || w.state != wRunning || w.freed || j.closed },
		)
	}
	if j.effClass(w).tier() == 0 {
		before := w.yields
		j.oblige(
			RuleChunks,
			w.id,
			g.name,
			"a chunk of Interactive or Health work was paced: their bytes are never paced",
			func() bool { return w.chunk != ask || w.yields > before }, // a place given back for the order is no pace
		)
		return
	}
	if j.fastState(g) && (j.link(g) != Unknown || w.class != Bulk) && !j.budgetActive(g) && !j.higherWaits(g, w.class) {
		j.oblige(
			RuleFastLink,
			w.id,
			g.name,
			"a chunk was paced on an uncontended link in state Normal",
			func() bool { return w.chunk != ask },
		)
	}
}

func (j *judge) higherWaits(g *group, c Class) bool {
	for _, v := range g.active {
		if v.state == wWaiting && !v.nested && len(v.members) > 0 {
			if lo, _, _ := j.workClass(v); lo.tier() < c.tier() {
				return true
			}
		}
	}
	return false
}

func (j *judge) chunkGrant(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil || c.work.chunk == nil {
		j.violatef(RuleTrace, e.ID, e.Group, "a chunk granted that was not asked for")
		return
	}
	w := c.work
	g := w.g
	bytes := w.chunk.bytes
	if !w.nested && j.now > w.chunk.at && (w.yields == w.chunk.yields || w.regrantAt != j.now) {
		// A transfer holds no place while it waits for its pace or for a paused budget: it gives the place back
		// and asks for one again when the wait is over (Clarified 2027-01).
		j.violatef(
			RuleChunks,
			w.id,
			g.name,
			"a transfer held its place while it waited %v for its pace",
			j.now-w.chunk.at,
		)
	}
	// While no throughput is measured in Constrained, the first 64 KiB of a transfer are not paced: they go at
	// once, add nothing to the pace of Bulk, and a return after them is no sample (Clarified 2027-01).
	// A chunk that crosses them is paced only for the bytes beyond.
	paced := max(bytes, 0)
	if w.class == Bulk && !w.nested && j.link(g) == Constrained && !g.pm.hasRate {
		paced = min(paced, max(w.chunkBytes+max(bytes, 0)-unpacedBytes, 0))
	}
	j.checkBulkPace(w, paced)
	w.chunk = nil
	if w.class == Bulk && !w.nested {
		j.probeGranted(g, bytes, paced)
	}
	// The bytes of a chunk count at once, for the shares and for the key, not at the end of the transfer. For
	// nested work the key is that of the grant that it runs under, and the class its own.
	cls, started, key := w.class, w.startClass, w.key
	if w.nested {
		cls, started, key = j.effClass(w), w.parent.startClass, w.parent.key
		w.chunkBytes += max(bytes, 0)
		g.notef(
			backlogKey{started, key},
			"%v: id %d nested chunk %d under id %d (granted as %v, now %v)",
			j.now,
			w.id,
			bytes,
			w.parent.id,
			w.parent.startClass,
			w.parent.class,
		)
		nk := backlogKey{min(w.class, w.parent.ck.class), key}
		j.keyCounter(g, nk)
		g.counter[nk] += max(bytes, 0)
		j.bookedIdle(g, nk.class)
	} else {
		j.chargeChunk(w, bytes)
	}
	j.bookOver(w, bytes)
	g.pieces = append(g.pieces, piece{
		start:      j.now,
		end:        j.now,
		class:      cls,
		startClass: started,
		key:        key,
		cost:       max(bytes, 0),
		bytes:      max(bytes, 0),
		unit:       w.unit(),
		exempt:     max(bytes, 0) - paced,
	})
	g.chunks = append(g.chunks, chunkRec{at: j.now, seq: j.seq, class: cls, bytes: bytes})
	j.checkChunkBudget(w)
}

// checkChunkBudget judges a granted chunk of work that is not of the floor against the budget that holds.
func (j *judge) checkChunkBudget(w *work) {
	g := w.g
	cls := j.effClass(w) // nested work counts in the class of the grant it runs under, or in its own when higher
	if cls.tier() == 0 || !j.budgetActive(g) {
		return
	}
	b := &g.budget
	if b.Total.Paused || b.PerClass[cls].Paused {
		j.violatef(RuleBudget, w.id, g.name, "a chunk of %v granted while the budget paused it", cls)
		return
	}
	if j.p.PaceWindow <= 0 {
		return
	}
	check := func(bps int64, only Class, what string) {
		if bps <= 0 {
			return
		}
		from := max(j.now-j.p.PaceWindow, g.budgetAt)
		var sum, biggest int64
		for _, r := range g.chunks {
			if r.at < from || (r.at == g.budgetAt && r.seq < g.budgetSeq) || r.class.tier() == 0 ||
				(only != 0 && r.class != only) {
				continue
			}
			sum += r.bytes
			biggest = max(biggest, r.bytes)
		}
		allowed := bps*int64(j.now-from)/int64(time.Second) + biggest
		if sum > allowed {
			j.violatef(
				RuleBudget,
				w.id,
				g.name,
				"%s: %d bytes granted in %v, the budget allows %d B/s",
				what,
				sum,
				j.now-from,
				bps,
			)
		}
	}
	check(b.Total.BytesPerSecond, 0, "total")
	check(b.PerClass[cls].BytesPerSecond, cls, cls.String())
}

// ---- views ----

func (j *judge) viewSet(e *Event) {
	old := j.views[e.View]
	var why string
	switch {
	case j.p.MaxViews > 0 && old == nil && len(j.views) >= j.p.MaxViews:
		why = fmt.Sprintf("more than %d views", j.p.MaxViews)
	case j.p.MaxResources > 0 && len(e.Resources) > j.p.MaxResources:
		why = fmt.Sprintf("more than %d resources", j.p.MaxResources)
	default:
		for _, r := range e.Resources {
			if j.p.MaxKeyBytes > 0 && len(r) > j.p.MaxKeyBytes {
				why = fmt.Sprintf("a key longer than %d bytes", j.p.MaxKeyBytes)
				break
			}
		}
	}
	switch {
	case why != "" && e.Err != ErrLimit:
		j.violatef(RuleViews, 0, "", "SetView %q with %s returned %v, want ErrLimit", e.View, why, e.Err)
	case why == "" && e.Err != ErrNone:
		j.violatef(RuleViews, 0, "", "SetView %q within the bounds returned %v", e.View, e.Err)
	}
	if e.Err != ErrNone {
		return
	}
	if old != nil {
		j.unshow(old)
	}
	v := &view{name: e.View, res: slices.Clone(e.Resources), front: e.Front, expires: j.now + e.TTL}
	j.views[e.View] = v
	for _, r := range v.res {
		rv := j.res[r]
		if rv == nil {
			rv = &resVis{}
			j.res[r] = rv
		}
		rv.count++
		rv.seen = true
		if v.front {
			rv.front++
		}
	}
}

func (j *judge) viewClose(e *Event) {
	if v := j.views[e.View]; v != nil {
		j.unshow(v)
	}
}

func (j *judge) unshow(v *view) {
	delete(j.views, v.name)
	for _, r := range v.res {
		rv := j.res[r]
		rv.count--
		if v.front {
			rv.front--
		}
		if rv.count == 0 {
			rv.hiddenAt, rv.hiddenSeq = j.now, j.seq
		}
	}
}

// expireViews ends the views whose time to live ran out by t, each at its own
// time, and notes the work that visibility lowers on the way, each at its own time.
func (j *judge) expireViews(t time.Duration) {
	cur := j.now
	for {
		var first *view
		for _, v := range j.views {
			if v.expires <= t &&
				(first == nil || v.expires < first.expires || v.expires == first.expires && v.name < first.name) {
				first = v
			}
		}
		low, hasLow := j.nextLowering(cur, t)
		saved := j.now
		switch {
		case first != nil && (!hasLow || first.expires <= low):
			j.now = max(first.expires, saved)
			j.seq++
			j.unshow(first)
			j.trackBacklogs()
			cur = j.now
		case hasLow:
			j.now = low
			j.refreshClasses()
			j.trackBacklogs()
			cur = low
		default:
			return
		}
		j.now = saved
	}
}

// nextLowering returns the first time in (after, upTo] at which a resource that
// left every view has been hidden for the lowering delay.
func (j *judge) nextLowering(after, upTo time.Duration) (time.Duration, bool) {
	if j.p.LowerDelay <= 0 {
		return 0, false
	}
	var best time.Duration
	found := false
	for _, rv := range j.res {
		if !rv.seen || rv.count > 0 {
			continue
		}
		if at := rv.hiddenAt + j.p.LowerDelay; at > after && at <= upTo && (!found || at < best) {
			best, found = at, true
		}
	}
	return best, found
}

// refreshClasses notes, for the work that waits, the keys that wait in each class and since when. A key that
// begins to wait, also after a transfer gave its place back, continues with the higher of its own counter and the
// level of the class. It runs after every event and at every time that visibility lowers work.
func (j *judge) refreshClasses() {
	for _, g := range j.gorder {
		clear(g.seenKeys)
		for _, v := range g.active {
			if v.state != wWaiting || v.nested || v.provisional || len(v.members) == 0 {
				continue
			}
			lo, _, _ := j.workClass(v) // work that a view that flaps leaves open still counts as the higher class
			if v.qClass != lo {
				v.qClass, v.queued = lo, keyWait{at: j.now, seq: j.seq}
			}
			k := backlogKey{lo, v.key}
			if _, had := g.waiting[k]; !had {
				g.notef(k, "%v: begins to wait, counter %d, level %d", j.now, g.counter[k], g.level[lo])
				g.counter[k] = max(g.counter[k], g.level[lo])
				g.waiting[k] = keyWait{at: j.now, seq: j.seq}
			}
			g.seenKeys[k] = struct{}{}
		}
		for k := range g.waiting {
			if _, ok := g.seenKeys[k]; !ok {
				delete(g.waiting, k)
			}
		}
		j.idleClasses(g)
	}
}

// idleClasses applies the rule that when no work of a class waits or runs in a group, the level of the class
// becomes the highest counter of its keys, and the keys are forgotten: they all begin again at the new level
// (Clarified 2027-01). Work runs from its grant to its end, in the class it was granted in.
func (j *judge) idleClasses(g *group) {
	busy := j.busyClasses(g)
	for c := Interactive; c <= Bulk; c++ {
		if busy[c] || !g.wasBusy[c] {
			g.wasBusy[c] = busy[c]
			continue
		}
		g.wasBusy[c] = false
		j.forgetClass(g, c)
	}
}

// busyClasses says which classes have work that waits or runs in g. Work runs from its grant to its end, in the
// class that holds its charge, which a raise moves.
func (j *judge) busyClasses(g *group) [Bulk + 1]bool {
	var busy [Bulk + 1]bool
	for _, v := range g.active {
		switch {
		case v.virtual || v.nested:
		case v.state == wRunning: // granted and not done: work whose place a cancel freed still runs
			busy[v.ck.class] = true // in the class that holds its charge: a raise moves it
		case v.state == wWaiting && len(v.members) > 0:
			busy[v.qClass] = true
		}
	}
	return busy
}

// forgetClass makes the level of an idle class the highest counter of its keys, and forgets the keys: they all
// begin again at the new level.
func (j *judge) forgetClass(g *group, c Class) {
	top, seen := int64(0), false
	for k, n := range g.counter {
		if k.class == c {
			top, seen = max(top, n), true
			delete(g.counter, k)
			delete(g.notes, k)
		}
	}
	if seen {
		g.raiseLevel(c, top, fmt.Sprintf("the class went idle: the highest counter, keys forgotten, at %v", j.now))
	}
}

// bookedIdle applies the idle rule after a booking into class c that holds no work of its own: nested work books
// its cost to the key of its grant in a class that may have nothing waiting or running.
func (j *judge) bookedIdle(g *group, c Class) {
	if busy := j.busyClasses(g); !busy[c] {
		g.wasBusy[c] = false
		j.forgetClass(g, c)
	}
}

// ---- budgets ----

func (j *judge) setBudget(e *Event) {
	g := j.group(e.Group)
	g.overBytes, g.overNotes = 0, nil
	g.budgetGen++
	running := 0
	var held, other []string
	for _, v := range g.active { // work that already ran when the budget is set
		if v.state == wRunning { // freed work still runs; nested work that outlived its parent counts by itself
			v.ranSet = g.budgetGen
			if !v.nested && !v.freed && !v.yielded { // the places held: freed work and pacing transfers hold none
				running++
				held = append(held, fmt.Sprintf("id %d %v", v.id, v.class))
			} else {
				other = append(
					other,
					fmt.Sprintf(
						"id %d %v (nested %v, freed %v, pacing %v)",
						v.id,
						v.class,
						v.nested,
						v.freed,
						v.yielded,
					),
				)
			}
		}
	}
	g.setNote = fmt.Sprintf("set at %v: places held %d (%s); running without a place: %s", j.now, running,
		strings.Join(held, ", "), strings.Join(other, ", "))
	// A budget of places alone: if more work ran than its limit allows, the bytes that this work moves from then on
	// count, all of them; if not more, none of them.
	if b := &e.Budget; b.Total.Places > 0 && !b.Total.Paused && b.Total.BytesPerSecond <= 0 &&
		running > b.Total.Places {
		for _, v := range g.active {
			if v.state == wRunning {
				v.heldOverGen = g.budgetGen
			}
		}
	}
	if j.budgetActive(g) {
		g.budgetEnd = j.now // the budget that held ends here, replaced or removed
	}
	if e.Budget.zero() {
		g.hasBudget = false
		return
	}
	g.budgetEnd = e.Budget.Until
	g.budget, g.hasBudget, g.budgetAt, g.budgetSeq = e.Budget, true, j.now, j.seq
}

// ---- observer and snapshot ----

func (j *judge) heldLong(e *Event) {
	g := j.group(e.Group)
	if j.p.HeldLimit > 0 && e.Held+j.p.Slack < j.p.HeldLimit {
		j.violatef(RuleHeldLong, 0, g.name, "a grant reported as held long after %v, limit %v", e.Held, j.p.HeldLimit)
	}
	for _, w := range g.active {
		if w.state != wRunning || w.nested || w.heldLong {
			continue
		}
		if d := j.now - w.grantAt - e.Held; d <= j.p.Slack && d >= -j.p.Slack {
			w.heldLong = true
			if w.class != e.Class {
				j.violatef(
					RuleHeldLong,
					w.id,
					g.name,
					"held-long report names class %v, the grant runs as %v",
					e.Class,
					w.class,
				)
			}
			return
		}
	}
	j.violatef(RuleHeldLong, 0, g.name, "a held-long report of %v matches no grant", e.Held)
}

func (j *judge) snapshot(e *Event) {
	g := j.group(e.Group)
	s := &e.Snapshot
	if s.State.Link != j.link(g) {
		j.violatef(
			RuleSnapshot,
			0,
			g.name,
			"snapshot state %v, the last reported change was %v",
			s.State.Link,
			j.link(g),
		)
	}
	j.snapshotPlaces(g, s.Places)
	j.checkOver(g, s.OverBudget)
	j.snapshotCounts(g, s)
}

// snapshotPlaces checks the places that a snapshot reports against the state: all of them on a good link, fewer
// in Constrained (section 6 lists the lowering as decided), and never more than the plugin allows.
func (j *judge) snapshotPlaces(g *group, places int) {
	switch {
	case j.fastState(g) && !j.budgetActive(g):
		if places != g.base {
			j.violatef(
				RulePlaces,
				0,
				g.name,
				"%d places in state %v, the plugin allows %d: no lowered parallelism on a good link",
				places,
				j.link(g),
				g.base,
			)
		}
	case places < 1 || places > g.base:
		j.violatef(RulePlaces, 0, g.name, "%d places, want 1..%d", places, g.base)
	case j.link(g) == Constrained:
		j.checkPlaces(g, places)
	}
}

// snapshotCounts checks the waiting and running counts of a snapshot against the trace. Where joined work or
// a view that flaps leaves the class open, a range of counts is right.
func (j *judge) snapshotCounts(g *group, s *Snapshot) {
	var sure, maybe [Bulk + 1]int
	waiting := 0
	nMin, nMax := j.counts(g, false), j.counts(g, true)
	j.addFreedWork(g, &nMin, &nMax)
	for _, w := range g.active {
		if w.state != wWaiting || w.nested || w.provisional || len(w.members) == 0 {
			continue
		}
		waiting++
		lo, hi, _ := j.workClass(w)
		if lo == hi {
			sure[lo]++
		}
		for c := lo; c <= hi; c++ {
			maybe[c]++
		}
	}
	sumW, sumR := 0, 0
	for c := Interactive; c <= Bulk; c++ {
		sumW += s.Waiting[c]
		sumR += s.Running[c]
		if s.Waiting[c] < sure[c] || s.Waiting[c] > maybe[c] {
			j.violatef(
				RuleSnapshot,
				0,
				g.name,
				"%d waiting of class %v, the trace has %d..%d",
				s.Waiting[c],
				c,
				sure[c],
				maybe[c],
			)
		}
	}
	if sumW != waiting {
		j.violatef(RuleSnapshot, 0, g.name, "%d waiting, the trace has %d", sumW, waiting)
	}
	if sumR < nMin.total || sumR > nMax.total {
		j.violatef(RuleSnapshot, 0, g.name, "%d running, the trace has %d..%d", sumR, nMin.total, nMax.total)
	}
	for _, c := range []Class{Interactive, Health, Bulk} {
		if s.Running[c] < nMin.per[c] || s.Running[c] > nMax.per[c] {
			j.violatef(
				RuleSnapshot,
				0,
				g.name,
				"%d running of class %v, the trace has %d..%d",
				s.Running[c],
				c,
				nMin.per[c],
				nMax.per[c],
			)
		}
	}
}

// ---- link state ----

type signal uint8

const (
	sigRTT signal = iota
	sigQueue
	sigRate
	sigLost
	nsig
)

type verdict uint8

const (
	vNone verdict = iota // the signal is not affected
	vGood
	vNeutral
	vBad
)

// minRTTWindow is the time over which the lowest round-trip time is taken (Clarified 2027-01).
const minRTTWindow = 10 * time.Minute

type rttRec struct{ at, rtt time.Duration }

type linkModel struct {
	rtts        []rttRec
	run         [nsig]int
	wasBad      [nsig]bool // the signal was bad since the state last changed
	goodAfter   [nsig]bool // and it has a good sample since its last bad one
	goodSince   time.Duration
	exitReady   bool // the last sample met every condition for leaving Constrained
	anyBad      bool
	goods       int
	lastNotGood time.Duration
	hasNotGood  bool
	lastGood    time.Duration
	hasGood     bool
	lastSample  time.Duration
	hasSample   bool
}

// bitsPerByte turns the bytes of a transfer into bits for its throughput.
const bitsPerByte = 8

func (j *judge) classify(m *linkModel, s Sample, at time.Duration) [nsig]verdict {
	var v [nsig]verdict
	p := &j.p
	switch s.Kind {
	case SampleRoundTrip:
		v = j.classifyRoundTrip(m, s.Time, at)
	case SampleFirstByte:
		// An upper bound only: a low value proves a quick link, a high one proves nothing.
		if p.RTTOut > 0 && s.Time < p.RTTOut {
			v[sigRTT] = vGood
		}
	case SampleTransfer:
		if s.Time > 0 {
			v[sigRate] = j.classifyRate(float64(s.Bytes) * bitsPerByte / s.Time.Seconds())
		}
	case SampleConnectionLost:
		v[sigLost] = vBad
	}
	return v
}

// classifyRoundTrip judges a round-trip time against the thresholds and against the lowest value seen.
func (j *judge) classifyRoundTrip(m *linkModel, rtt, at time.Duration) [nsig]verdict {
	var v [nsig]verdict
	p := &j.p
	switch {
	case p.RTTIn > 0 && rtt > p.RTTIn:
		v[sigRTT] = vBad
	case p.RTTOut == 0 || rtt < p.RTTOut:
		v[sigRTT] = vGood
	default:
		v[sigRTT] = vNeutral
	}
	m.rtts = append(m.rtts, rttRec{at, rtt})
	lowest := rtt // the lowest of the last ten minutes
	for _, r := range m.rtts {
		if r.at > at-minRTTWindow && r.rtt < lowest {
			lowest = r.rtt
		}
	}
	if p.QueueFactor > 0 {
		v[sigQueue] = vGood
		if float64(rtt) > p.QueueFactor*float64(lowest) && rtt-lowest > p.QueueAbove {
			v[sigQueue] = vBad
		}
	}
	return v
}

// classifyRate judges a throughput in bits per second against the thresholds.
func (j *judge) classifyRate(bps float64) verdict {
	p := &j.p
	switch {
	case p.ThroughputIn > 0 && bps < float64(p.ThroughputIn):
		return vBad
	case p.ThroughputOut == 0 || bps > float64(p.ThroughputOut):
		return vGood
	}
	return vNeutral
}

func (j *judge) sample(e *Event) {
	g := j.group(e.Group)
	m := &g.lm
	// The time of a sample is its own, but never after now. One that is older than the last known never moves
	// the state back in time.
	at := j.now
	if e.Sample.HasAt {
		at = min(e.Sample.At, j.now)
		if j.p.SampleMaxAge > 0 && j.now-at > j.p.SampleMaxAge {
			return // already older than the age limit when it arrives: it changes neither the state nor the age mark
		}
	}
	silent := m.hasSample && j.p.SampleMaxAge > 0 && at-m.lastSample > j.p.SampleMaxAge
	now := at
	if m.hasSample {
		now = max(at, m.lastSample)
	}
	v := j.classify(m, e.Sample, at)
	if v[sigQueue] == vBad { // the round-trip time rose: a probe stops
		j.probeStops(g)
	}
	if e.Sample.Kind == SampleRoundTrip { // a standing queue holds from the latest round trip that shows it to the next that does not
		j.noteQueue(g, v[sigQueue] == vBad)
	}
	switch e.Sample.Kind {
	case SampleRoundTrip:
		j.noteRoundTrip(g, e.Sample.Time, at)
	case SampleTransfer:
		j.noteTransfer(g, e.Sample, at)
	case SampleFirstByte, SampleConnectionLost:
	}
	allGood, touched, badNow, endsLost := j.applyVerdicts(m, &v)
	if endsLost { // a sample that is good or between the thresholds ends the run of lost connections
		m.run[sigLost] = 0
	}
	if !touched { // a sample that judges no signal renews nothing: a high first byte proves nothing
		return
	}
	m.lastSample, m.hasSample = now, true
	// The good time runs from the last sample that was not good, and starts again after a silence.
	if !allGood || silent || !m.hasGood && !m.hasNotGood {
		m.goodSince = now
	}
	if allGood {
		m.lastGood, m.hasGood = now, true
		if !m.anyBad {
			m.goods++
		}
	} else {
		m.lastNotGood, m.hasNotGood = now, true
	}
	st := j.link(g)
	m.exitReady = st == Constrained && allGood && j.p.GoodTime > 0 && now-m.goodSince >= j.p.GoodTime &&
		j.signalsGood(m)
	if want := j.stateByRuns(m, st, badNow); want != st {
		j.oblige(
			RuleState,
			0,
			g.name,
			fmt.Sprintf("the samples call for state %v, the scheduler stayed %v", want, st),
			func() bool { return j.link(g) == want },
		)
	}
}

// stateByRuns is the state that the runs of the samples call for.
func (j *judge) stateByRuns(m *linkModel, st LinkState, badNow bool) LinkState {
	switch {
	case st == Unknown && badNow && j.badRun(m, j.p.FirstBad) || st == Normal && j.badRun(m, j.p.BadInRow):
		return Constrained
	case st == Unknown && !m.anyBad && j.p.FirstGood > 0 && m.goods >= j.p.FirstGood:
		return Normal
	case m.exitReady:
		return Normal
	}
	return st
}

// applyVerdicts takes the verdicts of a sample into the runs and the marks of the signals. It says whether every
// signal that the sample touches is good, whether it touches any, whether any is bad, and whether it ends the
// run of lost connections.
func (j *judge) applyVerdicts(m *linkModel, v *[nsig]verdict) (bool, bool, bool, bool) {
	allGood, touched, badNow, endsLost := true, false, false, false
	for s, x := range v {
		switch x {
		case vNone:
			continue
		case vBad:
			m.run[s]++
			m.anyBad = true
			m.wasBad[s], m.goodAfter[s] = true, false
			badNow = true
		case vGood:
			m.run[s] = 0
			endsLost = true
			if m.wasBad[s] {
				m.goodAfter[s] = true
			}
			m.goodAfter[sigLost] = true // the lost connections are over when a sample is good
		case vNeutral:
			m.run[s] = 0
			endsLost = true
			m.goodAfter[s] = false // a sample between the thresholds: the signal needs a good sample again
		}
		touched = true
		if x != vGood {
			allGood = false
		}
	}
	return allGood, touched, badNow, endsLost
}

// signalsGood says whether each signal that was bad has good samples again.
func (j *judge) signalsGood(m *linkModel) bool {
	for s := range nsig {
		if m.wasBad[s] && !m.goodAfter[s] {
			return false
		}
	}
	return true
}

// badRun says whether a signal had n bad samples in a row. A lost connection is a bad sample
// of its own signal (Clarified 2027-01).
func (j *judge) badRun(m *linkModel, n int) bool {
	n = max(n, 1)
	for s := range nsig {
		if m.run[s] >= n {
			return true
		}
	}
	return false
}

func (j *judge) state(e *Event) {
	g := j.group(e.Group)
	ns, st := &e.State, j.link(g)
	if ns.Link != st {
		j.checkChange(g, ns, st)
	}
	j.checkNotice(g, ns)
	if ns.Link != st {
		g.snapPlace, g.unlowered = 0, false
		if ns.Link == Constrained {
			j.enterPlaces(g)
		} else {
			g.pm.value = 0
		}
		m := &g.lm // a new state starts without the runs and the marks of the old one
		m.run, m.exitReady = [nsig]int{}, false
		if ns.Link == Normal { // the signals that made it Constrained are over; Constrained keeps them
			m.wasBad, m.goodAfter = [nsig]bool{}, [nsig]bool{}
		}
	}
	g.reported, g.hasState = *ns, true
}

// checkChange checks a change of state against the samples that came before it.
func (j *judge) checkChange(g *group, ns *State, st LinkState) {
	m := &g.lm
	switch ns.Link {
	case Constrained:
		if (st != Unknown || !j.badRun(m, j.p.FirstBad)) && !j.badRun(m, j.p.BadInRow) {
			j.violatef(RuleState, 0, g.name, "went to Constrained without enough bad samples in a row")
		}
	case Normal:
		fresh := m.hasGood && (j.p.SampleMaxAge == 0 || j.now-m.lastGood <= j.p.SampleMaxAge)
		switch {
		case !fresh:
			j.violatef(RuleState, 0, g.name, "went to Normal without a fresh good sample: never Normal by silence")
		case st == Constrained && !m.exitReady:
			j.violatef(
				RuleState,
				0,
				g.name,
				"left Constrained without good samples of every signal that was bad over the whole good time %v",
				j.p.GoodTime,
			)
		case st == Unknown && m.anyBad:
			j.violatef(RuleState, 0, g.name, "went from Unknown to Normal after a bad sample")
		}
	case Unknown:
		j.violatef(RuleState, 0, g.name, "went back to Unknown")
	}
	if d := ns.Since - j.now; d > j.p.Slack || d < -j.p.Slack {
		j.violatef(RuleState, 0, g.name, "State.Since is %v, the change was at %v", ns.Since, j.now)
	}
}

// stretchEpsilon is how far a stretch factor of 1 may be off.
const stretchEpsilon = 1e-9

// checkNotice checks the flags of a state notice: the age of the samples, the stretch factor and the budget.
func (j *judge) checkNotice(g *group, ns *State) {
	m := &g.lm
	stale := m.hasSample && j.p.SampleMaxAge > 0 && j.now-m.lastSample >= j.p.SampleMaxAge
	switch {
	case ns.Old && !stale && m.hasSample:
		j.violatef(
			RuleState,
			0,
			g.name,
			"state marked old with a sample %v ago (last sample at %v, limit %v)",
			j.now-m.lastSample,
			m.lastSample,
			j.p.SampleMaxAge,
		)
	case !ns.Old && stale && j.now-m.lastSample > j.p.SampleMaxAge+j.p.Slack:
		j.violatef(
			RuleState,
			0,
			g.name,
			"state not marked old with the last sample %v ago (last sample at %v, limit %v)",
			j.now-m.lastSample,
			m.lastSample,
			j.p.SampleMaxAge,
		)
	}
	switch {
	case ns.Link == Constrained:
		if ns.Stretch < 1 || (j.p.MaxStretch > 0 && ns.Stretch > j.p.MaxStretch) {
			j.violatef(RuleState, 0, g.name, "stretch %v in Constrained, want 1..%v", ns.Stretch, j.p.MaxStretch)
		}
	case math.Abs(ns.Stretch-1) > stretchEpsilon:
		j.violatef(RuleState, 0, g.name, "stretch %v in %v, want 1", ns.Stretch, ns.Link)
	}
	if ns.Budget != j.budgetActive(g) {
		j.violatef(RuleBudget, 0, g.name, "State.Budget is %v, a budget holds: %v", ns.Budget, j.budgetActive(g))
	}
}

// ---- transfers that give their place back ----

// yield reads a transfer that gave its place back between two chunks (Clarified 2027-01): in Constrained,
// while View or Background work waits. It holds no place until EvRegrant and waits in the queue of
// its class, so a waiter stands for it that every rule sees.
func (j *judge) yield(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil || c.work.state != wRunning || c.work.nested || c.work.yielded || c.work.freed {
		j.violatef(RuleTrace, e.ID, e.Group, "a place given back by work that holds none")
		return
	}
	w := c.work
	g := w.g
	if w.chunk == nil {
		j.violatef(RuleTrace, c.id, g.name, "a place given back without a chunk asked for")
	}
	// A place is given back for work of a higher class that waits, or to wait for the pace: EvPace follows then.
	w.needsPace = !j.othersFirst(g, w, false)
	w.yieldNote = j.yieldDetail(g, w) // what it saw at the yield, for the report
	j.closeSeg(w)
	j.release(g, w) // the transfer gives its place back
	w.yields++
	w.yielded = true
	// The scheduler frees the place and looks at the queue before it queues the transfer: it waits from EvAsk,
	// or is regranted at once (EvRegrant).
}

// newWaiter makes the transfer that gave its place back a waiter of its class.
func (j *judge) newWaiter(w *work) {
	g := w.g
	vc := &caller{id: w.id, ev: Event{Class: w.class, Group: g.name, Key: w.key}, reqAt: j.now, seq: j.seq}
	y := &work{
		id: w.id, g: g, key: w.key, owner: vc, members: []*caller{vc}, reqAt: j.now, seq: j.seq,
		origin: w, virtual: true,
	}
	vc.work = y
	w.yw = y
	g.active = append(g.active, y)
}

// pace: the transfer sleeps without a place and without waiting for one.
func (j *judge) pace(e *Event) {
	c := j.callers[e.ID]
	if c != nil && c.work != nil && !c.work.yielded && c.work.freed {
		return // a cancel freed the place: the transfer sleeps without one and gave none back
	}
	if c == nil || c.work == nil || !c.work.yielded {
		j.violatef(RuleTrace, e.ID, e.Group, "a transfer sleeps for its pace that gave no place back")
		return
	}
	w := c.work
	w.needsPace = false
	if y := w.yw; y != nil { // it may sleep again without a place after a sleep
		w.yw = nil
		y.state, y.endAt = wEnded, j.now
		y.members = nil
	}
}

// ask: the transfer that gave its place back waits for one again.
func (j *judge) ask(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil || !c.work.yielded {
		j.violatef(RuleTrace, e.ID, e.Group, "a transfer asks for a place again that gave none back")
		return
	}
	w := c.work
	j.checkPaced(w)
	if w.yw == nil {
		j.newWaiter(w)
	}
}

// checkPaced reports a place that was given back for nothing: no higher class waited and the transfer did not sleep.
func (j *judge) checkPaced(w *work) {
	if w.needsPace {
		w.needsPace = false
		j.softf(
			RuleChunks,
			w.id,
			w.g.name,
			"a transfer gave its place back while no waiting work that goes before it could have started, and did not wait for its pace: %s",
			w.yieldNote,
		)
	}
}

// othersFirst says whether, if the place of transfer w were free and w counted as waiting in its present class,
// the order would give the place to waiting work of another class (Clarified 2027-01): to a higher class, to
// Interactive or Health when it is their turn, and to Background or Bulk when the share goes first, but not the
// last or only place before a whole share window of waiting. With sure, only work that is certainly of its class
// counts, and a share only when it is clearly below. Other keys of its own class do not count.
func (j *judge) othersFirst(g *group, w *work, sure bool) bool {
	n := j.counts(g, false)
	if w.state == wRunning && !w.freed && !w.yielded {
		n.total--
		n.per[w.class]--
		if w.class.tier() > 0 {
			n.lower--
		}
	}
	for _, v := range g.active {
		// A transfer of another key that waits for its place again is waiting work too.
		if v.state != wWaiting || v.nested || len(v.members) == 0 {
			continue
		}
		lo, hi, _ := j.workClass(v)
		for c := lo; c <= hi; c++ {
			if sure && lo != hi || !j.takesPlaceBefore(g, w, c, n, sure) {
				continue
			}
			if r, _ := j.admit(g, c, n, sure); r == "" {
				return true
			}
		}
	}
	return false
}

// takesPlaceBefore says whether work of class c would get the free place before transfer w, counted as waiting in its
// own class.
func (j *judge) takesPlaceBefore(g *group, w *work, c Class, n counts, sure bool) bool {
	switch {
	case c == w.class:
		return false
	case c < w.class && c.tier() == 0 && w.class.tier() == 0:
		return !sure || g.ihLast == w.class // Interactive and Health take turns
	case c < w.class:
		return !j.transferGoesFirst(g, w, c, n, sure)
	}
	return false // the share of a lower class takes places only when they are free, never between two chunks
}

// regrant reads the place that a transfer got again. It is a grant like any other: the order of the classes,
// the fairness between keys and the places hold.

func (j *judge) regrant(e *Event) {
	c := j.callers[e.ID]
	if c == nil || c.work == nil || !c.work.yielded {
		j.violatef(RuleTrace, e.ID, e.Group, "a place regranted to work that gave none back")
		return
	}
	w := c.work
	g := w.g
	j.checkPaced(w)
	if w.yw == nil {
		j.newWaiter(w)
		// It woke at a time that the trace does not show: work asked for at this very instant may have come
		// after it, whatever the order of the records.
		w.yw.seq = 0
	}
	y := w.yw
	gc := w.class
	if e.Class != 0 && e.Class != gc {
		j.violatef(RuleClass, c.id, g.name, "regranted as %v, the transfer waits as %v", e.Class, gc)
	}
	if j.closed {
		j.violatef(RuleClose, c.id, g.name, "a place regranted after Close")
	}
	n := j.counts(g, false)
	j.checkOrder(y, gc, n)
	j.checkTurn(y, gc)
	// it begins again with the counter that it has
	g.raiseLevel(gc, g.counter[backlogKey{gc, w.key}], fmt.Sprintf("regrant of id %d key %q at %v", w.id, w.key, j.now))
	if r, why := j.admit(g, gc, n, false); r != "" {
		j.violatef(r, c.id, g.name, "regranted as %v although %s", gc, why)
	}
	w.regrantAt = j.now
	j.endYield(w, true)
	g.since[gc], g.sinceSure[gc] = j.now, j.now // a transfer that gets its place back is a grant of its class
	g.sinceNotef("%v: %v regranted to id %d", j.now, gc, w.id)
}

// endYield ends the wait of a transfer that gave its place back. With regranted it holds a place again;
// without, the wait ended by Done, a cancel or Close, and it holds none.
func (j *judge) endYield(w *work, regranted bool) {
	if y := w.yw; y != nil { // none while the transfer sleeps for its pace
		y.state, y.endAt = wEnded, j.now
		y.members = nil
	}
	w.yielded, w.yw = false, nil
	if regranted {
		j.openSeg(w)
	} else {
		w.freed, w.endAt = true, j.now
	}
}

// uninterrupted says whether a transfer held a place through [a, b] without asking for a chunk, but for the
// last stretch of the window, in which a piece of work could not have finished anyway. Work that cannot be
// interrupted is admitted and not interrupted (section 5): such a transfer cannot give way to Background,
// whatever its share. One that asks for chunks must give way at each, and is judged by the rule for chunks.
func (j *judge) uninterrupted(g *group, a, b time.Duration) bool {
	lag := j.p.ShareWindow / uninterruptedLag
	for i := range g.pieces {
		p := &g.pieces[i]
		for _, sg := range p.segs {
			if sg.from <= a && sg.to >= b-lag {
				return true
			}
		}
	}
	return false
}

// uninterruptedLag is the part of a share window that a piece of work needs to finish, as one over.
const uninterruptedLag = 10

// admitBulk applies the rules that Constrained adds for a transfer (Clarified 2027-01): it holds at most one
// place, and does not take the last place below the floor while Background waits. The second is a bound
// known to be free only, so it is read for the conserving rule and not for a grant.
func (j *judge) admitBulk(g *group, c Class, n counts, lo bool, limit int) (Rule, string) {
	if c != Bulk || j.link(g) != Constrained {
		return "", ""
	}
	if n.per[Bulk] >= 1 {
		return RulePlaces, "a transfer holds at most one place in Constrained"
	}
	if lo && j.backgroundWaits(g) && n.lower >= max(limit-1, 1)-1 {
		return RulePlaces, "the last place below the floor is kept for Background"
	}
	return "", ""
}

// heldBack says whether a budget holds class c back: it pauses it, caps its places or paces its bytes. While it
// does, the class has no minimum share to claim.
func heldBack(b *Budget, c Class) bool {
	l := b.PerClass[c]
	return b.Total.Paused || l.Paused || b.Total.Places > 0 || l.Places > 0 || b.Total.BytesPerSecond > 0 ||
		l.BytesPerSecond > 0
}

// unit is the piece of work that a transfer does between two of its grants.
func (w *work) unit() unitKey { return unitKey{w.id, w.yields} }

// transferGoesFirst says whether the order, with transfer w counted as waiting in its class, gives the free place
// to w before work of the higher class c: w is Background or Bulk and below its minimum share. Then, as for a
// grant, Interactive and Health still go first on the last or only place, and Bulk gives way to Background that
// is below its share too. With sure, a doubt about the shares is for the higher class: no yield is owed only
// when w may be below its share by the margin of a call; without it, a yield is allowed unless w is clearly
// below.
func (j *judge) transferGoesFirst(g *group, w *work, c Class, n counts, sure bool) bool {
	call := float64(j.p.CallCost)
	if sure {
		call = -call // the lenient test: below by less than a call still counts as below
	}
	// belowShare(margin) is true while cost < share*total + margin: a positive margin is lenient.
	lenient := func(class Class) bool { return j.belowShare(g, class, -call) }
	if w.class.tier() == 0 || !lenient(w.class) {
		return false
	}
	switch {
	case c.tier() == 0:
		// The last or only place is the floor's until the work of the share has waited a whole window: the
		// transfer itself has just asked, but another piece of its class may have waited that long.
		return n.total+1 < j.capacity(g).hi || j.waitedWindow(g, w.class)
	case w.class == Bulk && c == Background:
		// Background goes first only when it is below its share too, and for an obligation only when it
		// surely is: a doubt keeps the place with the transfer.
		return !j.belowShare(g, Background, call)
	}
	return true
}

// bytesIn returns the bytes that Bulk and the other classes moved in [a, b], each piece spread evenly over the time
// it ran. Bulk is paced by what the others use of the link, and a call's fixed cost does not use it.
func (j *judge) bytesIn(g *group, a, b time.Duration) (float64, float64) {
	var bulk, others float64
	for i := range g.pieces {
		p := &g.pieces[i]
		if p.end < a || p.start > b {
			continue
		}
		part := float64(p.bytes)
		if d := p.end - p.start; d > 0 {
			part *= float64(min(p.end, b)-max(p.start, a)) / float64(d)
		}
		if p.class == Bulk {
			if p.bytes > 0 { // the first bytes of a transfer add nothing to the pace
				bulk += part * float64(p.bytes-p.exempt) / float64(p.bytes)
			}
		} else {
			others += part
		}
	}
	return bulk, others
}

// yieldDetail describes what the judge saw when it found that a transfer owed a yield: the cost of each class in
// the share window, the class that took the last turn of Interactive and Health, and the work that waits.
func (j *judge) yieldDetail(g *group, w *work) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%v transfer; window cost", w.class)
	var total float64
	for c := Interactive; c <= Bulk; c++ {
		cc, tot, _, _ := j.costIn(g, c, j.now-j.p.ShareWindow, j.now)
		fmt.Fprintf(&b, " %v %.0f", c, cc)
		total = tot
	}
	n := j.counts(g, false)
	if w.state == wRunning && !w.freed && !w.yielded { // its place counts as free
		n.total--
		n.per[w.class]--
		if w.class.tier() > 0 {
			n.lower--
		}
	}
	cp := j.capacity(g)
	fmt.Fprintf(&b, " (all %.0f); last floor turn %v; link %v; places %d..%d, held without it %d (lower %d); waiting",
		total, g.ihLast, j.link(g), cp.lo, cp.hi, n.total, n.lower)
	for _, v := range g.active {
		if v.state == wWaiting && !v.nested && len(v.members) > 0 {
			lo, hi, _ := j.workClass(v)
			fmt.Fprintf(&b, " %d:%v-%v", v.id, lo, hi)
			for c := lo; c <= hi; c++ {
				r, why := j.admit(g, c, n, false)
				fmt.Fprintf(&b, "[first %v/%v, admit %q %s]",
					j.takesPlaceBefore(g, w, c, n, false), j.takesPlaceBefore(g, w, c, n, true), r, why)
			}
		}
	}
	return b.String()
}

// mustGoBefore says whether waiting work whose class is between lo and hi (a view that is hidden or flaps leaves
// it open) goes before work of class gc whatever its class is in that interval: no class in it is below gc, and no
// budget keeps it out.
func (j *judge) mustGoBefore(g *group, gc, lo, hi Class, n counts) bool {
	for c := lo; c <= hi; c++ {
		if c.tier() >= gc.tier() || j.budgetBlocks(g, c, n) {
			return false
		}
	}
	return true
}

// release is a place that was freed: the time, and whether it was the last or only place while Interactive or
// Health work waited, so that a minimum share was not yet allowed to take it.
type release struct {
	at        time.Duration
	floorLast bool
	bgFirst   bool // Background waited and was below its share: it goes before Bulk
	// A place that the class could not take, or did not need, is no loss for it: the class was not below its share
	// in the window that ends with the release, or the class cannot take the place (the floor keeps one place for
	// Interactive and Health).
	below   [Bulk + 1]bool
	canTake [Bulk + 1]bool
	waited  [Bulk + 1]time.Duration // how long the work of the class has waited: see group.since
	costs   [Bulk + 1]float64       // the cost of each class in the window that ends here, for the reports
	total   float64
}

// release notes that a place is freed now. It is called before the work that held it is counted as ended.
func (j *judge) release(g *group, w *work) {
	floor, background := false, false
	for _, v := range g.active {
		if v.state == wWaiting && !v.nested && len(v.members) > 0 {
			lo, _, _ := j.workClass(v)
			floor = floor || lo.tier() == 0
			background = background || lo == Background
		}
	}
	n := j.counts(g, false)
	r := release{
		at:        j.now,
		floorLast: floor && n.total >= j.capacity(g).hi,
		bgFirst:   background && j.belowShare(g, Background, float64(j.p.CallCost)),
	}
	if w.state == wRunning && !w.nested && !w.freed && !w.yielded { // its place is free in the counts
		n.total--
		n.per[w.class]--
		if w.class.tier() > 0 {
			n.lower--
		}
	}
	for _, c := range [...]Class{Background, Bulk} {
		r.below[c] = j.belowShare(g, c, float64(j.p.CallCost))
		rule, _ := j.admit(g, c, n, false)
		r.canTake[c] = rule == ""
	}
	for c := Interactive; c <= Bulk; c++ {
		r.waited[c] = j.now - g.since[c]
		r.costs[c], r.total, _, _ = j.costIn(g, c, j.now-j.p.ShareWindow, j.now)
	}
	g.releases = append(g.releases, r)
}

// freedFor says whether, in [a, b), a place was freed that the share class, which began to wait at from, could have
// had: not the last or only place with a floor class waiting, before the class has waited a whole window.
func freedFor(g *group, c Class, a, b, win time.Duration) bool {
	return slices.ContainsFunc(g.releases, func(r release) bool {
		// Background below its share goes before Bulk below its share (Clarified 2027-01).
		return r.at >= a && r.at < b && (!r.floorLast || r.waited[c] >= win) && (c != Bulk || !r.bgFirst) &&
			r.below[c] && r.canTake[c] && !slices.Contains(g.grantedAs[c], r.at)
	})
}

// orderNote says what the judge saw when it found that work was granted before higher work: the cost of each class
// in the share window, the minimum shares, the places and what runs.
func (j *judge) orderNote(g *group, gc Class, v *work) string {
	var b strings.Builder
	b.WriteString("window cost")
	var total float64
	for c := Interactive; c <= Bulk; c++ {
		cc, tot, _, _ := j.costIn(g, c, j.now-j.p.ShareWindow, j.now)
		fmt.Fprintf(&b, " %v %.0f", c, cc)
		total = tot
	}
	n := j.counts(g, false)
	cp := j.capacity(g)
	fmt.Fprintf(&b, "; waited since")
	for c := Interactive; c <= Bulk; c++ {
		if g.sinceOn[c] {
			fmt.Fprintf(&b, " %v %v", c, g.since[c])
		}
	}
	fmt.Fprintf(&b, " [%s]", strings.Join(g.sinceLog, "; "))
	lo, hi, _ := j.workClass(v)
	fmt.Fprintf(
		&b,
		" (all %.0f); %v below share %v (strict %v); places %d..%d, running %d (lower %d); waiter %v-%v queued since %v",
		total,
		gc,
		j.belowShare(g, gc, float64(j.p.CallCost)),
		j.belowShare(g, gc, -float64(j.p.CallCost)),
		cp.lo,
		cp.hi,
		n.total,
		n.lower,
		lo,
		hi,
		v.queued.at,
	)
	return b.String()
}

// moveEstimate moves, when a running piece is raised, its estimate to the counter of its key in the new class; the
// chunks already booked stay in the class of the grant, and everything later goes to the class that it has then
// (Clarified 2027-01).
func (j *judge) moveEstimate(w *work, to Class) {
	if w.nested || w.ck.class == to {
		return
	}
	g := w.g
	moved := max(w.est-(w.chunkBytes-w.chunkAtRaise), 0) // the chunks since the last raise covered part of it
	old, nk := w.ck, backlogKey{to, w.key}
	g.notef(old, "%v: id %d raised to %v, %d of its estimate leave", j.now, w.id, to, moved)
	g.counter[old] = max(g.counter[old]-moved, 0)
	if _, ok := g.counter[nk]; !ok {
		g.counter[nk] = g.level[to] // a key that is new in the class begins at its level
	}
	g.notef(nk, "%v: id %d raised here, %d of its estimate arrive, counter %d", j.now, w.id, moved, g.counter[nk])
	g.counter[nk] += moved
	w.ck, w.est, w.chunkAtRaise = nk, moved, w.chunkBytes
}

// effClass is the class that the bytes of work count in, for the pace, the shares and OverBudget: its own class,
// and for nested work the higher of its own, when it was raised, and that of the grant that it runs under.
func (j *judge) effClass(w *work) Class {
	if w.nested && w.parent.state == wRunning { // once the grant is done, the piece counts in its own class
		return min(w.class, w.parent.class)
	}
	return w.class
}

// addFreedWork adds to the counts of running work the work whose place a cancel freed: it holds no place, but runs
// until Done, and the report counts it.
func (j *judge) addFreedWork(g *group, counted ...*counts) {
	for _, w := range g.active {
		if w.state == wRunning && !w.nested && w.freed {
			for _, n := range counted {
				n.total++
				n.per[w.class]++
			}
		}
	}
}

// keyCounter makes sure that a key that is new in a class has a counter: it begins at the level of the class.
func (j *judge) keyCounter(g *group, k backlogKey) {
	if _, ok := g.counter[k]; !ok {
		g.counter[k] = g.level[k.class]
	}
}

// freezeNested gives nested work that goes on after the end of its grant the class that it has at this moment, the
// higher of its grant's class and its own raises, not the one that it asked for.
func (j *judge) freezeNested(w *work) {
	if w.nested {
		return
	}
	for _, v := range w.g.active {
		if v.nested && v.parent == w && v.state == wRunning {
			v.class = min(v.class, w.class)
		}
	}
}

// grantEnds is the end of a grant at Done: its place is free, if it held one, and nested work that goes on keeps the
// class that it has now.
func (j *judge) grantEnds(w *work, holds bool) {
	if holds {
		j.release(w.g, w)
	}
	j.freezeNested(w)
}

// releaseNote lists the places that were freed in [a, b) for the report of a share, with what excused them or not.
func releaseNote(g *group, c Class, a, b time.Duration) string {
	var parts []string
	for i := range g.releases {
		r := &g.releases[i]
		if r.at >= a && r.at < b {
			parts = append(
				parts,
				fmt.Sprintf(
					"%v(floor-last %v, waited %v, background-first %v, below %v, can take %v, served %v; window cost %.0f/%.0f/%.0f/%.0f/%.0f of %.0f)",
					r.at,
					r.floorLast,
					r.waited[c],
					r.bgFirst,
					r.below[c],
					r.canTake[c],
					slices.Contains(g.grantedAs[c], r.at),
					r.costs[Interactive],
					r.costs[Health],
					r.costs[View],
					r.costs[Background],
					r.costs[Bulk],
					r.total,
				),
			)
		}
	}
	return strings.Join(parts, " ")
}

// bookDone takes the true cost of a piece, at Done, against the counter that holds its estimate: the estimate was
// booked at the grant, and the cost counts once. Nested work books the chunks as they went.
func (j *judge) bookDone(w *work, cost int64, key string) {
	g := w.g
	booked := w.est                // the estimate was booked at the grant; the cost counts once, at Done
	bk := w.ck                     // the counter that holds it: the class of the grant, or the class it was raised to
	bcost := cost - w.chunkAtRaise // what the chunks booked before a raise stays in the class of the grant
	if w.nested {
		booked = w.chunkBytes                                 // nested work booked its chunks as they went
		bk = backlogKey{min(w.class, w.parent.ck.class), key} // the class of the grant, or its own when raised above
	}
	g.notef(bk, "%v: id %d done, cost %d, booked %d, counter %d", j.now, w.id, bcost, booked, g.counter[bk])
	j.keyCounter(g, bk)
	g.counter[bk] = max(g.counter[bk]+bcost-booked, 0)
	g.lastCost[bk] = max(bcost, 0)
	if w.nested {
		j.bookedIdle(g, bk.class)
	}
}

// sinceNotef keeps the last changes of the wait of the classes.
func (g *group) sinceNotef(format string, args ...any) {
	g.sinceLog = append(g.sinceLog, fmt.Sprintf(format, args...))
	if len(g.sinceLog) > keepNotes {
		g.sinceLog = g.sinceLog[len(g.sinceLog)-keepNotes:]
	}
}

// ranAtSet says whether w was granted and not done when the budget that holds was set.
func (j *judge) ranAtSet(w *work) bool { return w.ranSet != 0 && w.ranSet == w.g.budgetGen }

// accrueFast counts, for work that waits, the time dt in which the link was fast (Normal, or Unknown as Normal), no
// budget held and a place was free that its class may take. Such a wait is no more than FastLinkWait: a fast link is
// not affected by admission (Clarified 2027-01). The state is that after the whole step that ended at the last instant.
func (j *judge) accrueFast(dt time.Duration) {
	if dt <= 0 || j.p.Off[RuleFastLink] {
		return
	}
	for _, g := range j.gorder {
		if !j.fastState(g) || j.budgetActive(g) {
			continue
		}
		n := j.counts(g, true)
		for _, v := range g.active {
			if v.state != wWaiting || v.nested || v.provisional || len(v.members) == 0 || v.fastSaid {
				continue
			}
			lo, _, _ := j.workClass(v)
			if r, _ := j.admit(g, lo, n, true); r != "" {
				continue
			}
			v.fastWait += dt
			if v.fastWait > j.p.FastLinkWait {
				v.fastSaid = true
				j.violatef(
					RuleFastLink,
					v.id,
					g.name,
					"waited %v while the link was fast and a place was free",
					v.fastWait,
				)
			}
		}
	}
}

// heldNote lists the work that holds a place in g besides w, for the reports: id, class, state of its place.
func (j *judge) heldNote(g *group, except *work) string {
	var parts []string
	for _, v := range g.active {
		if v != except && v.state == wRunning && !v.nested && !v.freed && !v.yielded && !(v.maybeHeld) {
			parts = append(parts, fmt.Sprintf("id %d %v", v.id, v.class))
		}
	}
	return fmt.Sprintf("limit %d, held by %s", except.g.budget.Total.Places, strings.Join(parts, ", "))
}

// trackBacklogs notes the queues of every group at the present time: a view that expires or a lowering changes the
// class of work between two events, and the wait of a class begins then, not at the next event.
func (j *judge) trackBacklogs() {
	for _, g := range j.gorder {
		j.trackBacklog(g)
	}
}

// raiseLevel raises the level of class c to at least to, and notes why, for the reports. The level falls only when
// a class goes idle: then it is set to the highest counter.
func (g *group) raiseLevel(c Class, to int64, why string) {
	idle := strings.Contains(why, "idle")
	if !idle && to <= g.level[c] {
		return
	}
	g.levelLog[c] = append(g.levelLog[c], fmt.Sprintf("%d -> %d: %s", g.level[c], to, why))
	if len(g.levelLog[c]) > keepNotes {
		g.levelLog[c] = g.levelLog[c][len(g.levelLog[c])-keepNotes:]
	}
	g.level[c] = to
}
