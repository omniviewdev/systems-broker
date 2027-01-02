package linkschedtest //nolint:testpackage // the tests are written in the names of the judge, as the drivers of the core are, and read better so

import (
	"strings"
	"testing"
	"time"
)

// Builders for hand-written traces. Times are in milliseconds; group "g", key "k".

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

type opt func(*Event)

func key(k string) opt               { return func(e *Event) { e.Key = k } }
func grp(g string) opt               { return func(e *Event) { e.Group = g } }
func res(r ...string) opt            { return func(e *Event) { e.Resources = r } }
func maxWait(d time.Duration) opt    { return func(e *Event) { e.MaxWait = d } }
func runTimeout(d time.Duration) opt { return func(e *Event) { e.RunTimeout = d } }
func deadline(d time.Duration) opt   { return func(e *Event) { e.Deadline = d } }
func sameRead() opt                  { return func(e *Event) { e.Join = "x" } }
func nested() opt                    { return func(e *Event) { e.Parent = 1 } }
func est(n int64) opt                { return func(e *Event) { e.EstimatedBytes = n } }

func rq(at int, id ID, c Class, o ...opt) Event {
	e := Event{At: ms(at), Kind: EvRequest, ID: id, Class: c, Group: "g", Key: "k"}
	for _, f := range o {
		f(&e)
	}
	return e
}

func gr(at int, id ID, c Class) Event { return Event{At: ms(at), Kind: EvGrant, ID: id, Class: c} }

func grd(at int, id ID, c Class, d time.Duration) Event {
	e := gr(at, id, c)
	e.Deadline = d
	return e
}

func dn(at int, id ID, bytes int64) Event {
	return Event{At: ms(at), Kind: EvDone, ID: id, Usage: Usage{BytesReceived: bytes}}
}

func fl(at int, id ID, k ErrKind, waited time.Duration) Event {
	return Event{At: ms(at), Kind: EvFail, ID: id, Err: k, Waited: waited}
}

// jn joins request id to work 2.
func jn(at int, id ID) Event { return Event{At: ms(at), Kind: EvJoin, ID: id, To: 2} }

func cn(at int, id ID) Event          { return Event{At: ms(at), Kind: EvCancel, ID: id} }
func rs(at int, id ID, c Class) Event { return Event{At: ms(at), Kind: EvRaise, ID: id, Class: c} }

// ck and ckg ask for a chunk of request 1 and grant it.
func ck(at int, n int64) Event      { return Event{At: ms(at), Kind: EvChunk, ID: 1, Bytes: n} }
func ckg(at int) Event              { return Event{At: ms(at), Kind: EvChunkGrant, ID: 1} }
func closeEv(at int) Event          { return Event{At: ms(at), Kind: EvClose} }
func vclose(at int, v string) Event { return Event{At: ms(at), Kind: EvViewClose, View: v} }
func held(at int, c Class, h time.Duration) Event {
	return Event{At: ms(at), Kind: EvHeldLong, Group: "g", Class: c, Held: h}
}

func vset(at int, v string, front bool, ttl time.Duration, r ...string) Event {
	return Event{At: ms(at), Kind: EvViewSet, View: v, Front: front, TTL: ttl, Resources: r}
}

func rtt(at int, d time.Duration) Event {
	return Event{At: ms(at), Kind: EvSample, Group: "g", Sample: Sample{Kind: SampleRoundTrip, Time: d}}
}

// xfer is a transfer sample of bytes in ten seconds.
func xfer(at int, bytes int64) Event {
	return Event{
		At:     ms(at),
		Kind:   EvSample,
		Group:  "g",
		Sample: Sample{Kind: SampleTransfer, Bytes: bytes, Time: 10 * time.Second},
	}
}

func st(at int, l LinkState, stretch float64) Event {
	return Event{At: ms(at), Kind: EvState, Group: "g", State: State{Link: l, Since: ms(at), Stretch: stretch}}
}

// budget sets the budget at the start of the trace.
func budget(b Budget) Event { return Event{Kind: EvBudget, Group: "g", Budget: b} }

// pausedBulk is a budget that pauses Bulk until the given time.
func pausedBulk(until time.Duration) Budget {
	pc := make(map[Class]Limit)
	pc[Bulk] = Limit{Paused: true}
	return Budget{Until: until, PerClass: pc}
}

// off returns the set of rules that a test switches off.
func off(rules ...Rule) map[Rule]bool {
	m := make(map[Rule]bool)
	for _, r := range rules {
		m[r] = true
	}
	return m
}

// only returns the count of one class: one.
func only(c Class) map[Class]int {
	m := make(map[Class]int)
	m[c] = 1
	return m
}

// snap is a snapshot of a group with nothing waiting.
func snap(at, places int, running map[Class]int, l LinkState) Event {
	return Event{
		At:       ms(at),
		Kind:     EvSnapshot,
		Group:    "g",
		Snapshot: Snapshot{Places: places, Running: running, State: State{Link: l}},
	}
}

// cat joins parts of a trace.
func cat(parts ...[]Event) []Event {
	var out []Event
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func evs(e ...Event) []Event { return e }

func dump(vs []Violation) string {
	var b strings.Builder
	for _, v := range vs {
		b.WriteString("\n  ")
		b.WriteString(v.String())
	}
	return b.String()
}

// clean fails the test when the trace breaks any rule.
func clean(
	t *testing.T,
	name string,
	trace []Event,
	p Params, //nolint:gocritic // a helper of the tests, which read better with values
) {
	t.Helper()
	p.exact = !p.margined
	if vs := Check(trace, p); len(vs) > 0 {
		t.Errorf("%s: want no violation, got:%s", name, dump(vs))
	}
}

// breaks fails the test unless the trace breaks rule r.
func breaks(
	t *testing.T,
	name string,
	trace []Event,
	p Params, //nolint:gocritic // a helper of the tests, which read better with values
	r Rule,
) {
	t.Helper()
	p.exact = !p.margined
	vs := Check(trace, p)
	for _, v := range vs {
		if v.Rule == r {
			if v.Section == "" || v.Section == "?" {
				t.Errorf("%s: violation without a section: %v", name, v)
			}
			return
		}
	}
	t.Errorf("%s: want a violation of %s, got:%s", name, r, dump(vs))
}

// yd and rg are a transfer (request 1) that gives its place back and gets one again.
// yd is at 100 ms.
func yd() Event { return Event{At: ms(100), Kind: EvYield, ID: 1} }

// ak: the transfer asks for a place again, after the work that went first.
func ak() Event       { return Event{At: ms(100), Kind: EvAsk, ID: 1} }
func rg(at int) Event { return Event{At: ms(at), Kind: EvRegrant, ID: 1, Class: Bulk} }

// lost is a lost connection.
func lost(at int) Event {
	return Event{At: ms(at), Kind: EvSample, Group: "g", Sample: Sample{Kind: SampleConnectionLost}}
}

// pausedView is a budget that pauses View work for a minute.
func pausedView() Budget {
	pc := make(map[Class]Limit)
	pc[View] = Limit{Paused: true}
	return Budget{Until: time.Minute, PerClass: pc}
}

// measured puts a group of two places into Constrained with the link measured so that the number of places is
// n: a finished call of 1000 bytes, a round trip of half a second and a transfer sample of n-0.5 round trips.
func measured(n int) []Event {
	return evs(
		rq(0, 900, Interactive), gr(0, 900, Interactive), dn(0, 900, 1000),
		rtt(0, 500*time.Millisecond), xfer(0, int64(n)*20000-10000),
		st(0, Constrained, 2),
	)
}

// pausedClass is a budget that pauses one class for a minute.
func pausedClass(c Class) Budget {
	pc := make(map[Class]Limit)
	pc[c] = Limit{Paused: true}
	return Budget{Until: time.Minute, PerClass: pc}
}

// margined makes the helpers of the tests judge with the margins of the soft findings.
func margined(p Params) Params { //nolint:gocritic // a helper of the tests
	p.margined = true
	return p
}

// exactly makes the judge find every difference, without the margins of the soft findings.
func exactly(p Params) Params { //nolint:gocritic // a helper of the tests
	p.exact = true
	return p
}
