package schedstream

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// fakeSocket is what a socket says: its round trip, the bytes acknowledged, and a delivery rate
// that is zero while the sender is limited by its source.
type fakeSocket struct {
	mu  sync.Mutex
	inf sockInfo
}

func (f *fakeSocket) info() (sockInfo, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inf, true
}

// fakeStream returns a stream whose socket is fs, named as a fresh or a busy connection, with
// windows of a millisecond, and the count of its transfer samples.
func fakeStream(
	t *testing.T,
	g linksched.Group,
	fs *fakeSocket,
	fresh bool,
) (*Stream, *atomic.Int32, *linksched.Scheduler) {
	t.Helper()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 2 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	st, err := Start(context.Background(), s, linksched.Request{Class: linksched.ClassBulk, Group: g})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Done() })
	var n atomic.Int32
	sm := newSampler(fs.info, 0)
	sm.fresh, sm.every = fresh, time.Millisecond
	sm.observe = func(linksched.Sample) { n.Add(1) }
	st.smp.Store(sm)
	return st, &n, s
}

// stepRate is the delivery rate of the fake socket, in bytes per second.
const stepRate = 100 << 10

// step acknowledges n bytes (limited by the source when limited is set), sends segs segments, and
// lets the stream look after a window.
func step(st *Stream, fs *fakeSocket, n int64, limited bool, segs int64) {
	fs.mu.Lock()
	fs.inf.acked += n
	fs.inf.rate, fs.inf.appLimited = stepRate, limited
	fs.inf.segsOut += segs
	fs.mu.Unlock()
	time.Sleep(2 * time.Millisecond)
	st.count(n, false)
}

// A fresh connection gives no throughput in its slow start, until 1 MiB was acknowledged.
func TestSocketSamplerWaitsForTheSlowStartOfAFreshConnection(t *testing.T) {
	t.Parallel()
	fs := &fakeSocket{inf: sockInfo{rtt: time.Hour}} // no round trips pass
	st, n, _ := fakeStream(t, "fresh", fs, true)
	for range 15 { // 960 KiB
		step(st, fs, 64<<10, false, 0)
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("%d transfer samples before 1 MiB of a fresh connection", got)
	}
	step(st, fs, 128<<10, false, 0)
	if got := n.Load(); got != 1 {
		t.Fatalf("%d transfer samples after 1 MiB, want 1", got)
	}
}

// A connection that a pool hands out again, busy a moment ago, gives throughput at once, window
// after window; a window limited by the source gives one only when the pace held it back.
func TestSocketSamplerOfABusyConnection(t *testing.T) {
	t.Parallel()
	fs := &fakeSocket{inf: sockInfo{rtt: time.Hour}}
	st, n, _ := fakeStream(t, "busy", fs, false)
	step(st, fs, 64<<10, false, 0)
	step(st, fs, 64<<10, false, 0)
	if got := n.Load(); got != 2 {
		t.Fatalf("%d transfer samples of two windows of a busy connection, want 2", got)
	}
	step(st, fs, 64<<10, true, 0) // limited by the source, no pace
	if got := n.Load(); got != 2 {
		t.Fatal("a slow source gave a sample")
	}
	st.hmu.Lock()
	st.held += time.Hour // the pace held the window back
	st.hmu.Unlock()
	step(st, fs, 64<<10, true, 0)
	if got := n.Load(); got != 3 {
		t.Fatalf("a paced window gave %d samples, want the offer", got-2)
	}
}

// A short transfer gives its sample at its end; a round trip is reported only after the
// connection sent enough segments to renew it.
func TestSocketSamplerFlushesAtTheEndAndReportsRenewedRoundTrips(t *testing.T) {
	t.Parallel()
	fs := &fakeSocket{inf: sockInfo{rtt: 10 * time.Millisecond}}
	st, n, s := fakeStream(t, "short", fs, false)
	st.smp.Load().every = time.Hour // no window ends before the end
	step(st, fs, 64<<10, false, renewSegs-1)
	if s.State("short").Link != linksched.StateUnknown {
		t.Fatal("a round trip that was not renewed was reported")
	}
	step(st, fs, 64<<10, false, 1)
	if s.State("short").Link != linksched.StateNormal {
		t.Fatalf("a renewed round trip of 10 ms was not reported: %+v", s.State("short"))
	}
	if got := n.Load(); got != 0 {
		t.Fatalf("%d samples before the end", got)
	}
	st.Done()
	if got := n.Load(); got != 1 {
		t.Fatalf("%d samples at the end of a short transfer, want 1", got)
	}
}
