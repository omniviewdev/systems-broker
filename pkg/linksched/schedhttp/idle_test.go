package schedhttp_test

import (
	"context"
	"io"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedhttp"
)

// faults fails the test on a fault of the scheduler: a step of a grant that its life does not
// allow, as a second end.
type faults struct{ t *testing.T }

func (f faults) StateChanged(linksched.Group, linksched.State)                 {}
func (f faults) GrantHeldLong(linksched.Group, linksched.Class, time.Duration) {}

func (f faults) Fault(
	err error,
) {
	f.t.Errorf("fault of the scheduler: %v", err)
}

// watchedSched returns a scheduler of one place per group whose faults fail the test.
func watchedSched(t *testing.T) *linksched.Scheduler {
	t.Helper()
	s, err := linksched.New(linksched.Config{
		Places: func(linksched.Group) int { return 1 }, Observer: faults{t},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// An answer that nobody reads gives its place to an action that waits, after the bound, without a
// collection of the garbage; the body still reads to its end afterwards.
func TestUnreadBodyGivesItsPlaceToAWaitingAction(t *testing.T) {
	t.Parallel()
	s := watchedSched(t)
	srv := httptest.NewServer(sized(256 << 10))
	defer srv.Close()
	var idle atomic.Int32
	cl, _ := client(t, s, &schedhttp.Options{
		Strict: true, IdleBody: 100 * time.Millisecond, BodyIdle: func(linksched.Request) { idle.Add(1) },
	})
	resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
	start := time.Now()
	action, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassInteractive, Group: group, MaxWait: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("the action did not get the place of an unread body: %v", err)
	}
	action.Done(linksched.Usage{})
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("the action waited %v for an unread body, bound 100 ms", d)
	}
	if n := idle.Load(); n != 1 {
		t.Fatalf("BodyIdle was told %d times, want 1", n)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if err != nil || n != 256<<10 {
		t.Fatalf("the body read %d bytes after it gave its place back: %v", n, err)
	}
}

// A body that is not read while nobody waits keeps its place: the bound frees places only for
// work that waits.
func TestUnreadBodyKeepsItsPlaceWhileNobodyWaits(t *testing.T) {
	t.Parallel()
	s := watchedSched(t)
	srv := httptest.NewServer(sized(1024))
	defer srv.Close()
	var idle atomic.Int32
	cl, _ := client(t, s, &schedhttp.Options{
		Strict: true, IdleBody: 50 * time.Millisecond, BodyIdle: func(linksched.Request) { idle.Add(1) },
	})
	resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
	defer resp.Body.Close()
	time.Sleep(300 * time.Millisecond)
	if idle.Load() != 0 || running(s) != 1 {
		t.Fatalf("an unread body gave its place back with nobody waiting: told %d, running %d", idle.Load(), running(s))
	}
}

// A slow reader that pauses longer than the bound while an action waits loses no byte: its place
// goes to the action, and it reads on without one.
func TestSlowReaderLosesNothing(t *testing.T) {
	t.Parallel()
	s := watchedSched(t)
	const size = 32 << 10
	srv := httptest.NewServer(sized(size))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true, IdleBody: 100 * time.Millisecond})
	resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
	defer resp.Body.Close()
	got := make(chan error, 1)
	go func() {
		g, err := s.Acquire(context.Background(), linksched.Request{
			Class: linksched.ClassInteractive, Group: group, MaxWait: 10 * time.Second,
		})
		if err == nil {
			g.Done(linksched.Usage{})
		}
		got <- err
	}()
	var n int
	buf := make([]byte, 4<<10)
	for {
		k, err := resp.Body.Read(buf)
		n += k
		if err != nil {
			break
		}
		time.Sleep(300 * time.Millisecond)
	}
	if n != size {
		t.Fatalf("the slow reader got %d of %d bytes", n, size)
	}
	if err := <-got; err != nil {
		t.Fatalf("the waiting action got no place: %v", err)
	}
}

// Close, the end of the body, a cancel and the release of an unread body may meet: the grant ends
// once, and no place stays taken.
func TestTheEndsOfABodyMeetOnce(t *testing.T) {
	t.Parallel()
	s := watchedSched(t)
	srv := httptest.NewServer(sized(8 << 10))
	defer srv.Close()
	var idle atomic.Int32
	cl, _ := client(t, s, &schedhttp.Options{
		Strict: true, IdleBody: time.Millisecond, BodyIdle: func(linksched.Request) { idle.Add(1) },
	})
	for i := range 50 {
		ctx, cancel := context.WithCancel(with(context.Background(), linksched.ClassView))
		resp := get(t, cl, ctx, srv.URL)
		waiter := make(chan struct{})
		go func() { // work that waits, so that the unread body gives its place back
			defer close(waiter)
			if g, err := s.Acquire(context.Background(), linksched.Request{
				Class: linksched.ClassInteractive, Group: group, MaxWait: 5 * time.Second,
			}); err == nil {
				g.Done(linksched.Usage{})
			}
		}()
		time.Sleep(time.Duration(i%4) * time.Millisecond)
		var wg sync.WaitGroup
		wg.Go(func() { _, _ = io.Copy(io.Discard, resp.Body) })
		wg.Go(func() { _ = resp.Body.Close() })
		wg.Go(cancel)
		wg.Wait()
		<-waiter
		runtime.KeepAlive(resp)
	}
	if n := running(s); n != 0 {
		t.Fatalf("%d places stay taken", n)
	}
	if n := idle.Load(); n > 50 {
		t.Fatalf("BodyIdle was told %d times for 50 bodies", n)
	}
}
