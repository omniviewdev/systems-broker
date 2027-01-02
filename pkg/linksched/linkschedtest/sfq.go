package linkschedtest

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Fairness between keys is start-time fair queuing, per group and class (Clarified 2027-01, section 5). Each
// key has a counter of the cost it was served. The cost of a piece is added when the piece is done; before that
// its estimate counts. The class has a level: the counter with which the piece granted last began. It never goes
// down. A key that begins to wait, also after a transfer gave its place back, continues with the higher of its
// own counter and the level. The waiting key with the lowest counter goes first, and between equal counters the
// one that waits longest. The judge keeps these numbers from the trace alone and judges each grant exactly.

// keyWait is the time that the present wait of a key began, and the place of that event in the trace.
type keyWait struct {
	at  time.Duration
	seq int
}

func (a keyWait) before(b keyWait) bool { return a.at < b.at || a.at == b.at && a.seq < b.seq }

// oldestWaiting returns, for the waiting work of class c that passes in, the time that the oldest waiting piece of
// each key was queued. A key waits for as long as its oldest waiting piece has.
func (j *judge) oldestWaiting(g *group, c Class, in func(*work) bool) map[string]keyWait {
	oldest := map[string]keyWait{}
	for _, v := range g.active {
		if v.state != wWaiting || v.nested || v.provisional || len(v.members) == 0 || !in(v) {
			continue
		}
		// Work whose class is open (a hidden or flapping view) may not be in this class: it makes no order in it.
		if lo, hi, _ := j.workClass(v); lo != c || hi != c {
			continue
		}
		if _, ok := g.waiting[backlogKey{c, v.key}]; !ok {
			continue
		}
		if q, ok := oldest[v.key]; !ok || v.queued.before(q) {
			oldest[v.key] = v.queued
		}
	}
	return oldest
}

// goesBefore returns a waiting key that goes strictly before key of work w: a lower counter, or an equal counter
// and an older waiting piece. Two keys that began to wait at the same event wait equally long: neither is first.
func (j *judge) goesBefore(w *work, c Class, in func(*work) bool) (string, bool) {
	g := w.g
	oldest := j.oldestWaiting(g, c, in)
	mine, ok := oldest[w.key]
	if !ok {
		return "", false
	}
	mk := backlogKey{c, w.key}
	for key, q := range oldest {
		k := backlogKey{c, key}
		if key != w.key && (g.counter[k] < g.counter[mk] || g.counter[k] == g.counter[mk] && q.before(mine)) {
			return key, true
		}
	}
	return "", false
}

// checkTurn judges the grant of w, in class gc, against the counters. In View the front view goes first by
// weight (section 7), so the key of a front piece is judged among the keys with front work, and the key of
// other work among the keys with other work; the run of grants outside the front view is judged by its own rule.
func (j *judge) checkTurn(w *work, gc Class) {
	g := w.g
	if _, ok := g.waiting[backlogKey{gc, w.key}]; !ok {
		return
	}
	in := func(*work) bool { return true }
	if gc == View {
		front := j.front(w)
		in = func(v *work) bool { return j.front(v) == front }
	}
	want, ok := j.goesBefore(w, gc, in)
	if !ok {
		return
	}
	mine, theirs := backlogKey{gc, w.key}, backlogKey{gc, want}
	why := fmt.Sprintf("counter %d against %d", g.counter[mine], g.counter[theirs])
	if g.counter[mine] == g.counter[theirs] {
		why = fmt.Sprintf("equal counters %d, but key %q has the older waiting piece", g.counter[mine], want)
	}
	// A person notices a difference of the keys only beyond one piece: the larger of the last pieces that the two
	// keys finished, at least the cost of a call. Equal counters, and the age of the waiting piece, are no finding.
	margin := max(g.lastCost[mine], g.lastCost[theirs], j.p.CallCost)
	if !j.p.exact && g.counter[mine]-g.counter[theirs] <= margin {
		return
	}
	j.violatef(
		RuleKeys,
		w.id,
		g.name,
		"key %q goes before key %q of the same class, which goes first: %s [level %d; %q: %s] [%q: %s]; waiting pieces: %s %s; level of %v rose: %s",
		w.key,
		want,
		why,
		g.level[gc],
		w.key,
		strings.Join(g.notes[mine], "; "),
		want,
		strings.Join(g.notes[theirs], "; "),
		j.keyPieces(g, w.key),
		j.keyPieces(g, want),
		gc,
		strings.Join(g.levelLog[gc], " | "),
	)
}

// keyPieces lists the waiting pieces of a key for a report: id, the classes that it may be in, and when it began to
// wait in the class that the judge holds it in.
func (j *judge) keyPieces(g *group, key string) string {
	var parts []string
	for _, v := range g.active {
		if v.key == key && v.state == wWaiting && !v.nested && len(v.members) > 0 {
			lo, hi, _ := j.workClass(v)
			parts = append(parts, fmt.Sprintf("id %d %v-%v in %v since %v", v.id, lo, hi, v.qClass, v.queued.at))
		}
	}
	slices.Sort(parts)
	return fmt.Sprintf("%q{%s}", key, strings.Join(parts, ", "))
}

// lowestOverall says whether no waiting key goes before the key of w: the counters themselves put it before the
// front view.
func (j *judge) lowestOverall(w *work) bool {
	for _, v := range w.g.active {
		// Within one key the front view goes first: the counters say nothing about its pieces.
		if v != w && v.key == w.key && v.state == wWaiting && !v.nested && len(v.members) > 0 && j.front(v) {
			return false
		}
	}
	_, before := j.goesBefore(w, View, func(*work) bool { return true })
	return !before
}

// levelHistory is how many bookings of a key a note of the level shows.
const levelHistory = 6

// chargeGrant books a grant: the class level rises to the counter with which the piece begins, and the estimate
// is added to the counter of its key.
func (j *judge) chargeGrant(w *work, gc Class) {
	g := w.g
	k := backlogKey{gc, w.key}
	hist := g.notes[k]
	hist = hist[max(len(hist)-levelHistory, 0):]
	g.raiseLevel(
		gc,
		g.counter[k],
		fmt.Sprintf("start of id %d key %q at %v [history of the key: %s]", w.id, w.key, j.now,
			strings.Join(hist, "; ")),
	)
	g.notef(
		k,
		"%v: id %d granted, counter %d, estimate %d (cap %d), level %d",
		j.now,
		w.id,
		g.counter[k],
		w.owner.ev.EstimatedBytes,
		j.estimateCap(g),
		g.level[gc],
	)
	w.estCap = min(max(w.owner.ev.EstimatedBytes, 0), j.estimateCap(g))
	w.est = w.estCap + j.p.CallCost
	w.ck = k
	g.counter[k] += w.est
}

// maxRate keeps a rate that is converted to bytes inside int64.
const maxRate = 1 << 60

// unmeasuredEstimateCap is the most that an estimate books while no throughput is measured (Clarified 2027-01).
const unmeasuredEstimateCap = 256 << 10

// estimateCap is the most that an estimate books to a key: what the link carries in a second, or a fixed number
// while no throughput is measured.
func (j *judge) estimateCap(g *group) int64 {
	m := &g.pm
	if !m.hasRate { // "until that is measured": a measurement that has aged is still the last one known
		return unmeasuredEstimateCap
	}
	var rate float64
	for _, r := range m.rates {
		rate = max(rate, r)
	}
	return int64(min(rate, maxRate))
}

// chargeChunk books the bytes of a chunk of a transfer to its key at once, beyond what the estimate covered.
func (j *judge) chargeChunk(w *work, bytes int64) {
	before := max(w.chunkBytes-w.estCap, 0)
	w.chunkBytes += max(bytes, 0)
	extra := max(w.chunkBytes-w.estCap, 0) - before
	w.g.notef(w.ck, "%v: id %d chunk %d, booked beyond estimate %d, estCap %d", j.now, w.id, bytes, extra, w.estCap)
	w.g.counter[w.ck] += extra
	w.est += extra
}

// notef keeps the last bookings to the counter of a key, for the reports.
func (g *group) notef(k backlogKey, format string, args ...any) {
	const keep = 24
	n := slices.Clone(g.notes[k])
	n = append(n, fmt.Sprintf(format, args...))
	if len(n) > keep {
		n = n[len(n)-keep:]
	}
	g.notes[k] = n
}
