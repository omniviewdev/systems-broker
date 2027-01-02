package linksched

import (
	"context"
	"errors"
	"math"
	"time"
)

type grantKey struct{}

// grantCtx is the context of work under a grant. It carries the grant and, if
// the request has a RunTimeout, the deadline that starts with the work.
type grantCtx struct {
	context.Context

	g  *Grant
	dl time.Time
}

func (c *grantCtx) Value(key any) any {
	if _, ok := key.(grantKey); ok {
		return c.g
	}
	return c.Context.Value(key)
}

func (c *grantCtx) Deadline() (time.Time, bool) {
	d, ok := c.Context.Deadline()
	if c.dl.IsZero() || ok && !c.dl.Before(d) {
		return d, ok
	}
	return c.dl, true
}

func (c *grantCtx) Err() error {
	err := c.Context.Err()
	if err != nil && errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	return err
}

// Context returns the context of the work: the caller's context, RunTimeout
// from the start, and the grant itself for nested work. Work that is joined
// runs under a context of its own, which carries only the grant and the request.
func (w *Grant) Context() context.Context {
	s := w.s
	s.mu.Lock()
	defer s.unlock()
	return s.contextOf(w)
}

// contextOf returns the context of a grant and makes it when it is the first call.
// The caller holds the lock.
func (s *Scheduler) contextOf(w *Grant) context.Context {
	if w.ctx != nil {
		return w.ctx
	}
	base := w.baseCtx
	gc := &grantCtx{Context: base, g: w}
	if rt := w.req.RunTimeout; rt > 0 && w.parent == nil {
		cctx, cancel := context.WithCancelCause(base)
		gc.Context, gc.dl = cctx, w.grantAt.Add(rt)
		prev := w.cancel
		w.cancel = func(cause error) {
			cancel(cause)
			if prev != nil {
				prev(cause)
			}
		}
		now := s.clock.Now()
		w.runCancel, w.runLeft = cancel, rt-now.Sub(w.grantAt)
		if w.state == gHolding {
			s.runArm(w, now)
		}
	}
	w.ctx = gc
	return gc
}

// runArm starts the time limit of work that holds a place, on the clock of the scheduler. The
// limit stays after Close: running work keeps its grant, and its limit with it.
// The caller holds the lock.
func (s *Scheduler) runArm(w *Grant, now time.Time) {
	if w.runCancel == nil {
		return
	}
	w.runFrom = now
	if w.runLeft <= 0 {
		w.runCancel(context.DeadlineExceeded)
		return
	}
	s.tseq++
	w.runEnt = &tentry{at: now.Add(w.runLeft), seq: s.tseq, idx: -1, keep: true, fire: func(time.Time) {
		w.runEnt, w.runLeft = nil, 0
		w.runCancel(context.DeadlineExceeded)
	}}
	s.pushTimer(w.runEnt)
}

// runPause stops the time limit while the work holds no place: the time without one does not count.
func (s *Scheduler) runPause(w *Grant, now time.Time) {
	if w.runEnt != nil {
		s.delTimer(w.runEnt)
		w.runEnt = nil
		w.runLeft -= now.Sub(w.runFrom)
	}
}

// Class returns the class the work runs in now.
func (w *Grant) Class() Class {
	w.s.mu.Lock()
	defer w.s.unlock()
	return w.class
}

// Raise moves the work to a higher class. A lower or equal class is ignored.
func (w *Grant) Raise(c Class) {
	s := w.s
	s.mu.Lock()
	s.raise(w, c)
	s.unlock()
}

// raise moves running work to a higher class. The caller holds the lock.
func (s *Scheduler) raise(w *Grant, c Class) {
	if w.parent != nil && c.valid() && c < w.ownClass && w.state.granted() { // nested: its own class, not the grant's
		w.ownClass = c
		w.class = nestedClass(w)
		s.dispatchAll(w.g) // a transfer that sleeps may now go at once
		return
	}
	if !c.valid() || c >= w.class || !w.state.granted() {
		return
	}
	if w.parent == nil {
		s.moveCharge(w, c)
	}
	if w.state == gQueued { // it waits for a place again, in the queue of its class: move it
		w.g.dequeue(w)
		w.class = c
		w.g.enqueue(w, s.clock.Now())
		s.dispatchAll(w.g)
		return
	}
	if w.parent != nil || w.state != gHolding {
		w.class = c
		s.dispatchAll(w.g) // a transfer that sleeps may now go at once
		return
	}
	g := w.g
	if w.class.tier() > 0 {
		g.runLower--
	}
	g.run[w.class]--
	w.class = c
	g.run[c]++
	if c.tier() > 0 {
		g.runLower++
	}
	s.dispatchAll(g)
}

// moveCharge moves what the estimate of a running piece still holds in the counter of its key to
// the key in class c: the bytes its chunks booked stay where they were booked, and what comes later,
// also the correction at Done, goes to the class it has then. The caller holds the lock.
func (s *Scheduler) moveCharge(w *Grant, c Class) {
	g, from := w.g, w.chargeC
	if from == 0 || from == c {
		return
	}
	m := satAdd(w.estRem, w.callPart)
	oq := &g.q[from]
	if kq := oq.key(w.req.Key); kq != nil {
		kq.counter = max(kq.counter-m, 0)
		kq.running--
		oq.running--
		oq.forget(kq)
	}
	nq := &g.q[c]
	kq := nq.key(w.req.Key)
	kq.counter = satAdd(kq.counter, m)
	kq.running++
	nq.running++
	w.chargeC = c
}

// ChunkSize returns the size of the next chunk of a transfer that asks for
// budget with [Grant.Wait]: the bytes that the link moves in 250 ms, at least
// 4 KiB and at most 256 KiB. While the throughput is not known, or its samples
// are old, it starts at the lower bound and doubles with each chunk that the
// grant got, so that a transfer starts gently and grows. It is zero for work that has ended.
func (w *Grant) ChunkSize() int64 {
	s := w.s
	s.mu.Lock()
	defer s.unlock()
	if !w.state.granted() {
		return 0
	}
	g := w.g
	now := s.clock.Now()
	rate := s.rate(g)
	if g.budgetActive(now) {
		if r := budgetRate(&g.budget, w.class); r > 0 && (rate == 0 || r < rate) {
			rate = r
		}
	}
	lo, hi := s.tun.ChunkMin, s.tun.ChunkMax
	if rate <= 0 && w.class == ClassBulk && g.lk.state == StateConstrained && !g.budgetActive(now) &&
		w.chunked >= unsentBytes {
		// Nothing measured: the chunk follows the pace in force, so that it comes back early.
		pace := min(s.bulkRate(g)*max(g.probe.mult, probeDrain), s.unmeasuredCap())
		return min(max(int64(pace*s.tun.ChunkTime.Seconds()), lo), hi)
	}
	if rate <= 0 || g.lk.state == StateUnknown || g.stale(now, s.tun.SampleMaxAge) {
		n := lo
		for i := 0; i < min(w.nchunks, maxGrowth) && n < hi; i++ {
			n *= 2
		}
		return min(n, hi)
	}
	n := int64(rate * s.tun.ChunkTime.Seconds())
	return min(max(n, lo), hi)
}

const maxGrowth = 16

// budgetRate returns the lowest byte rate that a budget sets for class c, or zero.
func budgetRate(b *Budget, c Class) float64 {
	r := float64(0)
	for _, v := range [...]int64{b.Total.BytesPerSecond, b.PerClass[c].BytesPerSecond} {
		if v > 0 && (r == 0 || float64(v) < r) {
			r = float64(v)
		}
	}
	return r
}

// Done reports the end of the work and frees the place. Calls after the first are ignored.
func (w *Grant) Done(u Usage) {
	s := w.s
	s.mu.Lock()
	s.finish(w, u)
	s.unlock()
}

// doneAuto ends work that a wrapper ran: it books the duration from the grant and one call, and no
// call when nested work booked calls: those are its cost.
func (w *Grant) doneAuto() {
	s := w.s
	s.mu.Lock()
	w.noCall = w.nused > 0
	s.finish(w, Usage{Duration: s.clock.Now().Sub(w.grantAt)})
	s.unlock()
}

// finish ends a granted grant: Done. A Wait that waits gets ErrDone. The caller holds the lock.
func (s *Scheduler) finish(w *Grant, u Usage) {
	if !w.state.granted() {
		return
	}
	now := s.clock.Now()
	if w.state == gHolding {
		s.freePlace(w, now)
	}
	s.leaveChunk(w, ErrDone)
	s.move(w, gDone)
	w.doneGen = w.g.budGen
	if w.cancel != nil && w.runner != nil { // shared work: its context ends with it, under this lock, not later
		w.cancel(ErrDone)
	}
	s.tr.done(w, u)
	s.book(w, u, now)
	if w.parent != nil {
		s.dispatchAll(w.g) // its call may have changed the places of Constrained
		return
	}
	s.unjoin(w)
	if w.stop != nil {
		w.stop()
	}
	if w.cancel != nil && w.runner == nil {
		w.cancel(ErrDone)
	}
	s.dispatchAll(w.g)
}

// maxUsage bounds the bytes of one report: more is no measurement, and sums stay far from overflow.
const maxUsage = 1 << 50

// book adds the cost of finished work to the accounts of its class and key. The counter of the key
// has the estimate of the piece, less what the chunks took of it; it now takes the true cost instead.
func (s *Scheduler) book(w *Grant, u Usage, now time.Time) {
	g := w.g
	sent, recv := min(max(u.BytesSent, 0), maxUsage), min(max(u.BytesReceived, 0), maxUsage)
	bytes := satAdd(sent, recv)
	cost := bytes
	if !w.noCall {
		cost = satAdd(cost, s.callCost(g))
	}
	class := w.class
	if p := w.parent; p != nil {
		// Nested work counts for the grant that it runs under: its cost is added to that piece.
		p.nused++
		class = nestedClass(w)
		w.class = class
		nc := min(class, p.chargeC)                  // the higher of its own raised class and its grant's
		if kq := g.q[nc].key(p.req.Key); kq != nil { // the piece keeps it: its own end does not take it back
			kq.counter = satAdd(kq.counter, max(cost-w.chunked, 0)) // its chunks counted at once
			g.q[nc].forget(kq)
		}
	} else {
		q := &g.q[w.chargeC]
		kq := q.key(w.req.Key)
		kq.counter = max(satAdd(kq.counter, max(cost-w.charged, 0))+min(cost-w.charged, 0), 0)
		kq.running--
		q.running--
		q.forget(kq)
	}
	g.acct.add(w.grantAt, now, class, max(cost-w.chunked, 0)) // what the chunks did not book
	g.moved.add(w.grantAt, now, class, max(bytes-w.chunked, 0))
	g.costs[class] = satAdd(g.costs[class], cost)
	if class != ClassBulk {
		g.noteCall(bytes)
	}
	s.refreshPlaces(g, now)
	s.bookOver(w, max(bytes-w.chunked, 0), now)
}

// noteCall keeps the bytes of a finished call that was not Bulk, for the average call.
func (g *group) noteCall(n int64) {
	i := g.callN % callSamples
	if g.ncalls == callSamples {
		g.callSum -= g.calls[i]
	} else {
		g.ncalls++
	}
	g.calls[i] = n
	g.callSum += n
	g.callN++
}

// callCost is the fixed cost of one call in bytes: the bytes of a round trip at
// the measured throughput unless the tuning fixes it.
func (s *Scheduler) callCost(g *group) int64 {
	if s.tun.CallCost > 0 {
		return s.tun.CallCost
	}
	const lo, hi = 1 << 10, 1 << 20
	if g.lk.rateSet && g.lk.lastRTT > 0 {
		v := g.lk.rate * g.lk.lastRTT.Seconds()
		if v > hi {
			return hi
		}
		return max(int64(v), lo)
	}
	return defCallCost
}

// nestedClass is the class of nested work: the higher of its own raised class and the present class
// of the grant it runs under. A grant that is done keeps its last class, so nested work that outlives
// it keeps the class it had then; only a raise of its own lifts it further.
func nestedClass(w *Grant) Class {
	return min(w.ownClass, w.parent.class)
}

// nestedUnder returns a grant for work under a held grant of the same group.
// The caller holds the lock.
func (s *Scheduler) nestedUnder(ctx context.Context, r *Request) *Grant {
	pg, _ := ctx.Value(grantKey{}).(*Grant)
	// Work is nested while the grant it runs under still holds its work, also when that grant is
	// nested work that outlived the grant with the place.
	// A grant that sleeps for its pace or waits for its place again still runs its work; a freed
	// or finished one does not.
	if pg == nil || pg.s != s || pg.g.name != r.Group ||
		pg.state != gHolding && pg.state != gPacing && pg.state != gQueued {
		return nil
	}
	if pg.parent != nil { // work nested in nested work runs under, and counts for, the grant of the place
		pg = pg.parent
	}
	now := s.clock.Now()
	s.seq++
	ng := &Grant{s: s, g: pg.g, req: *r, class: pg.class, state: gHolding, seq: s.seq, grantAt: now,
		parent: pg, baseCtx: ctx, budGen: pg.g.budGen, ownClass: pg.class}
	ng.req.EstimatedBytes = 0
	s.traceGrant(ng)
	return ng
}

// finite returns f, or zero when it is not a finite number.
func finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}
