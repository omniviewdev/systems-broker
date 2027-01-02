package linksched_test

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func TestExitNeedsAGoodSampleOfEverySignalThatWasBad(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes) // the throughput is bad
	r.state(linksched.StateConstrained)
	// Round trips alone are good for four minutes: the throughput was not measured again.
	for range 8 {
		r.clk.Advance(30 * time.Second)
		r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	}
	r.state(linksched.StateConstrained)
	r.sample(linksched.SampleTransfer, time.Second, fastBytes)
	r.state(linksched.StateNormal)
}

// A link that became fast leaves Constrained although its transfers are sampled only once: the good
// sample of the throughput stays good when a round trip of another signal is not good for a while.
// The good time begins again at that round trip; the throughput needs no new sample for it.
func TestExitKeepsTheGoodSampleOfASignalThatWasNotBadAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.constrain() // round trip 800 ms and throughput 0.9 Mbit/s: both bad
	r.clk.Advance(time.Second)
	r.sample(linksched.SampleTransfer, time.Second, fastBytes) // the link is fast: one transfer sample
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	for range 10 { // a connection whose round trip is still high, and falls
		r.clk.Advance(time.Second)
		r.sample(linksched.SampleRoundTrip, 400*time.Millisecond, 0)
	}
	for range 70 { // then good round trips only, for more than the good time
		r.clk.Advance(time.Second)
		r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	}
	r.state(linksched.StateNormal)
}

func TestBudgetPlacesOfAClassHold(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	r.s.SetBudget("g", linksched.Budget{
		Until:    r.clk.Now().Add(time.Hour),
		PerClass: perClass(linksched.ClassView, linksched.Limit{Places: 1}),
	})
	first := r.must(ctx, req(linksched.ClassView, "a"))
	second := r.acquireAsync(ctx, req(linksched.ClassView, "b"))
	r.waiting(linksched.ClassView, 1)
	first.Done(linksched.Usage{})
	r.recv(second).g.Done(linksched.Usage{})
}

func TestPausedBudgetHoldsBackAndEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.s.SetBudget("g", linksched.Budget{
		Until: r.clk.Now().Add(time.Minute),
		Total: linksched.Limit{Paused: true},
	})
	got := r.acquireAsync(context.Background(), req(linksched.ClassView, "a"))
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(time.Minute)
	r.recv(got).g.Done(linksched.Usage{})
}

func TestOverBudgetCountsTheFloorAndWorkThatRanBefore(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	before := r.must(ctx, req(linksched.ClassView, "a")) // runs when the budget is set
	r.s.SetBudget("g", linksched.Budget{
		Until: r.clk.Now().Add(time.Hour),
		Total: linksched.Limit{BytesPerSecond: 1000},
	})
	before.Done(linksched.Usage{BytesReceived: 5000})
	person := r.must(ctx, req(linksched.ClassInteractive, "p"))
	person.Done(linksched.Usage{BytesReceived: 10 << 20}) // the first lump counts as well
	if over, want := r.snap().OverBudget, int64(5000+10<<20); over != want {
		t.Fatalf("over budget %d, want %d: the bytes the budget did not let go, at once", over, want)
	}
	r.clk.Advance(time.Second)
	if over, want := r.snap().OverBudget, int64(5000+10<<20-1000); over != want {
		t.Fatalf("over budget %d after a second, want %d: the rate of the budget is subtracted", over, want)
	}
}

// A budget that limits neither bytes nor places in total, here one that pauses only Bulk, lets
// every byte of the floor and of the work that ran before it go: nothing is over it.
func TestOverBudgetWithoutALimitInTotalIsZero(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	before := r.must(ctx, req(linksched.ClassView, "a"))
	pause := map[linksched.Class]linksched.Limit{linksched.ClassBulk: {Paused: true}} //nolint:exhaustive // only Bulk
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Hour), PerClass: pause})
	before.Done(linksched.Usage{BytesReceived: 5000})
	person := r.must(ctx, req(linksched.ClassInteractive, "p"))
	person.Done(linksched.Usage{BytesReceived: 10 << 20})
	if over := r.snap().OverBudget; over != 0 {
		t.Fatalf("over budget %d, want 0: the budget limits no bytes and no places in total", over)
	}
}

// A paused budget has rate zero: all the bytes of the floor are over it, and stay over.
func TestOverBudgetOfAPausedTotalKeepsTheFloorBytes(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{Paused: true}})
	person := r.must(ctx, req(linksched.ClassInteractive, "p"))
	person.Done(linksched.Usage{BytesReceived: 10 << 20})
	r.clk.Advance(time.Second)
	if over, want := r.snap().OverBudget, int64(10<<20); over != want {
		t.Fatalf("over budget %d, want %d: a paused budget lets nothing go", over, want)
	}
}

// A budget that limits only the places counts the work that took a place above them: the floor
// beyond the limit. Work that ran before it, and floor work within the limit, are not over it.
func TestOverBudgetOfPlacesCountsTheWorkAboveThem(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	before := r.must(ctx, req(linksched.ClassView, "a")) // holds the one place of the budget
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{Places: 1}})
	above := r.must(ctx, req(linksched.ClassInteractive, "p")) // the floor goes above the limit
	before.Done(linksched.Usage{BytesReceived: 5000})
	above.Done(linksched.Usage{BytesReceived: 7000})
	within := r.must(ctx, req(linksched.ClassInteractive, "q")) // the only place: within the limit
	within.Done(linksched.Usage{BytesReceived: 9000})
	if over, want := r.snap().OverBudget, int64(7000); over != want {
		t.Fatalf("over budget %d, want %d: only the bytes of the work above the places", over, want)
	}
}

// When more work holds places at the set than a budget of places allows, all of that running work
// goes over the lower budget: the bytes it moves from then on count.
func TestOverBudgetOfPlacesCountsWorkThatRanAboveThemAtTheSet(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	a := r.must(ctx, req(linksched.ClassView, "a"))
	b := r.must(ctx, req(linksched.ClassView, "b"))
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{Places: 1}})
	a.Done(linksched.Usage{BytesReceived: 5000})
	b.Done(linksched.Usage{BytesReceived: 6000})
	if over, want := r.snap().OverBudget, int64(11000); over != want {
		t.Fatalf("over budget %d, want %d: two pieces ran at the set of a budget of one place", over, want)
	}
}

// Nested work that outlived its grant and ran when a budget of places was set, while more places
// were held than it allows, counts over the budget: it ran at the set too.
func TestOverBudgetOfPlacesCountsNestedWorkThatRanAtTheSet(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	parent := r.must(ctx, req(linksched.ClassView, "a"))
	nested, err := r.s.Acquire(parent.Context(), req(linksched.ClassView, "a"))
	if err != nil {
		t.Fatal(err)
	}
	parent.Done(linksched.Usage{}) // the nested work runs on without its grant
	b := r.must(ctx, req(linksched.ClassView, "b"))
	c := r.must(ctx, req(linksched.ClassView, "c"))
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{Places: 1}})
	nested.Done(linksched.Usage{BytesReceived: 7000})
	b.Done(linksched.Usage{})
	c.Done(linksched.Usage{})
	if over, want := r.snap().OverBudget, int64(7000); over != want {
		t.Fatalf("over budget %d, want %d: the nested work ran at the set of a budget of one place", over, want)
	}
}

func TestNestedCostCountsForTheKeyOfTheParent(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	ctx := context.Background()
	holder := r.must(ctx, req(linksched.ClassView, "h")) // the class has work throughout: its keys stay
	// key b reads half as much, in a piece of its own: without the nested cost, a would have read less
	other := r.must(ctx, req(linksched.ClassView, "b"))
	other.Done(linksched.Usage{BytesReceived: 1 << 19})
	parent := r.must(ctx, req(linksched.ClassView, "a"))
	nested, err := r.s.Acquire(parent.Context(), req(linksched.ClassView, "a"))
	if err != nil {
		t.Fatal(err)
	}
	nested.Done(linksched.Usage{BytesReceived: 1 << 20})
	a := r.acquireAsync(ctx, req(linksched.ClassView, "a"))
	r.waiting(linksched.ClassView, 1)
	b := r.acquireAsync(ctx, req(linksched.ClassView, "b"))
	r.waiting(linksched.ClassView, 2)
	parent.Done(linksched.Usage{})
	defer holder.Done(linksched.Usage{})
	i, g := r.nextGrant([]<-chan outcome{a, b})
	if i != 1 {
		t.Fatal("key a read 1 MiB under its parent and came first before key b")
	}
	g.Done(linksched.Usage{})
}

func TestNestedWorkOfAnotherGroupIsNotNested(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	parent := r.must(ctx, req(linksched.ClassView, "a"))
	other := linksched.Request{Class: linksched.ClassView, Group: "h", Key: "k"}
	blocker := r.must(ctx, other)
	got := r.acquireAsync(parent.Context(), other)
	r.until("work of another group to wait for its own place", func() bool {
		select {
		case o := <-got:
			t.Errorf("work of group h ran under a grant of group g: %v", o.err)
			return true
		default:
		}
		for _, g := range r.s.Snapshot().Groups {
			if g.Group == "h" && g.Waiting[linksched.ClassView] == 1 {
				return true
			}
		}
		return false
	})
	blocker.Done(linksched.Usage{})
	parent.Done(linksched.Usage{})
}

func TestNewBudgetStartsWithoutTheOldPace(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	slow := func(bps int64) linksched.Budget {
		return linksched.Budget{
			Until:    r.clk.Now().Add(time.Hour),
			PerClass: perClass(linksched.ClassBulk, linksched.Limit{BytesPerSecond: bps}),
		}
	}
	r.s.SetBudget("g", slow(1000))
	bulk := r.must(ctx, req(linksched.ClassBulk, "k"))
	if err := bulk.Wait(ctx, 10_000); err != nil { // the next chunk is 10 s away
		t.Fatal(err)
	}
	r.s.SetBudget("g", slow(1_000_000))
	done := make(chan error, 1)
	go func() { done <- bulk.Wait(ctx, 100) }()
	r.until("the chunk under the new budget", func() bool {
		select {
		case err := <-done:
			return err == nil
		default:
			return false
		}
	})
	bulk.Done(linksched.Usage{})
}

func TestAViewChangeLetsWaitingWorkStart(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	r.s.SetBudget("g", linksched.Budget{
		Until:    r.clk.Now().Add(time.Hour),
		PerClass: perClass(linksched.ClassBackground, linksched.Limit{Paused: true}),
	})
	q := req(linksched.ClassView, "k")
	q.Resources = []linksched.Resource{"x"}
	got := r.acquireAsync(ctx, q) // nobody sees x: it is Background, and that is paused
	r.waiting(linksched.ClassBackground, 1)
	if err := r.s.SetView("v", linksched.View{Resources: []linksched.Resource{"x"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	r.recv(got).g.Done(linksched.Usage{})
}

func TestVisibilityNeverLowersInteractive(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	q := req(linksched.ClassInteractive, "p")
	q.Resources = []linksched.Resource{"unseen"}
	g := r.must(context.Background(), q)
	if c := g.Class(); c != linksched.ClassInteractive {
		t.Fatalf("class %v, want Interactive: what a person does is not lowered by what is on screen", c)
	}
	g.Done(linksched.Usage{})
}

func TestTransferGivesItsPlaceBackForInteractiveWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	bulk := r.must(ctx, req(linksched.ClassBulk, "t"))
	if err := bulk.Wait(ctx, 1000); err != nil {
		t.Fatal(err)
	}
	person := r.acquireAsync(ctx, req(linksched.ClassInteractive, "p"))
	r.waiting(linksched.ClassInteractive, 1)
	next := make(chan error, 1)
	go func() { next <- bulk.Wait(ctx, 1000) }()
	g := r.recv(person).g
	g.Done(linksched.Usage{})
	if err := <-next; err != nil {
		t.Fatal(err)
	}
	bulk.Done(linksched.Usage{})
}

func TestPacedTransferHoldsNoPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	r.constrain()
	bulk := r.must(ctx, req(linksched.ClassBulk, "t"))
	if err := bulk.Wait(ctx, 64<<10); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- bulk.Wait(ctx, 64<<10) }() // the pace puts this one to sleep
	r.until("the sleep of the transfer", func() bool { return r.clk.Timers() > 0 })
	view := r.acquireAsync(ctx, req(linksched.ClassView, "v"))
	g := r.recv(view).g // a transfer that waits for its pace holds no place
	g.Done(linksched.Usage{})
	next, _ := r.clk.Next()
	r.clk.AdvanceTo(next)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	bulk.Done(linksched.Usage{})
}

func TestWaitAfterDoneSaysSo(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	g := r.must(context.Background(), req(linksched.ClassBulk, "t"))
	g.Done(linksched.Usage{})
	if err := g.Wait(context.Background(), 1); !errors.Is(err, linksched.ErrDone) {
		t.Fatalf("Wait after Done: %v, want ErrDone", err)
	}
	if n := g.ChunkSize(); n != 0 {
		t.Fatalf("ChunkSize after Done: %d, want 0", n)
	}
}

func TestRunTimeoutSurvivesClose(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	q := req(linksched.ClassView, "k")
	q.RunTimeout = 50 * time.Millisecond
	g := r.must(context.Background(), q)
	ctx := g.Context()
	_ = r.s.Close()
	r.armed(50*time.Millisecond, true)
	r.clk.Advance(50 * time.Millisecond)
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Fatalf("error %v, want the deadline", ctx.Err())
		}
	case <-time.After(guard):
		t.Fatal("the time limit of running work did not hold after Close")
	}
	g.Done(linksched.Usage{})
}

func TestGoexitInSharedWorkReachesTheCaller(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	result := make(chan bool, 1)
	go func() {
		exited := true
		defer func() { result <- exited }()
		_, _ = linksched.Do(context.Background(), r.s, req(linksched.ClassView, "k"), "j",
			func(context.Context) (int, error) {
				runtime.Goexit()
				return 1, nil
			})
		exited = false
	}()
	select {
	case exited := <-result:
		if !exited {
			t.Fatal("a caller got a value from work that left its goroutine")
		}
	case <-time.After(guard):
		t.Fatal("a caller of shared work that called Goexit never came back")
	}
}

func TestBackgroundKeepsItsShareUnderConstantViewLoad(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	classes := [2]linksched.Class{linksched.ClassView, linksched.ClassBackground}
	chans := make([]<-chan outcome, 2)
	cur := r.must(ctx, req(linksched.ClassView, "v"))
	for i, c := range classes {
		chans[i] = r.acquireAsync(ctx, req(c, "k"))
		r.waiting(c, 1)
	}
	background := 0
	const rounds = 15
	for range rounds {
		cur.Done(linksched.Usage{BytesReceived: 10_000})
		i, g := r.nextGrant(chans)
		if classes[i] == linksched.ClassBackground {
			background++
		}
		chans[i] = r.acquireAsync(ctx, req(classes[i], "k"))
		r.waiting(classes[i], 1)
		cur = g
	}
	cur.Done(linksched.Usage{})
	if background < 2 || background > rounds/2 {
		t.Fatalf("Background got %d of %d places beside constant View work, want about its fifth", background, rounds)
	}
}

// pacedGap starts a chunk of 64 KiB of a transfer that is paced now and returns how long it waits.
func pacedGap(t *testing.T, r *rig, bulk *linksched.Grant) time.Duration {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- bulk.Wait(context.Background(), 64<<10) }()
	r.until("a paced chunk", func() bool { // the next deadline is that of the chunk, not the expiry of the samples
		next, ok := r.clk.Next()
		return ok && next.Sub(r.clk.Now()) < time.Minute
	})
	next, _ := r.clk.Next()
	gap := next.Sub(r.clk.Now())
	r.clk.AdvanceTo(next)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return gap
}

func TestPacedTransferProbesAboveTheEstimateAndFollowsAFasterLink(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.constrain() // the probe begins as the group enters Constrained
	bulk := r.must(context.Background(), req(linksched.ClassBulk, "t"))
	if err := bulk.Wait(context.Background(), 64<<10); err != nil {
		t.Fatal(err)
	}
	if gap := pacedGap(t, r, bulk); gap > 500*time.Millisecond { // 64 KiB at 1.25 times 112.5 kB/s
		t.Fatalf("gap %v, want the pace of a probe above the estimate", gap)
	}
	r.sample(linksched.SampleTransfer, 500*time.Millisecond, 128<<10) // the link carried the two chunks offered
	pacedGap(t, r, bulk)                                              // this chunk was paced before the sample
	if gap := pacedGap(t, r, bulk); gap > 300*time.Millisecond {
		t.Fatalf("gap %v after a probe that the link followed, want the pace doubled", gap)
	}
	bulk.Done(linksched.Usage{})
}

func TestProbeDoesNotGrowWhenTheLinkDoesNotFollowAndEndsAfterTwoWindows(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	r.constrain()
	bulk := r.must(context.Background(), req(linksched.ClassBulk, "t"))
	if err := bulk.Wait(context.Background(), 64<<10); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(2 * time.Second)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes) // the link is full: it gave no more
	if err := bulk.Wait(context.Background(), 64<<10); err != nil {
		t.Fatal(err)
	}
	if gap := pacedGap(t, r, bulk); gap < 400*time.Millisecond { // 64 KiB at 1.25 times 112.5 kB/s
		t.Fatalf("gap %v, want the first step of the probe, not doubled", gap)
	}
	r.clk.Advance(20 * time.Second) // two windows after the probe began, it is over
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes)
	if err := bulk.Wait(context.Background(), 64<<10); err != nil {
		t.Fatal(err)
	}
	if gap := pacedGap(t, r, bulk); gap < 550*time.Millisecond {
		t.Fatalf("gap %v, want the pace of the estimate between two probes", gap)
	}
	bulk.Done(linksched.Usage{})
}

func TestShareDoesNotTakeTheOnlyPlaceFromInteractiveBeforeAWindow(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	cur := r.must(ctx, req(linksched.ClassInteractive, "p"))
	cur.Done(linksched.Usage{BytesReceived: 10_000}) // the window holds work, so Background is below its share
	cur = r.must(ctx, req(linksched.ClassInteractive, "p"))
	bg := r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
	r.waiting(linksched.ClassBackground, 1)
	person := r.acquireAsync(ctx, req(linksched.ClassInteractive, "p"))
	r.waiting(linksched.ClassInteractive, 1)
	var firstBackground time.Duration
	background := 0
	for i := 1; i <= 25; i++ {
		r.clk.Advance(time.Second)
		cur.Done(linksched.Usage{BytesReceived: 10_000})
		chans := []<-chan outcome{person, bg}
		k, g := r.nextGrant(chans)
		if k == 1 {
			background++
			if firstBackground == 0 {
				firstBackground = time.Duration(i) * time.Second
			}
			bg = r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
			r.waiting(linksched.ClassBackground, 1)
			person = chans[0]
		} else {
			person = r.acquireAsync(ctx, req(linksched.ClassInteractive, "p"))
			r.waiting(linksched.ClassInteractive, 1)
			bg = chans[1]
		}
		cur = g
	}
	cur.Done(linksched.Usage{})
	if background < 1 || background > 4 || firstBackground < 10*time.Second {
		t.Fatalf("Background got %d pieces, the first after %v: want about one a window, none before a whole one",
			background, firstBackground)
	}
}

func TestShareGoesFirstOnPlacesThatAreNotTheLastButNotBeforeInteractiveOnTheLast(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	ctx := context.Background()
	warm := r.must(ctx, req(linksched.ClassView, "w"))
	warm.Done(linksched.Usage{BytesReceived: 100_000}) // Background is below its share now
	b1 := r.must(ctx, req(linksched.ClassBackground, "b"))
	b2 := r.must(ctx, req(linksched.ClassBackground, "b"))
	b3 := r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
	r.waiting(linksched.ClassBackground, 1)
	person := r.acquireAsync(ctx, req(linksched.ClassInteractive, "p"))
	r.waiting(linksched.ClassInteractive, 1)
	b1.Done(linksched.Usage{BytesReceived: 100}) // the last place frees: the person goes first
	g := r.recv(person).g
	b2.Done(linksched.Usage{BytesReceived: 100})
	r.recv(b3).g.Done(linksched.Usage{})
	g.Done(linksched.Usage{})
}

// After a window in which nothing but Bulk finished, Background that has waited a whole window is
// below its share: it gets the next free place before a View that waits too.
func TestShareOfAnEmptyWindowAfterAWholeWindowOfWaiting(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	bulk := r.must(ctx, req(linksched.ClassBulk, "x"))
	bg := r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
	r.waiting(linksched.ClassBackground, 1)
	r.clk.Advance(10500 * time.Millisecond) // Background waits longer than a share window
	view := r.acquireAsync(ctx, req(linksched.ClassView, "v"))
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(500 * time.Millisecond)
	bulk.Done(linksched.Usage{BytesReceived: 50_000})
	chans := []<-chan outcome{bg, view}
	i, g := r.nextGrant(chans)
	g.Done(linksched.Usage{})
	_, g = r.nextGrant(chans)
	g.Done(linksched.Usage{})
	if i != 0 {
		t.Fatal("a View got the place before Background, which had waited a whole window without a share")
	}
}

// After a quiet moment, the first free place stays with the order: a page that opens together
// with Background work goes first, though nothing counted in the window.
func TestShareOfAnEmptyWindowLeavesTheFirstPlaceToThePage(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	bulk := r.must(ctx, req(linksched.ClassBulk, "x"))
	r.clk.Advance(10500 * time.Millisecond) // a quiet moment longer than a share window
	bg := r.acquireAsync(ctx, req(linksched.ClassBackground, "b"))
	r.waiting(linksched.ClassBackground, 1)
	view := r.acquireAsync(ctx, req(linksched.ClassView, "v"))
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(500 * time.Millisecond)
	bulk.Done(linksched.Usage{BytesReceived: 50_000})
	chans := []<-chan outcome{bg, view}
	i, g := r.nextGrant(chans)
	g.Done(linksched.Usage{})
	_, g = r.nextGrant(chans)
	g.Done(linksched.Usage{})
	if i != 1 {
		t.Fatal("Background took the first place after a quiet moment from a View that opened with it")
	}
}

// On one place with constant Interactive and constant Background work, Background gets its
// share about once per share window: its wait counts from its last place, so it never goes twice
// in a row before a waiting action.
func TestShareOnOnePlaceWaitsFromItsLastPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	// two Background pieces wait all the time, so its queue never empties
	classes := []linksched.Class{linksched.ClassInteractive, linksched.ClassBackground, linksched.ClassBackground}
	chans := make([]<-chan outcome, len(classes))
	for i, c := range classes {
		chans[i] = r.acquireAsync(ctx, req(c, "k"))
	}
	order := make([]linksched.Class, 0, 60)
	for range 60 {
		i, g := r.nextGrant(chans)
		order = append(order, classes[i])
		chans[i] = r.acquireAsync(ctx, req(classes[i], "k"))
		want := 1
		if classes[i] == linksched.ClassBackground {
			want = 2
		}
		r.waiting(classes[i], want)
		r.clk.Advance(time.Second)
		g.Done(linksched.Usage{BytesReceived: 10_000})
	}
	bg := 0
	for i, c := range order {
		if c != linksched.ClassBackground {
			continue
		}
		bg++
		if i > 0 && order[i-1] == linksched.ClassBackground {
			t.Fatalf("Background got two places in a row before a waiting action: %v", order)
		}
	}
	if bg < 4 || bg > 8 { // 60 s of one-second pieces: about one Background piece per 10 s window
		t.Fatalf("Background got %d of 60 places, want about one per share window: %v", bg, order)
	}
}

// The time limit of a run counts only the time with a place: a transfer that a budget pauses for
// longer than its RunTimeout, without a place, keeps its context.
func TestRunTimeoutDoesNotCountTheTimeWithoutAPlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	q := req(linksched.ClassBulk, "k")
	q.RunTimeout = 2 * time.Second
	g := r.must(ctx, q)
	defer g.Done(linksched.Usage{})
	pause := map[linksched.Class]linksched.Limit{linksched.ClassBulk: {Paused: true}} //nolint:exhaustive // only Bulk
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(10 * time.Second), PerClass: pause})
	done := make(chan error, 1)
	go func() { done <- g.Wait(ctx, 1000) }()
	r.until("the transfer to sleep without its place", func() bool {
		return r.snap().Running[linksched.ClassBulk] == 0
	})
	r.clk.Advance(10 * time.Second)
	if err := r.recvErr(done); err != nil {
		t.Fatal(err)
	}
	if err := g.Context().Err(); err != nil {
		t.Fatalf("the run ended after %v without a place and none with one: %v", 10*time.Second, err)
	}
}

// A key that begins to wait again continues at the level of its class, not from where it stopped:
// a key that was served while others waited keeps no credit for its idle time.
func TestKeyThatBeginsToWaitContinuesAtTheLevel(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	bg := linksched.ClassBackground
	next := func(chans ...<-chan outcome) (int, *linksched.Grant) { return r.nextGrant(chans) }
	// b keeps the class busy; a reads 300 kB once and goes idle above the level.
	b1 := r.must(ctx, req(bg, "b"))
	a1 := r.acquireAsync(ctx, req(bg, "a"))
	r.waiting(bg, 1)
	b2 := r.acquireAsync(ctx, req(bg, "b"))
	r.waiting(bg, 2)
	b1.Done(linksched.Usage{BytesReceived: 100_000})
	_, g := next(a1) // a has the lowest counter
	g.Done(linksched.Usage{BytesReceived: 300_000})
	chans := []<-chan outcome{b2}
	for range 4 { // b reads 100 kB at a time: the level passes the counter of the idle key a
		bn := r.acquireAsync(ctx, req(bg, "b"))
		r.waiting(bg, 1)
		_, g = next(chans...)
		chans = []<-chan outcome{bn}
		g.Done(linksched.Usage{BytesReceived: 100_000})
	}
	_, held := next(chans...) // the last b piece holds the place while c and a come
	last := r.acquireAsync(ctx, req(bg, "b"))
	r.waiting(bg, 1)
	c := r.acquireAsync(ctx, req(bg, "c")) // a new key begins at the level
	r.waiting(bg, 2)
	a2 := r.acquireAsync(ctx, req(bg, "a")) // a comes back: at the level too, after c
	r.waiting(bg, 3)
	held.Done(linksched.Usage{BytesReceived: 100_000})
	i, g := next(c, a2)
	g.Done(linksched.Usage{})
	if i != 0 {
		t.Fatal("key a came back below the level and went before key c, which waited longer at the same level")
	}
	_, g = next(a2, last)
	g.Done(linksched.Usage{})
	_, g = next(a2, last)
	g.Done(linksched.Usage{})
}

// Nested work that a person raises counts in its own raised class, not in the lower class of the
// grant that it runs under: a budget that holds the grant's class back does not hold it.
func TestNestedWorkRaisedByAPersonCountsInItsOwnClass(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	ctx := context.Background()
	parent := r.must(ctx, req(linksched.ClassBackground, "k"))
	defer parent.Done(linksched.Usage{})
	nested, err := r.s.Acquire(parent.Context(), req(linksched.ClassBackground, "k"))
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Done(linksched.Usage{})
	nested.Raise(linksched.ClassInteractive)
	if c := nested.Class(); c != linksched.ClassInteractive {
		t.Fatalf("raised nested work is in class %v, want Interactive", c)
	}
	if c := parent.Class(); c != linksched.ClassBackground {
		t.Fatalf("the grant is in class %v after a raise of its nested work, want Background", c)
	}
}
