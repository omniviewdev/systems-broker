package linksched_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

func TestFastLinkAddsNoWait(t *testing.T) {
	t.Parallel()
	r := newRigWith(t, 4, false)
	held := make([]*linksched.Grant, 0, 4)
	for _, c := range []linksched.Class{
		linksched.ClassBulk, linksched.ClassBackground, linksched.ClassView, linksched.ClassHealth,
	} {
		held = append(held, r.must(context.Background(), req(c, "k")))
	}
	if n := r.clk.Timers(); n != 0 {
		t.Fatalf("%d timers after admission on a free link, want none", n)
	}
	if n := schedulerGoroutines(r.s); n != 0 {
		t.Fatalf("admission started %d goroutines of the scheduler, want none", n)
	}
	for _, g := range held {
		if err := g.Wait(context.Background(), fastBytes); err != nil {
			t.Fatalf("Wait on a fast link: %v", err)
		}
		g.Done(linksched.Usage{BytesReceived: fastBytes})
	}
	if n := r.clk.Timers(); n != 0 {
		t.Fatalf("%d timers after paced work on a fast link, want none", n)
	}
	if s := r.snap(); s.Places != 4 || s.State.Link != linksched.StateUnknown {
		t.Fatalf("places %d state %v, want 4 places and Unknown", s.Places, s.State.Link)
	}
}

func TestClassOrderAndTurns(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	hold := r.must(ctx, req(linksched.ClassInteractive, "k"))
	queued := make(map[linksched.Class]int, 3)
	names := make([]string, 0, 5)
	chans := make([]<-chan outcome, 0, 5)
	for _, c := range []struct {
		name string
		c    linksched.Class
	}{
		{"view", linksched.ClassView}, {"health1", linksched.ClassHealth}, {"health2", linksched.ClassHealth},
		{"inter1", linksched.ClassInteractive}, {"inter2", linksched.ClassInteractive},
	} {
		names = append(names, c.name)
		chans = append(chans, r.acquireAsync(ctx, req(c.c, c.name)))
		queued[c.c]++
		r.waiting(c.c, queued[c.c])
	}
	order := make([]string, 0, len(names))
	release := hold
	for range names {
		release.Done(linksched.Usage{BytesReceived: 100})
		var i int
		i, release = r.nextGrant(chans)
		order = append(order, names[i])
	}
	release.Done(linksched.Usage{})
	// The held grant was Interactive, so Health has the next turn.
	want := []string{"health1", "inter1", "health2", "inter2", "view"}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order %v, want %v: Interactive and Health take places in turn, then View", order, want)
		}
	}
}

func TestNestedWorkDoesNotWaitForItself(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	parent := r.must(context.Background(), req(linksched.ClassInteractive, "k"))
	ctx := parent.Context()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 8 {
			g, err := r.s.Acquire(ctx, req(linksched.ClassBackground, "k"))
			if err != nil {
				t.Errorf("nested Acquire: %v", err)
				return
			}
			g.Done(linksched.Usage{BytesReceived: 10})
		}
	}()
	select {
	case <-done:
	case <-time.After(guard):
		t.Fatal("nested work waited for the place that its own action holds")
	}
	if s := r.snap(); s.Running[linksched.ClassInteractive] != 1 || s.Waiting[linksched.ClassBackground] != 0 {
		t.Fatalf("snapshot %+v: nested work must not count as a place", s)
	}
	other, err := r.s.Acquire(ctx, linksched.Request{Class: linksched.ClassHealth, Group: "other", Key: "k"})
	if err != nil {
		t.Fatalf("another group is asked for in the normal way: %v", err)
	}
	other.Done(linksched.Usage{})
	parent.Done(linksched.Usage{})
}

func TestDoJoinsCallersOfOneRead(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	var runs atomic.Int32
	release := make(chan struct{})
	fn := func(ctx context.Context) (string, error) {
		runs.Add(1)
		<-release
		return "result", ctx.Err()
	}
	results := make(chan string, 2)
	call := func(c linksched.Class) {
		v, err := linksched.Do(context.Background(), r.s, req(c, "k"), "read", fn)
		if err != nil {
			t.Errorf("Do: %v", err)
		}
		results <- v
	}
	go call(linksched.ClassBackground)
	r.until("the first caller to run", func() bool { return r.snap().Running[linksched.ClassBackground] == 1 })
	go call(linksched.ClassInteractive)
	r.until(
		"the second caller to raise the work",
		func() bool { return r.snap().Running[linksched.ClassInteractive] == 1 },
	)
	close(release)
	for range 2 {
		if v := <-results; v != "result" {
			t.Fatalf("result %q", v)
		}
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("the read ran %d times, want once for two callers", n)
	}
	other := func(context.Context) (int, error) { return 7, nil }
	if v, err := linksched.Do(
		context.Background(),
		r.s,
		req(linksched.ClassHealth, "k"),
		"read",
		other,
	); v != 7 ||
		err != nil {
		t.Fatalf("a caller of another result type must not join: %v %v", v, err)
	}
	if v, _ := linksched.Do(
		context.Background(),
		r.s,
		req(linksched.ClassHealth, "k"),
		"read",
		fn2("again"),
	); v != "again" {
		t.Fatalf("a caller after the work ended must start new work, got %q", v)
	}
	if s := r.snap(); s.Running[linksched.ClassBackground]+s.Running[linksched.ClassInteractive] != 0 {
		t.Fatalf("places left: %+v", s.Running)
	}
}

func fn2(v string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return v, nil }
}

func TestLastCallerLeavingCancelsSharedWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	started := make(chan struct{})
	ended := make(chan error, 1)
	fn := func(ctx context.Context) (int, error) {
		close(started)
		<-ctx.Done()
		ended <- ctx.Err()
		return 0, ctx.Err()
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	errs := make(chan error, 2)
	for _, c := range []context.Context{ctxA, ctxB} {
		go func() {
			_, err := linksched.Do(c, r.s, req(linksched.ClassView, "k"), "read", fn)
			errs <- err
		}()
	}
	<-started
	r.until("both callers", func() bool { return r.snap().Running[linksched.ClassView] == 1 })
	cancelA()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller that leaves gets the error of its context, got %v", err)
	}
	select {
	case <-ended:
		t.Fatal("the work was cancelled while a caller still waited")
	default:
	}
	cancelB()
	if err := <-errs; !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the work must be cancelled when the last caller leaves, got %v", err)
	}
	r.until("the place of the cancelled work", func() bool { return r.snap().Running[linksched.ClassView] == 0 })
}

func TestPanicReturnsThePlace(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("a panic of fn must reach the caller of a plain Do")
			}
		}()
		_, _ = linksched.Do(
			context.Background(),
			r.s,
			req(linksched.ClassView, "k"),
			"",
			func(context.Context) (int, error) {
				panic("boom")
			},
		)
	}()
	if s := r.snap(); s.Running[linksched.ClassView] != 0 {
		t.Fatalf("the place was not returned after a panic: %+v", s.Running)
	}
	func() {
		defer func() {
			if p := recover(); p == nil {
				t.Error("a panic in shared work must reach its caller as a panic")
			}
		}()
		_, _ = linksched.Do(
			context.Background(),
			r.s,
			req(linksched.ClassView, "k"),
			"shared",
			func(context.Context) (int, error) {
				panic("boom")
			},
		)
	}()
	r.until("the place after a panic in shared work", func() bool { return r.snap().Running[linksched.ClassView] == 0 })
	g := r.must(context.Background(), req(linksched.ClassView, "k"))
	g.Done(linksched.Usage{})
	g.Done(linksched.Usage{BytesReceived: 1 << 30})
	if s := r.snap(); s.Cost[linksched.ClassView] > 1<<20 {
		t.Fatalf("a second Done must be ignored: cost %d", s.Cost[linksched.ClassView])
	}
}

func TestCloseEndsWaitersAndLeavesNoGoroutine(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	hold := r.must(context.Background(), req(linksched.ClassInteractive, "k"))
	chans := make([]<-chan outcome, 0, 3)
	for _, c := range []linksched.Class{linksched.ClassBulk, linksched.ClassView, linksched.ClassHealth} {
		chans = append(chans, r.acquireAsync(context.Background(), linksched.Request{
			Class: c, Group: "g", Key: "k", MaxWait: time.Hour,
		}))
	}
	shared := make(chan error, 1)
	go func() {
		_, err := linksched.Do(context.Background(), r.s, req(linksched.ClassBackground, "k"), "read", fn2("x"))
		shared <- err
	}()
	r.until("four waiters", func() bool {
		s := r.snap()
		return s.Waiting[linksched.ClassBulk]+s.Waiting[linksched.ClassView]+s.Waiting[linksched.ClassHealth]+
			s.Waiting[linksched.ClassBackground] == 4
	})
	if err := r.s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, ch := range chans {
		if o := r.recv(ch); !errors.Is(o.err, linksched.ErrClosed) {
			t.Fatalf("a waiter got %v, want ErrClosed", o.err)
		}
	}
	if err := <-shared; !errors.Is(err, linksched.ErrClosed) {
		t.Fatalf("a caller of shared work got %v, want ErrClosed", err)
	}
	if _, err := r.s.Acquire(
		context.Background(),
		req(linksched.ClassHealth, "k"),
	); !errors.Is(
		err,
		linksched.ErrClosed,
	) {
		t.Fatalf("Acquire after Close: %v", err)
	}
	if _, err := linksched.Do(
		hold.Context(),
		r.s,
		req(linksched.ClassHealth, "k"),
		"x",
		fn2(""),
	); !errors.Is(
		err,
		linksched.ErrClosed,
	) {
		t.Fatalf("nested work after Close: %v, want ErrClosed", err)
	}
	hold.Done(linksched.Usage{})
	if n := schedulerGoroutines(r.s); n != 0 {
		t.Fatalf("%d goroutines of the scheduler after Close", n)
	}
}

func TestWaitErrorsAreOfTheLinkNotOfTheTarget(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	hold := r.must(context.Background(), req(linksched.ClassInteractive, "k"))
	q := req(linksched.ClassView, "k")
	q.MaxWait = 3 * time.Second
	ch := r.acquireAsync(context.Background(), q)
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(3 * time.Second)
	o := r.recv(ch)
	var we *linksched.WaitError
	if !errors.Is(o.err, linksched.ErrLinkWait) || !errors.As(o.err, &we) || we.Waited != 3*time.Second {
		t.Fatalf("MaxWait gave %v, want a WaitError of 3s that matches ErrLinkWait", o.err)
	}
	if errors.Is(o.err, context.DeadlineExceeded) {
		t.Fatal("MaxWait is not a deadline of the context")
	}
	dctx := deadlineCtx{Context: context.Background(), at: r.clk.Now().Add(time.Second)}
	ch = r.acquireAsync(dctx, req(linksched.ClassView, "k"))
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(time.Second)
	o = r.recv(ch)
	if !errors.Is(o.err, linksched.ErrLinkWait) || !errors.Is(o.err, context.DeadlineExceeded) {
		t.Fatalf("a deadline that passes in the queue gave %v, want ErrLinkWait and DeadlineExceeded", o.err)
	}
	cctx, cancel := context.WithCancel(context.Background())
	ch = r.acquireAsync(cctx, req(linksched.ClassView, "k"))
	r.waiting(linksched.ClassView, 1)
	cancel()
	if o = r.recv(ch); !errors.Is(o.err, context.Canceled) || errors.Is(o.err, linksched.ErrLinkWait) {
		t.Fatalf("a cancel gave %v, want the error of the context", o.err)
	}
	r.until("an empty queue", func() bool { return r.snap().Waiting[linksched.ClassView] == 0 })
	hold.Done(linksched.Usage{})
}

// deadlineCtx has a deadline on the manual clock.
type deadlineCtx struct {
	context.Context

	at time.Time
}

func (c deadlineCtx) Deadline() (time.Time, bool) { return c.at, true }

func TestRunTimeoutBeginsWhenWorkStarts(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	hold := r.must(context.Background(), req(linksched.ClassInteractive, "k"))
	q := req(linksched.ClassView, "k")
	q.RunTimeout = 5 * time.Second
	ch := r.acquireAsync(context.Background(), q)
	r.waiting(linksched.ClassView, 1)
	r.clk.Advance(10 * time.Second) // longer than RunTimeout, spent in the queue
	hold.Done(linksched.Usage{})
	g := r.recv(ch).g
	if g == nil {
		t.Fatal("no grant")
	}
	ctx := g.Context()
	d, ok := ctx.Deadline()
	if !ok || !d.Equal(r.clk.Now().Add(5*time.Second)) {
		t.Fatalf("deadline %v, want 5s after the start of the work", d)
	}
	if ctx.Err() != nil {
		t.Fatal("the time limit ran in the queue")
	}
	r.clk.Advance(5 * time.Second)
	r.until("the limit of the work", func() bool { return errors.Is(ctx.Err(), context.DeadlineExceeded) })
	g.Done(linksched.Usage{})
}

func TestHeldGrantIsReportedOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, 2)
	g := r.must(context.Background(), req(linksched.ClassBackground, "k"))
	quick := r.must(context.Background(), req(linksched.ClassBackground, "k"))
	quick.Done(linksched.Usage{})
	r.clk.Advance(5*time.Minute - time.Second)
	r.clk.Advance(time.Second)
	r.until("the report", func() bool {
		r.obs.mu.Lock()
		defer r.obs.mu.Unlock()
		return len(r.obs.held) == 1
	})
	r.clk.Advance(time.Hour)
	r.obs.mu.Lock()
	n, held := len(r.obs.held), r.obs.held[0]
	r.obs.mu.Unlock()
	if n != 1 || held != 5*time.Minute {
		t.Fatalf("%d reports, first of %v, want one of 5m", n, held)
	}
	g.Done(linksched.Usage{})
}

func TestInvalidInputDoesNotPanicOrStall(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx := context.Background()
	for _, q := range []linksched.Request{{Group: "g"}, {Class: linksched.ClassView}, {Class: 9, Group: "g"}} {
		if _, err := r.s.Acquire(ctx, q); !errors.Is(err, linksched.ErrInvalidRequest) {
			t.Fatalf("Acquire(%+v): %v, want ErrInvalidRequest", q, err)
		}
	}
	if _, err := linksched.New(linksched.Config{}); err == nil {
		t.Fatal("New without Places must fail")
	}
	g := r.must(ctx, linksched.Request{Class: linksched.ClassView, Group: "g", EstimatedBytes: 1<<63 - 1})
	g.Done(linksched.Usage{BytesSent: -5, BytesReceived: 1<<63 - 1, Duration: -time.Hour})
	g.Done(linksched.Usage{})
	r.s.Observe("g", linksched.Sample{Kind: linksched.SampleTransfer})
	r.s.Observe("g", linksched.Sample{Kind: linksched.SampleTransfer, Bytes: -1, Time: -time.Second})
	r.s.Observe("g", linksched.Sample{Kind: linksched.SampleRoundTrip, Time: -1})
	r.s.Observe("", linksched.Sample{Kind: linksched.SampleRoundTrip, Time: 1})
	r.s.SetBudget(
		"g",
		linksched.Budget{Until: r.clk.Now().Add(time.Hour), Total: linksched.Limit{Places: -1, BytesPerSecond: -9}},
	)
	if st := r.s.State("g"); st.Link != linksched.StateUnknown {
		t.Fatalf("samples without a time or bytes must judge nothing, state %v", st.Link)
	}
	again := r.must(ctx, req(linksched.ClassView, "k"))
	again.Done(linksched.Usage{})
	if err := r.s.SetView("v", linksched.View{}, 0); !errors.Is(err, linksched.ErrInvalidRequest) {
		t.Fatalf("SetView with ttl 0: %v", err)
	}
}

func TestPlacesThatPanicCountAsOne(t *testing.T) {
	t.Parallel()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { panic("no") }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	g, err := s.Acquire(context.Background(), req(linksched.ClassView, "k"))
	if err != nil {
		t.Fatal(err)
	}
	if snap := s.Snapshot(); snap.Groups[0].Places != 1 {
		t.Fatalf("places %d, want 1", snap.Groups[0].Places)
	}
	g.Done(linksched.Usage{})
}

func TestCancelFreesThePlaceAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	g := r.must(ctx, req(linksched.ClassView, "k"))
	next := r.acquireAsync(context.Background(), req(linksched.ClassBackground, "k"))
	r.waiting(linksched.ClassBackground, 1)
	cancel()
	o := r.recv(next)
	if o.err != nil {
		t.Fatalf("the place of a cancelled grant must go to the next: %v", o.err)
	}
	g.Done(linksched.Usage{BytesReceived: 5})
	o.g.Done(linksched.Usage{})
	if s := r.snap(); s.Running[linksched.ClassView]+s.Running[linksched.ClassBackground] != 0 {
		t.Fatalf("places left: %+v", s.Running)
	}
}

func TestManyCallersManyGroupsUnderRace(t *testing.T) {
	t.Parallel()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 2 }})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			cls := []linksched.Class{
				linksched.ClassInteractive, linksched.ClassHealth, linksched.ClassView,
				linksched.ClassBackground, linksched.ClassBulk,
			}[i%5]
			for range 50 {
				g, aerr := s.Acquire(context.Background(), linksched.Request{
					Class: cls,
					Group: linksched.Group("g" + string(rune('0'+i%3))),
					Key:   linksched.Key(string(rune('a' + i%4))),
				})
				if aerr != nil {
					t.Errorf("Acquire: %v", aerr)
					return
				}
				g.Raise(linksched.ClassInteractive)
				g.Done(linksched.Usage{BytesReceived: 100})
			}
		})
	}
	wg.Wait()
	for _, g := range s.Snapshot().Groups {
		for c, n := range g.Running {
			if n != 0 {
				t.Errorf("group %s: %d running of %v", g.Group, n, c)
			}
		}
	}
	_ = s.Close()
}
