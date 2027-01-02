package linksched

import "time"

// glist is a doubly linked list of waiting grants, oldest first.
type glist struct{ head, tail *Grant }

func (l *glist) push(w *Grant) {
	w.prev, w.next = l.tail, nil
	if l.tail != nil {
		l.tail.next = w
	} else {
		l.head = w
	}
	l.tail = w
}

// insert puts w into the list at its place by age: after the pieces that were queued before it.
func (l *glist) insert(w *Grant) {
	at := l.tail
	for at != nil && at.qseq > w.qseq {
		at = at.prev
	}
	if at == nil {
		w.prev, w.next = nil, l.head
		if l.head != nil {
			l.head.prev = w
		} else {
			l.tail = w
		}
		l.head = w
		return
	}
	w.prev, w.next = at, at.next
	if at.next != nil {
		at.next.prev = w
	} else {
		l.tail = w
	}
	at.next = w
}

func (l *glist) remove(w *Grant) {
	if w.prev != nil {
		w.prev.next = w.next
	} else {
		l.head = w.next
	}
	if w.next != nil {
		w.next.prev = w.prev
	} else {
		l.tail = w.prev
	}
	w.prev, w.next = nil, nil
}

// Lists of one key: the front view's work, and the rest.
const (
	listOther = 0
	listFront = 1
)

// keyq is the state of one key in one class: the counter of start-time fair queuing, the pieces
// that run, and the waiting pieces. The counter is the cost that the key was served: the estimate of a
// piece counts from its grant, and its true cost from its end.
type keyq struct {
	key     Key
	counter int64
	running int // pieces granted and not done, also those that gave their place back
	n       int // waiting pieces
	ai      int // position in the list of keys that wait, when n > 0
	lists   [2]glist
}

// classQueue holds the keys and the waiting work of one class.
type classQueue struct {
	keys    map[Key]*keyq
	active  []*keyq // the keys with waiting work
	n       int     // waiting pieces
	running int     // pieces granted and not done
	level   int64   // the counter with which the piece granted last began; never goes down
	// since is when the work of the class began to wait: when its queue filled, or when the class
	// last got a place, whichever is later; zero while the queue is empty.
	since time.Time
}

// key returns the state of a key, and makes it with the level as its counter when it is new.
func (q *classQueue) key(k Key) *keyq {
	kq := q.keys[k]
	if kq == nil {
		if q.keys == nil {
			q.keys = make(map[Key]*keyq)
		}
		kq = &keyq{key: k, counter: q.level}
		q.keys[k] = kq
	}
	return kq
}

// forget looks at a key after its work or its counter changed. When no work of the class waits
// or runs, the level becomes the highest counter of its keys, and every key goes: all would begin
// there. Work that a cancel left without a place still runs until its Done. Otherwise a key without
// work whose counter is not above the level goes: it would continue at the level anyway. Keys above
// the level stay only while the class has work.
func (q *classQueue) forget(kq *keyq) {
	if q.n == 0 && q.running == 0 {
		for _, k := range q.keys {
			q.level = max(q.level, k.counter)
		}
		clear(q.keys)
		return
	}
	if kq.n == 0 && kq.running == 0 && kq.counter <= q.level {
		delete(q.keys, kq.key)
	}
}

// maxAsked bounds the places asked for names that never became groups.
const maxAsked = 4096

// enqueue puts w into the queue of its class. A key that begins to wait continues with the
// higher of its counter and the level of the class. The caller holds the lock.
func (g *group) enqueue(w *Grant, now time.Time) {
	q := &g.q[w.class]
	if q.n == 0 {
		q.since = now
	}
	kq := q.key(w.req.Key)
	if kq.n == 0 {
		kq.counter = max(kq.counter, q.level)
		kq.ai = len(q.active)
		q.active = append(q.active, kq)
	}
	list := listOther
	if w.front {
		list = listFront
	}
	g.qseq++
	w.qseq = g.qseq
	kq.lists[list].push(w)
	kq.n++
	w.kq = kq
	q.n++
	g.waiting++
}

// dequeue takes w out of its queue. The caller holds the lock.
func (g *group) dequeue(w *Grant) {
	kq := w.kq
	if kq == nil {
		return
	}
	q := &g.q[w.class]
	list := listOther
	if w.front {
		list = listFront
	}
	kq.lists[list].remove(w)
	kq.n--
	w.kq = nil
	q.n--
	g.waiting--
	if q.n == 0 {
		q.since = time.Time{}
	}
	if kq.n > 0 {
		return
	}
	last := len(q.active) - 1
	q.active[kq.ai] = q.active[last]
	q.active[kq.ai].ai = kq.ai
	q.active[last] = nil
	q.active = q.active[:last]
	q.forget(kq)
}

// head returns the oldest waiting piece of the key in the preferred list, or in the other.
func (k *keyq) head(front bool) *Grant {
	a, b := listOther, listFront
	if front {
		a, b = b, a
	}
	if h := k.lists[a].head; h != nil {
		return h
	}
	return k.lists[b].head
}

// pickFromClass chooses the next work of class c: the waiting key with the lowest counter, and
// between equal counters the one whose oldest piece of the kind waits longest. Inside ClassView the front view goes first
// by weight: FrontWeight grants to its work for one to the rest.
// The caller knows that the class has waiting work.
func (s *Scheduler) pickFromClass(g *group, c Class) *Grant {
	q := &g.q[c]
	hasFront, hasOther := false, false
	for _, k := range q.active {
		hasFront = hasFront || k.lists[listFront].head != nil
		hasOther = hasOther || k.lists[listOther].head != nil
	}
	wantFront := c == ClassView && hasFront && (!hasOther || g.frontRun < s.tun.FrontWeight)
	var best *keyq
	for _, k := range q.active {
		if c == ClassView && k.head(wantFront).front != wantFront && (wantFront || hasOther) {
			continue // this key has only work of the other kind
		}
		if best == nil || k.counter < best.counter ||
			k.counter == best.counter && k.head(wantFront).qseq < best.head(wantFront).qseq {
			best = k
		}
	}
	w := best.head(wantFront)
	if c == ClassView {
		if w.front && hasOther {
			g.frontRun++
		} else {
			g.frontRun = 0
		}
	}
	return w
}

// unmeasuredEstimate is the most that an estimate counts for while the throughput is not known.
const unmeasuredEstimate = 256 << 10

// charge is the cost that a piece of work is booked for when it starts: its estimate, at most what
// the link moves in a second, and the cost of a call. The chunks of a transfer and the end of the
// work correct it.
func (s *Scheduler) charge(w *Grant) int64 {
	limit := int64(unmeasuredEstimate)
	if r := s.rate(w.g); r > 0 {
		limit = int64(min(r, maxRate))
	}
	w.estRem = min(max(w.req.EstimatedBytes, 0), limit)
	return satAdd(w.estRem, s.callCost(w.g))
}

// satAdd adds two non-negative numbers without overflow.
func satAdd(a, b int64) int64 {
	if a > maxInt64-b {
		return maxInt64
	}
	return a + b
}

const maxInt64 = int64(^uint64(0) >> 1)
