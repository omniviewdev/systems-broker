package linksched

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	lt "github.com/omniviewdev/systems-broker/pkg/linksched/linkschedtest"
)

// This file holds the driver that runs a workload of the judge against the
// scheduler, on the manual clock, and records the trace for the judge.
//
// The driver makes one call at a time and lets the scheduler settle before the
// next. Outputs are recorded where the scheduler decides them, through the
// internal tracer, so that the order of the trace is the order of the
// decisions. The goroutine that a request blocks in is checked against that
// record when the run ends.

type clockA struct{ *lt.Clock }

func (c clockA) NewTimer(d time.Duration) Timer { return c.Clock.NewTimer(d) }

type idKey struct{}

func withID(ctx context.Context, id lt.ID) context.Context {
	return context.WithValue(ctx, idKey{}, id)
}

func idOf(ctx context.Context) lt.ID {
	id, _ := ctx.Value(idKey{}).(lt.ID)
	return id
}

// dlCtx gives a context a deadline on the manual clock.
type dlCtx struct {
	context.Context

	dl time.Time
}

func (c dlCtx) Deadline() (time.Time, bool) { return c.dl, true }

// req is the driver's record of one request of the workload.
type req struct {
	ev           lt.Event
	ctx          context.Context
	cancel       context.CancelFunc
	grant        *Grant // its own grant, or the shared work that it owns
	work         *Grant // shared work that it takes part in
	finish       chan struct{}
	seen         bool
	ended        bool // ended with an error
	completed    bool // its work ended
	holding      bool // holds its own place
	nested       bool
	failErr      error
	pendingRaise lt.Class
	chunkIdx     int
	chunkWaiting bool
	t0           time.Duration
	returned     bool
	gotGrant     *Grant
	gotErr       error
}

type action struct {
	at   time.Duration
	prio int
	seq  int
	fn   func()
}

type stateRec struct {
	g  Group
	st State
}

type driver struct {
	t testing.TB
	// tolerate lists the findings that the run reports without failing: the disputes with the judge.
	tolerate func(v *lt.Violation, trace []lt.Event) bool
	clk      *lt.Clock
	s        *Scheduler
	params   lt.Params

	mu        sync.Mutex
	trace     []lt.Event
	reqs      map[lt.ID]*req
	grants    map[*Grant]lt.ID
	isGranted map[*Grant]bool
	doneSet   map[*Grant]bool
	agenda    []*action
	pokeCh    chan struct{}
	trStates  []stateRec
	obStates  []stateRec
	obsMu     sync.Mutex
	errs      []string
	wg        sync.WaitGroup
	pending   []*req
	dirty     bool
}

func newDriver(t testing.TB, p *lt.Params, tun *Tuning) *driver {
	t.Helper()
	d := &driver{
		t: t, clk: lt.NewClock(), params: *p,
		reqs: map[lt.ID]*req{}, grants: map[*Grant]lt.ID{}, isGranted: map[*Grant]bool{}, doneSet: map[*Grant]bool{},
		pokeCh: make(chan struct{}, 1),
	}
	s, err := New(Config{
		Places:   func(g Group) int { return p.Places(string(g)) },
		Clock:    clockA{d.clk},
		Observer: d,
		Tuning:   *tun,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	s.tr = d
	d.s = s
	return d
}

func (d *driver) poke() {
	select {
	case d.pokeCh <- struct{}{}:
	default:
	}
}

func (d *driver) failf(format string, args ...any) {
	d.mu.Lock()
	d.errs = append(d.errs, fmt.Sprintf(format, args...))
	d.mu.Unlock()
}

// waitFor blocks, without sleeping, until cond holds. A real-time guard turns a lost wake-up into a failure.
func (d *driver) waitFor(what string, cond func() bool) {
	d.t.Helper()
	guard := time.NewTimer(20 * time.Second)
	defer guard.Stop()
	for {
		d.mu.Lock()
		ok := cond()
		d.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-d.pokeCh:
		case <-guard.C:
			d.t.Fatalf("stuck waiting for %s at %v\n%s", what, d.clk.Since(), d.dump(30))
		}
	}
}

// quiet says whether the timekeeper has nothing left to do at this time.
func (d *driver) quiet() bool {
	s := d.s
	s.mu.Lock()
	defer s.mu.Unlock()
	k := &s.tk
	if k.dirty {
		return false
	}
	if !k.running {
		return true
	}
	// A timer that is due has fired and the timekeeper has not yet taken the lock to act on it.
	return k.parked && k.armed.After(d.clk.Now()) && (k.timer == nil || len(k.timer.C()) == 0)
}

func (d *driver) settle() {
	d.t.Helper()
	guard := time.NewTimer(20 * time.Second)
	defer guard.Stop()
	for !d.quiet() || !d.runnersEnded() {
		select {
		case <-d.pokeCh:
		case <-guard.C:
			d.t.Fatalf("the timekeeper did not settle at %v\n%s", d.clk.Since(), d.dump(30))
		}
	}
	d.checkArmed()
}

// runnersEnded says whether every shared work whose context ended (a time limit, a last caller that
// left) has ended too: its function returns on its own goroutine, and the trace must hold its end
// before the driver does anything else at this time.
func (d *driver) runnersEnded() bool {
	d.mu.Lock()
	var works []*Grant
	for w := range d.isGranted {
		if w.runner != nil && !d.doneSet[w] {
			works = append(works, w)
		}
	}
	d.mu.Unlock()
	d.s.mu.Lock()
	defer d.s.mu.Unlock()
	for _, w := range works {
		if w.ctx != nil && w.ctx.Err() != nil && w.state.granted() {
			return false
		}
	}
	return true
}

// checkArmed checks that a settled timekeeper waits for the earliest deadline.
func (d *driver) checkArmed() {
	// Another goroutine may act between the two reads (a caller that leaves, a shared work that
	// ends): a state that stays wrong over many looks is a fault, one look is not.
	var msg string
	for range 2000 {
		if msg = d.armedProblem(); msg == "" {
			return
		}
		runtime.Gosched()
	}
	d.failf("%s", msg)
}

// armedProblem says what is wrong with the earliest deadline of the scheduler and the timer of its
// timekeeper, or returns "".
func (d *driver) armedProblem() string {
	s := d.s
	s.mu.Lock()
	var top time.Time
	has := len(s.timers) > 0
	if has {
		top = s.timers[0].at
	}
	tk := s.tk
	n := len(s.timers)
	s.mu.Unlock()
	tm, hasT := d.clk.Next()
	// A timekeeper that is not parked, or was poked since, has not settled: nothing to say yet.
	if has && (!hasT || tm.After(top)) && tk.parked && !tk.dirty {
		return fmt.Sprintf(
			"at %v the earliest deadline is %v (%v, %d), the clock waits for %v (%v); keeper running=%v parked=%v dirty=%v armed=%v",
			d.clk.Since(),
			top.Sub(lt.Epoch),
			has,
			n,
			tm.Sub(lt.Epoch),
			hasT,
			tk.running,
			tk.parked,
			tk.dirty,
			tk.armed.Sub(lt.Epoch),
		)
	}
	return ""
}

func (d *driver) addLocked(e *lt.Event) int {
	e.At = d.clk.Since()
	d.trace = append(d.trace, *e)
	d.dirty = true
	return len(d.trace) - 1
}

func (d *driver) add(e *lt.Event) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.addLocked(e)
}

func (d *driver) dump(n int) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var b strings.Builder
	tail := d.trace[max(0, len(d.trace)-n):]
	for i := range tail {
		e := &tail[i]
		fmt.Fprintf(&b, "  %v %v id=%d class=%v grp=%s %+v\n", e.At, e.Kind, e.ID, e.Class, e.Group, summary(e))
	}
	return b.String()
}

func summary(e *lt.Event) string {
	switch e.Kind { //nolint:exhaustive // only these events have a detail to show
	case lt.EvFail:
		return fmt.Sprintf("err=%v waited=%v", e.Err, e.Waited)
	case lt.EvState:
		return fmt.Sprintf("state=%+v", e.State)
	case lt.EvJoin:
		return fmt.Sprintf("to=%d", e.To)
	}
	return ""
}

// ---- the tracer: decisions of the scheduler, recorded in order ----

func (d *driver) accepted(ctx context.Context, w *Grant) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r := d.reqs[idOf(ctx)]; r != nil {
		r.seen = true
		if w.runner != nil {
			r.work = w
		}
	}
	d.poke()
}

func deadlineOf(ctx context.Context) time.Duration {
	dl, ok := ctx.Deadline()
	if !ok {
		return lt.NoDeadline
	}
	return max(dl.Sub(lt.Epoch), 1)
}

func (d *driver) granted(first context.Context, w *Grant) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := idOf(first)
	r := d.reqs[id]
	d.grants[w], d.isGranted[w] = id, true
	ev := lt.Event{Kind: lt.EvGrant, ID: id, Class: lt.Class(w.class)}
	if w.parent == nil && w.runner == nil {
		ev.Deadline = deadlineOf(d.s.contextOf(w))
	}
	d.addLocked(&ev)
	r.seen, r.grant, r.holding = true, w, true
	if w.runner != nil {
		r.work = w
	}
	r.t0 = d.clk.Since()
	d.stepLocked(r)
}

func (d *driver) failed(ctx context.Context, g Group, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := idOf(ctx)
	r := d.reqs[id]
	if r == nil {
		d.errs = append(d.errs, fmt.Sprintf("failure %v for an unknown request", err))
		return
	}
	ev := lt.Event{Kind: lt.EvFail, ID: id, Group: string(g)}
	var we *WaitError
	switch {
	case errors.Is(err, ErrInvalidRequest):
		ev.Err = lt.ErrInvalid
	case errors.Is(err, ErrClosed):
		ev.Err = lt.ErrClosed
	case errors.As(err, &we):
		ev.Err, ev.Waited = lt.ErrWaitMax, we.Waited
		if we.Cause != nil {
			ev.Err = lt.ErrWaitDeadline
		}
	case errors.Is(err, context.Canceled):
		ev.Err = lt.ErrCanceled
	default:
		d.errs = append(d.errs, fmt.Sprintf("request %d ended with %v", id, err))
	}
	d.addLocked(&ev)
	r.seen, r.ended, r.failErr = true, true, err
}

func (d *driver) joined(ctx context.Context, w *Grant) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := idOf(ctx)
	r := d.reqs[id]
	to := idOf(w.c0.ctx)
	d.addLocked(&lt.Event{Kind: lt.EvJoin, ID: id, To: to})
	r.seen, r.work = true, w
}

// moved records the steps of a transfer between two chunks, as the scheduler tells them. The
// steps of the first grant and of the end are recorded by granted, failed and done.
func (d *driver) moved(w *Grant, from, to gstate) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := d.grants[w]
	r := d.reqs[id]
	switch {
	case w.parent != nil && to == gPacing: // nested work sleeps under the place of its parent: no place moves
		r.chunkWaiting = true
	case from == gHolding && (to == gPacing || to == gQueued): // the place is given back between two chunks
		r.holding, r.chunkWaiting = false, true
		d.addLocked(&lt.Event{Kind: lt.EvYield, ID: id})
		kind := lt.EvAsk
		if to == gPacing {
			kind = lt.EvPace
		}
		d.addLocked(&lt.Event{Kind: kind, ID: id})
	case from == gFreed && to == gPacing: // work that a cancel left without a place sleeps for its pace
		r.chunkWaiting = true
		d.addLocked(&lt.Event{Kind: lt.EvPace, ID: id})
	case from == gPacing && to == gQueued:
		d.addLocked(&lt.Event{Kind: lt.EvAsk, ID: id})
	case from == gQueued && to == gHolding:
		r.holding = true
		d.addLocked(&lt.Event{Kind: lt.EvRegrant, ID: id, Class: lt.Class(w.class)})
	case from == gHolding && to == gFreed: // a cancel freed the place: no yield
		r.holding = false
	}
}

func (d *driver) chunk(w *Grant, _ int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := d.grants[w]
	r := d.reqs[id]
	d.addLocked(&lt.Event{Kind: lt.EvChunkGrant, ID: id})
	r.chunkWaiting = false
	r.chunkIdx++
	d.stepLocked(r)
}

func (d *driver) state(g Group, st State) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addLocked(&lt.Event{Kind: lt.EvState, Group: string(g), State: convState(st)})
	d.trStates = append(d.trStates, stateRec{g, st})
	d.poke()
}

func (d *driver) heldLong(g Group, c Class, held time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.addLocked(&lt.Event{Kind: lt.EvHeldLong, Group: string(g), Class: lt.Class(c), Held: held})
	d.poke()
}

func (d *driver) done(w *Grant, u Usage) {
	d.mu.Lock()
	defer d.mu.Unlock()
	defer d.poke()
	id := d.grants[w]
	d.addLocked(&lt.Event{Kind: lt.EvDone, ID: id, Usage: lt.Usage{
		BytesSent: u.BytesSent, BytesReceived: u.BytesReceived, Duration: u.Duration, FirstByte: u.FirstByte,
	}})
	d.doneSet[w] = true
	for _, r := range d.reqs {
		if (r.grant == w || r.work == w) && !r.ended {
			r.completed, r.holding = true, false
		}
	}
}

func (d *driver) parked() { d.poke() }

// StateChanged and GrantHeldLong are the public observer; the driver checks that it saw what the tracer saw.
func (d *driver) StateChanged(g Group, st State) {
	d.obsMu.Lock()
	d.obStates = append(d.obStates, stateRec{g, st})
	d.obsMu.Unlock()
}

func (d *driver) GrantHeldLong(Group, Class, time.Duration) {}

func convState(st State) lt.State {
	return lt.State{
		Link:    lt.LinkState(st.Link),
		Since:   st.Since.Sub(lt.Epoch),
		Old:     st.Old,
		Stretch: st.Stretch,
		Budget:  st.Budget,
	}
}

// ---- agenda ----

const (
	prioDerived  = 0
	prioWorkload = 1
)

// schedLocked plans fn at a time. Actions at the same time and of the same priority go in the order of
// key: the index of a workload event, or the id of the request of a derived action, so that the order
// does not depend on the goroutine that planned it.
func (d *driver) schedLocked(at time.Duration, prio, key int, fn func()) {
	d.agenda = append(d.agenda, &action{at: at, prio: prio, seq: key, fn: fn})
}

func (d *driver) peek() *action {
	d.mu.Lock()
	defer d.mu.Unlock()
	var best *action
	for _, a := range d.agenda {
		if best == nil || a.at < best.at ||
			a.at == best.at && (a.prio < best.prio || a.prio == best.prio && a.seq < best.seq) {
			best = a
		}
	}
	return best
}

func (d *driver) remove(a *action) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if i := slices.Index(d.agenda, a); i >= 0 {
		d.agenda = slices.Delete(d.agenda, i, i+1)
	}
}

// stepLocked plans what a running request does next: a chunk, or its end.
func (d *driver) stepLocked(r *req) {
	plan := r.ev.Plan
	now := d.clk.Since()
	if plan.Chunks > 0 && r.chunkIdx < plan.Chunks {
		at := max(now, r.t0+plan.Run*time.Duration(r.chunkIdx)/time.Duration(plan.Chunks))
		d.schedLocked(at, prioDerived, int(r.ev.ID), func() { d.launchChunk(r) })
		return
	}
	d.schedLocked(max(now, r.t0+plan.Run), prioDerived, int(r.ev.ID), func() { d.finishRun(r) })
}

func (d *driver) launchChunk(r *req) {
	d.mu.Lock()
	w := r.grant
	if d.doneSet[w] {
		d.mu.Unlock()
		return
	}
	n := (r.ev.Plan.Usage.BytesSent + r.ev.Plan.Usage.BytesReceived) / int64(r.ev.Plan.Chunks)
	idx := r.chunkIdx
	d.mu.Unlock()
	d.add(&lt.Event{Kind: lt.EvChunk, ID: r.ev.ID, Bytes: n})
	d.wg.Go(func() {
		err := w.Wait(r.ctx, n)
		if err != nil {
			// A cancel or Close ended the wait: the work ends now.
			d.mu.Lock()
			r.chunkWaiting = false
			r.chunkIdx = r.ev.Plan.Chunks
			d.stepLocked(r)
			d.mu.Unlock()
			d.poke()
		}
	})
	d.waitFor(fmt.Sprintf("chunk %d of request %d", idx, r.ev.ID), func() bool {
		return r.chunkWaiting || r.chunkIdx > idx || r.chunkIdx >= r.ev.Plan.Chunks
	})
}

func (d *driver) finishRun(r *req) {
	d.mu.Lock()
	w := r.grant
	if w == nil || d.doneSet[w] {
		d.mu.Unlock()
		return
	}
	u := r.ev.Plan.Usage
	d.mu.Unlock()
	w.Done(Usage{BytesSent: u.BytesSent, BytesReceived: u.BytesReceived, Duration: u.Duration, FirstByte: u.FirstByte})
	if r.finish != nil {
		close(r.finish)
	}
}

// ---- the run ----

func (d *driver) run(events []lt.Event) {
	d.t.Helper()
	d.mu.Lock()
	for i := range events {
		e := &events[i]
		d.schedLocked(e.At, prioWorkload, i, func() { d.apply(e) })
	}
	d.mu.Unlock()
	for iter := 0; ; iter++ {
		if iter > 2_000_000 {
			d.t.Fatalf("the run does not end\n%s", d.dump(30))
		}
		act := d.peek()
		tm, hasT := d.clk.Next()
		switch {
		case act == nil && !hasT:
			d.snapshots()
			d.finalChecks()
			return
		case hasT && (act == nil || tm.Sub(lt.Epoch) <= act.at):
			d.advanceTo(tm)
			d.settle()
		default:
			d.advanceTo(lt.Epoch.Add(act.at))
			d.settle()
			d.remove(act)
			act.fn()
			d.settle()
			d.afterStep()
			d.settle() // a raise can grant work and arm its time limit
		}
	}
}

// advanceTo moves the clock; it records the snapshots of the time that ends first.
func (d *driver) advanceTo(t time.Time) {
	// A timekeeper that still works on a deadline reads the clock: moving it now would make its timer late.
	if !d.quiet() {
		d.failf("the clock was moved to %v while the timekeeper had work at %v", t.Sub(lt.Epoch), d.clk.Since())
	}
	if t.After(d.clk.Now()) {
		d.snapshots()
	}
	d.clk.AdvanceTo(t)
}

// snapshots records one snapshot per group, if something happened since the last ones.
func (d *driver) snapshots() {
	d.mu.Lock()
	dirty := d.dirty
	d.dirty = false
	d.mu.Unlock()
	if !dirty {
		return
	}
	// The snapshot and its place in the trace are one step: the scheduler lock is held while the
	// events are added, so that no decision of the scheduler lands between them. The tracer takes
	// the locks in the same order (scheduler, then driver).
	s := d.s
	s.mu.Lock()
	now := s.clock.Now()
	groups := make([]GroupSnapshot, 0, len(s.groups))
	for _, g := range s.groups {
		groups = append(groups, s.snapshotOf(g, now))
	}
	slices.SortFunc(groups, func(a, b GroupSnapshot) int { return strings.Compare(string(a.Group), string(b.Group)) })
	d.mu.Lock()
	for i := range groups {
		g := &groups[i]
		d.addLocked(&lt.Event{Kind: lt.EvSnapshot, Group: string(g.Group), Snapshot: lt.Snapshot{
			Places:     g.Places,
			Waiting:    convCounts(g.Waiting),
			Running:    convCounts(g.Running),
			State:      convState(g.State),
			OverBudget: g.OverBudget,
		}})
	}
	d.mu.Unlock()
	s.mu.Unlock()
	d.mu.Lock()
	d.dirty = false
	d.mu.Unlock()
}

func convCounts(m map[Class]int) map[lt.Class]int {
	out := make(map[lt.Class]int, len(m))
	for c, n := range maps.All(m) {
		out[lt.Class(c)] = n
	}
	return out
}

// afterStep applies the raises that waited for a grant.
func (d *driver) afterStep() {
	d.mu.Lock()
	pend := d.pending
	d.pending = nil
	d.mu.Unlock()
	for _, r := range pend {
		d.raiseReq(r, r.pendingRaise)
	}
}

func (d *driver) apply(e *lt.Event) {
	switch e.Kind { //nolint:exhaustive // the workload makes input events only
	case lt.EvRequest:
		d.request(e)
	case lt.EvRaise:
		d.mu.Lock()
		r := d.reqs[e.ID]
		d.mu.Unlock()
		if r != nil {
			d.raiseReq(r, e.Class)
		}
	case lt.EvCancel:
		d.mu.Lock()
		r := d.reqs[e.ID]
		d.mu.Unlock()
		if r != nil {
			d.cancelReq(r)
		}
	case lt.EvViewSet:
		d.viewSet(e)
	case lt.EvViewClose:
		d.add(e)
		d.s.CloseView(ViewID(e.View))
	case lt.EvSample:
		d.add(e)
		d.s.Observe(
			Group(e.Group),
			Sample{
				Kind:  SampleKind(e.Sample.Kind),
				At:    sampleTime(d.clk, &e.Sample),
				Time:  e.Sample.Time,
				Bytes: e.Sample.Bytes,
			},
		)
	case lt.EvBudget:
		d.add(e)
		d.s.SetBudget(Group(e.Group), convBudget(&e.Budget))
	case lt.EvClose:
		d.add(e)
		if err := d.s.Close(); err != nil {
			d.failf("Close: %v", err)
		}
		d.waitFor("chunk waits to end after Close", func() bool {
			for _, r := range d.reqs {
				if r.chunkWaiting {
					return false
				}
			}
			return true
		})
	default:
		d.failf("unexpected input event %v", e.Kind)
	}
}

// sampleTime is the time of a sample: the time of the clock, or the time that the trace gives it.
func sampleTime(c *lt.Clock, s *lt.Sample) time.Time {
	if s.HasAt {
		return lt.Epoch.Add(s.At)
	}
	return c.Now()
}

func convBudget(b *lt.Budget) Budget {
	if b.Until == 0 && b.Total == (lt.Limit{}) && len(b.PerClass) == 0 {
		return Budget{}
	}
	out := Budget{Until: lt.Epoch.Add(b.Until), Total: Limit(b.Total)}
	if len(b.PerClass) > 0 {
		out.PerClass = make(map[Class]Limit, len(b.PerClass))
		for c, l := range maps.All(b.PerClass) {
			out.PerClass[Class(c)] = Limit(l)
		}
	}
	return out
}

func (d *driver) viewSet(e *lt.Event) {
	idx := d.add(e)
	res := make([]Resource, len(e.Resources))
	for i, r := range e.Resources {
		res[i] = Resource(r)
	}
	err := d.s.SetView(ViewID(e.View), View{Resources: res, Front: e.Front}, e.TTL)
	d.mu.Lock()
	switch {
	case err == nil:
	case errors.Is(err, ErrLimit):
		d.trace[idx].Err = lt.ErrLimit
	default:
		d.errs = append(d.errs, fmt.Sprintf("SetView: %v", err))
	}
	d.mu.Unlock()
}

// holderLocked returns the grant that a request holds, for work that runs under it.
// Shared work whose callers all left runs under a cancelled context: nothing can nest under it.
func (d *driver) holderLocked(p *req) *Grant {
	var h *Grant
	switch {
	case p.grant != nil && p.holding && !d.doneSet[p.grant]:
		h = p.grant
	case p.work != nil && d.isGranted[p.work] && !d.doneSet[p.work]:
		h = p.work
	}
	if h != nil && h.runner != nil && !d.liveMembersLocked(h) {
		return nil
	}
	return h
}

func (d *driver) liveMembersLocked(w *Grant) bool {
	for _, r := range d.reqs {
		if r.work == w && !r.ended && !r.completed {
			return true
		}
	}
	return false
}

func (d *driver) request(e *lt.Event) {
	r := &req{ev: *e, finish: make(chan struct{})}
	base := d.parentContext(r)
	d.mu.Lock()
	d.reqs[e.ID] = r
	d.mu.Unlock()
	cctx, cancel := context.WithCancel(base)
	r.cancel = cancel
	r.ctx = withID(cctx, e.ID)
	if e.Deadline > 0 {
		r.ctx = dlCtx{Context: r.ctx, dl: lt.Epoch.Add(e.Deadline)}
	}
	d.add(&r.ev)
	rq := Request{
		Class: Class(e.Class), Group: Group(e.Group), Key: Key(e.Key), EstimatedBytes: e.EstimatedBytes,
		MaxWait: e.MaxWait, RunTimeout: e.RunTimeout,
	}
	for _, x := range e.Resources {
		rq.Resources = append(rq.Resources, Resource(x))
	}
	if e.Join == "" {
		d.wg.Go(func() { d.callAcquire(r, &rq) })
	} else {
		d.wg.Go(func() { d.callDo(r, &rq) })
	}
	d.waitFor(fmt.Sprintf("request %d to be decided", e.ID), func() bool { return r.seen })
}

// parentContext returns the context for a request: the context of the grant that its parent holds, when
// the workload makes it nested and the grant can carry work, else a plain one. It sets r.nested.
func (d *driver) parentContext(r *req) context.Context {
	if r.ev.Parent == 0 {
		return context.Background()
	}
	d.mu.Lock()
	var h *Grant
	if p := d.reqs[r.ev.Parent]; p != nil {
		h = d.holderLocked(p)
	}
	d.mu.Unlock()
	if h != nil {
		// A grant whose context ended, by RunTimeout or a cancel, has nothing to nest under.
		if base := h.Context(); base.Err() == nil {
			if string(h.g.name) == r.ev.Group {
				r.nested = true
				return base
			}
			// The grant of another group: work under it is asked for in the normal way. Its cancel and its
			// deadline are not the work's, so that the trace knows every cancel.
			return context.WithoutCancel(base)
		}
	}
	r.ev.Parent = 0
	return context.Background()
}

func (d *driver) callAcquire(r *req, rq *Request) {
	g, err := d.s.Acquire(r.ctx, *rq)
	d.mu.Lock()
	r.gotGrant, r.gotErr, r.returned = g, err, true
	d.mu.Unlock()
	d.poke()
}

func (d *driver) callDo(r *req, rq *Request) {
	nested := r.nested
	fn := func(c context.Context) (int, error) {
		if nested {
			<-r.finish
			return 1, nil
		}
		select {
		case <-r.finish:
			return 1, nil
		case <-c.Done():
			return 0, c.Err()
		}
	}
	_, err := Do(r.ctx, d.s, *rq, r.ev.Join, fn)
	d.mu.Lock()
	r.gotErr, r.returned = err, true
	d.mu.Unlock()
	d.poke()
}

func (d *driver) raiseReq(r *req, c lt.Class) {
	d.mu.Lock()
	if r.ended || r.completed {
		d.mu.Unlock()
		return
	}
	var target *Grant
	switch {
	case r.grant != nil && r.holding:
		target = r.grant
	case r.work != nil && d.isGranted[r.work] && !d.doneSet[r.work]:
		target = r.work
	}
	if target == nil {
		if r.pendingRaise == 0 || c < r.pendingRaise {
			r.pendingRaise = c
		}
		d.pending = append(d.pending, r)
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	d.add(&lt.Event{Kind: lt.EvRaise, ID: r.ev.ID, Class: c})
	target.Raise(Class(c))
}

func (d *driver) cancelReq(r *req) {
	d.add(&lt.Event{Kind: lt.EvCancel, ID: r.ev.ID})
	d.mu.Lock()
	ended, completed := r.ended || r.completed, false
	grant, work, holding, chunk := r.grant, r.work, r.holding, r.chunkWaiting
	d.mu.Unlock()
	_ = completed
	r.cancel()
	switch {
	case ended:
	case work != nil:
		d.waitFor("a caller of shared work to leave", func() bool { return r.ended || r.completed })
		d.waitForAbandonedWork(work)
	case grant != nil && grant.parent == nil && holding:
		d.waitFor("the place of a cancelled grant", func() bool { return !r.holding || r.completed })
	case grant == nil:
		d.waitFor("a waiting request to leave", func() bool { return r.ended })
	}
	if chunk {
		d.waitFor("a chunk wait to end", func() bool { return !r.chunkWaiting })
	}
}

// waitForAbandonedWork waits for shared work that lost its last caller while it runs: its fn ends and frees the place.
func (d *driver) waitForAbandonedWork(w *Grant) {
	d.mu.Lock()
	live := false
	for _, r := range d.reqs {
		if r.work == w && !r.ended && !r.completed {
			live = true
		}
	}
	running := d.isGranted[w] && !d.doneSet[w]
	d.mu.Unlock()
	if running && !live {
		d.waitFor("abandoned shared work to end", func() bool { return d.doneSet[w] })
	}
}

// ---- checks at the end ----

func (d *driver) finalChecks() {
	d.t.Helper()
	d.mu.Lock()
	for _, r := range d.reqs {
		close0(r.finish)
	}
	d.mu.Unlock()
	d.waitGroup()
	d.mu.Lock()
	var errs []string
	errs = append(errs, d.errs...)
	for _, r := range d.reqs {
		errs = append(errs, d.checkReturn(r)...)
	}
	d.mu.Unlock()
	errs = append(errs, d.checkObserver()...)
	for _, g := range d.s.Snapshot().Groups {
		for c, n := range g.Running {
			if n != 0 {
				errs = append(errs, fmt.Sprintf("group %s: %d places of class %v left at the end", g.Group, n, c))
			}
		}
		for c, n := range g.Waiting {
			if n != 0 {
				errs = append(errs, fmt.Sprintf("group %s: %d waiting of class %v left at the end", g.Group, n, c))
			}
		}
	}
	errs = append(errs, d.checkGoroutines()...)
	if len(errs) > 0 {
		d.t.Fatalf("driver checks failed:\n%s", strings.Join(errs, "\n"))
	}
	trace := d.copyTrace()
	for _, v := range lt.Check(trace, d.params) {
		if d.tolerate != nil && d.tolerate(&v, trace) {
			d.t.Logf("disputed finding, not counted: %v", v)
			continue
		}
		d.t.Errorf("judge: %v", v)
	}
	if d.t.Failed() {
		d.t.Logf("trace tail:\n%s", d.dump(60))
	}
}

func close0(c chan struct{}) {
	select {
	case <-c:
	default:
		close(c)
	}
}

func (d *driver) copyTrace() []lt.Event {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.trace)
}

// checkReturn compares what the goroutine of a request got with what the scheduler decided.
func (d *driver) checkReturn(r *req) []string {
	id := r.ev.ID
	if !r.returned {
		return []string{fmt.Sprintf("request %d never returned", id)}
	}
	if r.ev.Join != "" {
		if r.completed && r.gotErr != nil &&
			(errors.Is(r.gotErr, context.Canceled) || errors.Is(r.gotErr, context.DeadlineExceeded)) {
			return nil // the caller left, or the work hit its time limit, as its result came
		}
		if r.ended != (r.gotErr != nil) {
			return []string{fmt.Sprintf("request %d: scheduler ended=%v, Do returned %v", id, r.ended, r.gotErr)}
		}
		return nil
	}
	switch {
	case r.ended && !errors.Is(r.gotErr, r.failErr):
		return []string{fmt.Sprintf("request %d: scheduler said %v, Acquire returned %v", id, r.failErr, r.gotErr)}
	case !r.ended && (r.gotErr != nil || r.gotGrant != r.grant):
		return []string{
			fmt.Sprintf("request %d: scheduler granted %p, Acquire returned %p, %v", id, r.grant, r.gotGrant, r.gotErr),
		}
	}
	return nil
}

func (d *driver) checkObserver() []string {
	d.obsMu.Lock()
	defer d.obsMu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	if !slices.Equal(statesOf(d.obStates), statesOf(d.trStates)) {
		return []string{fmt.Sprintf("the observer saw %d state changes, the scheduler made %d, or in another order",
			len(d.obStates), len(d.trStates))}
	}
	return nil
}

func statesOf(rs []stateRec) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = fmt.Sprintf("%s %v", r.g, r.st)
	}
	return out
}

// checkGoroutines says whether goroutines of this scheduler are left. It lets the others run
// and looks again, so that a goroutine that is about to end is not counted.
func (d *driver) checkGoroutines() []string {
	mark := fmt.Sprintf("(%p", d.s)
	var left []string
	for range 100000 {
		left = left[:0]
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		for g := range strings.SplitSeq(string(buf), "\n\n") {
			if strings.Contains(g, "linksched.(*Scheduler)") && strings.Contains(g, mark) ||
				strings.Contains(g, "linksched.(*call[") && strings.Contains(g, "run(") {
				left = append(left, g)
			}
		}
		if len(left) == 0 {
			return nil
		}
		runtime.Gosched()
	}
	return []string{"goroutines left:\n" + strings.Join(left, "\n\n")}
}

// workloadParams returns the parameters of the judge and the tuning of the core, the same numbers.
func workloadParams(seed uint64) (lt.Params, Tuning) {
	p := lt.ProposedParams(1)
	places := func(g string) int {
		n := 0
		for _, c := range g {
			n = int(c-'0') + 1
		}
		return int((uint64(n)+seed)%6) - 1 // -1 to 4: the scheduler and the judge take at least one
	}
	p.Places = places
	return p, Tuning{CallCost: p.CallCost}
}

// runWorkload runs one workload against the scheduler, judges the trace and returns it.
func runWorkload(t testing.TB, seed uint64, events []lt.Event) []lt.Event {
	t.Helper()
	return runWorkloadWith(t, seed, events, nil)
}

func runWorkloadWith(
	t testing.TB,
	seed uint64,
	events []lt.Event,
	tolerate func(*lt.Violation, []lt.Event) bool,
	off ...lt.Rule,
) []lt.Event {
	t.Helper()
	p, tun := workloadParams(seed)
	if len(off) > 0 {
		p.Off = make(map[lt.Rule]bool, len(off))
		for _, r := range off {
			p.Off[r] = true
		}
	}
	d := newDriver(t, &p, &tun)
	d.tolerate = tolerate
	d.run(events)
	return d.copyTrace()
}

// shrink makes the pieces of a workload small, so that a starved share shows: a
// piece costs about as much as a call, and many fit in the window of a share.
func shrink(events []lt.Event) []lt.Event {
	out := slices.Clone(events)
	for i := range out {
		e := &out[i]
		if e.Kind != lt.EvRequest {
			continue
		}
		e.Plan.Run = max(e.Plan.Run/20, 10*time.Millisecond)
		e.Plan.Usage.BytesReceived = min(e.Plan.Usage.BytesReceived, 2048)
		e.Plan.Usage.BytesSent = min(e.Plan.Usage.BytesSent, 512)
		e.Plan.Usage.Duration = e.Plan.Run
		e.Plan.Usage.FirstByte = e.Plan.Run / 4
		e.EstimatedBytes = min(e.EstimatedBytes, 2048)
	}
	return out
}

// waitGroup waits for the goroutines of the driver; a real-time guard turns a goroutine that never ends into a failure.
func (d *driver) waitGroup() {
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	guard := time.NewTimer(20 * time.Second)
	defer guard.Stop()
	select {
	case <-done:
	case <-guard.C:
		buf := make([]byte, 1<<18)
		buf = buf[:runtime.Stack(buf, true)]
		d.t.Fatalf("goroutines of the driver do not end\n%s", buf)
	}
}
