package linkschedtest

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"
)

// Workload returns a random valid workload for a fuzz test: input events only,
// ordered by time, the same for the same seed. No two events are at the same instant: each has its own time,
// a random 1 to 999 microseconds after the time that it would have had, so that the order of two outside events
// is never an accident of the clock, and what the scheduler does in one step is judged as a whole.
// [WorkloadSameInstant] is the workload with the events at the same instant, for the hard findings alone.
// A driver feeds the events to the
// scheduler at their times and records the answers in a trace for [Check]:
//
//   - EvRequest: call Acquire, or Do when Join is set. Parent names an earlier
//     request; if that request holds its grant when this one is made, make
//     it under the grant's context and record Parent, else record Parent 0.
//     Once granted, run for Plan.Run, call Wait for Plan.Chunks chunks spread
//     over that time, then call Done with Plan.Usage.
//   - EvRaise, EvCancel: act on the request, if it has not ended.
//   - EvViewSet, EvViewClose, EvSample, EvBudget: call SetView, CloseView,
//     Observe and SetBudget. Record the result of SetView in Err.
//   - EvClose: call Close. It is the last event.
//
// Events use groups "g0".."g2", keys "k0".."k3" and resources "r0".."r23".
func Workload(seed uint64) []Event {
	events := WorkloadSameInstant(seed)
	//nolint:gosec // a workload must be reproducible from its seed; nothing here is a secret
	rng := rand.New(rand.NewPCG(seed^jitterMix, seed))
	var prev time.Duration
	for i := range events {
		at := events[i].At + time.Duration(1+rng.IntN(maxJitterMicros))*time.Microsecond
		if at <= prev {
			at = prev + time.Duration(1+rng.IntN(maxJitterMicros))*time.Microsecond
		}
		events[i].At, prev = at, at
	}
	return events
}

// WorkloadSameInstant is [Workload] with the events of the same millisecond at the same instant. The judge
// holds it to the hard findings only: the order of two outside events at one instant is not the scheduler's to
// decide.
func WorkloadSameInstant(seed uint64) []Event {
	//nolint:gosec // a workload must be reproducible from its seed; nothing here is a secret
	rng := rand.New(rand.NewPCG(seed, seed^seedMix))
	raisable := [...]Class{Interactive, Health, View, Background} // the classes that a raise event can name
	w := &workloadGen{rng: rng, groups: 1 + rng.IntN(maxGroups)}
	n := minEvents + rng.IntN(extraEvents)
	for range n {
		w.at += time.Duration(rng.IntN(maxGapMillis)) * time.Millisecond
		switch x := rng.IntN(percent); {
		case x < pctRequest:
			w.request()
		case x < pctView:
			w.view()
		case x < pctSample:
			w.sample()
		case x < pctBudget:
			w.budget()
		case x < pctRaise && w.next > 1:
			w.events = append(
				w.events,
				Event{At: w.at, Kind: EvRaise, ID: w.pick(), Class: raisable[rng.IntN(len(raisable))]},
			)
		case x < pctCancel && w.next > 1:
			w.events = append(w.events, Event{At: w.at, Kind: EvCancel, ID: w.pick()})
		default:
			w.request()
		}
	}
	w.at += closeAfter
	w.events = append(w.events, Event{At: w.at, Kind: EvClose})
	return w.events
}

// The numbers of the generator. Each draw of the generator keeps its order and range, so that a seed
// gives the same workload as before.
const (
	seedMix         = 0x9e3779b97f4a7c15
	jitterMix       = 0xbf58476d1ce4e5b9
	maxJitterMicros = 999 // the time that an event is moved so that none shares its instant
	maxGroups       = 4   // groups g0 to g3
	minEvents       = 40  // events of a workload: this many, plus up to extraEvents
	extraEvents     = 160 //
	maxGapMillis    = 400 // the gap between two events
	closeAfter      = 30 * time.Second

	// Percent of the events of each kind: a request, a view, a sample, a budget, a raise, a cancel.
	percent    = 100
	pctRequest = 55
	pctView    = 63
	pctSample  = 75
	pctBudget  = 80
	pctRaise   = 87
	pctCancel  = 94

	keyCount      = 7  // keys k0 to k6
	resourceCount = 40 // resources r0 to r39
	joinStrings   = 3  // join strings read-0 to read-2

	// A request: sizes, run times and how often each option is drawn (one in the odds).
	minBytes        = 200
	extraBytes      = 64 << 10
	minSent         = 100
	extraSent       = 2000
	minRunMillis    = 20
	extraRunMillis  = 3000
	firstByteShare  = 4 // the first byte arrives after a quarter of the run
	estimateOdds    = 3 // two of three requests carry an estimate
	requestResource = 4 // up to this many resources
	maxWaitOdds     = 5
	maxWaitSeconds  = 20
	runTimeoutOdds  = 6
	runTimeoutSecs  = 60
	deadlineOdds    = 8
	deadlineSeconds = 30
	joinOdds        = 5
	resourceOdds    = 2  // one in two requests of the other classes carries resources
	crossGroupOdds  = 3  // one parent in three is in another group
	oddOdds         = 40 // one request in this many carries a negative or a huge number
	oddSampleOdds   = 6  // one sample in this many carries its own time, old or in the future
	oddTimeSeconds  = 180
	oddTimeRange    = 2 * oddTimeSeconds // from that long ago to that long ahead
	oddNegative     = 1 << 20
	oddSmall        = 1000
	oddHuge         = 1 << 40
	parentOdds      = 8

	// A transfer.
	minBulkBytes   = 256 << 10
	extraBulkBytes = 8 << 20
	maxChunks      = 16
	minBulkSeconds = 2
	extraBulkSecs  = 60

	// A view.
	viewCloseOdds = 4
	viewNames     = 4
	viewResources = 6
	frontOdds     = 3
	viewTTLSecs   = 30

	// A sample.
	minRTTMillis      = 5
	extraRTTMillis    = 900
	minXferBytes      = 64 << 10
	extraXferBytes    = 4 << 20
	minXferMillis     = 100
	extraXferMillis   = 20000
	sampleKindChoices = 4

	// A budget.
	budgetClearOdds   = 4
	budgetSeconds     = 60
	budgetPlaces      = 4
	budgetRateOdds    = 3
	budgetSingleOdds  = 2 // one budget in two has one limit only
	budgetSingleKinds = 4
	limitedClasses    = 3 // View, Background and Bulk can be limited
	limitKinds        = 3 // places, a rate or a pause
	minBudgetRate     = 16 << 10
	extraBudgetRate   = 1 << 20
	perClassOdds      = 3
	pausedOdds        = 2
	totalPausedOdds   = 8 // one budget in eight pauses the whole group
	perClassEachOdds  = 2
	extraBulkRate     = 64 << 10
)

type workloadGen struct {
	rng    *rand.Rand
	at     time.Duration
	groups int
	next   ID
	views  []string
	events []Event
	reqs   []Event
}

func (w *workloadGen) group() string { return fmt.Sprintf("g%d", w.rng.IntN(w.groups)) }

func (w *workloadGen) pick() ID {
	//nolint:gosec // the number of requests of a workload is small
	return ID(1 + w.rng.IntN(int(w.next)))
}

func (w *workloadGen) resources(most int) []string {
	n := w.rng.IntN(most + 1)
	rs := make([]string, 0, n)
	for range n {
		rs = append(rs, fmt.Sprintf("r%d", w.rng.IntN(resourceCount)))
	}
	return rs
}

func (w *workloadGen) request() {
	rng := w.rng
	w.next++
	classes := [...]Class{Interactive, Health, View, View, Background, Background, Background, Bulk}
	cls := classes[rng.IntN(len(classes))]
	e := Event{
		At:    w.at,
		Kind:  EvRequest,
		ID:    w.next,
		Class: cls,
		Group: w.group(),
		Key:   fmt.Sprintf("k%d", rng.IntN(keyCount)),
	}
	var size int64
	if cls == Bulk {
		size = int64(minBulkBytes + rng.IntN(extraBulkBytes))
		e.Plan.Chunks = 1 + rng.IntN(maxChunks)
		e.Plan.Run = time.Duration(minBulkSeconds+rng.IntN(extraBulkSecs)) * time.Second
	} else {
		size = int64(minBytes + rng.IntN(extraBytes))
		e.Plan.Run = time.Duration(minRunMillis+rng.IntN(extraRunMillis)) * time.Millisecond
	}
	e.Plan.Usage = Usage{BytesSent: int64(minSent + rng.IntN(extraSent)), BytesReceived: size, Duration: e.Plan.Run}
	e.Plan.Usage.FirstByte = e.Plan.Run / firstByteShare
	if rng.IntN(estimateOdds) > 0 {
		e.EstimatedBytes = size
	}
	if cls == View || cls == Background || rng.IntN(resourceOdds) == 0 { // the other classes carry resources too
		e.Resources = w.resources(requestResource)
	}
	w.oddNumbers(&e, size)
	if rng.IntN(maxWaitOdds) == 0 {
		e.MaxWait = time.Duration(1+rng.IntN(maxWaitSeconds)) * time.Second
	}
	if rng.IntN(runTimeoutOdds) == 0 {
		e.RunTimeout = time.Duration(1+rng.IntN(runTimeoutSecs)) * time.Second
	}
	if rng.IntN(deadlineOdds) == 0 {
		e.Deadline = w.at + time.Duration(1+rng.IntN(deadlineSeconds))*time.Second
	}
	if cls != Bulk && rng.IntN(joinOdds) == 0 {
		e.Join = fmt.Sprintf("read-%d", rng.IntN(joinStrings))
	}
	if len(w.reqs) > 0 && rng.IntN(parentOdds) == 0 {
		p := w.reqs[rng.IntN(len(w.reqs))]
		e.Parent = p.ID // any class; the group of the parent only two times of three
		if rng.IntN(crossGroupOdds) != 0 {
			e.Group = p.Group
		}
	}
	w.reqs = append(w.reqs, e)
	w.events = append(w.events, e)
}

func (w *workloadGen) view() {
	rng := w.rng
	if len(w.views) > 0 && rng.IntN(viewCloseOdds) == 0 {
		i := rng.IntN(len(w.views))
		w.events = append(w.events, Event{At: w.at, Kind: EvViewClose, View: w.views[i]})
		w.views = slices.Delete(w.views, i, i+1)
		return
	}
	name := fmt.Sprintf("v%d", rng.IntN(viewNames))
	w.events = append(w.events, Event{At: w.at, Kind: EvViewSet, View: name, Resources: w.resources(viewResources),
		Front: rng.IntN(frontOdds) == 0, TTL: time.Duration(1+rng.IntN(viewTTLSecs)) * time.Second})
	if !slices.Contains(w.views, name) {
		w.views = append(w.views, name)
	}
}

func (w *workloadGen) sample() {
	rng := w.rng
	kinds := [...]SampleKind{SampleRoundTrip, SampleFirstByte, SampleTransfer, SampleConnectionLost}
	s := Sample{Kind: kinds[rng.IntN(sampleKindChoices)]}
	switch s.Kind {
	case SampleRoundTrip, SampleFirstByte:
		s.Time = time.Duration(minRTTMillis+rng.IntN(extraRTTMillis)) * time.Millisecond
	case SampleTransfer:
		s.Bytes = int64(minXferBytes + rng.IntN(extraXferBytes))
		s.Time = time.Duration(minXferMillis+rng.IntN(extraXferMillis)) * time.Millisecond
	case SampleConnectionLost:
	}
	if rng.IntN(oddSampleOdds) == 0 { // a sample that comes late, or that is dated in the future
		s.HasAt = true
		s.At = w.at + time.Duration(rng.IntN(oddTimeRange)-oddTimeSeconds)*time.Second
	}
	w.events = append(w.events, Event{At: w.at, Kind: EvSample, Group: w.group(), Sample: s})
}

func (w *workloadGen) budget() {
	rng := w.rng
	if rng.IntN(budgetClearOdds) == 0 {
		w.events = append(w.events, Event{At: w.at, Kind: EvBudget, Group: w.group()})
		return
	}
	b := Budget{Until: w.at + time.Duration(1+rng.IntN(budgetSeconds))*time.Second}
	b.Total.Places = rng.IntN(budgetPlaces)
	if rng.IntN(budgetRateOdds) == 0 {
		b.Total.BytesPerSecond = int64(minBudgetRate + rng.IntN(extraBudgetRate))
	}
	b.Total.Paused = rng.IntN(totalPausedOdds) == 0
	if rng.IntN(perClassOdds) == 0 {
		b.PerClass = make(map[Class]Limit)
		for _, c := range [...]Class{View, Background, Bulk} {
			if rng.IntN(perClassEachOdds) != 0 {
				continue
			}
			b.PerClass[c] = Limit{
				Paused:         rng.IntN(pausedOdds) == 0,
				BytesPerSecond: int64(rng.IntN(extraBulkRate)),
				Places:         rng.IntN(budgetPlaces),
			}
		}
	}
	if rng.IntN(budgetSingleOdds) == 0 { // a budget with one field only
		b = w.singleBudget(b.Until)
	}
	w.events = append(w.events, Event{At: w.at, Kind: EvBudget, Group: w.group(), Budget: b})
}

// singleBudget is a budget with one limit only: places, a rate or a pause of the whole group, or one limit of one
// class. What it does not hold back, it does not make over the budget.
func (w *workloadGen) singleBudget(until time.Duration) Budget {
	rng := w.rng
	b := Budget{Until: until}
	switch rng.IntN(budgetSingleKinds) {
	case 0:
		b.Total.Places = 1 + rng.IntN(budgetPlaces)
	case 1:
		b.Total.BytesPerSecond = int64(minBudgetRate + rng.IntN(extraBudgetRate))
	case limitKinds - 1:
		b.Total.Paused = true
	default:
		c := [...]Class{View, Background, Bulk}[rng.IntN(limitedClasses)]
		l := Limit{}
		switch rng.IntN(limitKinds) {
		case 0:
			l.Places = 1 + rng.IntN(budgetPlaces)
		case 1:
			l.BytesPerSecond = int64(minBudgetRate + rng.IntN(extraBudgetRate))
		default:
			l.Paused = true
		}
		b.PerClass = make(map[Class]Limit)
		b.PerClass[c] = l
	}
	return b
}

// oddKind is a kind of odd number.
type oddKind int

const (
	oddNegativeEstimate oddKind = iota
	oddHugeEstimate
	oddNegativeUsage
	oddHugeUsage
	oddKinds
)

// oddNumbers gives some requests a negative or a huge number: an estimate or a usage that the scheduler must
// clamp or cap, not trust.
func (w *workloadGen) oddNumbers(e *Event, size int64) {
	rng := w.rng
	if rng.IntN(oddOdds) != 0 {
		return
	}
	switch oddKind(rng.IntN(int(oddKinds))) {
	case oddNegativeEstimate:
		e.EstimatedBytes = -int64(1 + rng.IntN(oddNegative))
	case oddHugeEstimate:
		e.EstimatedBytes = oddHuge
	case oddNegativeUsage:
		e.Plan.Usage.BytesReceived = -size
		e.Plan.Usage.BytesSent = -int64(1 + rng.IntN(oddSmall))
	case oddHugeUsage, oddKinds:
		e.Plan.Usage.BytesReceived = oddHuge
	}
}
