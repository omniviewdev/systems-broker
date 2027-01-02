package linksched_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/linkschedtest"
)

// clock lets the manual clock of the judge's package drive a scheduler.
type clock struct{ *linkschedtest.Clock }

func (c clock) NewTimer(d time.Duration) linksched.Timer { return c.Clock.NewTimer(d) }

const guard = 20 * time.Second

// rig is a scheduler on a manual clock.
type rig struct {
	t   *testing.T
	clk *linkschedtest.Clock
	s   *linksched.Scheduler
	obs *recorder
}

// recorder keeps the events that the observer got.
type recorder struct {
	mu     sync.Mutex
	states []linksched.State
	groups []linksched.Group
	held   []time.Duration
}

func (r *recorder) StateChanged(g linksched.Group, s linksched.State) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.groups = append(r.groups, g)
	r.states = append(r.states, s)
}

func (r *recorder) GrantHeldLong(_ linksched.Group, _ linksched.Class, held time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held = append(r.held, held)
}

func (r *recorder) last() (linksched.State, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.states) == 0 {
		return linksched.State{}, 0
	}
	return r.states[len(r.states)-1], len(r.states)
}

func newRig(t *testing.T, places int) *rig {
	t.Helper()
	return newRigWith(t, places, true)
}

// newRigWith makes a rig; without an observer, nothing needs a report of a held grant.
func newRigWith(t *testing.T, places int, observer bool) *rig {
	t.Helper()
	clk := linkschedtest.NewClock()
	obs := &recorder{}
	cfg := linksched.Config{
		Places: func(linksched.Group) int { return places },
		Clock:  clock{clk},
	}
	if observer {
		cfg.Observer = obs
	}
	s, err := linksched.New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return &rig{t: t, clk: clk, s: s, obs: obs}
}

func req(c linksched.Class, key string) linksched.Request {
	return linksched.Request{Class: c, Group: "g", Key: linksched.Key(key)}
}

// until waits, without sleeping, until cond holds. The scheduler works on other
// goroutines, so it lets them run; a real-time guard ends a wait that cannot end.
func (r *rig) until(what string, cond func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(guard)
	for !cond() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		runtime.Gosched()
	}
}

// waiting waits until n requests of class c wait in group "g".
func (r *rig) waiting(c linksched.Class, n int) {
	r.t.Helper()
	r.until("waiting requests", func() bool { return r.snap().Waiting[c] == n })
}

func (r *rig) snap() linksched.GroupSnapshot {
	for _, g := range r.s.Snapshot().Groups {
		if g.Group == "g" {
			return g
		}
	}
	return linksched.GroupSnapshot{}
}

// acquireAsync starts an Acquire on its own goroutine and returns what it gets.
type outcome struct {
	g   *linksched.Grant
	err error
}

func (r *rig) acquireAsync(
	ctx context.Context,
	q linksched.Request, //nolint:gocritic // a helper of the tests, which read better with values
) <-chan outcome {
	ch := make(chan outcome, 1)
	go func() {
		g, err := r.s.Acquire(ctx, q)
		ch <- outcome{g, err}
	}()
	return ch
}

func (r *rig) must(
	ctx context.Context,
	q linksched.Request, //nolint:gocritic // a helper of the tests, which read better with values
) *linksched.Grant {
	r.t.Helper()
	g, err := r.s.Acquire(ctx, q)
	if err != nil {
		r.t.Fatalf("Acquire(%v): %v", q.Class, err)
	}
	return g
}

func (r *rig) recv(ch <-chan outcome) outcome {
	r.t.Helper()
	select {
	case o := <-ch:
		return o
	case <-time.After(guard):
		r.t.Fatalf("timed out waiting for an answer of the scheduler")
	}
	return outcome{}
}

// sample feeds a sample at the time of the clock.
func (r *rig) sample(kind linksched.SampleKind, d time.Duration, bytes int64) {
	r.s.Observe("g", linksched.Sample{Kind: kind, At: r.clk.Now(), Time: d, Bytes: bytes})
}

const (
	msec      = time.Millisecond
	slowRTT   = 800 * msec
	goodRTT   = 20 * msec
	slowBytes = 112_500 // 0.9 Mbit/s for one second
	fastBytes = 1 << 20
)

// schedulerGoroutines counts the goroutines that run code of a scheduler of this package, after
// the others had a chance to end. Other tests of the package may run beside it, so it
// counts the goroutines of one scheduler by their stacks.
func schedulerGoroutines(s *linksched.Scheduler) int {
	mark := fmt.Sprintf("(%p", s)
	n := 0
	for range 2000 {
		runtime.Gosched()
		buf := make([]byte, 1<<20)
		buf = buf[:runtime.Stack(buf, true)]
		n = 0
		for g := range strings.SplitSeq(string(buf), "\n\n") {
			if strings.Contains(g, "linksched.(*Scheduler)") && strings.Contains(g, mark) {
				n++
			}
		}
		if n == 0 {
			return 0
		}
	}
	return n
}

// armed waits until the scheduler waits for the deadline at d since the start of the clock,
// or for no deadline when none is true: its timekeeper has then acted on everything before.
func (r *rig) armed(d time.Duration, wait bool) {
	r.t.Helper()
	r.until("the timekeeper to wait for the next deadline", func() bool {
		next, ok := r.clk.Next()
		return ok == wait && (!ok || next.Sub(linkschedtest.Epoch) == d)
	})
}

// perClass returns a budget entry for one class.
func perClass(c linksched.Class, l linksched.Limit) map[linksched.Class]linksched.Limit {
	m := make(map[linksched.Class]linksched.Limit, 1)
	m[c] = l
	return m
}

// nextGrant waits until one of the pending requests got its grant and returns its index; the
// entry is set to nil, so that the next call looks at the others.
func (r *rig) nextGrant(chans []<-chan outcome) (int, *linksched.Grant) {
	r.t.Helper()
	idx := -1
	var got *linksched.Grant
	r.until("a grant", func() bool {
		for i, ch := range chans {
			if ch == nil {
				continue
			}
			select {
			case o := <-ch:
				idx, got, chans[i] = i, o.g, nil
				return true
			default:
			}
		}
		return false
	})
	return idx, got
}

// recvErr waits for an error from ch, with the real-time guard.
func (r *rig) recvErr(ch <-chan error) error {
	r.t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(guard):
		r.t.Fatalf("timed out waiting for an answer of the scheduler")
	}
	return nil
}
