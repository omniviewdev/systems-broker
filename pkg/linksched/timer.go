package linksched

import "time"

// tentry is one deadline of the scheduler. fire runs under the lock of the
// scheduler, from the timekeeper.
type tentry struct {
	at   time.Time
	seq  uint64
	fire func(now time.Time)
	idx  int  // position in the heap; -1 when not queued
	keep bool // the time limit of running work: it stays after Close
}

func (e *tentry) before(o *tentry) bool {
	if e.at.Equal(o.at) {
		return e.seq < o.seq
	}
	return e.at.Before(o.at)
}

// heapArity is the number of children of a node of the binary heaps of the package.
const heapArity = 2

// timerHeap is a binary heap of deadlines, earliest first.
type timerHeap []*tentry

func (h *timerHeap) swap(i, j int) {
	t := *h
	t[i], t[j] = t[j], t[i]
	t[i].idx, t[j].idx = i, j
}

func (h *timerHeap) up(i int) {
	t := *h
	for i > 0 {
		p := (i - 1) / heapArity
		if !t[i].before(t[p]) {
			return
		}
		h.swap(i, p)
		i = p
	}
}

func (h *timerHeap) down(i int) {
	t := *h
	for {
		l := heapArity*i + 1
		if l >= len(t) {
			return
		}
		m := l
		if r := l + 1; r < len(t) && t[r].before(t[l]) {
			m = r
		}
		if !t[m].before(t[i]) {
			return
		}
		h.swap(i, m)
		i = m
	}
}

func (h *timerHeap) push(e *tentry) {
	e.idx = len(*h)
	*h = append(*h, e)
	h.up(e.idx)
}

func (h *timerHeap) remove(e *tentry) {
	i := e.idx
	if i < 0 {
		return
	}
	old := *h
	last := len(old) - 1
	if i != last {
		h.swap(i, last)
	}
	old[last] = nil
	*h = old[:last]
	e.idx = -1
	if i != last {
		h.down(i)
		h.up(i)
	}
}

// keepOnly removes the deadlines for which keep is false.
func (h *timerHeap) keepOnly(keep func(e *tentry) bool) {
	old := *h
	*h = nil
	for _, e := range old {
		e.idx = -1
		if keep(e) {
			h.push(e)
		}
	}
}

// keeper is the state of the timekeeper goroutine. It runs only while
// deadlines wait, and stops when none is left.
type keeper struct {
	running bool
	parked  bool
	dirty   bool
	wake    chan struct{}
	done    chan struct{}
	timer   Timer
	armed   time.Time
}

// addTimer queues a deadline. The caller holds the lock.
func (s *Scheduler) addTimer(at time.Time, fire func(now time.Time)) *tentry {
	s.tseq++
	e := &tentry{at: at, seq: s.tseq, fire: fire, idx: -1}
	s.pushTimer(e)
	return e
}

// pushTimer queues a deadline. After Close it queues only the time limits of running work.
// The caller holds the lock.
func (s *Scheduler) pushTimer(e *tentry) {
	if s.closed && !e.keep {
		return
	}
	s.timers.push(e)
	// A timekeeper that sleeps until an earlier time wakes then anyway and finds the new deadline:
	// it is woken only for a deadline before the one it waits for.
	if k := &s.tk; e.idx == 0 && (!k.parked || k.dirty || e.at.Before(k.armed)) {
		s.poke()
	}
}

// setTimer queues or moves a deadline that the scheduler keeps for itself. The caller holds the lock.
func (s *Scheduler) setTimer(e *tentry, at time.Time) {
	s.timers.remove(e)
	s.tseq++
	e.at, e.seq = at, s.tseq
	s.pushTimer(e)
}

// delTimer removes a deadline. After Close, the timekeeper ends with the last one. The caller holds the lock.
func (s *Scheduler) delTimer(e *tentry) {
	if e == nil || e.idx < 0 {
		return
	}
	s.timers.remove(e)
	if s.closed && len(s.timers) == 0 {
		s.poke()
	}
}

// poke tells the timekeeper that the earliest deadline changed, and starts it when a deadline
// waits. The caller holds the lock.
func (s *Scheduler) poke() {
	k := &s.tk
	if !k.running && len(s.timers) == 0 {
		return
	}
	k.dirty = true
	if !k.running {
		k.running = true
		k.done = make(chan struct{})
		go s.loop(k.done)
		return
	}
	select {
	case k.wake <- struct{}{}:
	default:
	}
}

// loop is the timekeeper: it fires due deadlines and sleeps until the next one.
func (s *Scheduler) loop(done chan struct{}) {
	defer close(done)
	s.mu.Lock()
	for {
		k := &s.tk
		if s.closed && len(s.timers) == 0 {
			s.endLoop()
			return
		}
		select { // a token left by a poke that this pass already knows of
		case <-k.wake:
		default:
		}
		k.dirty = false
		now := s.clock.Now()
		next := s.fireDue(now)
		if k.dirty {
			continue
		}
		if next == nil {
			s.endLoop()
			return
		}
		t := s.clock.NewTimer(next.at.Sub(now))
		if !next.at.After(s.clock.Now()) { // the clock moved on while the timer was made: it is due
			t.Stop()
			continue
		}
		k.timer, k.armed, k.parked = t, next.at, true
		s.tr.parked()
		s.unlock()
		select {
		case <-t.C():
		case <-k.wake:
		}
		t.Stop()
		s.mu.Lock()
		k.parked, k.timer = false, nil
	}
}

// endLoop ends the timekeeper. It holds the lock and releases it.
func (s *Scheduler) endLoop() {
	s.tk.running, s.tk.parked, s.tk.dirty, s.tk.timer = false, false, false, nil
	s.tr.parked()
	s.unlock()
}

// fireDue fires every deadline that is due at now, in order, and returns the next one.
func (s *Scheduler) fireDue(now time.Time) *tentry {
	for len(s.timers) > 0 {
		e := s.timers[0]
		if e.at.After(now) {
			return e
		}
		s.timers.remove(e)
		e.fire(now)
	}
	return nil
}
