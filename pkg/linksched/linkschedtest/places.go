package linkschedtest

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// The places of a group in Constrained (Clarified 2027-01): as many as the link can keep busy, that is the bytes
// that the link carries in one round trip divided by the average bytes of a finished call, rounded up, at most
// the number of Normal and at least one. The judge computes the number from the inputs of the trace and compares
// it with every snapshot.
//
//   - Throughput is the highest of the last 8 transfer samples, as bytes per second: a sample taken beside other
//     transfers shows only a part of the link.
//   - The round trip is the latest round-trip sample.
//   - The average is over the last 32 finished calls that are not Bulk.
//   - Until both values are measured, and when the newest sample of either is older than the age limit, the
//     number is that of Normal.
//   - The number is looked at again with each finished call and each transfer sample, and changes at most once
//     per second.
const (
	placeRates = 8  // transfer samples that the throughput is taken from
	placeCalls = 32 // finished calls that the average is taken from
)

// placeModel holds what the number of places is computed from.
type placeModel struct {
	rates     []float64 // bytes per second of the last transfer samples
	rateAt    time.Duration
	hasRate   bool
	rtt       time.Duration
	rttAt     time.Duration
	hasRTT    bool
	queue     bool    // the latest round trip shows a standing queue
	queuePace float64 // the pace of Bulk when the queue began, bytes per second
	calls     []int64 // bytes of the last finished calls
	value     int     // the number in force in Constrained; 0 before the state is entered
	pr        probeState
	changedAt time.Duration
	enteredAt time.Duration // when Constrained was entered
}

// noteTransfer adds a transfer sample and looks at the number again.
func (j *judge) noteTransfer(g *group, s Sample, at time.Duration) {
	m := &g.pm
	if s.Time <= 0 || s.Bytes <= 0 {
		return
	}
	rate := float64(s.Bytes) / s.Time.Seconds()
	j.probeSample(g, s, at)
	m.rates = append(m.rates, rate)
	if len(m.rates) > placeRates {
		m.rates = m.rates[1:]
	}
	if m.hasRate {
		at = max(m.rateAt, at)
	}
	m.rateAt, m.hasRate = at, true
	j.refreshPlaces(g)
}

// noteRoundTrip keeps the latest round-trip sample.
func (j *judge) noteRoundTrip(g *group, rtt, at time.Duration) {
	m := &g.pm
	if rtt <= 0 || m.hasRTT && at < m.rttAt {
		return
	}
	m.rtt, m.rttAt, m.hasRTT = rtt, at, true
}

// noteCall adds a finished call that is not Bulk and looks at the number again.
func (j *judge) noteCall(g *group, bytes int64) {
	m := &g.pm
	m.calls = append(m.calls, max(bytes, 0))
	if len(m.calls) > placeCalls {
		m.calls = m.calls[1:]
	}
	j.refreshPlaces(g)
}

// placesNow is the number of places in force: the number that the inputs gave at their last look. Samples that have
// grown older than the age limit give the number of Normal at the next look, after a finished call or a transfer
// sample (Clarified 2027-01).
func (j *judge) placesNow(g *group) int { return g.pm.value }

// computePlaces returns the number of places by the inputs now.
func (j *judge) computePlaces(g *group) int {
	m := &g.pm
	maxAge := j.p.SampleMaxAge
	if !m.hasRate || !m.hasRTT || len(m.calls) == 0 ||
		maxAge > 0 && (j.now-m.rateAt > maxAge || j.now-m.rttAt > maxAge) {
		return g.base
	}
	var rate float64
	for _, r := range m.rates {
		rate = math.Max(rate, r)
	}
	var sum int64
	for _, c := range m.calls {
		sum += c
	}
	avg := float64(sum) / float64(len(m.calls))
	if avg <= 0 {
		return g.base
	}
	n := math.Ceil(rate * m.rtt.Seconds() / avg)
	if math.IsNaN(n) || n >= float64(g.base) {
		return g.base
	}
	return max(int(n), 1)
}

// refreshPlaces applies the number in Constrained if it changed and a second passed since the last change.
func (j *judge) refreshPlaces(g *group) {
	m := &g.pm
	if j.link(g) != Constrained || m.value == 0 {
		return
	}
	if v := j.computePlaces(g); v != m.value && j.now-m.changedAt >= time.Second {
		m.value, m.changedAt = v, j.now
	}
}

// enterPlaces sets the number when the group goes into Constrained.
func (j *judge) enterPlaces(g *group) {
	g.pm.pr = probeState{set: true, guess: probeGuess}
	g.pm.pr.probeStart(j.now) // the first probe starts at the entry
	g.pm.value, g.pm.changedAt, g.pm.enteredAt = j.computePlaces(g), j.now, j.now
}

// checkPlaces compares the places of a snapshot in Constrained with the number that the inputs give.
func (j *judge) checkPlaces(g *group, places int) {
	if want := j.placesNow(g); want != 0 && places != want {
		j.violatef(
			RulePlaces,
			0,
			g.name,
			"%d places in Constrained, the link carries %d%s",
			places,
			want,
			j.placesNote(g),
		)
	}
}

// throughput is the highest of the last transfer samples, in bytes per second, whatever their age, or the guess
// while none is measured.
func (j *judge) throughput(g *group) (float64, bool) {
	m := &g.pm
	if !m.hasRate { // a guess while none is measured, in Constrained
		return m.pr.guess, m.pr.set
	}
	var rate float64
	for _, r := range m.rates { // aged samples still count as measured
		rate = math.Max(rate, r)
	}
	return rate, true
}

// othersUseTheLink says whether work of a class above Bulk runs or waits in g.
func (j *judge) othersUseTheLink(g *group) bool {
	return slices.ContainsFunc(g.active, j.usesLink)
}

// usesLink says whether v is running or waiting work that is not Bulk.
func (j *judge) usesLink(v *work) bool {
	switch {
	case v.virtual: // a transfer that waits for a place again
		return v.state == wWaiting && len(v.members) > 0 && v.origin != nil && v.origin.class != Bulk
	case v.state == wRunning:
		return !v.freed && !v.yielded && v.class != Bulk
	case v.state == wWaiting && !v.nested && len(v.members) > 0:
		lo, _, _ := j.workClass(v)
		return lo != Bulk
	}
	return false
}

// paceMarginShare is the part of the share window that a chunk may go early without a finding: a tenth.
const paceMarginShare = 10

// checkBulkPace judges a chunk of a transfer that is granted. In Constrained Bulk is paced as far as the other
// classes use the link, chunk by chunk: the chunk that goes sets the time of the next one, at the measured
// throughput R (times the probe's factor) less the bytes that the others moved in the share window that ends at the
// chunk, at least the minimum share of Bulk (Clarified 2027-01). A chunk that goes before that time is wrong. While
// a budget holds, the budget paces.
func (j *judge) checkBulkPace(w *work, paced int64) {
	g := w.g
	last := &g.pm.pr.last
	if w.class != Bulk || w.nested || j.link(g) != Constrained || j.budgetActive(g) {
		last.ok = false
		return
	}
	if paced <= 0 {
		return // a chunk that is not paced goes at once and changes nothing
	}
	if last.ok && j.othersUseTheLink(g) {
		next := last.at + time.Duration(float64(last.n)/last.rate*float64(time.Second))
		// A person notices a chunk that goes early only by more than a chunk of the pace, and a tenth of a window.
		margin := j.p.Slack
		if !j.p.exact {
			margin = max(time.Duration(float64(paced)/last.rate*float64(time.Second)), j.p.ShareWindow/paceMarginShare)
		}
		if j.now < next-margin {
			j.softf(
				RuleChunks,
				w.id,
				g.name,
				"a chunk of a transfer went at %v, before %v that the pace of the chunk at %v gave (%d bytes at %.0f B/s)",
				j.now,
				next,
				last.at,
				last.n,
				last.rate,
			)
		}
	}
	last.ok, last.at, last.n, last.rate = true, j.now, paced, j.paceRate(g)
}

// paceRate is the rate that a Bulk chunk that goes now is paced at: the measured throughput (the guess while none
// is measured, and then at most 2 Mbit/s) times the factor of the probe, less what the others moved in the window
// that ends now, and at least the minimum share of Bulk.
func (j *judge) paceRate(g *group) float64 {
	rate, ok := j.throughput(g)
	if !ok {
		rate = g.pm.pr.guess
	}
	pace := rate * j.probeFactor(g)
	if !g.pm.hasRate {
		pace = math.Min(pace, probeGentle)
	}
	if g.pm.queue { // a standing queue drains: half the throughput, half the pace at its beginning if none is measured
		pace = rate * standingQueueShare
		if !g.pm.hasRate {
			pace = g.pm.queuePace * standingQueueShare
		}
	}
	others := j.othersBytes(g)
	return max(pace-others/j.p.ShareWindow.Seconds(), rate*j.p.MinShare[Bulk], probeMinRate)
}

// The probe (Clarified 2027-01): a paced transfer runs above the measured throughput for a short time, first by a
// quarter, and by more while the samples follow, then drains below it for as long as it ran. The judge anchors it
// on the times of the trace alone.
//
//   - The first probe of a stay in Constrained starts at the entry.
//   - A running probe ends at the earliest of: a transfer sample that does not follow (the offer was at least half
//     of what the link carries in the time of the sample, and it carried less than nine tenths of it); a round-trip
//     time that rose; the last transfer sample of the probe, or its start, plus the larger of a second and twice
//     the latest round-trip time, when none came since; its last doubling, or its start, plus two share windows.
//   - A sample that follows (nine tenths of the offer or more) doubles the factor.
//   - At the end, at time t, the factor is 0.75 until t plus the time that the probe ran, whatever waits; the next
//     probe starts at t plus the larger of a window and the time that it ran.
//   - Otherwise the factor is that of the probe, but at most one while work of another class waits.
//
// While no throughput has been measured the throughput is a guess: 16 KiB/s, then what a probe found. The samples
// are the returns of the transfer itself: a Bulk transfer that asks for its next chunk at t2, after the last Bulk
// chunk of the group, n bytes granted at t1 and paced at q, has a sample of n/(t2-t1), which follows when it
// reaches nine tenths of q. A probe that does not follow ends, and a probe that doubled leaves the guess at the
// last factor that followed; the next probe starts right after the drain.
const (
	probeFirst    = 1.25 // the first probe of a window
	probeFollows  = 0.9  // the part of the offer that the link must carry for the samples to follow
	probeOffered  = 0.5  // below this part of what the link carries, an offer decides nothing
	probeLong     = 2    // windows after its last doubling in which a probe is over
	probeDrain    = 0.75 // the factor while a probe drains
	probeGuess    = 16 << 10
	unpacedBytes  = 64 << 10 // the first bytes of each transfer, while no throughput is measured, are not paced
	probeEvidence = 64 << 10 // the first bytes of a start that is not measured are no evidence
	probeGentle   = 250_000  // a start that is not measured never goes above 2 Mbit/s, in bytes per second
	probeMinRate  = 1 << 10
	probeQuiet    = time.Second
	probeRTTs     = 2 // round-trip times of silence that end a probe
	probeDouble   = 2 // the factor doubles with each sample that follows
)

// probeState is the state of the probe of a group in Constrained.
type probeState struct {
	set        bool
	on         bool
	factor     float64
	begin      time.Duration // the start of the probe that runs
	lastDouble time.Duration // its last doubling, or its start
	lastSample time.Duration // its last transfer sample, or its start
	drainFrom  time.Duration
	drainUntil time.Duration
	next       time.Duration // when the next probe starts
	guess      float64       // the throughput while none is measured
	moved      int64         // the bytes of Bulk chunks granted in the group since the entry
	last       struct {      // the last paced Bulk chunk that was granted in Constrained: it sets the time of the next
		ok   bool
		at   time.Duration
		n    int64
		rate float64
	}
	chunk struct { // the last Bulk chunk granted in the group, while none is measured
		ok   bool
		at   time.Duration
		n    int64
		rate float64
	}
}

// probeStart starts a probe at the time at.
func (p *probeState) probeStart(at time.Duration) {
	p.on, p.factor = true, probeFirst
	p.begin, p.lastDouble, p.lastSample = at, at, at
}

// probeAdvance moves the probe to the time now: it ends by its own deadlines and starts again.
func (j *judge) probeAdvance(m *placeModel, now time.Duration) {
	p := &m.pr
	win := j.p.ShareWindow
	if !p.set || win <= 0 {
		return
	}
	for {
		if p.on {
			quiet := max(probeQuiet, probeRTTs*m.rtt)
			if end := min(p.lastSample+quiet, p.lastDouble+probeLong*win); now > end {
				j.probeEnd(m, end)
				continue
			}
		} else if now >= p.next {
			p.probeStart(p.next)
			continue
		}
		return
	}
}

// probeEnd ends the running probe at the time at.
func (j *judge) probeEnd(m *placeModel, at time.Duration) {
	p := &m.pr
	ran := at - p.begin
	p.on = false
	p.drainFrom, p.drainUntil = at, at+ran
	if m.hasRate {
		p.next = at + max(j.p.ShareWindow, ran)
		return
	}
	if p.factor > probeFirst { // the last factor that followed was half of this one
		p.guess *= p.factor / probeDouble
	}
	p.next = p.drainUntil
}

// probeSample judges a transfer sample at the time at against the probe that runs: it follows, it does not, or its
// offer was too small to decide.
func (j *judge) probeSample(g *group, s Sample, at time.Duration) {
	m := &g.pm
	p := &m.pr
	if j.link(g) != Constrained {
		return
	}
	j.probeAdvance(m, j.now) // a probe that has run silent is over before a sample that arrives late counts
	base, ok := j.throughput(g)
	if !ok || !p.on || at < p.begin {
		return
	}
	p.lastSample = at
	bulk, others := j.bytesIn(g, at-s.Time, at)
	offer := bulk + others
	if offer < probeOffered*base*s.Time.Seconds() {
		return
	}
	if float64(s.Bytes) >= probeFollows*offer {
		p.factor, p.lastDouble = p.factor+p.factor, at
		return
	}
	j.probeEnd(m, at)
}

// probeChunk reads the return of a Bulk transfer that asks for its next chunk while no throughput is measured.
func (j *judge) probeChunk(g *group) {
	m := &g.pm
	p := &m.pr
	if m.hasRate || !p.set || !p.chunk.ok || j.link(g) != Constrained {
		return
	}
	j.probeAdvance(m, j.now)
	dt := j.now - p.chunk.at
	if !p.on || dt <= 0 {
		return
	}
	if p.moved <= probeEvidence { // the first bytes are no evidence
		return
	}
	p.lastSample = j.now
	if float64(p.chunk.n)/dt.Seconds() >= probeFollows*p.chunk.rate {
		if j.now-p.lastDouble >= m.rtt { // at most one doubling per round trip
			p.factor, p.lastDouble = p.factor+p.factor, j.now
		}
		return
	}
	j.probeEnd(m, j.now)
}

// probeGranted keeps the last Bulk chunk granted in the group, with the rate that it was paced at, while no
// throughput is measured.
func (j *judge) probeGranted(g *group, n int64, paced int64) {
	m := &g.pm
	p := &m.pr
	if m.hasRate || !p.set {
		return
	}
	q := j.paceRate(g)
	// The return sample is of the bytes that were paced; a chunk that was not paced at all is no sample.
	p.chunk.ok, p.chunk.at, p.chunk.n, p.chunk.rate = paced > 0, j.now, paced, q
	p.moved += max(n, 0)
}

// othersBytes is what the other classes moved in the window of the Bulk pace.
func (j *judge) othersBytes(g *group) float64 {
	_, others := j.bytesIn(g, max(j.now-j.p.ShareWindow, g.pm.enteredAt, g.budgetEnd), j.now)
	return others
}

// probeFactor is the most that the pace of a transfer may be above the measured throughput now.
func (j *judge) probeFactor(g *group) float64 {
	m := &g.pm
	j.probeAdvance(m, j.now)
	p := &m.pr
	switch {
	case p.set && j.now >= p.drainFrom && j.now < p.drainUntil:
		return probeDrain
	case !p.on || j.othersWait(g):
		return 1
	}
	return p.factor
}

// probeStops ends the probe: the round-trip time rose.
func (j *judge) probeStops(g *group) {
	m := &g.pm
	j.probeAdvance(m, j.now)
	if m.pr.on {
		j.probeEnd(m, j.now)
	}
}

// othersWait says whether work of a class above Bulk waits for a place in g.
func (j *judge) othersWait(g *group) bool {
	for _, v := range g.active {
		if v.state == wWaiting && !v.nested && len(v.members) > 0 {
			if lo, _, _ := j.workClass(v); lo != Bulk {
				return true
			}
		}
	}
	return false
}

// placesNote describes the model of the places of a Constrained group, for the reports that depend on them.
func (j *judge) placesNote(g *group) string {
	if j.link(g) != Constrained {
		return ""
	}
	m := &g.pm
	var sum int64
	for _, c := range m.calls {
		sum += c
	}
	avg := 0.0
	if len(m.calls) > 0 {
		avg = float64(sum) / float64(len(m.calls))
	}
	rate, _ := j.throughput(g)
	return fmt.Sprintf(
		" (model: %d places since %v; throughput %.0f B/s, round trip %v, average %.0f bytes of %d calls)",
		m.value,
		m.changedAt,
		rate,
		m.rtt,
		avg,
		len(m.calls),
	)
}

// standingQueueShare is the part of its pace that Bulk keeps while a standing queue drains (Clarified 2027-01).
const standingQueueShare = 0.5

// noteQueue keeps whether the latest round trip shows a standing queue, and the pace of Bulk when it began.
func (j *judge) noteQueue(g *group, standing bool) {
	m := &g.pm
	if standing && !m.queue {
		m.queuePace = m.pr.guess
		if m.pr.last.ok {
			m.queuePace = m.pr.last.rate
		}
	}
	m.queue = standing
}
