package linksched

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	lt "github.com/omniviewdev/systems-broker/pkg/linksched/linkschedtest"
)

// boundN is the number of entries that each bound is tested with.
const boundN = 100_000

func boundScheduler(t *testing.T) (*Scheduler, *lt.Clock) {
	t.Helper()
	clk := lt.NewClock()
	s, err := New(Config{Places: func(Group) int { return 4 }, Clock: clockA{clk}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, clk
}

func run1(t *testing.T, s *Scheduler, g Group, k Key, bytes int64) {
	t.Helper()
	w, err := s.Acquire(context.Background(), Request{Class: ClassBackground, Group: g, Key: k})
	if err != nil {
		t.Fatal(err)
	}
	w.Done(Usage{BytesReceived: bytes})
}

// When no work of a class waits or runs, its level becomes the highest counter and every key
// goes: keys that never come back are not kept.
func TestKeysOfAnIdleClassAreForgotten(t *testing.T) {
	t.Parallel()
	s, _ := boundScheduler(t)
	for i := range boundN { // one after the other
		run1(t, s, "g", Key(fmt.Sprint("a", i)), 1000)
	}
	if n := len(s.groups["g"].q[ClassBackground].keys); n != 0 {
		t.Fatalf("%d keys left after one key at a time, want none", n)
	}
	ctx := context.Background()
	for b := range boundN / 4 { // bursts of four pieces that run at once, with an idle moment after each
		held := make([]*Grant, 0, 4)
		for i := range 4 {
			w, err := s.Acquire(ctx, Request{Class: ClassBackground, Group: "g", Key: Key(fmt.Sprint("b", b, "-", i))})
			if err != nil {
				t.Fatal(err)
			}
			held = append(held, w)
		}
		for i, w := range held {
			w.Done(Usage{BytesReceived: int64(1000 * i)})
		}
	}
	if n := len(s.groups["g"].q[ClassBackground].keys); n != 0 {
		t.Fatalf("%d keys left after bursts, want none", n)
	}
}

// The share account keeps the pieces of the last window only.
func TestShareAccountKeepsOneWindow(t *testing.T) {
	t.Parallel()
	t0 := lt.Epoch
	a := shareAcct{t0: t0, win: 10 * time.Second}
	for i := range boundN {
		at := t0.Add(time.Duration(i) * 10 * time.Millisecond) // 1000 s in all
		a.add(at.Add(-50*time.Millisecond), at, ClassView, 100)
	}
	if n := len(a.full) + len(a.part); n > 1100 {
		t.Fatalf("%d pieces kept, want those of one window (about 1000)", n)
	}
}

// A group without work, budget and judged state is dropped, with its keys and timers, the age
// limit of a sample after its last work.
func TestIdleGroupsAreDropped(t *testing.T) {
	t.Parallel()
	s, clk := boundScheduler(t)
	for i := range boundN {
		g := Group(fmt.Sprint("g", i))
		run1(t, s, g, "k", 0)
	}
	clk.Advance(s.tun.SampleMaxAge)
	deadline := time.Now().Add(20 * time.Second)
	for {
		s.mu.Lock()
		groups, timers := len(s.groups), len(s.timers)
		s.mu.Unlock()
		if groups == 0 && timers == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d groups and %d timers left after the age of the samples", groups, timers)
		}
		runtime.Gosched()
	}
}
