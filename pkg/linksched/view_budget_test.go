package linksched_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func withRes(c linksched.Class, res ...linksched.Resource) linksched.Request {
	q := req(c, "k")
	q.Resources = res
	return q
}

func TestVisibleResourceIsViewAndHiddenIsBackground(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	if err := r.s.SetView("tab", linksched.View{Resources: []linksched.Resource{"guest-1"}}, time.Minute); err != nil {
		t.Fatal(err)
	}
	vis := r.must(ctx, withRes(linksched.ClassBackground, "guest-1"))
	hid := r.must(ctx, withRes(linksched.ClassView, "guest-2"))
	none := r.must(ctx, req(linksched.ClassView, "k"))
	if vis.Class() != linksched.ClassView || hid.Class() != linksched.ClassBackground ||
		none.Class() != linksched.ClassView {
		t.Fatalf("classes %v %v %v: a view raises, no view lowers, no resources keep the class",
			vis.Class(), hid.Class(), none.Class())
	}
	vis.Done(linksched.Usage{})
	hid.Done(linksched.Usage{})
	none.Done(linksched.Usage{})
}

func TestScrollingRaisesAtOnceAndLowersAfterTheDelay(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	hold := r.must(ctx, req(linksched.ClassInteractive, "k"))
	if err := r.s.SetView("tab", linksched.View{Resources: []linksched.Resource{"row-1"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	row1 := r.acquireAsync(ctx, withRes(linksched.ClassBackground, "row-1"))
	row2 := r.acquireAsync(ctx, withRes(linksched.ClassView, "row-2"))
	r.until("two waiters", func() bool {
		s := r.snap()
		return s.Waiting[linksched.ClassView] == 1 && s.Waiting[linksched.ClassBackground] == 1
	})
	// Scrolling: row-2 comes into view at once; row-1 leaves and keeps its class for 2 s.
	if err := r.s.SetView("tab", linksched.View{Resources: []linksched.Resource{"row-2"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if s := r.snap(); s.Waiting[linksched.ClassView] != 2 || s.Waiting[linksched.ClassBackground] != 0 {
		t.Fatalf("waiting %+v right after scrolling: row-2 is raised at once, row-1 is not lowered yet", s.Waiting)
	}
	r.clk.Advance(time.Second)
	if s := r.snap(); s.Waiting[linksched.ClassView] != 2 {
		t.Fatalf("waiting %+v: a resource that left is lowered only after 2 s", s.Waiting)
	}
	// Scrolling back inside the delay lowers nothing.
	if err := r.s.SetView(
		"tab",
		linksched.View{Resources: []linksched.Resource{"row-1", "row-2"}},
		time.Hour,
	); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetView("tab", linksched.View{Resources: []linksched.Resource{"row-2"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(1500 * msec)
	if s := r.snap(); s.Waiting[linksched.ClassView] != 2 {
		t.Fatalf("waiting %+v: a resource that returned in time is not lowered", s.Waiting)
	}
	r.clk.Advance(time.Second)
	r.until("the lowering of row-1", func() bool { return r.snap().Waiting[linksched.ClassBackground] == 1 })
	hold.Done(linksched.Usage{})
	// Background is below its minimum share, so its work may go first: take the grants as they come.
	want := map[string]linksched.Class{"row-1": linksched.ClassBackground, "row-2": linksched.ClassView}
	chans := map[string]<-chan outcome{"row-1": row1, "row-2": row2}
	for len(chans) > 0 {
		var g *linksched.Grant
		var name string
		r.until("a grant", func() bool {
			for n, ch := range chans {
				select {
				case o := <-ch:
					g, name = o.g, n
					delete(chans, n)
					return true
				default:
				}
			}
			return false
		})
		if g.Class() != want[name] {
			t.Fatalf("%s runs as %v, want %v: running work keeps the class it got", name, g.Class(), want[name])
		}
		g.Done(linksched.Usage{})
	}
}

func TestViewsEndWithTheirTimeToLiveAndAreBounded(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	ctx := context.Background()
	if err := r.s.SetView("window", linksched.View{Resources: []linksched.Resource{"a"}}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetView("window", linksched.View{Resources: []linksched.Resource{"a"}}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(9 * time.Second) // the renewal at the same set: the time to live starts again
	if err := r.s.SetView("window", linksched.View{Resources: []linksched.Resource{"a"}}, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(9 * time.Second)
	if g := r.must(ctx, withRes(linksched.ClassBackground, "a")); g.Class() != linksched.ClassView {
		t.Fatalf("a renewed view must still show its resource, class %v", g.Class())
	}
	r.clk.Advance(time.Second)
	r.armed(21*time.Second, true) // the view ended at 19 s; the resource is lowered at 21 s
	// New work for a resource that left less than 2 s ago counts as View; later it is Background.
	g := r.must(ctx, withRes(linksched.ClassBackground, "a"))
	if g.Class() != linksched.ClassView {
		t.Fatalf("class %v at %v, want View", g.Class(), r.clk.Since())
	}
	g.Done(linksched.Usage{})
	r.clk.Advance(2 * time.Second)
	// The lowering at 21 s is done; what waits is the report of the grant of 18 s that is still held.
	r.armed(18*time.Second+5*time.Minute, true)
	g = r.must(ctx, withRes(linksched.ClassBackground, "a"))
	if g.Class() != linksched.ClassBackground {
		t.Fatalf("class %v at %v, want Background", g.Class(), r.clk.Since())
	}
	g.Done(linksched.Usage{})
	big := make([]linksched.Resource, 1025)
	if err := r.s.SetView("big", linksched.View{Resources: big}, time.Minute); !errors.Is(err, linksched.ErrLimit) {
		t.Fatalf("1025 resources: %v, want ErrLimit", err)
	}
	long := linksched.Resource(make([]byte, 257))
	if err := r.s.SetView(
		"long",
		linksched.View{Resources: []linksched.Resource{long}},
		time.Minute,
	); !errors.Is(
		err,
		linksched.ErrLimit,
	) {
		t.Fatalf("a key of 257 bytes: %v, want ErrLimit", err)
	}
	for i := range 64 {
		if err := r.s.SetView(linksched.ViewID(string(rune('A'+i))), linksched.View{}, time.Minute); err != nil {
			t.Fatalf("view %d: %v", i, err)
		}
	}
	if err := r.s.SetView("one too many", linksched.View{}, time.Minute); !errors.Is(err, linksched.ErrLimit) {
		t.Fatalf("65 views: %v, want ErrLimit", err)
	}
	r.s.CloseView("A")
	if err := r.s.SetView("one too many", linksched.View{}, time.Minute); err != nil {
		t.Fatalf("after CloseView: %v", err)
	}
}

func TestFrontViewGoesFirstByWeightNotAbsolutely(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	if err := r.s.SetView(
		"front",
		linksched.View{Resources: []linksched.Resource{"f"}, Front: true},
		time.Hour,
	); err != nil {
		t.Fatal(err)
	}
	if err := r.s.SetView("back", linksched.View{Resources: []linksched.Resource{"b"}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	hold := r.must(ctx, req(linksched.ClassInteractive, "hold"))
	names := []string{"b1", "f1", "f2", "f3", "f4"}
	chans := make([]<-chan outcome, 0, len(names))
	for _, n := range names {
		res := linksched.Resource("f")
		if n[0] == 'b' {
			res = "b"
		}
		chans = append(chans, r.acquireAsync(ctx, withRes(linksched.ClassView, res)))
		r.waiting(linksched.ClassView, len(chans))
	}
	cur := hold
	order := make([]string, 0, len(names))
	for range names {
		cur.Done(linksched.Usage{BytesReceived: 1})
		var i int
		i, cur = r.nextGrant(chans)
		order = append(order, names[i])
	}
	cur.Done(linksched.Usage{})
	// b1 came first and the others are front work: two front pieces go ahead of it only after it
	// waited one turn, so it goes first or second, never last.
	pos := -1
	for i, n := range order {
		if n == "b1" {
			pos = i
		}
	}
	if pos < 0 || pos > 2 {
		t.Fatalf("order %v: the work of the other view must not wait behind all the front work", order)
	}
}

func TestBudgetPausesBulkAndEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	ctx := context.Background()
	until := r.clk.Now().Add(10 * time.Second)
	r.s.SetBudget(
		"g",
		linksched.Budget{Until: until, PerClass: perClass(linksched.ClassBulk, linksched.Limit{Paused: true})},
	)
	if st := r.s.State("g"); !st.Budget {
		t.Fatal("State.Budget must say that a budget holds")
	}
	bulk := r.acquireAsync(ctx, req(linksched.ClassBulk, "k"))
	r.waiting(linksched.ClassBulk, 1)
	view := r.must(ctx, req(linksched.ClassView, "k"))
	view.Done(linksched.Usage{})
	if s := r.snap(); s.Running[linksched.ClassBulk] != 0 {
		t.Fatal("the budget pauses Bulk")
	}
	r.clk.Advance(10 * time.Second)
	g := r.recv(bulk).g
	if g == nil {
		t.Fatal("a budget always ends: the paused transfer must run when it does")
	}
	g.Done(linksched.Usage{})
	if st := r.s.State("g"); st.Budget {
		t.Fatal("State.Budget after the end of the budget")
	}
	if _, n := r.obs.last(); n != 2 {
		t.Fatalf("the observer saw %d changes, want the start and the end of the budget", n)
	}
}

func TestBudgetCapsPlacesButNotTheFloor(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	r.s.SetBudget("g", linksched.Budget{Until: r.clk.Now().Add(time.Minute), Total: linksched.Limit{Places: 2}})
	a := r.must(ctx, req(linksched.ClassView, "k"))
	waiter := r.acquireAsync(ctx, req(linksched.ClassBackground, "k"))
	r.waiting(linksched.ClassBackground, 1) // 2 places of the budget, one is the floor
	i1 := r.must(ctx, req(linksched.ClassInteractive, "k"))
	h1 := r.must(ctx, req(linksched.ClassHealth, "k"))
	if s := r.snap(); s.Running[linksched.ClassView] != 1 ||
		s.Running[linksched.ClassInteractive]+s.Running[linksched.ClassHealth] != 2 {
		t.Fatalf("snapshot %+v: Interactive and Health run above the budget", s)
	}
	for _, g := range []*linksched.Grant{i1, h1, a} {
		g.Done(linksched.Usage{})
	}
	r.recv(waiter).g.Done(linksched.Usage{})
}

func TestBudgetPacesChunksAndNeverTheFloor(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	r.s.SetBudget(
		"g",
		linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{BytesPerSecond: 1000}},
	)
	bulk := r.must(ctx, req(linksched.ClassBulk, "k"))
	if err := bulk.Wait(ctx, 500); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- bulk.Wait(ctx, 500) }()
	r.until("the second chunk to wait", func() bool { return r.clk.Timers() > 0 })
	select {
	case err := <-done:
		t.Fatalf("the second chunk went at once: %v", err)
	default:
	}
	r.clk.Advance(500 * msec)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	floor := r.must(ctx, req(linksched.ClassInteractive, "k"))
	for range 5 {
		if err := floor.Wait(ctx, 1<<20); err != nil {
			t.Fatal(err)
		}
	}
	if s := r.snap(); s.OverBudget < 5<<20-1000 { // the floor, less the rate of half a second
		t.Fatalf("over budget %d, want the bytes of the floor", s.OverBudget)
	}
	cctx, cancel := context.WithCancel(ctx)
	go func() { done <- bulk.Wait(cctx, 1<<20) }()
	r.until("the third chunk to wait", func() bool { return r.clk.Timers() > 0 })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancel frees a chunk wait: %v", err)
	}
	floor.Done(linksched.Usage{})
	bulk.Done(linksched.Usage{})
}

func TestConstrainedPacesBulkBesideOtherWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, 8)
	ctx := context.Background()
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes)
	bulk := r.must(ctx, req(linksched.ClassBulk, "k"))
	if err := bulk.Wait(ctx, 64<<10); err != nil {
		t.Fatal(err)
	}
	chunk := func() <-chan error {
		done := make(chan error, 1)
		go func() { done <- bulk.Wait(ctx, 64<<10) }()
		r.until("a paced chunk", func() bool { // the next deadline is the chunk's, not the expiry of the samples
			next, ok := r.clk.Next()
			return ok && next.Sub(r.clk.Now()) < time.Minute
		})
		return done
	}
	// Alone on the link a transfer goes at the pace of the link: 64 KiB take 0.6 s at 112 kB/s.
	done := chunk()
	next, _ := r.clk.Next()
	if gap := next.Sub(r.clk.Now()); gap < 400*time.Millisecond || gap > 800*time.Millisecond {
		t.Fatalf("alone, 64 KiB wait %v: want the pace of the link", gap)
	}
	r.clk.AdvanceTo(next)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Other classes moved 1 MiB in the window: what they use of the link is theirs; Bulk keeps its minimum share.
	other := r.must(ctx, req(linksched.ClassView, "k"))
	other.Done(linksched.Usage{BytesReceived: 1 << 20})
	done = chunk() // this chunk waits for the pace that was set before the others came
	next, _ = r.clk.Next()
	r.clk.AdvanceTo(next)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	done = chunk()
	next, _ = r.clk.Next()
	if gap := next.Sub(r.clk.Now()); gap < 1500*time.Millisecond {
		t.Fatalf("pace %v for 64 KiB beside other work: want what the others leave of a link of 112 kB/s", gap)
	}
	r.clk.AdvanceTo(next)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	bulk.Done(linksched.Usage{})
}

func TestChunkSizeStartsGentlyAndFollowsTheLink(t *testing.T) {
	t.Parallel()
	r := newRig(t, 4)
	ctx := context.Background()
	g := r.must(ctx, req(linksched.ClassBulk, "k"))
	first := g.ChunkSize()
	if first != 4<<10 {
		t.Fatalf("first chunk %d, want 4 KiB while the throughput is not known", first)
	}
	for range 3 {
		if err := g.Wait(ctx, first); err != nil {
			t.Fatal(err)
		}
	}
	if grown := g.ChunkSize(); grown != 32<<10 {
		t.Fatalf("chunk %d after 3 chunks, want it to double each time", grown)
	}
	r.sample(linksched.SampleRoundTrip, goodRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, 4<<20)
	if size := g.ChunkSize(); size != 256<<10 {
		t.Fatalf("chunk %d on a fast link, want the upper bound 256 KiB", size)
	}
	for range 8 { // the throughput is the highest of the last eight samples
		r.sample(linksched.SampleTransfer, time.Second, 40<<10)
	}
	if size := g.ChunkSize(); size < 4<<10 || size >= 256<<10 {
		t.Fatalf("chunk %d on a narrow link, want 250 ms of it between the bounds", size)
	}
	g.Done(linksched.Usage{})
}

// While a queue stands (the round trip is more than twice its lowest value and more than 100 ms
// above it), Bulk runs at half the measured throughput, so that the queue drains while the link
// stays busy; when the round trip falls again, it goes back to the pace of the link.
func TestBulkRunsAtHalfTheThroughputWhileAQueueStands(t *testing.T) {
	t.Parallel()
	r := newRig(t, 8)
	ctx := context.Background()
	r.sample(linksched.SampleRoundTrip, slowRTT, 0)
	r.sample(linksched.SampleTransfer, time.Second, slowBytes)
	bulk := r.must(ctx, req(linksched.ClassBulk, "k"))
	defer bulk.Done(linksched.Usage{})
	if err := bulk.Wait(ctx, 64<<10); err != nil {
		t.Fatal(err)
	}
	gap := func() time.Duration { // the wait of the next chunk, for the pace that the last one set
		done := make(chan error, 1)
		go func() { done <- bulk.Wait(ctx, 64<<10) }()
		r.until("a paced chunk", func() bool {
			next, ok := r.clk.Next()
			return ok && next.Sub(r.clk.Now()) < time.Minute
		})
		next, _ := r.clk.Next()
		d := next.Sub(r.clk.Now())
		r.clk.AdvanceTo(next)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		return d
	}
	r.sample(linksched.SampleRoundTrip, 5*time.Second, 0) // 4.2 s of queue stand before the link
	gap()                                                 // this chunk still waits for the pace of the last one
	if d := gap(); d < time.Second || d > 1400*time.Millisecond {
		t.Fatalf("64 KiB wait %v while a queue stands: want half the pace of a link of 112 kB/s (1.17 s)", d)
	}
	r.sample(linksched.SampleRoundTrip, slowRTT, 0) // the queue is gone
	gap()
	if d := gap(); d > 800*time.Millisecond {
		t.Fatalf("64 KiB wait %v after the queue drained: want the pace of the link again", d)
	}
}
