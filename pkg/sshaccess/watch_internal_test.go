package sshaccess

import (
	"sync/atomic"
	"testing"
	"time"
)

// fakeSocket is a connection whose bytes, signal and round trip a test sets; each look at Sent is
// announced on looked.
type fakeSocket struct {
	sent, received atomic.Uint64
	moved          chan struct{}
	looked         chan struct{}
	none           bool // the system gives no round trip
}

func newFakeSocket() *fakeSocket {
	return &fakeSocket{moved: make(chan struct{}, 1), looked: make(chan struct{})}
}

func (f *fakeSocket) Sent() uint64           { f.looked <- struct{}{}; return f.sent.Load() }
func (f *fakeSocket) Received() uint64       { return f.received.Load() }
func (f *fakeSocket) Moved() <-chan struct{} { return f.moved }

func (f *fakeSocket) SocketRTT() (time.Duration, bool) { return 800 * time.Millisecond, !f.none }

// signal is what sshroute's countingConn does when bytes move.
func (f *fakeSocket) signal() {
	select {
	case f.moved <- struct{}{}:
	default:
	}
}

// quiet says that the watcher does not look within a moment: it sleeps.
func quiet(f *fakeSocket) bool {
	select {
	case <-f.looked:
		return false
	case <-time.After(50 * time.Millisecond):
		return true
	}
}

// The clock of the watcher is the test's: it looks only when bytes moved and its interval ended,
// reads nothing for a signal without new bytes, and sleeps while nothing moves.
func TestWatchSocketReadsOnlyAfterBytesMovedAndAtMostOncePerInterval(t *testing.T) {
	t.Parallel()
	f := newFakeSocket()
	tick := make(chan time.Time)
	reports := make(chan time.Duration, 8)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchSocket(f, nil, stop, func() <-chan time.Time { return tick }, func(d time.Duration) { reports <- d })
	}()
	defer func() { close(stop); <-done }()

	if !quiet(f) {
		t.Fatal("the watcher looked while nothing moved")
	}
	select { // a tick without a signal is not taken: it sleeps on the signal, not on a timer
	case tick <- time.Time{}:
		t.Fatal("the watcher woke on its timer while nothing moved")
	case <-time.After(50 * time.Millisecond):
	}

	f.signal() // a signal without new bytes
	if !quiet(f) {
		t.Fatal("the watcher looked before its interval ended")
	}
	tick <- time.Time{}
	<-f.looked

	f.sent.Add(1000)
	f.signal()
	tick <- time.Time{}
	<-f.looked // the watcher ended the look of the signal without bytes before this one
	if len(reports) != 0 {
		t.Fatal("a signal without new bytes gave a report")
	}
	if d := <-reports; d != 800*time.Millisecond {
		t.Fatalf("report %v", d)
	}
}

func TestWatchSocketDoesNotRunWithoutARoundTripOfTheSystem(t *testing.T) {
	t.Parallel()
	f := newFakeSocket()
	f.none = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		watchSocket(f, nil, nil, func() <-chan time.Time { return nil },
			func(time.Duration) { t.Error("a report without a round trip") })
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher runs where the system gives no round trip")
	}
}
