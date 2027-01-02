package schedstream

import (
	"bytes"
	"context"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// qlink is a link with a buffer: Write queues its bytes while the buffer has room, and the link
// delivers them at its rate and counts what arrived, as the node counts the size of its file.
type qlink struct {
	rate    float64 // bytes per second
	room    int64   // bytes that the buffer holds
	mu      sync.Mutex
	cond    *sync.Cond
	queued  int64
	closed  bool
	arrived atomic.Int64
	busy    atomic.Int64 // time in which the link delivered, in ns: its true rate is arrived/busy
}

func newQlink(rate float64, room int64) *qlink {
	l := &qlink{rate: rate, room: room}
	l.cond = sync.NewCond(&l.mu)
	go l.deliver()
	return l
}

func (l *qlink) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for l.queued+int64(len(p)) > l.room && !l.closed {
		l.cond.Wait()
	}
	l.queued += int64(len(p))
	l.cond.Broadcast()
	return len(p), nil
}

func (l *qlink) close() {
	l.mu.Lock()
	l.closed = true
	l.cond.Broadcast()
	l.mu.Unlock()
}

func (l *qlink) deliver() {
	const piece = 4 << 10
	for {
		l.mu.Lock()
		for l.queued == 0 && !l.closed {
			l.cond.Wait()
		}
		if l.closed {
			l.mu.Unlock()
			return
		}
		n := min(l.queued, piece)
		l.mu.Unlock()
		st := time.Now()
		time.Sleep(time.Duration(float64(n) / l.rate * float64(time.Second)))
		l.busy.Add(int64(time.Since(st)))
		l.arrived.Add(n)
		l.mu.Lock()
		l.queued -= n
		l.cond.Broadcast()
		l.mu.Unlock()
	}
}

// rateOf runs a paced upload into a link with a buffer and returns the rates of its samples and
// the rate that the link delivered.
func rateOf(t *testing.T, budget, room int64) ([]float64, float64) {
	t.Helper()
	const rate = 1 << 20
	s, err := linksched.New(linksched.Config{
		Places: func(linksched.Group) int { return 2 },
		Tuning: linksched.Tuning{ChunkMax: 16 << 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.SetBudget(
		"g",
		linksched.Budget{Until: time.Now().Add(time.Minute), Total: linksched.Limit{BytesPerSecond: budget}},
	)
	l := newQlink(rate, room)
	defer l.close()
	up := NewUpload(context.Background(), s, linksched.Request{Group: "g", Key: "node"}, l)
	var mu sync.Mutex
	var samples []float64
	up.observe = func(smp linksched.Sample) {
		mu.Lock()
		samples = append(samples, float64(smp.Bytes)/smp.Time.Seconds())
		mu.Unlock()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(up, bytes.NewReader(make([]byte, 3<<20)))
	}()
	for open := true; open; {
		select {
		case <-done:
			open = false
		case <-time.After(time.Duration(50+rand.IntN(100)) * time.Millisecond):
			up.Arrived(l.arrived.Load())
		}
	}
	mu.Lock()
	defer mu.Unlock()
	return samples, float64(l.arrived.Load()) / time.Duration(l.busy.Load()).Seconds()
}

// An upload paced above the rate of a link with a deep buffer keeps the buffer full, and the pace
// holds it back meanwhile: the link delivers all the time. Its samples are the rate of the link,
// not more: the time in the pace is not taken out of a window in which the link delivered (that
// read this link at about twice its rate). The emulated link itself varies from window to window
// on a loaded machine, so the median is held to 20 % and each sample below one and a half times.
func TestUploadIntoADeepBufferReportsTheRateOfTheLink(t *testing.T) {
	t.Parallel()
	rates, truth := rateOf(t, 3<<19, 512<<10)
	t.Logf("delivered %.0f B/s, samples %v", truth, rates)
	if len(rates) < 3 {
		t.Fatalf("%d samples", len(rates))
	}
	sorted := slices.Sorted(slices.Values(rates))
	if m := sorted[len(sorted)/2]; m < 0.8*truth || m > 1.2*truth {
		t.Fatalf("median sample %.0f B/s, want %.0f within 20 %%: %v", m, truth, rates)
	}
	if hi := sorted[len(sorted)-1]; hi > 1.5*truth {
		t.Fatalf("a sample of %.0f B/s read the link faster than it is (%.0f): %v", hi, truth, rates)
	}
}

// An upload paced at half the rate of a link with a small buffer leaves the link idle between its
// chunks: the link carries all that is offered. Its samples are what was offered, the pace, which
// the core's probe reads to raise it: they come, and none reads the link faster than it is.
func TestUploadPacedBelowAFasterLinkReportsWhatWasOffered(t *testing.T) {
	t.Parallel()
	const pace = 1 << 19
	rates, truth := rateOf(t, pace, 16<<10)
	t.Logf("delivered %.0f B/s, samples %v", truth, rates)
	if len(rates) < 3 {
		t.Fatalf("%d samples: a paced upload on a faster link must give samples, or its pace never rises", len(rates))
	}
	sorted := slices.Sorted(slices.Values(rates))
	if m := sorted[len(sorted)/2]; m < 0.8*pace {
		t.Fatalf("median sample %.0f B/s, want what was offered, %d: %v", m, pace, rates)
	}
	if hi := sorted[len(sorted)-1]; hi > 1.2*truth {
		t.Fatalf("a sample of %.0f B/s read the link faster than it is (%.0f): %v", hi, truth, rates)
	}
}
