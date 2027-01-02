package linksched

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Scheduler orders the work of one plugin process. Its methods are safe for concurrent use.
type Scheduler struct {
	tun    Tuning
	clock  Clock
	obs    Observer
	places func(Group) int
	tr     tracer // noTrace but under tests

	mu         sync.Mutex
	closed     bool
	seq        uint64
	tseq       uint64
	groups     map[Group]*group
	glist      []*group      // the groups in the order they were made, so that a pass over them is the same each time
	gone       int           // dropped groups still in glist
	asked      map[Group]int // places that the plugin gave for groups that are about to be made
	views      map[ViewID]*view
	res        map[Resource]*resVis
	hidden     []hiddenItem
	hiddenEnt  *tentry
	joins      map[joinKey]*Grant
	resHead    *Grant // waiting work that carries resources, by rnext/rprev
	timers     timerHeap
	tk         keeper
	held       heldList
	heldEnt    *tentry
	startq     []*Grant
	outbox     []obsEvent
	delivering bool
	faulted    bool // a refused step of a grant was reported
}

// New returns a scheduler. It starts no goroutine until work arrives.
func New(cfg Config) (*Scheduler, error) { //nolint:gocritic // the signature is the contract's
	if cfg.Places == nil {
		return nil, errors.New("linksched: Config.Places is nil")
	}
	tun := cfg.Tuning
	tun.withDefaults()
	if err := tun.validate(); err != nil {
		return nil, err
	}
	s := &Scheduler{
		tun:    tun,
		clock:  cfg.Clock,
		obs:    cfg.Observer,
		places: cfg.Places,
		tr:     noTrace{},
		groups: make(map[Group]*group),
		asked:  make(map[Group]int),
		views:  make(map[ViewID]*view),
		res:    make(map[Resource]*resVis),
		joins:  make(map[joinKey]*Grant),
	}
	if s.clock == nil {
		s.clock = sysClock{}
	}
	s.tk.wake = make(chan struct{}, 1)
	return s, nil
}

// group holds the state of one network path.
type group struct {
	name      Group
	base      int // places in StateNormal
	cplaces   int // places in StateConstrained, looked at again with each finished call
	placesAt  time.Time
	q         [numClasses]classQueue
	waiting   int
	qseq      uint64
	run       [numClasses]int // running grants by class; nested and released grants are not counted
	runTotal  int
	runLower  int
	costs     [numClasses]int64
	acct      shareAcct // the cost of work by class, for the shares
	moved     shareAcct // the bytes of work by class, for the pace of Bulk
	probe     probe
	ihLast    Class
	frontRun  int
	lk        linkModel
	pub       State
	pubSet    bool
	budget    Budget
	hasBud    bool
	budgetAt  time.Time
	budEnt    *tentry
	pace      pacing
	pacing    []*Grant           // transfers in state gPacing, in the order they began to sleep
	budBytes  int64              // bytes that the budget in force did not let go
	overAtSet bool               // more work held places when the budget was set than its places allow
	freedRun  [numClasses]int    // freed work by class: no place, but running until Done
	budGen    uint64             // counts SetBudget calls
	calls     [callSamples]int64 // bytes of the last finished calls that were not Bulk
	callN     int
	ncalls    int
	callSum   int64
	staleEnt  *tentry
	dropEnt   *tentry // when the group is dropped if it stays without work
	gone      bool    // dropped: no longer in the table of groups
}

// group returns the state of a group and makes it when it is new. The caller holds the lock.
func (s *Scheduler) group(name Group) *group {
	if g := s.groups[name]; g != nil {
		return g
	}
	n, ok := s.asked[name]
	if !ok { // every entry asks before it locks, so this is only a guard
		n = s.callPlaces(name)
	}
	delete(s.asked, name)
	g := &group{name: name, base: n}
	g.cplaces = g.base
	g.acct = shareAcct{t0: s.clock.Now(), win: s.tun.ShareWindow}
	g.moved = g.acct
	s.groups[name] = g
	s.glist = append(s.glist, g)
	return g
}

// lockFor locks the scheduler. When the group is new, it asks the plugin for its places first,
// outside the lock, so that the callback may call the scheduler.
func (s *Scheduler) lockFor(name Group) {
	s.mu.Lock()
	if _, ok := s.groups[name]; ok || name == "" || len(name) > maxNameBytes || s.closed {
		return
	}
	if _, ok := s.asked[name]; ok {
		return
	}
	s.mu.Unlock()
	n := s.callPlaces(name)
	s.mu.Lock()
	if len(s.asked) >= maxAsked { // names that never became groups
		clear(s.asked)
	}
	s.asked[name] = n
}

// callPlaces asks the plugin for the places of a group. A panic or a number
// below one counts as one place.
func (s *Scheduler) callPlaces(name Group) int {
	n := 1
	func() {
		defer func() { _ = recover() }()
		n = max(s.places(name), 1)
	}()
	return n
}

// gstate is the life of a grant: one state, changed only under the lock by [Scheduler.move], which
// refuses a step that the table does not have and tells the tracer of each step where it happens.
//
//	from            to       function                  when
//	waiting         holding  start                     the work is picked for a free place
//	waiting         done     dropCaller, closeWaiting  its last caller left, or Close
//	holding         pacing   toPacing                  the next chunk must wait for its pace or a paused budget
//	holding         queued   toQueued                  work of a higher class waits for lack of a place
//	pacing          queued   paceDue                   the time of the chunk has come
//	pacing          holding  paceDue                   the same for nested work, which has no place to ask for
//	queued          holding  restart                   it is picked for a free place again
//	holding         freed    cancelGrant               the context of the grant ended
//	pacing, queued  freed    stopChunk                 the context of the grant or of Wait ended, or Close
//	freed           pacing   toPacing                  a chunk of work without a place must wait for its pace
//	pacing          freed    paceDue                   its time has come: the chunk goes, still without a place
//	granted         done     finish                    Done
//
// Only holding counts in the places of the group. A Wait waits exactly while the grant is pacing or
// queued, and has its answer when the grant leaves these states. Nested work runs under the place
// of its parent and has none of its own: it is holding, or pacing while its chunk waits.
type gstate uint8

const (
	gWaiting gstate = iota // queued for its first place
	gHolding               // holds a place
	gPacing                // a transfer without a place sleeps until its chunk may go
	gQueued                // a transfer without a place waits in the queue of its class for one
	gFreed                 // the place was freed by a cancel or Close; the work runs on without one until Done
	gDone                  // ended: Done, or the wait for the first place failed
)

// granted says whether the work got its place and has not ended.
func (st gstate) granted() bool { return st >= gHolding && st < gDone }

// steps returns the states that the table of gstate lets a grant go to from st, one bit each.
func (st gstate) steps() uint8 {
	switch st {
	case gWaiting:
		return 1<<gHolding | 1<<gDone
	case gHolding:
		return 1<<gPacing | 1<<gQueued | 1<<gFreed | 1<<gDone
	case gPacing:
		return 1<<gQueued | 1<<gHolding | 1<<gFreed | 1<<gDone
	case gQueued:
		return 1<<gHolding | 1<<gFreed | 1<<gDone
	case gFreed:
		return 1<<gPacing | 1<<gDone
	case gDone:
	}
	return 0
}

// move takes a grant to the state to. A step that the table does not have is a fault of the
// scheduler: it panics under a test, and is not taken otherwise. The caller holds the lock.
func (s *Scheduler) move(w *Grant, to gstate) {
	from := w.state
	if from.steps()&(1<<to) == 0 {
		err := fmt.Errorf("linksched: grant %d cannot go from state %d to %d", w.seq, from, to)
		if s.traced() {
			panic(err)
		}
		if !s.faulted && s.obs != nil { // told once: the counters of the scheduler may be wrong from here
			s.faulted = true
			s.outbox = append(s.outbox, obsEvent{fault: err})
		}
		return
	}
	w.state = to
	// Freed work holds no place, and runs until Done, also while it sleeps for its pace: Snapshot counts it.
	if after := to == gFreed || to == gPacing && w.freedIn; w.parent == nil && after != w.freedIn {
		if after {
			w.freedC = w.class
			w.g.freedRun[w.freedC]++
		} else {
			w.g.freedRun[w.freedC]--
		}
		w.freedIn = after
	}
	s.tr.moved(w, from, to)
}

// Grant is the place that one piece of work holds.
type Grant struct {
	s     *Scheduler
	g     *group
	req   Request
	class Class
	state gstate
	seq   uint64
	front bool

	grantAt     time.Time
	budGen      uint64 // the SetBudget count of the group when it was granted
	abovePlaces bool   // it took a place above the places of the budget in force at its grant
	freedC      Class  // the class in which it was freed, while it runs on without a place
	freedIn     bool   // counted in freedRun
	ownClass    Class  // nested work: the class it was granted in, or raised to
	doneGen     uint64 // the SetBudget count of the group when it was done
	charged     int64  // what the counters of its key hold for this piece
	callPart    int64  // the cost of the call in charged, which a raise moves with the estimate
	chargeC     Class
	estRem      int64 // the part of the estimate that the chunks have not taken yet
	chunked     int64 // bytes of chunks that were booked already

	next, prev   *Grant
	qseq         uint64 // the order in which it was queued
	kq           *keyq
	rnext, rprev *Grant
	inRes        bool

	c0      caller
	members []*caller // joined work: the callers that wait for it
	ready   chan struct{}
	err     error

	parent *Grant // nested work: the grant that it runs under
	nused  int    // calls that nested work booked under this grant
	noCall bool   // the end of the work books no call of its own

	cw        *chunkReq // the Wait that waits: set exactly while the state is gPacing or gQueued
	baseCtx   context.Context
	ctx       context.Context
	cancel    context.CancelCauseFunc
	stop      func() bool
	runCancel context.CancelCauseFunc // ends the work when its time limit has passed
	runEnt    *tentry                 // the time limit while the work holds a place
	runLeft   time.Duration           // what is left of RunTimeout
	runFrom   time.Time               // when the limit last started to run

	heldPrev, heldNext *Grant
	inHeld             bool

	jkey   joinKey
	joined bool
	runner runner

	nchunks int // chunks that the grant asked for
}

type runner interface{ run(g *Grant) }

// caller is one request: an Acquire, or one caller of Do.
type caller struct {
	ctx   context.Context
	class Class
	res   []Resource
	at    time.Time
	maxAt time.Time // time of MaxWait, or zero
	dl    time.Time // deadline of the context, or zero
	ent   *tentry
	wake  chan struct{}
	err   error
	left  bool
}

func (s *Scheduler) validate(r *Request) error {
	if !r.Class.valid() || r.Group == "" || len(r.Group) > maxNameBytes || len(r.Key) > maxNameBytes {
		return ErrInvalidRequest
	}
	return nil
}

// Acquire waits for a place and returns its grant. Under a context that holds
// a grant of the same group, it returns at once and counts for that grant.
func (s *Scheduler) Acquire(
	ctx context.Context,
	r Request, //nolint:gocritic // the signature is the contract's
) (*Grant, error) {
	s.lockFor(r.Group)
	if err := s.refuse(ctx, &r); err != nil {
		s.unlock()
		return nil, err
	}
	if ng := s.nestedUnder(ctx, &r); ng != nil {
		s.unlock()
		return ng, nil
	}
	now := s.clock.Now()
	g := s.group(r.Group)
	w := s.newGrant(ctx, g, &r, now)
	g.enqueue(w, now)
	s.trackRes(w)
	s.dispatch(g, now)
	if w.state != gWaiting {
		s.unlock()
		return w, nil
	}
	w.ready = make(chan struct{})
	s.armLimit(w, &w.c0, now)
	s.tr.accepted(ctx, w)
	s.unlock()
	return w.await(ctx)
}

// refuse returns the error of a request that cannot start: it is invalid, the
// scheduler is closed, or its context has ended. The caller holds the lock.
func (s *Scheduler) refuse(ctx context.Context, r *Request) error {
	var err error
	switch {
	case s.validate(r) != nil:
		err = ErrInvalidRequest
	case s.closed:
		err = ErrClosed
	default:
		if err = ctx.Err(); err == nil {
			return nil
		}
	}
	s.tr.failed(ctx, r.Group, err)
	return err
}

// newGrant makes the queue entry of a request. The caller holds the lock.
func (s *Scheduler) newGrant(ctx context.Context, g *group, r *Request, now time.Time) *Grant {
	s.seq++
	w := &Grant{s: s, g: g, req: *r, seq: s.seq}
	w.req.EstimatedBytes = max(w.req.EstimatedBytes, 0)
	w.c0 = s.newCaller(ctx, r, now)
	w.baseCtx = ctx
	w.refreshClass(now)
	return w
}

func (s *Scheduler) newCaller(ctx context.Context, r *Request, now time.Time) caller {
	c := caller{ctx: ctx, class: r.Class, res: r.Resources, at: now}
	if r.MaxWait > 0 {
		c.maxAt = now.Add(r.MaxWait)
	}
	if d, ok := ctx.Deadline(); ok {
		c.dl = d
	}
	return c
}

// await waits for the grant of a queued request.
func (w *Grant) await(ctx context.Context) (*Grant, error) {
	select {
	case <-w.ready:
		// The place was handed over, or the wait failed, before ready was closed; w.err is not
		// written after that, so the caller needs no second pass through the lock.
		if w.err != nil {
			return nil, w.err
		}
		return w, nil
	case <-ctx.Done():
	}
	s := w.s
	s.mu.Lock()
	var err error
	switch {
	case w.state == gWaiting:
		err = s.leaveWaiting(w, &w.c0, ctx.Err())
	case w.err != nil: // the wait failed
		err = w.err
	}
	s.unlock()
	if err != nil {
		return nil, err
	}
	return w, nil
}

// leaveWaiting takes a caller that gives up out of its queued work and returns
// its error. The caller holds the lock.
func (s *Scheduler) leaveWaiting(w *Grant, c *caller, cause error) error {
	now := s.clock.Now()
	err := cause
	if w.state == gWaiting && errors.Is(cause, context.DeadlineExceeded) {
		err = &WaitError{Class: c.class, Group: w.g.name, Waited: now.Sub(c.at), Cause: context.DeadlineExceeded}
	}
	s.dropCaller(w, c, err)
	return err
}

// armLimit sets the deadline of a waiting caller: MaxWait and the deadline of its context.
func (s *Scheduler) armLimit(w *Grant, c *caller, now time.Time) {
	at, ok := c.limit()
	if !ok {
		return
	}
	c.ent = s.addTimer(at, func(now time.Time) { s.limitHit(w, c, now) })
	_ = now
}

// limit returns the earlier of the two limits of a waiting caller.
func (c *caller) limit() (time.Time, bool) {
	switch {
	case !c.maxAt.IsZero() && !c.dl.IsZero():
		if c.dl.After(c.maxAt) {
			return c.maxAt, true
		}
		return c.dl, true
	case !c.maxAt.IsZero():
		return c.maxAt, true
	case !c.dl.IsZero():
		return c.dl, true
	}
	return time.Time{}, false
}

// limitHit ends the wait of a caller whose limit has come. It runs under the lock.
func (s *Scheduler) limitHit(w *Grant, c *caller, now time.Time) {
	c.ent = nil
	if w.state != gWaiting || c.left {
		return
	}
	var cause error
	if !c.dl.IsZero() && !now.Before(c.dl) && (c.maxAt.IsZero() || !c.dl.After(c.maxAt)) {
		cause = context.DeadlineExceeded
	}
	err := &WaitError{Class: c.class, Group: w.g.name, Waited: now.Sub(c.at), Cause: cause}
	s.dropCaller(w, c, err)
}

// dropCaller takes a caller out of waiting work, ends its wait with err, and
// cancels the work when no caller is left. The caller holds the lock.
func (s *Scheduler) dropCaller(w *Grant, c *caller, err error) {
	s.tr.failed(c.ctx, w.g.name, err)
	c.left = true
	c.err = err
	s.delTimer(c.ent)
	c.ent = nil
	if w.members == nil {
		s.abandon(w)
		w.err = err
		s.move(w, gDone)
		if w.ready != nil {
			close(w.ready)
		}
		return
	}
	w.removeMember(c)
	if c.wake != nil {
		close(c.wake)
	}
	if len(w.members) == 0 {
		s.abandon(w)
		s.move(w, gDone)
		return
	}
	now := s.clock.Now()
	s.requeue(w, now)
	s.dispatch(w.g, now)
}

// abandon takes waiting work out of the queue and out of the join table.
func (s *Scheduler) abandon(w *Grant) {
	if w.state == gWaiting {
		w.g.dequeue(w)
		s.untrackRes(w)
	}
	s.unjoin(w)
	s.dispatch(w.g, s.clock.Now())
}

// capacity is what a group allows at the moment.
type capacity struct {
	places  int
	floorOn bool
	budget  *Budget
}

func (s *Scheduler) capacity(g *group, now time.Time) capacity {
	cp := capacity{places: g.base}
	if g.lk.state == StateConstrained {
		cp.floorOn = true
		cp.places = g.cplaces // looked at again with each finished call and transfer sample (old samples: Normal's)
	}
	if g.budgetActive(now) {
		cp.budget, cp.floorOn = &g.budget, true
	}
	return cp
}

func (g *group) budgetActive(now time.Time) bool {
	return g.hasBud && now.Before(g.budget.Until)
}

// admit says whether work of class c may take a place now.
func (s *Scheduler) admit(g *group, c Class, now time.Time) bool {
	return s.admitWith(g, c, now, false)
}

// admitWith is admit; keep says that the work already holds the place, as a transfer between two
// chunks: then the rule that a transfer in Constrained takes a place only beside no other does not
// apply, since it takes none.
func (s *Scheduler) admitWith(g *group, c Class, now time.Time, keep bool) bool {
	cp := s.capacity(g, now)
	limit := cp.places
	if c.floorClass() {
		return g.runTotal < limit
	}
	if b := cp.budget; b != nil {
		if b.Total.Paused || b.PerClass[c].Paused {
			return false
		}
		if n := b.PerClass[c].Places; n > 0 && g.run[c] >= n {
			return false
		}
		if n := b.Total.Places; n > 0 && n < limit {
			limit = n
		}
	}
	if g.runTotal >= limit {
		return false
	}
	if c == ClassBulk && !keep && g.lk.state == StateConstrained && !s.bulkMayStart(g, limit, now) {
		return false
	}
	return !cp.floorOn || limit < 2 || g.runLower < limit-1
}

// dispatch grants places while work waits and a place is free. The caller holds the lock.
func (s *Scheduler) dispatch(g *group, now time.Time) {
	for g.waiting > 0 {
		w := s.pick(g, now)
		if w == nil {
			return
		}
		s.start(w, now)
	}
	if g.runTotal == 0 && len(g.pacing) == 0 {
		s.armDrop(g, now)
	}
}

// granted counts the pieces of a group that were granted and are not done, freed ones too.
func (g *group) granted() int {
	n := 0
	for c := range g.q {
		n += g.q[c].running
	}
	return n
}

// armDrop sets the time at which a group without work is dropped: when its samples are as old as
// the age limit, or that limit from now when it has none. The caller holds the lock.
func (s *Scheduler) armDrop(g *group, now time.Time) {
	if s.tun.SampleMaxAge <= 0 || g.gone {
		return
	}
	at := now.Add(s.tun.SampleMaxAge)
	if g.lk.hasSample {
		at = g.lk.lastSample.Add(s.tun.SampleMaxAge)
	}
	if g.dropEnt != nil && g.dropEnt.idx >= 0 && !at.After(g.dropEnt.at) {
		return
	}
	if g.dropEnt == nil {
		g.dropEnt = &tentry{idx: -1, fire: func(now time.Time) { s.dropGroup(g, now) }}
	}
	s.setTimer(g.dropEnt, at)
}

// dropGroup forgets a group that has nothing left to keep: no work, no budget, no judged link state
// (its last known state stays, section 6), and
// samples older than the age limit. Its keys go with it: what a key that waits for nothing owes
// is at most one piece, and a key that comes back after such a silence begins at the level.
// A later request makes the group new, as Unknown. The caller holds the lock.
func (s *Scheduler) dropGroup(g *group, now time.Time) {
	if g.granted() > 0 || g.runTotal > 0 || g.waiting > 0 || len(g.pacing) > 0 ||
		g.budgetActive(now) ||
		g.lk.state != StateUnknown ||
		g.lk.hasSample && !g.stale(now, s.tun.SampleMaxAge) {
		return // it has work again, or a budget, or new samples: armDrop looks again when it is idle
	}
	s.delTimer(g.staleEnt)
	s.delTimer(g.budEnt)
	delete(s.groups, g.name)
	g.gone = true
	if s.gone++; 2*s.gone > len(s.glist) {
		s.glist = slices.DeleteFunc(s.glist, func(x *group) bool { return x.gone })
		s.gone = 0
	}
}

// pick chooses the next work to start, or nil when none may start.
func (s *Scheduler) pick(g *group, now time.Time) *Grant {
	c := s.nextClass(g, now, 0)
	if c == 0 {
		return nil
	}
	if c.floorClass() {
		g.ihLast = c
	}
	return s.pickFromClass(g, c)
}

// nextClass is the class that the order of section 4 and 5 gives a free place of g now, or zero:
// the highest class that waits and may start, Interactive and Health in turn, and a class below
// its minimum share first. Work of class also counts as waiting: a transfer between two chunks; then
// the classes below it do not count, since between two chunks only a higher class takes the place.
func (s *Scheduler) nextClass(g *group, now time.Time, also Class) Class {
	var adm [numClasses]bool
	top, last := Class(0), ClassBulk
	if also != 0 {
		last = also
	}
	for c := ClassInteractive; c <= last; c++ {
		if (g.q[c].n > 0 || c == also) && s.admitWith(g, c, now, c == also) {
			adm[c] = true
			if top == 0 {
				top = c
			}
		}
	}
	if top == 0 {
		return 0
	}
	c := top
	if adm[ClassInteractive] && adm[ClassHealth] {
		c = ClassInteractive
		if g.ihLast == ClassInteractive {
			c = ClassHealth
		}
	}
	if sc := s.shareFirst(g, &adm, top, now); sc != 0 {
		c = sc
	}
	return c
}

// shareFirst returns the class below its minimum share that goes before the
// class top, or zero. The shares are the only exception to the order. On the last place of a group,
// or its only place, a share does not go before Interactive or Health work, unless the work of the
// share has waited for a whole share window.
func (s *Scheduler) shareFirst(g *group, adm *[numClasses]bool, top Class, now time.Time) Class {
	if (!adm[ClassBackground] || top >= ClassBackground) && (!adm[ClassBulk] || top >= ClassBulk) {
		return 0
	}
	by, tot := g.acct.window(now, s.tun.ShareWindow)
	for _, c := range [...]Class{ClassBackground, ClassBulk} {
		if c < top || !adm[c] || !s.below(g, &by, tot, c, now) {
			continue
		}
		if top.floorClass() && g.runTotal >= s.capacity(g, now).places-1 &&
			s.waited(g, c, now) < s.tun.ShareWindow {
			if c == ClassBackground { // both below their share: Background first, so Bulk does not go before it
				return 0
			}
			continue
		}
		return c
	}
	return 0
}

// start gives a place to waiting work. The caller holds the lock.
func (s *Scheduler) start(w *Grant, now time.Time) {
	g := w.g
	if w.state == gQueued {
		s.restart(w, now)
		return
	}
	w.charged, w.chargeC = s.charge(w), w.class
	w.callPart = w.charged - w.estRem
	q := &g.q[w.class]
	kq := w.kq
	q.level = max(q.level, kq.counter) // the piece begins with the counter of its key
	kq.counter = satAdd(kq.counter, w.charged)
	kq.running++
	q.running++
	g.dequeue(w)
	if q.n > 0 { // the class got a place: its work waits again from now
		q.since = now
	}
	s.untrackRes(w)
	s.stopLimits(w)
	w.grantAt = now
	w.budGen = g.budGen
	w.abovePlaces = s.abovePlaces(g, now)
	s.move(w, gHolding)
	s.takePlace(w, now)
	if w.runner != nil {
		s.startShared(w)
	}
	if w.req.RunTimeout > 0 { // the time limit starts with the grant, not with the first look at the context
		s.contextOf(w)
	}
	if w.runner != nil {
		s.traceGrant(w)
		s.startq = append(s.startq, w)
		return
	}
	s.traceGrant(w)
	if w.ready != nil {
		close(w.ready)
	}
	if w.c0.ctx.Done() != nil {
		w.stop = context.AfterFunc(w.c0.ctx, func() { s.cancelGrant(w) })
	}
}

// stopLimits cancels the deadlines of the callers of work that starts.
func (s *Scheduler) stopLimits(w *Grant) {
	s.delTimer(w.c0.ent)
	w.c0.ent = nil
	for _, c := range w.members {
		s.delTimer(c.ent)
		c.ent = nil
	}
}

// tier returns the rank of a class in the order of section 4: Interactive and Health share the first.
func (c Class) tier() int {
	if c == ClassInteractive {
		return 0
	}
	return int(c) - int(ClassHealth)
}

// cancelGrant frees the place of a grant whose context was cancelled: holding to freed, or ends the
// Wait of a transfer that has no place.
func (s *Scheduler) cancelGrant(w *Grant) {
	s.mu.Lock()
	switch w.state {
	case gHolding:
		s.freePlace(w, s.clock.Now())
		s.move(w, gFreed)
		s.dispatchAll(w.g)
	case gPacing, gQueued:
		s.stopChunk(w, context.Canceled)
	case gWaiting, gFreed, gDone:
	}
	s.unlock()
}

// takePlace counts the place that a grant takes. The caller holds the lock.
func (s *Scheduler) takePlace(w *Grant, now time.Time) {
	g := w.g
	g.run[w.class]++
	g.runTotal++
	if w.class.tier() > 0 {
		g.runLower++
	}
	s.heldAdd(w, now)
}

// freePlace gives back the place of a grant that holds one: its time limit stops while it has
// none. Nested work holds no place of its own. The caller holds the lock.
func (s *Scheduler) freePlace(w *Grant, now time.Time) {
	s.runPause(w, now)
	if w.parent != nil {
		return
	}
	g := w.g
	g.run[w.class]--
	g.runTotal--
	if w.class.tier() > 0 {
		g.runLower--
	}
	s.heldDel(w)
}

// dispatchAll grants places and looks again at the transfers that sleep for their pace, after a
// change that may let them go. The caller holds the lock.
func (s *Scheduler) dispatchAll(g *group) {
	now := s.clock.Now()
	s.dispatch(g, now)
	s.wakePacing(g, now)
}

// unlock releases the lock, delivers the events for the observer, and starts
// the goroutines of work that was granted.
func (s *Scheduler) unlock() {
	if len(s.outbox) > 0 && !s.delivering && s.obs != nil {
		s.delivering = true
		for len(s.outbox) > 0 {
			batch := s.outbox
			s.outbox = nil
			s.mu.Unlock()
			s.deliver(batch)
			s.mu.Lock()
		}
		s.delivering = false
	}
	starts := s.startq
	s.startq = nil
	s.mu.Unlock()
	for _, w := range starts {
		go w.runner.run(w)
	}
}

// Close ends every waiting request with ErrClosed and stops all goroutines.
// Running work keeps its grant until it reports that it is done.
func (s *Scheduler) Close() error {
	s.mu.Lock()
	if s.closed {
		s.unlock()
		return nil
	}
	s.closed = true
	for _, g := range s.glist {
		if !g.gone {
			s.closeGroup(g)
		}
	}
	s.timers.keepOnly(func(e *tentry) bool { return e.keep })
	// The timekeeper goes on only for the time limits of work that still runs, and ends with the last.
	ends := s.tk.running && len(s.timers) == 0
	if ends {
		s.poke()
	}
	done := s.tk.done
	s.unlock()
	if ends {
		<-done
	}
	return nil
}

// closeGroup ends the waiting work and the chunk waits of a group.
func (s *Scheduler) closeGroup(g *group) {
	for c := ClassInteractive; c <= ClassBulk; c++ {
		for g.q[c].n > 0 {
			w := g.q[c].active[0].head(false)
			s.closeWaiting(w)
		}
	}
	for len(g.pacing) > 0 {
		s.stopChunk(g.pacing[0], ErrClosed)
	}
}

// closeWaiting ends queued work with ErrClosed.
func (s *Scheduler) closeWaiting(w *Grant) {
	if w.state == gQueued {
		s.stopChunk(w, ErrClosed)
		return
	}
	s.abandonClosed(w)
	if w.members == nil {
		s.tr.failed(w.c0.ctx, w.g.name, ErrClosed)
		w.err = ErrClosed
		s.move(w, gDone)
		if w.ready != nil {
			close(w.ready)
		}
		return
	}
	for _, c := range w.members {
		s.tr.failed(c.ctx, w.g.name, ErrClosed)
		c.left, c.err = true, ErrClosed
		close(c.wake)
	}
	w.members = nil
	s.move(w, gDone)
}

func (s *Scheduler) abandonClosed(w *Grant) {
	w.g.dequeue(w)
	s.untrackRes(w)
	s.unjoin(w)
}

// bulkMayStart says whether a transfer may take a place in a Constrained group. A transfer holds at
// most one place, and does not take the last place below the floor while Background waits and
// is below its minimum share.
func (s *Scheduler) bulkMayStart(g *group, limit int, now time.Time) bool {
	if g.run[ClassBulk] >= 1 {
		return false
	}
	lowerCap := max(limit-1, 1) // a group of one place has no floor place
	if g.runLower < lowerCap-1 || g.q[ClassBackground].n == 0 || !s.admit(g, ClassBackground, now) {
		return true
	}
	by, tot := g.acct.window(now, s.tun.ShareWindow)
	return !s.below(g, &by, tot, ClassBackground, now)
}

// restart gives a place again to a transfer that gave it back between two chunks: queued to holding.
// Its Wait goes on at once with the chunk. The caller holds the lock.
func (s *Scheduler) restart(w *Grant, now time.Time) {
	g := w.g
	q := &g.q[w.class]
	q.level = max(q.level, w.kq.counter) // it begins again with the counter of its key; its cost was booked
	g.dequeue(w)
	if q.n > 0 { // the class got a place: its work waits again from now
		q.since = now
	}
	s.move(w, gHolding)
	s.takePlace(w, now)
	s.runArm(w, now)
	s.chunkStep(w, now)
}

// waited is how long the work of class c has waited: since its queue filled or since the class last
// got a place, whichever is later. A class with no queue, such as a transfer between its chunks
// that holds its place, has not waited.
func (s *Scheduler) waited(g *group, c Class, now time.Time) time.Duration {
	if g.q[c].since.IsZero() {
		return 0
	}
	return now.Sub(g.q[c].since)
}
