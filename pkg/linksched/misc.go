package linksched

import (
	"context"
	"sort"
	"time"
)

// tracer lets a test see each decision of the scheduler at the moment it is
// made, in order, under the lock. Production code never sets it.
type tracer interface {
	granted(first context.Context, w *Grant)
	failed(ctx context.Context, g Group, err error)
	joined(ctx context.Context, w *Grant)
	moved(w *Grant, from, to gstate) // every step of the state of a grant, from [Scheduler.move]
	chunk(w *Grant, n int64)
	state(g Group, st State)
	heldLong(g Group, c Class, held time.Duration)
	accepted(ctx context.Context, w *Grant)
	done(w *Grant, u Usage)
	parked()
}

// noTrace is the tracer of production code: it records nothing.
type noTrace struct{}

func (noTrace) granted(context.Context, *Grant)      {}
func (noTrace) failed(context.Context, Group, error) {}
func (noTrace) joined(context.Context, *Grant)       {}
func (noTrace) moved(*Grant, gstate, gstate)         {}
func (noTrace) chunk(*Grant, int64)                  {}
func (noTrace) state(Group, State)                   {}
func (noTrace) heldLong(Group, Class, time.Duration) {}
func (noTrace) accepted(context.Context, *Grant)     {}
func (noTrace) done(*Grant, Usage)                   {}
func (noTrace) parked()                              {}

// traced says whether a test traces the scheduler.
func (s *Scheduler) traced() bool {
	_, off := s.tr.(noTrace)
	return !off
}

func (s *Scheduler) traceGrant(w *Grant) {
	first := w.c0.ctx
	if first == nil {
		first = w.baseCtx
	}
	s.tr.granted(first, w)
}

// obsEvent is an event for the observer, kept until the lock is released.
type obsEvent struct {
	fault error // a fault of the scheduler, for an observer that implements FaultObserver
	state bool
	g     Group
	st    State
	c     Class
	held  time.Duration
}

// deliver calls the observer for each event, in order. A panic of the
// observer is dropped. It runs without the lock.
func (s *Scheduler) deliver(batch []obsEvent) {
	for i := range batch {
		s.deliverOne(&batch[i])
	}
}

func (s *Scheduler) deliverOne(e *obsEvent) {
	defer func() { _ = recover() }()
	if e.fault != nil {
		if fo, ok := s.obs.(FaultObserver); ok {
			fo.Fault(e.fault)
		}
		return
	}
	if e.state {
		s.obs.StateChanged(e.g, e.st)
		return
	}
	s.obs.GrantHeldLong(e.g, e.c, e.held)
}

// heldList lists the running grants that were not reported, oldest first.
type heldList struct{ head, tail *Grant }

// heldAdd puts a grant on the list of held places. The caller holds the lock.
func (s *Scheduler) heldAdd(w *Grant, now time.Time) {
	if w.parent != nil || w.inHeld || s.obs == nil && !s.traced() {
		return
	}
	h := &s.held
	w.inHeld = true
	w.heldPrev, w.heldNext = h.tail, nil
	if h.tail != nil {
		h.tail.heldNext = w
	} else {
		h.head = w
	}
	h.tail = w
	if h.head == w {
		s.armHeld(now)
	}
}

// heldDel takes a grant off the list of held places.
func (s *Scheduler) heldDel(w *Grant) {
	if !w.inHeld {
		return
	}
	h := &s.held
	w.inHeld = false
	wasHead := h.head == w
	if w.heldPrev != nil {
		w.heldPrev.heldNext = w.heldNext
	} else {
		h.head = w.heldNext
	}
	if w.heldNext != nil {
		w.heldNext.heldPrev = w.heldPrev
	} else {
		h.tail = w.heldPrev
	}
	w.heldPrev, w.heldNext = nil, nil
	if wasHead {
		s.armHeld(s.clock.Now())
	}
}

// armHeld sets the deadline of the oldest held grant.
func (s *Scheduler) armHeld(_ time.Time) {
	head := s.held.head
	if head == nil {
		s.delTimer(s.heldEnt)
		return
	}
	at := head.grantAt.Add(s.tun.HeldLimit)
	if s.heldEnt == nil {
		s.heldEnt = &tentry{idx: -1, fire: s.heldDue}
	}
	s.setTimer(s.heldEnt, at)
}

// heldDue reports every grant that is held longer than the limit. It runs under the lock.
func (s *Scheduler) heldDue(now time.Time) {
	for h := s.held.head; h != nil; h = s.held.head {
		if h.grantAt.Add(s.tun.HeldLimit).After(now) {
			break
		}
		held := now.Sub(h.grantAt)
		s.heldDelQuiet(h)
		s.tr.heldLong(h.g.name, h.class, held)
		if s.obs != nil {
			s.outbox = append(s.outbox, obsEvent{g: h.g.name, c: h.class, held: held})
		}
	}
	s.armHeld(now)
}

// heldDelQuiet takes the first grant off the list without setting a deadline.
func (s *Scheduler) heldDelQuiet(w *Grant) {
	h := &s.held
	w.inHeld = false
	h.head = w.heldNext
	if h.head != nil {
		h.head.heldPrev = nil
	} else {
		h.tail = nil
	}
	w.heldPrev, w.heldNext = nil, nil
}

// Snapshot returns counts for tests, the benchmark and a later view. The maps
// are copies; the call costs one pass over the groups.
func (s *Scheduler) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.unlock()
	now := s.clock.Now()
	snap := Snapshot{At: now, Groups: make([]GroupSnapshot, 0, len(s.groups))}
	for _, g := range s.groups {
		snap.Groups = append(snap.Groups, s.snapshotOf(g, now))
	}
	sort.Slice(snap.Groups, func(i, j int) bool { return snap.Groups[i].Group < snap.Groups[j].Group })
	return snap
}

func (s *Scheduler) snapshotOf(g *group, now time.Time) GroupSnapshot {
	gs := GroupSnapshot{
		Group:      g.name,
		State:      s.stateOf(g, now),
		Places:     g.base,
		Waiting:    make(map[Class]int, numClasses),
		Running:    make(map[Class]int, numClasses),
		Cost:       make(map[Class]int64, numClasses),
		OverBudget: s.overNow(g, now),
	}
	gs.Places = s.capacity(g, now).places // what admission uses
	for c := ClassInteractive; c <= ClassBulk; c++ {
		gs.Waiting[c] = g.q[c].n
		gs.Running[c] = g.run[c] + g.freedRun[c]
		gs.Cost[c] = g.costs[c]
	}
	return gs
}
