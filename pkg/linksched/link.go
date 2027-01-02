package linksched

import (
	"math"
	"time"
)

// Signals that a sample can judge. Bad samples are counted in a row for each signal.
const (
	sigRTT = iota
	sigQueue
	sigRate
	sigLost
	numSignals
)

const (
	bitsPerByte = 8
	rateSamples = 8  // the throughput is the highest of this many transfer samples
	callSamples = 32 // the average call is that of this many finished calls
	// rttWindow is the time of the lowest round trip: two buckets of half of it.
	rttWindow = 10 * time.Minute
	maxRate   = 1 << 40 // bytes per second: more is no measurement
)

type verdict uint8

const (
	vNone    verdict = iota // the signal is not affected
	vGood                   // better than the thresholds to go out
	vNeutral                // between the thresholds
	vBad                    // worse than the thresholds to go in
)

// linkModel is what the scheduler knows about the link of one group.
type linkModel struct {
	state      LinkState
	since      time.Time
	lastRTT    time.Duration
	lastRTTAt  time.Time
	queue      bool             // the latest round trip shows a standing queue
	rateAt     time.Time        // when the last transfer sample was measured        // when lastRTT was measured
	measured   time.Time        // when the sample being read was taken
	rtt        [2]time.Duration // lowest round trip of the current and the last bucket
	rttAt      time.Time        // start of the current bucket
	rate       float64          // bytes per second: the highest of the last transfer samples
	rates      [rateSamples]float64
	nrates     int
	rateSet    bool
	run        [numSignals]int
	anyBad     bool
	goods      int
	lastSample time.Time
	hasSample  bool
	badMask    uint8 // signals that were bad since the state changed
	goodMask   uint8 // signals with a good sample in the current good time
	goodSince  time.Time
}

// minRTT is the lowest round trip of the last 10 minutes, or zero.
func (l *linkModel) minRTT() time.Duration {
	a, b := l.rtt[0], l.rtt[1]
	if a == 0 || b != 0 && b < a {
		return b
	}
	return a
}

// noteRTT books a round trip that was measured at at.
func (l *linkModel) noteRTT(d time.Duration, at time.Time) {
	if l.rttAt.IsZero() || at.Sub(l.rttAt) >= rttWindow/2 {
		if !l.rttAt.IsZero() && at.Sub(l.rttAt) < rttWindow {
			l.rtt[1] = l.rtt[0]
		} else {
			l.rtt[1] = 0
		}
		l.rtt[0], l.rttAt = 0, at
	}
	if l.rtt[0] == 0 || d < l.rtt[0] {
		l.rtt[0] = d
	}
}

// noteRate books a transfer sample: the throughput is the highest of the last few.
func (l *linkModel) noteRate(bps float64) {
	l.rates[l.nrates%rateSamples] = bps
	l.nrates++
	l.rate, l.rateSet = 0, true
	for _, r := range l.rates[:min(l.nrates, rateSamples)] {
		l.rate = max(l.rate, r)
	}
}

// stale says whether the samples of the group have expired.
func (g *group) stale(now time.Time, maxAge time.Duration) bool {
	return g.lk.hasSample && maxAge > 0 && now.Sub(g.lk.lastSample) >= maxAge
}

// Observe feeds one sample of a group's link.
func (s *Scheduler) Observe(g Group, smp Sample) {
	s.lockFor(g)
	defer s.unlock()
	if s.closed || g == "" || len(g) > maxNameBytes {
		return
	}
	now := s.clock.Now()
	gr := s.group(g)
	l := &gr.lk
	at := smp.At
	if at.IsZero() || at.After(now) {
		at = now
	}
	if s.tun.SampleMaxAge > 0 && now.Sub(at) > s.tun.SampleMaxAge { // older than the limit on arrival: it says nothing
		return
	}
	l.measured = at                             // when the sample was taken, before an old one is moved up to the last known
	if l.hasSample && at.Before(l.lastSample) { // an old sample never sets the state back
		at = l.lastSample
	}
	base := s.rate(gr) // the throughput before this sample, for the probe
	v := s.classify(l, smp, at)
	if v == [numSignals]verdict{} { // a sample that judges nothing is no sign of life
		return
	}
	gap := l.hasSample && at.Sub(l.lastSample) >= s.tun.SampleMaxAge && s.tun.SampleMaxAge > 0
	l.lastSample, l.hasSample = at, true
	s.probeSample(gr, smp, &v, base, at)
	if gap { // a silence starts the good time again
		l.goodSince, l.goodMask = at, 0
	}
	s.armStale(gr)
	s.advance(gr, v, at, now)
	if smp.Kind == SampleTransfer {
		s.refreshPlaces(gr, now)
	}
	s.publish(gr, now)
	s.dispatchAll(gr)
}

// classify turns a sample into a verdict for each signal. A sample that
// cannot be used (no time, no bytes) judges nothing.
func (s *Scheduler) classify(l *linkModel, smp Sample, at time.Time) [numSignals]verdict {
	var v [numSignals]verdict
	t := &s.tun
	switch smp.Kind {
	case SampleRoundTrip:
		if smp.Time <= 0 {
			return v
		}
		if !l.measured.Before(l.lastRTTAt) { // the round trip of the places is the latest measured one
			l.lastRTT, l.lastRTTAt = smp.Time, l.measured
		}
		l.noteRTT(smp.Time, at)
		low := l.minRTT()
		v[sigRTT] = s.rttVerdict(smp.Time)
		v[sigQueue] = vGood
		if float64(smp.Time) > t.QueueFactor*float64(low) && smp.Time-low > t.QueueAbove {
			v[sigQueue] = vBad
		}
		if l.lastRTTAt.Equal(l.measured) { // the latest round trip says whether a queue stands now
			l.queue = v[sigQueue] == vBad
		}
	case SampleFirstByte:
		// An upper bound only: a low value proves a quick link, a high one proves nothing.
		if smp.Time > 0 && smp.Time < t.RTTOut {
			v[sigRTT] = vGood
		}
	case SampleTransfer:
		if smp.Time <= 0 || smp.Bytes <= 0 {
			return v
		}
		v[sigRate] = s.rateVerdict(l, smp)
	case SampleConnectionLost:
		v[sigLost] = vBad
	}
	return v
}

func (s *Scheduler) rttVerdict(rtt time.Duration) verdict {
	switch {
	case rtt > s.tun.RTTIn:
		return vBad
	case rtt < s.tun.RTTOut:
		return vGood
	}
	return vNeutral
}

func (s *Scheduler) rateVerdict(l *linkModel, smp Sample) verdict {
	bytesPerSec := min(max(float64(smp.Bytes)/smp.Time.Seconds(), 1), maxRate)
	l.noteRate(bytesPerSec)
	l.rateAt = laterOf(l.rateAt, l.measured)
	bps := bytesPerSec * bitsPerByte
	switch {
	case bps < float64(s.tun.ThroughputIn):
		return vBad
	case bps > float64(s.tun.ThroughputOut):
		return vGood
	}
	return vNeutral
}

// count takes the verdicts of a sample into the runs of the signals, and returns whether all of
// them were good, whether one was bad, and the signals that were good and bad.
func (s *Scheduler) count(l *linkModel, v *[numSignals]verdict) (bool, bool, uint8, uint8) {
	allGood, badNow := true, false
	var good, bad uint8
	for sig, x := range v {
		switch x {
		case vNone:
			continue
		case vBad:
			l.run[sig]++
			l.anyBad = true
			badNow = true
			bad |= 1 << sig
		case vGood, vNeutral:
			l.run[sig] = 0
			if sig != sigLost { // a sample that is not bad ends the run of lost connections
				l.run[sigLost] = 0
			}
			if x == vGood {
				good |= 1 << sig
			}
		}
		allGood = allGood && x == vGood
	}
	return allGood, badNow, good, bad
}

// advance counts the verdicts and moves the state: in after a few bad samples
// in a row (after one, from Unknown), out after a good time. A lost connection
// is a bad sample like any other.
func (s *Scheduler) advance(g *group, v [numSignals]verdict, at, now time.Time) {
	l := &g.lk
	allGood, badNow, good, bad := s.count(l, &v)
	if good != 0 { // a sample that is good ends a lost connection too
		good |= 1 << sigLost
	}
	l.badMask |= bad
	if allGood {
		l.goodMask |= good
	} else { // the good time begins again at a sample that is not good; the signals it did not judge badly keep their good sample
		var notGood uint8
		for sig, x := range v {
			if x == vBad || x == vNeutral {
				notGood |= 1 << sig
			}
		}
		l.goodSince = at
		l.goodMask = (l.goodMask | good) &^ notGood
	}
	if allGood && !l.anyBad {
		l.goods++
	}
	want := l.state
	switch {
	case l.state == StateUnknown && badNow && s.badRun(l, 1),
		l.state == StateNormal && s.badRun(l, s.tun.BadInRow):
		want = StateConstrained
	case l.state == StateUnknown && !l.anyBad && l.goods >= 1:
		want = StateNormal
	case l.state == StateConstrained && allGood && at.Sub(l.goodSince) >= s.tun.GoodTime &&
		l.goodMask&l.badMask == l.badMask:
		want = StateNormal
	}
	if want != l.state {
		s.setLink(g, want, now)
	}
}

// badRun says whether a signal had n bad samples in a row. A lost connection is a bad
// sample of its own signal, and a sample that is not bad ends its run.
func (s *Scheduler) badRun(l *linkModel, n int) bool {
	for sig := range numSignals {
		if l.run[sig] >= n {
			return true
		}
	}
	return false
}

// setLink changes the state of a group. Going into Constrained sets the places by what was
// measured; a new state starts the runs and the signals again.
func (s *Scheduler) setLink(g *group, to LinkState, now time.Time) {
	l := &g.lk
	l.state, l.since = to, now
	l.badMask = 0
	if to == StateConstrained {
		for sig, n := range l.run {
			if n > 0 {
				l.badMask |= 1 << sig
			}
		}
	}
	l.run = [numSignals]int{}
	if to == StateConstrained {
		g.cplaces, g.placesAt = s.constrainedPlaces(g, now), now
		s.probeStart(g, now)
	}
}

// constrainedPlaces is what the link can keep busy: the bytes that it carries in one round
// trip divided by the average bytes of a finished call, rounded up, between one and the places
// of Normal. Without both values, or with samples that are old, it is the places of Normal.
func (s *Scheduler) constrainedPlaces(g *group, now time.Time) int {
	l := &g.lk
	// Until throughput and round trip are measured, and when either is older than the age limit,
	// the number is that of Normal.
	if !l.rateSet || l.lastRTT <= 0 || g.ncalls == 0 || s.older(now, l.rateAt) || s.older(now, l.lastRTTAt) {
		return g.base
	}
	avg := max(float64(g.callSum)/float64(g.ncalls), 1)
	return int(min(max(math.Ceil(l.rate*l.lastRTT.Seconds()/avg), 1), float64(g.base)))
}

// refreshPlaces looks at the places of a Constrained group again: they follow the measured
// capacity, and change at most once per second. The caller holds the lock and dispatches.
func (s *Scheduler) refreshPlaces(g *group, now time.Time) {
	if g.lk.state != StateConstrained || now.Sub(g.placesAt) < placesEvery {
		return
	}
	if n := s.constrainedPlaces(g, now); n != g.cplaces {
		g.cplaces, g.placesAt = n, now
	}
}

// placesEvery is the least time between two changes of the places of a group.
const placesEvery = time.Second

// stretch is the factor for background intervals: 1 unless Constrained, then
// by how far the round trip and the throughput are past the thresholds, from
// 2 to MaxStretch.
func (s *Scheduler) stretch(g *group) float64 {
	if g.lk.state != StateConstrained {
		return 1
	}
	sev := 1.0
	if g.lk.lastRTT > 0 {
		sev = math.Max(sev, float64(g.lk.lastRTT)/float64(s.tun.RTTIn))
	}
	if g.lk.rateSet && g.lk.rate > 0 {
		sev = math.Max(sev, float64(s.tun.ThroughputIn)/(g.lk.rate*bitsPerByte))
	}
	const base = 2
	return math.Min(math.Max(base*finite(sev), min(base, s.tun.MaxStretch)), s.tun.MaxStretch)
}

// rate returns the measured throughput of a group in bytes per second, or zero.
func (s *Scheduler) rate(g *group) float64 {
	if g.lk.rateSet {
		return g.lk.rate
	}
	return 0
}

// armStale sets the deadline at which the samples of a group expire.
func (s *Scheduler) armStale(g *group) {
	if s.tun.SampleMaxAge <= 0 {
		return
	}
	at := g.lk.lastSample.Add(s.tun.SampleMaxAge)
	if g.staleEnt == nil {
		g.staleEnt = &tentry{idx: -1, fire: func(now time.Time) { s.publish(g, now); s.dispatchAll(g) }}
	}
	s.setTimer(g.staleEnt, at)
}

// State returns the state of a group.
func (s *Scheduler) State(g Group) State {
	s.mu.Lock()
	defer s.unlock()
	gr := s.groups[g]
	if gr == nil {
		return State{Stretch: 1}
	}
	return s.stateOf(gr, s.clock.Now())
}

func (s *Scheduler) stateOf(g *group, now time.Time) State {
	return State{
		Link:    g.lk.state,
		Since:   g.lk.since,
		Old:     g.stale(now, s.tun.SampleMaxAge),
		Stretch: s.stretch(g),
		Budget:  g.budgetActive(now),
	}
}

// publish tells the observer when the link state, its age or the budget flag of a group changed.
// The caller holds the lock.
func (s *Scheduler) publish(g *group, now time.Time) {
	st := s.stateOf(g, now)
	if !g.pubSet {
		g.pub, g.pubSet = State{Stretch: 1}, true
	}
	if st.Link == g.pub.Link && st.Old == g.pub.Old && st.Budget == g.pub.Budget {
		return
	}
	g.pub = st
	s.tr.state(g.name, st)
	if s.obs != nil {
		s.outbox = append(s.outbox, obsEvent{state: true, g: g.name, st: st})
	}
}

// older says whether a value measured at t is older than the age limit of a sample.
func (s *Scheduler) older(now, t time.Time) bool {
	return s.tun.SampleMaxAge > 0 && now.Sub(t) > s.tun.SampleMaxAge
}
