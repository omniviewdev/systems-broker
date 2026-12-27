package sshroute

import (
	"sync"
	"time"
)

// dialClock limits how long a dial waits for its servers. It runs only while
// the client waits for a server and pauses while a prompt waits for the user,
// so slow typing never exhausts it.
type dialClock struct {
	timer     *time.Timer
	expire    func()
	started   time.Time
	remaining time.Duration
	mu        sync.Mutex
	waits     int
	pauses    int
	stopped   bool
}

func newDialClock(limit time.Duration, expire func()) *dialClock {
	return &dialClock{remaining: limit, expire: expire}
}

// waiting marks the start of a wait for a server, answered its end.
func (c *dialClock) waiting()  { c.adjust(1, 0) }
func (c *dialClock) answered() { c.adjust(-1, 0) }

// Pause and Resume bracket a prompt that waits for the user.
func (c *dialClock) Pause()  { c.adjust(0, 1) }
func (c *dialClock) Resume() { c.adjust(0, -1) }

func (c *dialClock) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.halt()
	c.stopped = true
}

func (c *dialClock) adjust(waits, pauses int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	running := c.timer != nil
	c.waits += waits
	c.pauses += pauses
	shouldRun := c.waits > 0 && c.pauses == 0
	switch {
	case running && !shouldRun:
		c.halt()
	case !running && shouldRun:
		c.started = time.Now()
		c.timer = time.AfterFunc(c.remaining, c.expire)
	}
}

func (c *dialClock) halt() {
	if c.timer == nil {
		return
	}
	if c.timer.Stop() {
		c.remaining -= time.Since(c.started)
	}
	c.timer = nil
}
