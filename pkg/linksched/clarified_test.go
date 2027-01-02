package linksched_test

import (
	"context"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// constrain puts group "g" into Constrained with a known link: 800 ms and about 0.9 Mbit/s.
func (r *rig) constrain() {
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes)
	r.state(linksched.StateConstrained)
}

// measured is constrain, then one second later one finished call, so that the places follow the measurement.
func (r *rig) measured() {
	r.constrain()
	r.clk.Advance(time.Second)
	g := r.must(context.Background(), req(linksched.ClassView, "m"))
	g.Done(linksched.Usage{BytesReceived: 5000})
}

func TestConstrainedPlacesFollowTheMeasuredCapacity(t *testing.T) {
	t.Parallel()
	r := newRig(t, 8)
	ctx := context.Background()
	r.constrain()
	if p := r.snap().Places; p != 8 {
		t.Fatalf("places %d on entry, want the 8 of Normal while no call was measured", p)
	}
	// 112.5 kB/s times 0.8 s is 90 kB; calls of 5 kB make 18 places, capped at the 8 of Normal.
	r.measured()
	if p := r.snap().Places; p != 8 {
		t.Fatalf("places %d, want 8: at most the places of Normal", p)
	}
	// Calls of 60 kB: the average grows and fewer calls fit in one round trip.
	call := func() {
		g := r.must(ctx, req(linksched.ClassView, "k"))
		g.Done(linksched.Usage{BytesReceived: 60_000})
	}
	r.clk.Advance(time.Second)
	call()
	first := r.snap().Places
	if first >= 8 || first < 2 {
		t.Fatalf("places %d, want fewer after bigger calls", first)
	}
	// A change waits a second: more calls in it do not move the places.
	for range 12 {
		call()
	}
	if p := r.snap().Places; p != first {
		t.Fatalf("places %d changed within one second of the last change, from %d", p, first)
	}
	r.clk.Advance(time.Second)
	call()
	if p := r.snap().Places; p >= first || p < 1 {
		t.Fatalf("places %d, want fewer than %d after a second and more big calls", p, first)
	}
	one := newRig(t, 1)
	one.measured()
	if p := one.snap().Places; p != 1 {
		t.Fatalf("a group of one place keeps it, got %d", p)
	}
}

func TestDoBooksNoCallOfItsOwnWhenNestedWorkBookedCalls(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	cost := func() int64 { return r.snap().Cost[linksched.ClassInteractive] }
	_, err := linksched.Do(
		context.Background(),
		r.s,
		req(linksched.ClassInteractive, "k"),
		"",
		func(ctx context.Context) (int, error) {
			g, aerr := r.s.Acquire(ctx, req(linksched.ClassBackground, "k"))
			if aerr != nil {
				return 0, aerr
			}
			g.Done(linksched.Usage{BytesReceived: 1000})
			return 0, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	once := cost()
	_, _ = linksched.Do(
		context.Background(),
		r.s,
		req(linksched.ClassInteractive, "k"),
		"",
		func(context.Context) (int, error) {
			return 0, nil
		},
	)
	alone := cost() - once
	if alone <= 0 {
		t.Fatalf("a Do without nested work books one call, got %d", alone)
	}
	// 1000 bytes and one call for the nested call; the Do itself adds none.
	if once != 1000+alone {
		t.Fatalf("cost %d, want the nested call (%d bytes plus one call %d) and no second call", once, 1000, alone)
	}
}

func TestBothBelowTheirShareBackgroundGoesFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	// Only View work has been done, so both lower classes are below their share.
	v := r.must(ctx, req(linksched.ClassView, "k"))
	bulk := r.acquireAsync(ctx, req(linksched.ClassBulk, "b"))
	r.waiting(linksched.ClassBulk, 1)
	back := r.acquireAsync(ctx, req(linksched.ClassBackground, "g"))
	r.waiting(linksched.ClassBackground, 1)
	v.Done(linksched.Usage{BytesReceived: 1000})
	g := r.recv(back).g
	if g == nil {
		t.Fatal("Background must go before Bulk when both are below their share")
	}
	if s := r.snap(); s.Running[linksched.ClassBulk] != 0 {
		t.Fatalf("Bulk ran first: %+v", s.Running)
	}
	g.Done(linksched.Usage{BytesReceived: 1000})
	r.recv(bulk).g.Done(linksched.Usage{})
}

func TestReturningKeyKeepsAtMostOnePieceOfLead(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	// Key "a" is served ten pieces while it is the only key; then both keys wait with two pieces each.
	for range 10 {
		g := r.must(ctx, req(linksched.ClassView, "a"))
		g.Done(linksched.Usage{BytesReceived: 4096})
	}
	hold := r.must(ctx, req(linksched.ClassInteractive, "x"))
	keys := []string{"a", "a", "b", "b"}
	chans := make([]<-chan outcome, 0, len(keys))
	for i, k := range keys {
		chans = append(chans, r.acquireAsync(ctx, req(linksched.ClassView, k)))
		r.waiting(linksched.ClassView, i+1)
	}
	hold.Done(linksched.Usage{})
	order := make([]string, 0, len(keys))
	for range keys {
		i, g := r.nextGrant(chans)
		order = append(order, keys[i])
		g.Done(linksched.Usage{BytesReceived: 4096})
	}
	if order[0] == order[1] {
		t.Fatalf("order %v: the key that came back must not take two places in a row before the other key", order)
	}
}

func TestTransferGivesItsPlaceBackBetweenChunks(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	r.constrain()
	bulk := r.must(ctx, req(linksched.ClassBulk, "t"))
	if err := bulk.Wait(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	// One lower place is left for View work, so it waits behind the transfer.
	view := r.acquireAsync(ctx, req(linksched.ClassView, "v"))
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(time.Second) // the pace of the first chunk is over
	next := make(chan error, 1)
	go func() { next <- bulk.Wait(ctx, 1000) }()
	g := r.recv(view).g
	if g == nil {
		t.Fatal("the transfer did not give its place back to waiting View work")
	}
	r.waiting(linksched.ClassBulk, 1) // it waits for a place again, as Bulk
	if s := r.snap(); s.Running[linksched.ClassBulk] != 0 {
		t.Fatalf("snapshot %+v: the transfer holds no place while it waits", s)
	}
	g.Done(linksched.Usage{BytesReceived: 100})
	select {
	case err := <-next:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(guard):
		t.Fatal("the transfer did not get a place again")
	}
	if s := r.snap(); s.Running[linksched.ClassBulk] != 1 {
		t.Fatalf("snapshot %+v: the transfer holds a place again", s)
	}
	bulk.Done(linksched.Usage{BytesSent: 2000})
	if s := r.snap(); s.Running[linksched.ClassBulk] != 0 {
		t.Fatalf("places left: %+v", s.Running)
	}
}

func TestRequeuedTransferEndsWithItsContextAndWithClose(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"cancel", "close"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, 1)
			bg := context.Background()
			r.constrain()
			bulk := r.must(bg, req(linksched.ClassBulk, "t"))
			view := r.acquireAsync(bg, req(linksched.ClassView, "v"))
			r.waiting(linksched.ClassView, 1)
			ctx, cancel := context.WithCancel(bg)
			done := make(chan error, 1)
			go func() { done <- bulk.Wait(ctx, 10) }()
			vg := r.recv(view).g
			r.until("the transfer to wait again", func() bool { return r.snap().Waiting[linksched.ClassBulk] == 1 })
			if how == "cancel" {
				cancel()
			} else {
				_ = r.s.Close()
			}
			if err := <-done; err == nil {
				t.Fatal("a transfer that waits for a place again must end with the cancel or the close")
			}
			bulk.Done(linksched.Usage{})
			vg.Done(linksched.Usage{})
			r.until(
				"no place left",
				func() bool { return r.snap().Running[linksched.ClassBulk]+r.snap().Running[linksched.ClassView] == 0 },
			)
			cancel()
		})
	}
}

func TestConstrainedTransferHoldsOnePlaceAndLeavesTheLastLowerOne(t *testing.T) {
	t.Parallel()
	r := newRig(t, 3)
	ctx := context.Background()
	r.measured() // places: at most 2, one is the floor, so one place for lower work
	if p := r.snap().Places; p < 2 {
		t.Fatalf("places %d", p)
	}
	b1 := r.must(ctx, req(linksched.ClassBulk, "t1"))
	b2 := r.acquireAsync(ctx, req(linksched.ClassBulk, "t2"))
	r.waiting(linksched.ClassBulk, 1)
	if s := r.snap(); s.Running[linksched.ClassBulk] != 1 {
		t.Fatalf("a transfer holds at most one place in Constrained: %+v", s.Running)
	}
	b1.Done(linksched.Usage{BytesReceived: 100})
	r.recv(b2).g.Done(linksched.Usage{})
}

// Between two chunks, a transfer whose class is below its minimum share keeps its place: the share
// goes before the waiting View, also when another transfer runs beside it. The rule that a transfer
// in Constrained takes a place only beside no other is for a new place, not for the one it holds.
func TestTransferBelowItsShareKeepsItsPlaceBesideAnotherTransfer(t *testing.T) {
	t.Parallel()
	r := newRig(t, 3)
	ctx := context.Background()
	v0 := r.must(ctx, req(linksched.ClassView, "v0")) // cost of other work in the window: Bulk is below its share
	v0.Done(linksched.Usage{BytesReceived: 5000})
	tr := r.must(ctx, req(linksched.ClassBulk, "t"))
	x := r.must(ctx, req(linksched.ClassBulk, "x"))
	defer x.Done(linksched.Usage{})
	r.constrain()
	view := r.acquireAsync(ctx, req(linksched.ClassView, "v")) // the last place is the floor's: it waits
	r.waiting(linksched.ClassView, 1)
	done := make(chan error, 1)
	go func() { done <- tr.Wait(ctx, 1000) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case o := <-view:
		o.g.Done(linksched.Usage{})
		t.Fatal("the transfer gave its place to View although the share of Bulk goes first")
	case <-time.After(2 * time.Second):
		t.Fatal("the transfer neither went on nor gave its place")
	}
	if w := r.snap().Waiting[linksched.ClassView]; w != 1 {
		t.Fatalf("%d View waiting, want 1: the transfer kept its place", w)
	}
	tr.Done(linksched.Usage{})
	r.recv(view).g.Done(linksched.Usage{}) // the place of the transfer, once it is done
}
