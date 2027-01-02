package linksched_test

import (
	"context"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func (r *rig) state(want linksched.LinkState) {
	r.t.Helper()
	if got := r.s.State("g").Link; got != want {
		r.t.Fatalf("link state %v, want %v at %v", got, want, r.clk.Since())
	}
}

func TestOneBadRoundTripFromUnknownIsEnough(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.state(linksched.StateConstrained)
	st := r.s.State("g")
	if st.Stretch < 2 || st.Stretch > 4 || st.Old || st.Since != r.clk.Now() {
		t.Fatalf("state %+v: want stretch from 2 to 4, not old, since now", st)
	}
	if last, n := r.obs.last(); n != 1 || last.Link != linksched.StateConstrained {
		t.Fatalf("the observer saw %d changes, last %+v", n, last)
	}
}

func TestStateGoesInQuicklyAndOutSlowly(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.state(linksched.StateNormal)
	// Two bad samples, a good one, two bad ones: never three in a row.
	for _, d := range []time.Duration{slowRTT, slowRTT, goodRTT, slowRTT, slowRTT} {
		r.sample(linksched.SampleRoundTrip, d, 0)
		r.state(linksched.StateNormal)
	}
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.state(linksched.StateConstrained)
	// Good samples for less than the good time change nothing; a sample between the thresholds
	// (220 ms is not above 250 and not below 200) starts the good time again.
	r.clk.Advance(59 * time.Second)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.state(linksched.StateConstrained)
	r.sample(linksched.SampleRoundTrip, 220*msec, 0)
	r.clk.Advance(59 * time.Second)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.state(linksched.StateConstrained)
	r.clk.Advance(time.Second)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.state(linksched.StateNormal)
	if st := r.s.State("g"); st.Stretch != 1 || !st.Since.Equal(r.clk.Now()) {
		t.Fatalf("state %+v after going out", st)
	}
}

func TestLatencyAloneDoesNotDecide(t *testing.T) {
	t.Parallel()
	for name, samples := range map[string][]linksched.Sample{
		"satellite: slow answer, wide link": {
			{Kind: linksched.SampleRoundTrip, Time: slowRTT},
			{Kind: linksched.SampleTransfer, Time: time.Second, Bytes: 50_000_000},
		},
		"phone: quick answer, narrow link": {
			{Kind: linksched.SampleRoundTrip, Time: goodRTT},
			{Kind: linksched.SampleTransfer, Time: time.Second, Bytes: slowBytes},
			{Kind: linksched.SampleTransfer, Time: time.Second, Bytes: slowBytes},
			{Kind: linksched.SampleTransfer, Time: time.Second, Bytes: slowBytes},
		},
		"standing queue: round trip twice its lowest and 100 ms above it": {
			{Kind: linksched.SampleRoundTrip, Time: 50 * msec},
			{Kind: linksched.SampleRoundTrip, Time: 160 * msec},
			{Kind: linksched.SampleRoundTrip, Time: 170 * msec},
			{Kind: linksched.SampleRoundTrip, Time: 180 * msec},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 4)
			for _, s := range samples {
				s.At = r.clk.Now()
				r.s.Observe("g", s)
			}
			r.state(linksched.StateConstrained)
		})
	}
	r := newRig(t, 4)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, 50_000_000)
	r.sample(linksched.SampleFirstByte, 900*msec, 0) // an upper bound only: proves nothing
	r.state(linksched.StateNormal)
}

func TestLostConnectionIsOneBadSampleLikeAnyOther(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleConnectionLost, 0, 0)
	r.state(linksched.StateConstrained) // one bad sample is enough in Unknown

	n := newRig(t, 4)
	n.sample(linksched.SampleRoundTrip, goodRTT, 0)
	n.state(linksched.StateNormal)
	n.sample(linksched.SampleConnectionLost, 0, 0)
	n.sample(linksched.SampleConnectionLost, 0, 0)
	n.sample(linksched.SampleRoundTrip, goodRTT, 0) // a sample that is not bad ends the run
	n.sample(linksched.SampleConnectionLost, 0, 0)
	n.sample(linksched.SampleConnectionLost, 0, 0)
	n.state(linksched.StateNormal)
	n.sample(linksched.SampleConnectionLost, 0, 0)
	n.state(linksched.StateConstrained) // three in a row
	n.clk.Advance(time.Minute)
	n.sample(linksched.SampleRoundTrip, goodRTT, 0)
	n.state(linksched.StateNormal) // good samples after it lead back to Normal
}

func TestSamplesExpireAndSilenceNeverMakesNormal(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.clk.Advance(2*time.Minute - time.Second)
	if r.s.State("g").Old {
		t.Fatal("samples are not old before 2 minutes")
	}
	r.clk.Advance(time.Second)
	r.until("the notice of expiry", func() bool {
		last, n := r.obs.last()
		return n == 2 && last.Old
	})
	if st := r.s.State("g"); st.Link != linksched.StateConstrained || !st.Old {
		t.Fatalf("state %+v: the last known state stays, marked old", st)
	}
	r.clk.Advance(time.Hour)
	r.state(linksched.StateConstrained) // silence never makes a link Normal
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	if st := r.s.State("g"); st.Old {
		t.Fatal("a new sample ends the old mark")
	}
	// A silence starts the good time again: one good sample ends nothing.
	r.state(linksched.StateConstrained)
	r.clk.Advance(time.Minute)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.state(linksched.StateNormal)
}

func TestConstrainedLowersPlacesAndKeepsTheFloor(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	if p := r.snap().Places; p != 4 {
		t.Fatalf("places %d, want those of Normal until the throughput and the calls are measured", p)
	}
	// 0.9 Mbit/s and 800 ms carry 90 kB per round trip: calls of 50 kB keep two places busy.
	r.sample(linksched.SampleTransfer, time.Second, slowBytes)
	ctx := context.Background()
	warm := r.must(ctx, req(linksched.ClassView, "w"))
	r.clk.Advance(time.Second)
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	warm.Done(linksched.Usage{BytesReceived: 50_000})
	if p := r.snap().Places; p != 2 {
		t.Fatalf("places %d, want 2 of 4: what the link can keep busy", p)
	}
	v1 := r.must(ctx, req(linksched.ClassView, "a"))
	blocked := r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
	r.waiting(linksched.ClassBackground, 1)
	floor := r.must(ctx, req(linksched.ClassInteractive, "c"))
	if s := r.snap(); s.Running[linksched.ClassInteractive] != 1 {
		t.Fatalf("the last place is the floor of Interactive and Health: %+v", s.Running)
	}
	floor.Done(linksched.Usage{})
	v1.Done(linksched.Usage{})
	g := r.recv(blocked).g
	g.Done(linksched.Usage{})
	// Back to Normal: the parallelism of today.
	r.clk.Advance(time.Minute)
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, fastBytes)
	r.state(linksched.StateNormal)
	if p := r.snap().Places; p != 4 {
		t.Fatalf("places %d, want 4 in Normal", p)
	}
}

func TestStateOfAnUnknownGroup(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	if st := r.s.State("nobody"); st.Link != linksched.StateUnknown || st.Stretch != 1 || st.Budget || st.Old {
		t.Fatalf("state %+v", st)
	}
	if n := len(r.s.Snapshot().Groups); n != 0 {
		t.Fatalf("asking for a state must not make a group, got %d", n)
	}
}
