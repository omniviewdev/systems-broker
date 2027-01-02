package linksched

import (
	"context"
	"errors"
	"testing"
	"time"

	lt "github.com/omniviewdev/systems-broker/pkg/linksched/linkschedtest"
)

type rvClock struct{ *lt.Clock }

func (c rvClock) NewTimer(d time.Duration) Timer { return c.Clock.NewTimer(d) }

func rvNew(t *testing.T, places int) (*Scheduler, *lt.Clock) {
	t.Helper()
	clk := lt.NewClock()
	s, err := New(Config{Places: func(Group) int { return places }, Clock: rvClock{clk}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, clk
}

func rvReq(c Class, k string) *Request { return &Request{Class: c, Group: "g", Key: Key(k)} }

type rvOut struct {
	g   *Grant
	err error
}

func rvAsync(ctx context.Context, s *Scheduler, r *Request) <-chan rvOut {
	ch := make(chan rvOut, 1)
	go func() { g, err := s.Acquire(ctx, *r); ch <- rvOut{g, err} }()
	return ch
}

func rvRecv(ch <-chan rvOut, d time.Duration) (rvOut, bool) {
	select {
	case o := <-ch:
		return o, true
	case <-time.After(d):
		return rvOut{}, false
	}
}

// settle lets the timekeeper act on an advance of the fake clock.
func settle() { time.Sleep(50 * time.Millisecond) }

// A write that returns at once, because the operating system buffers it, is no evidence of a fast
// link: without a transfer sample the pace stays below the threshold of Constrained.
func TestBufferedWritesDoNotRunAwayWithoutSamples(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 4)
	s.Observe("g", Sample{Kind: SampleRoundTrip, At: clk.Now(), Time: 800 * time.Millisecond})
	g, err := s.Acquire(context.Background(), *rvReq(ClassBulk, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Done(Usage{})
	var total int64
	start := clk.Since()
	for range 16 {
		n := g.ChunkSize()
		done := make(chan error, 1)
		go func() { done <- g.Wait(context.Background(), n) }()
		for fin := false; !fin; {
			select {
			case werr := <-done:
				if werr != nil {
					t.Fatal(werr)
				}
				fin = true
			case <-time.After(300 * time.Microsecond):
				clk.Advance(20 * time.Millisecond)
			}
		}
		total += n
	}
	took := (clk.Since() - start).Seconds()
	if limit := s.unmeasuredCap()*took + 2*unsentBytes; float64(total) > limit {
		t.Fatalf("%d bytes went in %.2fs of link time; at most %.0f without a transfer sample", total, took, limit)
	}
}

// A grant that was freed and ends after its group was dropped must not drop the new group of the
// same name, whose place it would then give away twice.
func TestFreedGrantDoesNotDropTheNextGroup(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	a, err := s.Acquire(ctx, *rvReq(ClassBackground, "a"))
	if err != nil {
		t.Fatal(err)
	}
	cancel() // the place is freed; the work runs on until Done
	for range 2000 {
		s.mu.Lock()
		freed := a.state == gFreed
		s.mu.Unlock()
		if freed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	clk.Advance(3 * time.Minute)
	settle()
	b, err := s.Acquire(context.Background(), *rvReq(ClassBackground, "b"))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Done(Usage{})
	a.Done(Usage{})
	clk.Advance(3 * time.Minute)
	settle()
	c := rvAsync(context.Background(), s, rvReq(ClassBackground, "c"))
	if o, ok := rvRecv(c, 300*time.Millisecond); ok {
		if o.g != nil {
			o.g.Done(Usage{})
		}
		t.Fatalf("a third grant came at once (%v) while the only place is held", o.err)
	}
	b.Done(Usage{})
	if o, ok := rvRecv(c, 2*time.Second); !ok || o.err != nil {
		t.Fatalf("the third grant did not come after the place was free: %v", o.err)
	} else {
		o.g.Done(Usage{})
	}
}

// Work that a cancel freed runs until Done: its group is not forgotten while it runs, however long
// it stays without samples, and Snapshot shows it as running there.
func TestGroupWithFreedWorkIsNotDropped(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	a, err := s.Acquire(ctx, *rvReq(ClassBackground, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Done(Usage{})
	cancel() // the place is freed; the work runs on until Done
	for range 2000 {
		s.mu.Lock()
		freed := a.state == gFreed
		s.mu.Unlock()
		if freed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	clk.Advance(3 * time.Minute) // longer than the age limit of a sample: an idle group would go
	settle()
	running := -1
	for _, gs := range s.Snapshot().Groups {
		if gs.Group == "g" {
			running = gs.Running[ClassBackground]
		}
	}
	if running != 1 {
		t.Fatalf("Snapshot shows %d running Background in group g while the freed work runs, want 1 (-1: no group)",
			running)
	}
}

// Snapshot shows the places that admission uses, also when the samples of Constrained grew old.
func TestSnapshotPlacesAreThoseOfAdmission(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 8)
	ctx := context.Background()
	s.Observe("g", Sample{Kind: SampleRoundTrip, At: clk.Now(), Time: 800 * time.Millisecond})
	s.Observe("g", Sample{Kind: SampleTransfer, At: clk.Now(), Time: time.Second, Bytes: 112_500})
	clk.Advance(5 * time.Minute)
	settle()
	var held []*Grant
	for range 8 {
		if o, ok := rvRecv(rvAsync(ctx, s, rvReq(ClassView, "a")), 100*time.Millisecond); ok && o.g != nil {
			held = append(held, o.g)
		}
	}
	// View may leave the last place to the floor: the snapshot shows the places, not fewer.
	if p := s.Snapshot().Groups[0].Places; p < len(held) || p > len(held)+1 {
		t.Fatalf("snapshot shows %d places, admission gave View %d", p, len(held))
	}
	for _, g := range held {
		g.Done(Usage{})
	}
}

// A report of absurd size neither overflows the share window nor the level of a class.
func TestHugeUsageIsClamped(t *testing.T) {
	t.Parallel()
	s, _ := rvNew(t, 1)
	g, err := s.Acquire(context.Background(), *rvReq(ClassView, "p"))
	if err != nil {
		t.Fatal(err)
	}
	g.Done(Usage{BytesReceived: 1<<63 - 1, BytesSent: 1<<63 - 1})
	s.mu.Lock()
	defer s.mu.Unlock()
	g0 := s.groups["g"]
	for c := range g0.acct.fullSum {
		if g0.acct.fullSum[c] < 0 || g0.moved.fullSum[c] < 0 {
			t.Fatalf(
				"share window of class %d is %d, %d after a huge report",
				c,
				g0.acct.fullSum[c],
				g0.moved.fullSum[c],
			)
		}
	}
}

// A transfer that a cancel left without a place runs until Done, also while it sleeps for its
// pace: Snapshot counts it as running.
func TestFreedTransferCountsAsRunningWhileItPaces(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 2)
	ctx, cancel := context.WithCancel(context.Background())
	w, err := s.Acquire(ctx, *rvReq(ClassBulk, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Done(Usage{})
	cancel() // the place is freed; the transfer runs on until Done
	for range 2000 {
		s.mu.Lock()
		freed := w.state == gFreed
		s.mu.Unlock()
		if freed {
			break
		}
		time.Sleep(time.Millisecond)
	}
	pace := map[Class]Limit{ClassBulk: {BytesPerSecond: 1000}} //nolint:exhaustive // only Bulk is paced
	s.SetBudget("g", Budget{Until: clk.Now().Add(time.Hour), PerClass: pace})
	if err = w.Wait(context.Background(), 10_000); err != nil { // the first chunk goes and sets the pace
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- w.Wait(context.Background(), 10_000) }()
	for range 2000 {
		s.mu.Lock()
		pacing := w.state == gPacing
		s.mu.Unlock()
		if pacing {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got := s.Snapshot().Groups[0].Running[ClassBulk]; got != 1 {
		t.Fatalf("Snapshot shows %d running Bulk while the freed transfer sleeps for its pace, want 1", got)
	}
	clk.Advance(time.Minute)
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

// A chunk that would have to wait, asked for under a context that has already ended, is never given:
// Wait returns the error of the context at once: it is decided under the lock, not by the wake that a
// new budget could bring before the select.
func TestWaitUnderAnEndedContextTakesNoChunkThatWouldWait(t *testing.T) {
	t.Parallel()
	s, clk := rvNew(t, 1)
	s.SetBudget("g", Budget{Until: clk.Now().Add(time.Hour), PerClass: map[Class]Limit{ //nolint:exhaustive // only Bulk
		ClassBulk: {BytesPerSecond: 1000},
	}})
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	w, err := s.Acquire(context.Background(), *rvReq(ClassBulk, "a"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Done(Usage{})
	if err = w.Wait(context.Background(), 1000); err != nil { // sets the pace: the next chunk waits a second
		t.Fatal(err)
	}
	if err = w.Wait(ended, 1000); !errors.Is(err, context.Canceled) {
		t.Fatalf("a chunk that had to wait under an ended context gave %v, want context.Canceled", err)
	}
	s.mu.Lock()
	st := w.state
	s.mu.Unlock()
	if st != gFreed {
		t.Fatalf("the transfer is in state %d, want freed: it waits for no chunk and holds no place", st)
	}
}

// doneSeen records, at the moment the done of shared work is reported, whether its context had ended.
type doneSeen struct {
	nopTracer

	err chan error
}

func (d doneSeen) done(w *Grant, _ Usage) {
	if w.runner != nil {
		d.err <- w.baseCtx.Err()
	}
}

// The context of shared work ends under the same lock as the work: whoever sees the work done sees
// its context ended, and work asked for under it at the next instant is not nested by chance.
func TestSharedWorkEndsItsContextWithItsDone(t *testing.T) {
	t.Parallel()
	s, _ := rvNew(t, 1)
	seen := doneSeen{err: make(chan error, 1)}
	s.mu.Lock()
	s.tr = seen
	s.mu.Unlock()
	fn := func(context.Context) (int, error) { return 7, nil }
	v, err := Do(context.Background(), s, *rvReq(ClassView, "k"), "read", fn)
	if err != nil || v != 7 {
		t.Fatalf("Do gave %d, %v", v, err)
	}
	if got := <-seen.err; !errors.Is(got, context.Canceled) {
		t.Fatalf("the context of the shared work was %v when its done was reported, want ended", got)
	}
}
