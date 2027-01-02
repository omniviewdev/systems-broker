package linksched

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"time"
)

// pacing holds the earliest time of the next chunk, for the limits that pace by bytes per second.
type pacing struct {
	total time.Time
	class [numClasses]time.Time
	bulk  time.Time // Constrained: the next chunk of a transfer
}

// chunkReq is the Wait of a transfer that waits without a place: for its pace, for the end of a
// pause, or in the queue of its class. The scheduler decides each of its steps under the lock, at the
// moment of their cause, and the goroutine of the Wait only takes the answer.
type chunkReq struct {
	n       int64
	yielded bool          // it gave its place back once in this Wait
	from    gstate        // pacing: holding or freed, the state in which it began to sleep
	at      time.Time     // pacing: the time from which the chunk may go
	ent     *tentry       // pacing: the deadline of at
	answer  chan struct{} // closed with the answer
	err     error
}

// SetBudget sets the budget of a group. A zero Budget removes it.
func (s *Scheduler) SetBudget(g Group, b Budget) {
	s.lockFor(g)
	defer s.unlock()
	if s.closed || g == "" || len(g) > maxNameBytes {
		return
	}
	gr := s.group(g)
	now := s.clock.Now()
	gr.budBytes = 0
	gr.budGen++ // the work that runs now ran before this budget
	s.delTimer(gr.budEnt)
	gr.budEnt = nil
	gr.pace.total, gr.pace.class = time.Time{}, [numClasses]time.Time{} // the pace of Bulk outside a budget stays
	if b.zero() {
		gr.hasBud, gr.budget = false, Budget{}
	} else {
		gr.hasBud, gr.budgetAt = true, now
		gr.budget = sanitizeBudget(&b)
		gr.overAtSet = gr.budget.Total.Places > 0 && gr.runTotal > gr.budget.Total.Places
		if gr.budget.Until.After(now) {
			gr.budEnt = s.addTimer(gr.budget.Until, func(at time.Time) { s.budgetEnds(gr, at) })
		}
	}
	s.publish(gr, now)
	s.dispatchAll(gr)
}

// budgetEnds frees what a budget held back when it runs out. It runs under the lock.
func (s *Scheduler) budgetEnds(g *group, now time.Time) {
	g.budEnt = nil
	g.budBytes = 0
	s.publish(g, now)
	s.dispatchAll(g)
}

// sanitizeBudget copies a budget and drops what cannot mean anything: negative
// limits, and entries for the classes of the floor.
func sanitizeBudget(b *Budget) Budget {
	out := Budget{Until: b.Until, Total: cleanLimit(b.Total)}
	if len(b.PerClass) > 0 {
		out.PerClass = make(map[Class]Limit, len(b.PerClass))
		for c, l := range maps.All(b.PerClass) {
			if c.valid() && !c.floorClass() {
				out.PerClass[c] = cleanLimit(l)
			}
		}
	}
	return out
}

func cleanLimit(l Limit) Limit {
	l.BytesPerSecond = max(l.BytesPerSecond, 0)
	l.Places = max(l.Places, 0)
	return l
}

// ErrDone is the error of [Grant.Wait] for work that has ended.
var ErrDone = errors.New("linksched: the work has ended")

// errWaiting is the error of a Wait while another Wait of the same grant waits.
var errWaiting = errors.New("linksched: Wait called while another Wait of the grant waits")

// Wait asks for budget for the next n bytes of a transfer that can be
// interrupted. It returns at once for Interactive and Health work, and on a
// link that is not constrained while no budget holds and no one waits that a
// place of the transfer would let start. A transfer holds no place while it
// waits for its pace or for the end of a pause, and gives its place back for
// work of a higher class that waits for lack of one; it then asks for a place
// again as Bulk. When ctx ends meanwhile, the transfer goes on without a place
// until Done. It returns ErrDone for work that has ended. When ctx has ended
// before the call, a chunk that may go at once goes, and one that would have to
// wait is not taken: Wait returns the error of ctx. Calls must not overlap.
func (w *Grant) Wait(ctx context.Context, n int64) error {
	s := w.s
	s.mu.Lock()
	n = max(n, 0)
	now := s.clock.Now()
	switch w.state {
	case gWaiting, gDone:
		s.unlock()
		return ErrDone
	case gPacing, gQueued:
		s.unlock()
		return errWaiting
	case gHolding, gFreed:
	}
	cw := &chunkReq{n: n, answer: make(chan struct{})}
	w.cw = cw
	s.chunkStep(w, now)
	if w.cw == cw && ctx.Err() != nil { // the chunk must wait, and ctx has already ended: decided here, not by a race
		s.stopChunk(w, ctx.Err())
	}
	s.unlock()
	select {
	case <-cw.answer:
		return cw.err
	case <-ctx.Done():
	}
	s.mu.Lock()
	if w.cw == cw {
		s.stopChunk(w, ctx.Err())
	}
	s.unlock()
	return cw.err
}

// chunkStep decides the chunk of a transfer that holds its place, or that a cancel or Close left
// without one: it goes now, the transfer sleeps for its pace, or it gives its place back for
// higher work. The caller holds the lock.
func (s *Scheduler) chunkStep(w *Grant, now time.Time) {
	cw := w.cw
	if w.parent != nil { // nested work: the higher of its own raised class and its root's present one
		w.class = nestedClass(w)
	}
	if w.class == ClassBulk && w.parent == nil {
		s.probeSelf(w.g, now)
	}
	at := s.chunkAt(w, now)
	switch {
	case at.After(now) && s.closed: // no timer runs any more: a transfer that would have to wait is told to stop
		s.answer(w, ErrClosed)
	case at.After(now):
		s.toPacing(w, at, now)
	case !cw.yielded && s.shouldYield(w):
		s.toQueued(w, now)
	default:
		s.commitChunk(w, cw.n, now)
		s.answer(w, nil)
	}
}

// answer ends the Wait of a grant with err. The caller holds the lock.
func (s *Scheduler) answer(w *Grant, err error) {
	cw := w.cw
	w.cw = nil
	cw.err = err
	close(cw.answer)
}

// toPacing: holding or freed to pacing. The transfer gives its place back and sleeps until at; the
// place goes on only after that. Nested work sleeps under the place of its parent, which it cannot
// give back, and freed work has none. The caller holds the lock.
func (s *Scheduler) toPacing(w *Grant, at, now time.Time) {
	g := w.g
	w.cw.from = w.state
	held := w.state == gHolding && w.parent == nil
	if w.state == gHolding {
		s.freePlace(w, now)
	}
	s.move(w, gPacing)
	w.cw.at = at
	w.cw.ent = &tentry{idx: -1, fire: func(now time.Time) { s.paceDue(w, now) }}
	s.setTimer(w.cw.ent, at)
	g.pacing = append(g.pacing, w)
	if held {
		s.dispatch(g, now)
	}
}

// toQueued: holding to queued. The transfer gives its place back for work of a higher class and
// asks for one again in the queue of its class. The caller holds the lock.
func (s *Scheduler) toQueued(w *Grant, now time.Time) {
	s.freePlace(w, now)
	s.enqueueChunk(w, now)
}

// paceDue: pacing to queued, when the time of the chunk has come; a sleep whose time moved on
// goes on to the new time. Work that has no place to ask for, nested or freed, goes back to the
// state it slept from, and its chunk goes. The caller holds the lock.
func (s *Scheduler) paceDue(w *Grant, now time.Time) {
	at := s.chunkAt(w, now)
	if at.After(now) {
		if !at.Equal(w.cw.at) || w.cw.ent.idx < 0 {
			w.cw.at = at
			s.setTimer(w.cw.ent, at)
		}
		return
	}
	s.unpace(w)
	if w.parent != nil || w.cw.from == gFreed {
		s.move(w, w.cw.from)
		s.commitChunk(w, w.cw.n, now)
		s.answer(w, nil)
		return
	}
	s.enqueueChunk(w, now)
}

// enqueueChunk queues a transfer that has no place, as asking for one again, and lets the places go.
// A transfer asks once per Wait: it does not give its place back again for others when it gets it.
func (s *Scheduler) enqueueChunk(w *Grant, now time.Time) {
	g := w.g
	w.cw.yielded = true
	g.enqueue(w, now)
	s.move(w, gQueued)
	s.dispatch(g, now)
}

// unpace takes a transfer out of the list of sleepers of its group and stops its deadline.
func (s *Scheduler) unpace(w *Grant) {
	g := w.g
	s.delTimer(w.cw.ent)
	w.cw.ent = nil
	if i := slices.Index(g.pacing, w); i >= 0 {
		g.pacing = slices.Delete(g.pacing, i, i+1)
	}
}

// wakePacing looks again at the transfers that sleep for their pace, in the order they began to,
// after a change of the budget, the link or the load. The caller holds the lock.
func (s *Scheduler) wakePacing(g *group, now time.Time) {
	for i := 0; i < len(g.pacing); {
		w := g.pacing[i]
		s.paceDue(w, now)
		if i < len(g.pacing) && g.pacing[i] == w {
			i++
		}
	}
}

// leaveChunk ends the Wait of a transfer without a place with err, and takes it out of its sleep or
// its queue. The caller holds the lock and moves the grant on.
func (s *Scheduler) leaveChunk(w *Grant, err error) {
	switch w.state {
	case gPacing:
		s.unpace(w)
	case gQueued:
		w.g.dequeue(w)
	case gWaiting, gHolding, gFreed, gDone:
		return
	}
	s.answer(w, err)
}

// stopChunk: pacing or queued to freed. The context of the grant or of its Wait ended, or Close came:
// the Wait ends with err, and the transfer goes on without a place until Done. The caller holds the lock.
func (s *Scheduler) stopChunk(w *Grant, err error) {
	s.leaveChunk(w, err)
	s.move(w, gFreed)
}

// shouldYield says whether a transfer gives its place back before its next chunk: when the order
// would give the free place to waiting work of a higher class, the transfer itself counted as
// waiting in its present class. The minimum share of a lower class takes only free places, never
// one between two chunks. It asks again in that class.
func (s *Scheduler) shouldYield(w *Grant) bool {
	g := w.g
	if s.closed || w.parent != nil || w.state != gHolding || g.waiting == 0 {
		return false
	}
	now := s.clock.Now()
	lower := w.class.tier() > 0
	g.run[w.class]--
	g.runTotal--
	if lower {
		g.runLower--
	}
	c := s.nextClass(g, now, w.class)
	g.run[w.class]++
	g.runTotal++
	if lower {
		g.runLower++
	}
	// Only to waiting work of a higher class: a minimum share of a lower class takes only free places.
	return c != 0 && c < w.class
}

// chunkAt returns the time from which the next chunk of w may go.
func (s *Scheduler) chunkAt(w *Grant, now time.Time) time.Time {
	g, c := w.g, w.class
	switch {
	case c.floorClass():
		return now
	case g.budgetActive(now):
		b := &g.budget
		if b.Total.Paused || b.PerClass[c].Paused {
			return b.Until
		}
		at := now
		if b.Total.BytesPerSecond > 0 && g.pace.total.After(at) {
			at = g.pace.total
		}
		if b.PerClass[c].BytesPerSecond > 0 && g.pace.class[c].After(at) {
			at = g.pace.class[c]
		}
		return at
	case c == ClassBulk && g.lk.state == StateConstrained:
		return laterOf(now, g.pace.bulk)
	}
	return now
}

// bulkRate is the throughput of the link for the pace of Bulk: measured, or the threshold of
// Constrained until it is.
func (s *Scheduler) bulkRate(g *group) float64 {
	if r := s.rate(g); r > 0 {
		return r
	}
	return max(g.probe.guess, firstRate)
}

// firstRate is where a transfer begins in Constrained while no throughput is measured, in bytes
// per second: a tenth of the slowest link of the baseline. The probe finds the rest.
const firstRate = 16 << 10

// minBulkRate is the lowest pace of a transfer in bytes per second: it always ends.
const minBulkRate = 1 << 10

// paceBulk moves the pace of Bulk in a Constrained group on by a chunk of n bytes that goes now.
// Bulk is paced only as far as other classes use the link in the same time (Clarified 2027-01): it
// goes at the measured throughput, less the bytes that the others moved in the last share window
// per second, and at least at its minimum share. Use of the link is bytes; the fixed cost of a call
// is for the shares, not for the pace.
//
// While no throughput is measured, the first unsentBytes of a transfer are not paced: they may lie in
// a buffer, so they are no evidence, and a short transfer is done before a pace could know more.
func (s *Scheduler) paceBulk(w *Grant, n int64, now time.Time) {
	g := w.g
	p := &g.probe
	p.moved = satAdd(p.moved, n)
	if s.rate(g) <= 0 {
		if satAdd(w.chunked, n) <= unsentBytes {
			p.lastAt = time.Time{}
			return
		}
		n = min(n, satAdd(w.chunked, n)-unsentBytes) // only the bytes beyond the first 64 KiB are paced
	}
	r := s.bulkRate(g)
	by, tot := g.moved.window(now, s.tun.ShareWindow)
	others := (tot - by[ClassBulk]) / s.tun.ShareWindow.Seconds()
	rate := max(r*s.probeFactor(g, now)-others, r*s.tun.MinShareBulk, minBulkRate)
	if s.rate(g) <= 0 {
		rate = min(rate, s.unmeasuredCap())
	}
	switch {
	case g.lk.queue: // a queue stands: half the throughput, or half the pace when it began
		if p.qbase <= 0 {
			p.qbase = queueDrain * r
			if s.rate(g) <= 0 && p.lastRate > 0 {
				p.qbase = queueStart * p.lastRate
			}
		}
		rate = max(p.qbase, r*s.tun.MinShareBulk, minBulkRate)
	default:
		p.qbase = 0
	}
	g.pace.bulk = laterOf(now, g.pace.bulk).Add(byteTime(n, rate))
	p.lastN, p.lastAt, p.lastRate = n, now, rate
}

// probeSelf takes, while no throughput is measured, the time in which a transfer comes back for
// its next chunk as the sample of its last chunk. The first unsentBytes of the start may lie unsent
// in a buffer and are no evidence; a probe doubles at most once per round trip, and without a
// transfer sample the pace stays below the threshold of Constrained (see paceBulk).
func (s *Scheduler) probeSelf(g *group, now time.Time) {
	p := &g.probe
	if p.moved == 0 || s.rate(g) > 0 || g.lk.state != StateConstrained || g.lk.queue {
		return // measured, not Constrained, or a queue stands: it does not try for more
	}
	s.probeAdvance(g, now)
	if p.mult > 1 {
		p.seen = now // a transfer that comes back is a sample, also when it decides nothing
	}
	n, d := p.lastN, now.Sub(p.lastAt)
	if p.lastAt.IsZero() || p.mult <= 1 || d <= 0 || p.moved <= unsentBytes {
		p.lastAt = time.Time{}
		return
	}
	p.lastAt = time.Time{}
	if float64(n)/d.Seconds() < probeFollow*p.lastRate {
		s.probeEnd(g, now)
		return
	}
	if now.Sub(p.doubled) >= g.lk.lastRTT {
		p.mult, p.at, p.doubled = probeGrow*p.mult, now, now
	}
}

// While a queue stands (section 6: the latest round trip is more than QueueFactor times its lowest
// value and more than QueueAbove above it), Bulk runs at queueDrain of the measured throughput, or
// at queueStart of its pace when the queue began if no throughput is measured yet, and does not try
// for more. The queue then drains while the link stays busy: a queue that a transfer made at its
// start or in a probe otherwise stands before every other piece until the transfer pauses.
const (
	queueDrain = 0.5
	queueStart = 0.5
)

// unsentBytes is what a wrapper may leave unsent in the operating system (see the package doc).
const unsentBytes = 64 << 10

// unmeasuredCap is the most that Bulk goes in Constrained while no throughput is measured: the
// threshold of throughput below which the link is Constrained.
func (s *Scheduler) unmeasuredCap() float64 { return float64(s.tun.ThroughputIn) / bitsPerByte }

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// byteTime is the time that n bytes take at bps bytes per second.
func byteTime(n int64, bps float64) time.Duration {
	if bps <= 0 {
		return 0
	}
	const maxPause = float64(24 * time.Hour)
	// Rounded up: a chunk never goes before the bytes of the last one have had their time.
	return time.Duration(math.Ceil(min(float64(n)/bps*float64(time.Second), maxPause)))
}

// A transfer that is paced never fills the link, so its samples can only confirm the estimate.
// Once per share window it therefore runs above it for a short time (Clarified 2027-01): first by
// a quarter, and doubled while the samples follow: the link carried at least nine tenths of what
// was offered to it in the time of the sample (the chunks of transfers and the bytes of the other
// work); a sample whose offer was below half the estimate decides nothing. A sample that does not
// follow, a rising round trip, no sample for a second or two round trips, or two windows without a
// doubling end the probe. The transfer then runs a quarter below the estimate for as long as the
// probe ran, so that the queue it made drains; the next probe begins a window after the end, and
// not before the drain is over. The first begins when the group enters Constrained. While other
// work waits, the factor is at most one. The probe depends on the times of the samples only.
const (
	probeStep      = 1.25
	probeDrain     = 0.75        // the factor after a probe, for as long as it ran
	probeFollow    = 0.9         // of the offer that the link must carry for the probe to go on
	probeOffer     = 0.5         // of the estimate below which an offer decides nothing
	probeLong      = 2           // share windows after which a probe that did not double ends
	probeGrow      = 2           // the factor of each doubling
	probeQuiet     = time.Second // no transfer sample for this long, or probeQuietRTTs round trips, ends a probe
	probeQuietRTTs = 2
)

// probe is the state of the probe of a group. Outside Constrained mult is zero.
type probe struct {
	mult  float64   // probeStep and up while it runs, probeDrain while it drains, 1 between
	start time.Time // the start of the probe that runs
	at    time.Time // its last doubling; while it drains or between probes: the start of the next
	seen  time.Time // its last transfer sample, or its start
	drain time.Time // the end of the drain
	guess float64   // the rate found while no throughput is measured, in bytes per second

	lastN    int64     // the last chunk of Bulk, for the sample of probeSelf
	lastAt   time.Time // zero once read
	lastRate float64   // its pace
	qbase    float64   // while a queue stands: the rate that Bulk runs a quarter below
	moved    int64     // the bytes of Bulk since the probes began in this state
	doubled  time.Time // the last doubling by probeSelf
}

// probeFactor is what the pace of a transfer is multiplied by now.
func (s *Scheduler) probeFactor(g *group, now time.Time) float64 {
	s.probeAdvance(g, now)
	f := max(g.probe.mult, 1)
	if g.probe.mult == probeDrain {
		f = probeDrain
	}
	if g.waiting > g.q[ClassBulk].n {
		f = min(f, 1)
	}
	return f
}

// probeAdvance moves the probe of a group on to now.
func (s *Scheduler) probeAdvance(g *group, now time.Time) {
	p := &g.probe
	for p.mult > 0 {
		switch {
		case p.mult > 1:
			end := p.at.Add(probeLong * s.tun.ShareWindow)
			if quiet := p.seen.Add(max(probeQuiet, probeQuietRTTs*g.lk.lastRTT)); quiet.Before(end) {
				end = quiet
			}
			if now.Before(end) {
				return
			}
			s.probeEnd(g, end)
		case p.mult == probeDrain && !now.Before(p.drain):
			p.mult = 1
		case p.mult == 1 && !now.Before(p.at):
			p.mult, p.start, p.seen = probeStep, p.at, p.at
		default:
			return
		}
	}
}

// probeStart begins a probe at t.
func (s *Scheduler) probeStart(g *group, t time.Time) {
	g.probe = probe{mult: probeStep, start: t, at: t, seen: t}
}

// probeEnd ends the probe that runs at t: it drains for as long as it ran.
func (s *Scheduler) probeEnd(g *group, t time.Time) {
	p := &g.probe
	ran, m := t.Sub(p.start), p.mult
	p.mult, p.drain = probeDrain, t.Add(ran)
	p.at = t.Add(max(s.tun.ShareWindow, ran))
	if s.rate(g) <= 0 { // no throughput measured: keep what followed, and try again after the drain
		p.guess = s.bulkRate(g) * max(m/probeGrow, 1)
		p.at = p.drain
	}
}

// probeSample reads a sample of the link for the probe of its group, before the sample is noted.
func (s *Scheduler) probeSample(g *group, smp Sample, v *[numSignals]verdict, base float64, at time.Time) {
	p := &g.probe
	if g.lk.state != StateConstrained {
		return
	}
	s.probeAdvance(g, at)
	if p.mult <= 1 || at.Before(p.start) {
		return
	}
	if v[sigQueue] == vBad { // the round trip rises: the probe fills a queue
		s.probeEnd(g, at)
		return
	}
	if smp.Kind != SampleTransfer || smp.Time <= 0 || smp.Bytes <= 0 {
		return
	}
	p.seen = at
	offer := g.moved.sumIn(at.Add(-smp.Time), at)
	if at.Before(p.at) || base <= 0 || offer < probeOffer*base*smp.Time.Seconds() {
		return
	}
	if float64(smp.Bytes) < probeFollow*offer {
		s.probeEnd(g, at)
		return
	}
	if base*p.mult*probeGrow <= maxRate {
		p.mult, p.at = probeGrow*p.mult, at
	}
}

// commitChunk books a chunk that goes now: for the budget, for the shares and for the key.
func (s *Scheduler) commitChunk(w *Grant, n int64, now time.Time) {
	if w.parent != nil { // nested work runs in the class of its parent, or the higher one it was raised to
		w.class = nestedClass(w)
	}
	g, c := w.g, w.class
	if !c.floorClass() && g.budgetActive(now) {
		b := &g.budget
		if bps := b.Total.BytesPerSecond; bps > 0 {
			g.pace.total = laterOf(now, g.pace.total).Add(byteTime(n, float64(bps)))
		}
		if bps := b.PerClass[c].BytesPerSecond; bps > 0 {
			g.pace.class[c] = laterOf(now, g.pace.class[c]).Add(byteTime(n, float64(bps)))
		}
	}
	if c == ClassBulk && g.lk.state == StateConstrained && !g.budgetActive(now) {
		s.paceBulk(w, n, now)
	}
	s.bookOver(w, n, now)
	w.nchunks++
	w.chunked = satAdd(w.chunked, n)
	g.moved.add(now, now, c, n)
	if p := w.parent; p != nil { // nested bytes count for the key of the parent at once, in the higher class
		nc := min(c, p.chargeC)
		if kq := g.q[nc].key(p.req.Key); kq != nil {
			kq.counter = satAdd(kq.counter, n)
			g.q[nc].forget(kq)
		}
	} else { // the bytes lower the rest of the estimate, and count beyond it
		take := min(n, w.estRem)
		w.estRem -= take
		s.addToKey(w, n-take)
	}
	g.acct.add(now, now, c, n)
	s.tr.chunk(w, n)
}

// addToKey adds cost to the counter of the key of a running piece.
func (s *Scheduler) addToKey(w *Grant, n int64) {
	if kq := w.g.q[w.chargeC].key(w.req.Key); kq != nil {
		kq.counter = satAdd(kq.counter, n)
		w.charged = satAdd(w.charged, n)
	}
}

// bookOver counts bytes that a budget did not let go (section 7). A budget that limits bytes in total,
// by a rate or a pause, did not let go the bytes of the floor and of work that already ran when it
// was set; the report is what they moved above the rate since the set, a paused budget has rate
// zero. A budget that limits only the places in total did not let go the work that took a place
// above them, and, when more work held places at the set than it allows, all the work that ran then.
// A budget that limits neither lets every byte go. The caller holds the lock.
func (s *Scheduler) bookOver(w *Grant, n int64, now time.Time) {
	g := w.g
	if n <= 0 || !g.budgetActive(now) {
		return
	}
	var counts bool
	switch b := &g.budget; {
	case b.Total.Paused || b.Total.BytesPerSecond > 0: // a limit by bytes: all that it did not let go
		ranAtSet := w.budGen != g.budGen || w.parent != nil && w.parent.ranAtSet(g) // nested: or its grant
		counts = w.class.floorClass() || ranAtSet
	case b.Total.Places > 0: // a limit by places alone: the work that took a place above it
		root := w
		if w.parent != nil {
			root = w.parent
		}
		counts = root.abovePlaces && root.budGen == g.budGen || // the floor beyond the places
			g.overAtSet && (w.ranAtSet(g) || root.ranAtSet(g)) // more ran at the set than it allows: all that ran
	}
	if counts { // a budget that limits neither bytes nor places in total lets every byte go
		g.budBytes = satAdd(g.budBytes, n)
	}
}

// abovePlaces says whether a place that is taken now is above the places of the budget of g.
// Only the floor takes one. The caller holds the lock.
func (s *Scheduler) abovePlaces(g *group, now time.Time) bool {
	return g.budgetActive(now) && g.budget.Total.Places > 0 && g.runTotal >= g.budget.Total.Places
}

// overNow is the OverBudget of a group: while a budget holds, the bytes it did not let go above its
// rate times the time since it was set. A paused budget, or one that limits only places, allows none.
func (s *Scheduler) overNow(g *group, now time.Time) int64 {
	if !g.budgetActive(now) {
		return 0
	}
	b := &g.budget
	var allowed float64
	if !b.Total.Paused && b.Total.BytesPerSecond > 0 {
		allowed = float64(b.Total.BytesPerSecond) * now.Sub(g.budgetAt).Seconds()
	}
	return int64(max(float64(g.budBytes)-allowed, 0))
}

// ranAtSet says whether the grant was running when the budget in force was set: granted before it and
// not done before it.
func (w *Grant) ranAtSet(g *group) bool {
	return w.budGen != g.budGen && (w.state != gDone || w.doneGen == g.budGen)
}
