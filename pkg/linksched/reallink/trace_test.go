package reallink_test

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// A link trace shows, when LINKSCHED_LINKTRACE names a directory, what stood on the emulated link
// while a case ran: every 100 ms the queue of each direction and the bytes that each connection
// holds in the buffer, what the upload moved, the places and who holds them; the samples that the
// scheduler got; and for every read its steps (asked, granted, first byte, done). One file per run
// of a case and mode.

const traceEvery = 100 * time.Millisecond

type linkTrace struct {
	mu sync.Mutex
	f  *os.File
	w  *bufio.Writer
	t0 time.Time
}

func newLinkTrace(t *testing.T, m mode) *linkTrace {
	t.Helper()
	dir := os.Getenv("LINKSCHED_LINKTRACE")
	if dir == "" {
		return nil
	}
	name := strings.NewReplacer("/", "_", " ", "_", ",", "").Replace(t.Name())
	f, err := os.Create(filepath.Join(dir, fmt.Sprintf("%s-mode%d.txt", name, m)))
	if err != nil {
		t.Logf("link trace: %v", err)
		return nil
	}
	return &linkTrace{f: f, w: bufio.NewWriter(f), t0: time.Now()}
}

func (lt *linkTrace) logf(format string, args ...any) {
	if lt == nil {
		return
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	if lt.w == nil {
		return
	}
	fmt.Fprintf(lt.w, "%9.3f ", time.Since(lt.t0).Seconds())
	fmt.Fprintf(lt.w, format, args...)
	lt.w.WriteByte('\n')
}

func (lt *linkTrace) close() {
	if lt == nil {
		return
	}
	lt.mu.Lock()
	defer lt.mu.Unlock()
	_ = lt.w.Flush()
	_ = lt.f.Close()
	lt.w = nil
}

// queue is the time that the bytes already on a direction of the link take to leave it.
func (l *dirLink) queue() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return max(time.Until(l.next), 0)
}

// held is one direction of one connection of the proxy, and the bytes it holds in the buffer.
type held struct {
	name  string
	bytes atomic.Int64
}

// watchLink writes the state of the link and of the scheduler every traceEvery.
func (e *env) watchLink() {
	if e.lt == nil {
		return
	}
	go func() {
		var lastUp int64
		for e.ctx.Err() == nil {
			time.Sleep(traceEvery)
			up := e.upSent.Load()
			var b strings.Builder
			fmt.Fprintf(&b, "link qup=%v qdown=%v upload+%dB", e.px.up.queue().Round(time.Millisecond),
				e.px.down.queue().Round(time.Millisecond), up-lastUp)
			lastUp = up
			e.px.mu.Lock()
			for _, h := range e.px.held {
				if n := h.bytes.Load(); n > 0 {
					fmt.Fprintf(&b, " %s=%dB", h.name, n)
				}
			}
			e.px.mu.Unlock()
			if e.s != nil {
				for _, g := range e.s.Snapshot().Groups {
					fmt.Fprintf(&b, " | %s places=%d run=%v wait=%v over=%d", g.State.Link, g.Places,
						classCounts(g.Running), classCounts(g.Waiting), g.OverBudget)
				}
			}
			e.lt.logf("%s", b.String())
		}
	}()
}

func classCounts(m map[linksched.Class]int) string {
	return fmt.Sprintf("I%d/H%d/V%d/B%d/U%d", m[linksched.ClassInteractive], m[linksched.ClassHealth],
		m[linksched.ClassView], m[linksched.ClassBackground], m[linksched.ClassBulk])
}

// readID names a read in the trace by its first resource, or by its class and key.
func readID(r *linksched.Request) string {
	if len(r.Resources) > 0 {
		return string(r.Resources[0])
	}
	return fmt.Sprintf("%v/%s", r.Class, r.Key)
}
