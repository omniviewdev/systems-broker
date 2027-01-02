package linksched

import "time"

// piece is the cost of one finished piece of work, spread evenly over the time it ran.
type piece struct {
	start, end int64 // nanoseconds
	cost       int64
	class      Class
}

// shareAcct sums the cost of finished work by class over a sliding window. A
// piece counts for the part of its running time that lies inside the window,
// so a long transfer that ends is not booked as one lump at its end.
//
// Pieces whose start lies inside the window count in full: they wait in a
// min-heap by start (full). A piece whose start left the window moves to part,
// where it counts by its fraction, and is dropped when its end leaves too.
// At most one piece per place sits in part, so a query costs the places of
// the group plus the pieces that left the heap since the last one.
type shareAcct struct {
	full    []piece
	part    []piece
	fullSum [numClasses]int64
	edge    int64     // the start of the window at the last query
	t0      time.Time // the zero of the nanoseconds: they are read from the monotonic clock
	win     time.Duration
}

func (a *shareAcct) ns(t time.Time) int64 { return int64(t.Sub(a.t0)) }

func (a *shareAcct) pushFull(p piece) {
	a.full = append(a.full, p)
	i := len(a.full) - 1
	for i > 0 {
		par := (i - 1) / heapArity
		if a.full[par].start <= a.full[i].start {
			break
		}
		a.full[par], a.full[i] = a.full[i], a.full[par]
		i = par
	}
	a.fullSum[p.class] = satAdd(a.fullSum[p.class], p.cost)
}

func (a *shareAcct) popFull() piece {
	top := a.full[0]
	last := len(a.full) - 1
	a.full[0] = a.full[last]
	a.full = a.full[:last]
	i := 0
	for {
		l := heapArity*i + 1
		if l >= len(a.full) {
			break
		}
		m := l
		if r := l + 1; r < len(a.full) && a.full[r].start < a.full[l].start {
			m = r
		}
		if a.full[i].start <= a.full[m].start {
			break
		}
		a.full[i], a.full[m] = a.full[m], a.full[i]
		i = m
	}
	a.fullSum[top.class] -= top.cost
	return top
}

// add books a finished piece.
func (a *shareAcct) add(start, end time.Time, c Class, cost int64) {
	if cost <= 0 {
		return
	}
	p := piece{start: a.ns(start), end: a.ns(end), cost: cost, class: c}
	if p.end < p.start {
		p.end = p.start
	}
	switch {
	case p.start >= a.edge:
		a.pushFull(p)
	case p.end > a.edge:
		a.part = append(a.part, p)
	}
	a.trim(end) // what left the window is not kept, so the memory stays bounded
}

// window returns the cost of each class and of all classes in the window of
// length w that ends at now.
func (a *shareAcct) window(now time.Time, w time.Duration) ([numClasses]float64, float64) {
	a.win = w
	a.trim(now)
	edge := a.edge
	var byClass [numClasses]float64
	total := 0.0
	for c := range byClass {
		byClass[c] = float64(a.fullSum[c])
		total += byClass[c]
	}
	for _, p := range a.part {
		part := float64(p.cost) * float64(p.end-edge) / float64(p.end-p.start)
		byClass[p.class] += part
		total += part
	}
	return byClass, total
}

// sumIn returns the cost of all classes in [from, to], each piece spread over the time it ran. It
// changes nothing: the pieces that it sees are those of the last window.
func (a *shareAcct) sumIn(from, to time.Time) float64 {
	lo, hi := a.ns(from), a.ns(to)
	sum := 0.0
	for _, list := range [...][]piece{a.full, a.part} {
		for _, p := range list {
			if p.end < lo || p.start > hi {
				continue
			}
			if d := p.end - p.start; d > 0 {
				sum += float64(p.cost) * float64(min(p.end, hi)-max(p.start, lo)) / float64(d)
			} else {
				sum += float64(p.cost)
			}
		}
	}
	return sum
}

// trim moves the window to end at now and drops what has left it.
func (a *shareAcct) trim(now time.Time) {
	if a.win <= 0 {
		return
	}
	edge := max(a.ns(now)-int64(a.win), a.edge)
	a.edge = edge
	for len(a.full) > 0 && a.full[0].start < edge {
		a.part = append(a.part, a.popFull())
	}
	keep := a.part[:0]
	for _, p := range a.part {
		if p.end > edge {
			keep = append(keep, p)
		}
	}
	clear(a.part[len(keep):])
	a.part = keep
}

// below says whether class c of g is below its minimum share given the costs of a window. The
// share of Background is of the work of the classes above Bulk: what Bulk takes is what the others
// leave, and must not push the visible work back. The share of Bulk is of all work. When nothing
// that counts finished in the window, the class is below only once it has waited a whole window:
// its share is guaranteed, but the first place after a quiet moment stays with the order.
func (s *Scheduler) below(g *group, by *[numClasses]float64, total float64, c Class, now time.Time) bool {
	if c == ClassBackground {
		total -= by[ClassBulk]
	}
	share := s.minShare(c)
	if share <= 0 {
		return false
	}
	if total <= 0 {
		return s.waited(g, c, now) >= s.tun.ShareWindow
	}
	return by[c] < share*total
}

func (s *Scheduler) minShare(c Class) float64 {
	switch c {
	case ClassBackground:
		return s.tun.MinShareBackground
	case ClassBulk:
		return s.tun.MinShareBulk
	case ClassInteractive, ClassHealth, ClassView:
	}
	return 0
}
