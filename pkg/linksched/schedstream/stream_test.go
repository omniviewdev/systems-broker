package schedstream_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linktest"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

const group linksched.Group = "cluster"

// newSched returns a scheduler with places per group and tun, or the first values when tun is nil.
func newSched(t *testing.T, places int, tun *linksched.Tuning) *linksched.Scheduler {
	t.Helper()
	cfg := linksched.Config{Places: func(linksched.Group) int { return places }}
	if tun != nil {
		cfg.Tuning = *tun
	}
	s, err := linksched.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func bulk(key linksched.Key) linksched.Request {
	return linksched.Request{Class: linksched.ClassBulk, Group: group, Key: key}
}

// runningBulk returns the Bulk work that runs in the group.
func runningBulk(s *linksched.Scheduler) int {
	for _, g := range s.Snapshot().Groups {
		if g.Group == group {
			return g.Running[linksched.ClassBulk]
		}
	}
	return 0
}

// sink accepts TCP connections on loopback and reads them until they end.
func sink(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return serveSink(t, ln)
}

// lanListener listens on an address of this computer that is not loopback, so that its
// connections count as crossing a link; the test is skipped on a computer without one.
func lanListener(t *testing.T) net.Listener {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skip(err)
	}
	for _, a := range addrs {
		ip, ok := a.(*net.IPNet)
		if !ok || ip.IP.IsLoopback() || ip.IP.To4() == nil || ip.IP.IsLinkLocalUnicast() {
			continue
		}
		if ln, lerr := net.Listen("tcp", net.JoinHostPort(ip.IP.String(), "0")); lerr == nil {
			return ln
		}
	}
	t.Skip("no address that is not loopback")
	return nil
}

func serveSink(t *testing.T, ln net.Listener) string {
	t.Helper()
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String()
}

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// counter counts the bytes that a writer passed on.
type counter struct {
	w io.Writer
	n atomic.Int64
}

func (c *counter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

// TestUploadGivesWayToAnActionWithinOneChunk: an upload through the hook of pkg/nodebroker fills a
// slow link with a deep buffer; an action that comes meanwhile gets the only place after at most
// one more chunk of the upload.
func TestUploadGivesWayToAnActionWithinOneChunk(t *testing.T) {
	t.Parallel()
	const chunk = 64 << 10
	s := newSched(t, 1, &linksched.Tuning{ChunkMax: chunk})
	addr := sink(t)
	px, err := linktest.New(addr, 20*time.Millisecond, 1, 512<<10)
	if err != nil {
		t.Fatal(err)
	}
	defer px.Close()
	conn := dial(t, px.Addr())
	if err = schedstream.Bound(conn); err != nil {
		t.Logf("no bound of unsent bytes here: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cw := &counter{w: conn}
	hook := schedstream.UploadWriter(s, linksched.Request{Group: group, Key: "node-1"})
	up := hook(ctx, cw)
	go func() { _, _ = io.Copy(up, bytes.NewReader(make([]byte, 8<<20))) }()
	time.Sleep(300 * time.Millisecond)
	before := cw.n.Load()
	if before == 0 || runningBulk(s) != 1 {
		t.Fatalf("the upload did not start: %d bytes", before)
	}
	actx, acancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer acancel()
	action, err := s.Acquire(actx, linksched.Request{Class: linksched.ClassInteractive, Group: group, Key: "node-1"})
	if err != nil {
		t.Fatal(err)
	}
	moved := cw.n.Load() - before
	action.Done(linksched.Usage{})
	cancel()
	t.Logf("the upload moved %d bytes before the action got the place", moved)
	if moved > chunk {
		t.Fatalf("the upload moved %d bytes before it gave way, more than one chunk of %d", moved, chunk)
	}
}

func TestUploadTakesItsPlaceAtTheFirstWriteAsBulkAndEndsWithItsContext(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	ctx, cancel := context.WithCancel(linksched.WithRequest(context.Background(),
		linksched.Request{Class: linksched.ClassInteractive, Group: group, Key: "node-2"}))
	up := schedstream.NewUpload(ctx, s, linksched.Request{Group: "other"}, io.Discard)
	if n := len(s.Snapshot().Groups); n != 0 {
		t.Fatalf("a place was taken before the first write: %d groups", n)
	}
	if _, err := up.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if runningBulk(s) != 1 {
		t.Fatalf("the upload does not run as Bulk in the group of its context: %+v", s.Snapshot().Groups)
	}
	cancel()
	deadline := time.Now().Add(time.Second)
	for runningBulk(s) != 0 {
		if time.Now().After(deadline) {
			t.Fatal("the end of the context did not end the upload")
		}
		time.Sleep(time.Millisecond)
	}
	_ = up.Close()
	if _, err := up.Write([]byte("x")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("a write after Close gave %v", err)
	}
}

func TestUploadInAnActionRunsUnderItsGrant(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	action, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer action.Done(linksched.Usage{})
	ctx, cancel := context.WithTimeout(action.Context(), 5*time.Second)
	defer cancel()
	up := schedstream.NewUpload(ctx, s, linksched.Request{Group: group, Key: "node"}, io.Discard)
	defer up.Close()
	if _, err = up.Write(make([]byte, 1<<20)); err != nil {
		t.Fatalf("nested upload: %v", err)
	}
}

// pauseBulk pauses Bulk by a budget until resume is called.
func pauseBulk(s *linksched.Scheduler) func() {
	s.SetBudget(group, linksched.Budget{
		Until: time.Now().Add(time.Minute),
		//nolint:exhaustive // a budget names only the classes that it limits
		PerClass: map[linksched.Class]linksched.Limit{linksched.ClassBulk: {Paused: true}},
	})
	return func() { s.SetBudget(group, linksched.Budget{}) }
}

func TestDeadlineAndCloseEndAWaitForThePace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	addr := sink(t)
	st, err := schedstream.Start(context.Background(), s, bulk("node"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Done()
	c := st.Conn(dial(t, addr))
	st2, err := schedstream.Start(context.Background(), s, bulk("node-2"))
	if err != nil {
		t.Fatal(err)
	}
	c2 := st2.Conn(dial(t, addr))
	defer pauseBulk(s)()
	_ = c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	start := time.Now()
	_, err = c.Write(make([]byte, 1024))
	var ne net.Error
	if !errors.Is(err, os.ErrDeadlineExceeded) || !errors.As(err, &ne) || !ne.Timeout() {
		t.Fatalf("a deadline in the pace gave %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the deadline came after %v", d)
	}
	_ = c.SetWriteDeadline(time.Time{})
	if _, err = c.Write(make([]byte, 1024)); !errors.Is(err, linksched.ErrDone) {
		t.Fatalf("a write after a failed wait gave %v, want the end of the stream", err)
	}
	if runningBulk(s) != 1 {
		t.Fatal("the stream that timed out in its pace still holds its place")
	}
	res := make(chan error, 1)
	go func() { _, werr := c2.Write(make([]byte, 1024)); res <- werr }()
	time.Sleep(50 * time.Millisecond)
	_ = c2.Close()
	select {
	case err = <-res:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("a Close in the pace gave %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake a write that waited for the pace")
	}
}

func TestHeldCountsTheTimeInThePace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	st, err := schedstream.Start(context.Background(), s, bulk("node"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Done()
	resume := pauseBulk(s)
	time.AfterFunc(200*time.Millisecond, resume)
	if _, err = st.Writer(io.Discard).Write(make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	if h := st.Held(); h < 150*time.Millisecond {
		t.Fatalf("held %v, want the pause", h)
	}
	if u := st.Usage(); u.BytesSent != 1024 {
		t.Fatalf("usage %+v", u)
	}
}

// Held counts a wait for the pace while it still runs: a window that ends inside it reads the
// time that the pace held.
func TestHeldCountsAWaitInProgress(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	st, err := schedstream.Start(context.Background(), s, bulk("node"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Done()
	resume := pauseBulk(s)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = st.Writer(io.Discard).Write(make([]byte, 1024))
	}()
	time.Sleep(200 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the write did not wait for the pace")
	default:
	}
	if h := st.Held(); h < 150*time.Millisecond {
		t.Fatalf("held %v during a wait of 200 ms", h)
	}
	resume()
	<-done
}

func TestHeldOfAnUploadCountsTheWaitForItsFirstPlace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	hold, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { hold.Done(linksched.Usage{}) })
	up := schedstream.NewUpload(context.Background(), s, linksched.Request{Group: group, Key: "node"}, io.Discard)
	defer up.Close()
	if _, err = up.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if h := up.Held(); h < 150*time.Millisecond {
		t.Fatalf("held %v, want the wait for the place", h)
	}
}

func TestConnectionResetIsALostConnection(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	ln := lanListener(t)
	defer ln.Close()
	go func() {
		c, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		_, _ = c.Read(make([]byte, 1)) // the client is connected: now the reset
		_ = c.(*net.TCPConn).SetLinger(0)
		_ = c.Close()
	}()
	st, err := schedstream.Start(context.Background(), s, linksched.Request{Class: linksched.ClassView, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	c := st.Conn(dial(t, ln.Addr().String()))
	defer c.Close()
	if _, err = c.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(c)
	if err == nil {
		for range 100 { // the reset may come with a write
			if _, err = c.Write(make([]byte, 64<<10)); err != nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !schedstream.Broken(err) {
		t.Fatalf("a reset gave %v, which is not a broken connection", err)
	}
	if got := s.State(group); got.Link != linksched.StateConstrained {
		t.Fatalf("the lost connection was not reported: %+v", got)
	}
}

func TestLossOfALoopbackConnectionIsNoSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	st, err := schedstream.Start(context.Background(), s, linksched.Request{Class: linksched.ClassView, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	c := st.Conn(dial(t, sink(t)))
	defer c.Close()
	st.Lost()
	if got := s.State(group); got.Link != linksched.StateUnknown {
		t.Fatalf("a loopback loss was a sample: %+v", got)
	}
}

// uploadAt writes n bytes into an upload, so that they are under way, and returns it.
func uploadAt(t *testing.T, s *linksched.Scheduler, n int) *schedstream.Upload {
	t.Helper()
	up := schedstream.NewUpload(context.Background(), s, linksched.Request{Group: group, Key: "node"}, io.Discard)
	t.Cleanup(func() { _ = up.Close() })
	if _, err := up.Write(make([]byte, n)); err != nil {
		t.Fatal(err)
	}
	return up
}

// The counts of the node are the throughput of an upload, after its first MiB.
func TestArrivedCountsAreTheThroughputAfterTheSlowStart(t *testing.T) {
	t.Parallel()
	fast := newSched(t, 2, nil)
	up := uploadAt(t, fast, 8<<20)
	up.Arrived(0)
	time.Sleep(100 * time.Millisecond)
	up.Arrived(128 << 10) // in the slow start: no sample
	if got := fast.State(group); got.Link != linksched.StateUnknown {
		t.Fatalf("a count in the slow start was a sample: %+v", got)
	}
	time.Sleep(100 * time.Millisecond)
	up.Arrived(2 << 20) // 1.5 MiB in 100 ms: a wide link
	if got := fast.State(group); got.Link != linksched.StateNormal {
		t.Fatalf("a fast upload left the group %+v", got)
	}

	slow := newSched(t, 2, nil)
	up = uploadAt(t, slow, 8<<20)
	up.Arrived(2 << 20)
	time.Sleep(500 * time.Millisecond)
	up.Arrived(2<<20 + 64<<10) // 64 KiB in 500 ms: 1 Mbit/s
	if got := slow.State(group); got.Link != linksched.StateConstrained {
		t.Fatalf("a slow upload left the group %+v", got)
	}
}

// An upload whose bytes all arrived had nothing under way: its source was slower than the link.
func TestArrivedWithNothingUnderWayIsNoSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	up := uploadAt(t, s, 2<<20)
	up.Arrived(1 << 20)
	time.Sleep(500 * time.Millisecond)
	up.Arrived(2 << 20)
	if got := s.State(group); got.Link != linksched.StateUnknown {
		t.Fatalf("a starved upload was a sample: %+v", got)
	}
}

func TestBrokenTellsALostConnectionFromAnEnd(t *testing.T) {
	t.Parallel()
	for _, err := range []error{nil, io.EOF, context.Canceled, context.DeadlineExceeded, os.ErrDeadlineExceeded, net.ErrClosed} {
		if schedstream.Broken(err) {
			t.Errorf("%v counts as broken", err)
		}
	}
	if !schedstream.Broken(io.ErrUnexpectedEOF) {
		t.Error("an unexpected end does not count as broken")
	}
}

func TestSlowSourceOverASocketIsNoSlowLink(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	addr := serveSink(t, lanListener(t))
	st, err := schedstream.Start(context.Background(), s, bulk("node"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Done()
	c := dial(t, addr)
	st.Socket(c)
	w := st.Writer(c)
	piece := make([]byte, 3<<10) // 64 KB/s in pieces of 50 ms
	for range 40 {
		if _, err = w.Write(piece); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got := s.State(group); got.Link == linksched.StateConstrained {
		t.Fatalf("a slow source made the link look slow: %+v", got)
	}
}

// stallWriter takes its first write at once and blocks 300 ms on each later one.
type stallWriter struct{ n atomic.Int64 }

func (w *stallWriter) Write(p []byte) (int, error) {
	if w.n.Add(int64(len(p))) > int64(len(p)) {
		time.Sleep(300 * time.Millisecond)
	}
	return len(p), nil
}

// saysNotSent names the error that an adapter reads as "nothing was sent" that err matches, or "".
func saysNotSent(err error) string {
	for _, e := range []error{linksched.ErrClosed, linksched.ErrLinkWait, linksched.ErrInvalidRequest, linksched.ErrDone} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// Each way in which the scheduler stops an upload after its first byte gives an error that no
// adapter reads as "not sent"; before the first byte, the errors stay bare.
func TestAnErrorAfterTheFirstByteIsNoErrorOfNotSent(t *testing.T) {
	t.Parallel()
	ways := []struct {
		name string
		stop func(s *linksched.Scheduler, cancel context.CancelFunc)
	}{
		{"the scheduler closed", func(s *linksched.Scheduler, _ context.CancelFunc) { _ = s.Close() }},
		{"a paused budget and an ended context", func(_ *linksched.Scheduler, cancel context.CancelFunc) { cancel() }},
	}
	for _, w := range ways {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			s := newSched(t, 2, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := &counter{w: io.Discard}
			up := schedstream.NewUpload(ctx, s, linksched.Request{Group: group, Key: "node"}, c)
			defer up.Close()
			if _, err := up.Write(make([]byte, 1024)); err != nil {
				t.Fatal(err)
			}
			defer pauseBulk(s)() // the next chunk waits
			time.AfterFunc(50*time.Millisecond, func() { w.stop(s, cancel) })
			_, err := up.Write(make([]byte, 1024))
			if err == nil || c.n.Load() == 0 {
				t.Fatalf("error %v after %d bytes arrived", err, c.n.Load())
			}
			if e := saysNotSent(err); e != "" {
				t.Fatalf("an error after the first byte matches %q, which an adapter reads as not sent: %v", e, err)
			}
		})
	}
	t.Run("RunTimeout", uploadPastRunTimeout)
	t.Run("before the first byte", uploadRefusedBeforeTheFirstByte)
}

// uploadPastRunTimeout: RunTimeout counts while the work holds its place, as while a target blocks;
// the next Write fails with a deadline.
func uploadPastRunTimeout(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	st := &stallWriter{}
	up := schedstream.NewUpload(context.Background(), s,
		linksched.Request{Group: group, Key: "node", RunTimeout: 200 * time.Millisecond}, st)
	defer up.Close()
	var err error
	for i := 0; i < 5 && err == nil; i++ {
		_, err = up.Write(make([]byte, 1024))
	}
	if !errors.Is(err, context.DeadlineExceeded) || saysNotSent(err) != "" || st.n.Load() == 0 {
		t.Fatalf("after %d bytes, the end of RunTimeout gave %v, want a deadline and no error of not sent",
			st.n.Load(), err)
	}
}

// uploadRefusedBeforeTheFirstByte: a wait longer than MaxWait and a closed scheduler give the bare
// errors, and nothing arrives.
func uploadRefusedBeforeTheFirstByte(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	g, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	c := &counter{w: io.Discard}
	r := linksched.Request{Group: group, Key: "node", MaxWait: 50 * time.Millisecond}
	if _, err = schedstream.NewUpload(context.Background(), s, r, c).
		Write([]byte("x")); !errors.Is(
		err,
		linksched.ErrLinkWait,
	) {
		t.Fatalf("a wait longer than MaxWait gave %v, want the bare ErrLinkWait", err)
	}
	g.Done(linksched.Usage{})
	_ = s.Close()
	r.MaxWait = 0
	if _, err = schedstream.NewUpload(context.Background(), s, r, c).
		Write([]byte("x")); !errors.Is(
		err,
		linksched.ErrClosed,
	) {
		t.Fatalf("a write to a closed scheduler gave %v, want the bare ErrClosed", err)
	}
	if errors.Is(err, schedstream.ErrOutcomeUnknown) || c.n.Load() != 0 {
		t.Fatalf("before the first byte: %v, %d bytes arrived", err, c.n.Load())
	}
}
