package linkschedtest

import (
	"sync"
	"time"
)

// Epoch is the start time of every [Clock] and the zero point of a trace.
//
//nolint:gochecknoglobals // an immutable point in time, read by every driver that turns trace times into clock times
var Epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// Timer is a timer of a [Clock]. It has the method set of the Timer that the
// contract names, so a one-line adapter in a test of the core can return it.
type Timer interface {
	C() <-chan time.Time
	Stop() bool
}

// Clock is a manual clock. Time moves only when a test calls [Clock.Advance]
// or [Clock.AdvanceTo]. Timers fire in order of their deadline, and timers
// with the same deadline in the order they were made. Its methods are safe
// for concurrent use.
type Clock struct {
	mu     sync.Mutex
	now    time.Time
	seq    uint64
	timers []*fakeTimer
	moved  chan struct{} // closed and replaced whenever the set of timers changes
}

// NewClock returns a clock that stands at [Epoch].
func NewClock() *Clock {
	return &Clock{now: Epoch, moved: make(chan struct{})}
}

// Now returns the current time of the clock.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Since returns the time since [Epoch]: the time of a trace event.
func (c *Clock) Since() time.Duration {
	return c.Now().Sub(Epoch)
}

// NewTimer returns a timer that fires after d. A timer with d <= 0 fires at once.
func (c *Clock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &fakeTimer{clock: c, at: c.now.Add(d), seq: c.seq, ch: make(chan time.Time, 1)}
	if d <= 0 {
		t.ch <- c.now
		t.fired = true
		return t
	}
	c.timers = append(c.timers, t)
	c.signal()
	return t
}

// Timers returns the number of timers that wait.
func (c *Clock) Timers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.timers)
}

// Changed returns a channel that is closed at the next change of the set of
// timers. A test uses it to wait, without polling, until the code under test
// has set the timer it waits for.
func (c *Clock) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.moved
}

// Next returns the deadline of the earliest timer, and false when none waits.
func (c *Clock) Next() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.timers) == 0 {
		return time.Time{}, false
	}
	return c.timers[c.earliest()].at, true
}

// Advance moves the clock forward by d and fires every timer that is due, in order.
func (c *Clock) Advance(d time.Duration) {
	c.AdvanceTo(c.Now().Add(d))
}

// AdvanceTo moves the clock to t and fires every timer that is due, in order.
// Each timer sees the clock at its own deadline. A t before now leaves the clock where it is.
func (c *Clock) AdvanceTo(t time.Time) {
	for {
		c.mu.Lock()
		if len(c.timers) == 0 || c.timers[c.earliest()].at.After(t) {
			if t.After(c.now) {
				c.now = t
			}
			c.mu.Unlock()
			return
		}
		i := c.earliest()
		tm := c.timers[i]
		c.timers = append(c.timers[:i], c.timers[i+1:]...)
		if tm.at.After(c.now) {
			c.now = tm.at
		}
		tm.fired = true
		tm.ch <- tm.at
		c.signal()
		c.mu.Unlock()
	}
}

// earliest returns the index of the first timer to fire. The caller holds mu
// and knows that a timer waits.
func (c *Clock) earliest() int {
	best := 0
	for i, t := range c.timers[1:] {
		b := c.timers[best]
		if t.at.Before(b.at) || (t.at.Equal(b.at) && t.seq < b.seq) {
			best = i + 1
		}
	}
	return best
}

// signal wakes everyone who waits on Changed. The caller holds mu.
func (c *Clock) signal() {
	close(c.moved)
	c.moved = make(chan struct{})
}

type fakeTimer struct {
	clock *Clock
	at    time.Time
	seq   uint64
	ch    chan time.Time
	fired bool
}

func (t *fakeTimer) C() <-chan time.Time { return t.ch }

// Stop stops the timer. It returns false when the timer has already fired or was stopped.
func (t *fakeTimer) Stop() bool {
	c := t.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.fired {
		return false
	}
	for i, x := range c.timers {
		if x == t {
			c.timers = append(c.timers[:i], c.timers[i+1:]...)
			c.signal()
			t.fired = true
			return true
		}
	}
	return false
}
