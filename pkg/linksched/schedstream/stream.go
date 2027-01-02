package schedstream

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
)

// Stream is one piece of work of the scheduler that moves bytes: it holds one grant, counts the
// bytes that pass through its readers and writers, and paces them in chunks when the work is Bulk.
// Its methods are safe for concurrent use.
type Stream struct {
	s     *linksched.Scheduler
	g     *linksched.Grant
	group linksched.Group
	ctx   context.Context
	start time.Time
	paced bool

	sent, recv atomic.Int64
	first      atomic.Int64  // from the start to the first byte received, in ns; 0 while none came
	hmu        sync.Mutex    // held and waitAt change together
	held       time.Duration // time spent in Grant.Wait that ended
	waitAt     time.Time     // the start of a Wait in progress; zero while none

	wmu   sync.Mutex // the Waits of a grant must not overlap
	smp   atomic.Pointer[sampler]
	local atomic.Bool // the named connection does not cross the link: no sample at all
	lost  atomic.Bool
	done  atomic.Bool
}

// Start waits for a place for r and returns the stream that holds it. Under a context that holds a
// grant of the same group it returns at once and runs under that grant. The errors are those of
// [linksched.Scheduler.Acquire].
func Start(
	ctx context.Context,
	s *linksched.Scheduler,
	r linksched.Request, //nolint:gocritic // the request is the core's value type, as in Acquire
) (*Stream, error) {
	g, err := s.Acquire(ctx, r)
	if err != nil {
		return nil, err
	}
	return &Stream{
		s: s, g: g, group: r.Group, ctx: g.Context(), start: time.Now(),
		paced: r.Class == linksched.ClassBulk,
	}, nil
}

// Context returns the context of the work: it carries the grant, so that work started under it
// nests, and the RunTimeout of the request.
func (t *Stream) Context() context.Context { return t.ctx }

// Grant returns the grant of the stream, for Raise.
func (t *Stream) Grant() *linksched.Grant { return t.g }

// Reader returns a reader of bytes that come over the link, for example a response body.
func (t *Stream) Reader(r io.Reader) io.Reader { return &reader{t: t, r: r, recv: true} }

// Outbound returns a reader of local bytes that the caller sends over the link, for example
// the standard input of a remote command or a request body.
func (t *Stream) Outbound(r io.Reader) io.Reader { return &reader{t: t, r: r} }

// Writer returns a writer of bytes that go over the link.
func (t *Stream) Writer(w io.Writer) io.Writer { return &writer{t: t, w: w} }

// Inbound returns a writer of bytes that came over the link, for example the output of a remote
// command that the SSH library writes into it.
func (t *Stream) Inbound(w io.Writer) io.Writer { return &writer{t: t, w: w, recv: true} }

// Socket names the TCP connection that carries the bytes of the stream. The stream then reports
// what the operating system measures of it (see the package doc), and bounds its unsent bytes when
// it is Bulk. A connection that does not cross the link (loopback, a Unix socket) gives no sample
// at all, not even a lost connection. A connection that reaches only the first hop of the path (a
// proxy, a jump host) must not be named.
func (t *Stream) Socket(c net.Conn) {
	if !t.name(c) {
		return
	}
	sk := socketOf(c)
	if sk == nil {
		return
	}
	if t.paced {
		_ = sk.bound()
	}
	t.smp.Store(newSampler(sk.info, t.Held()))
}

// name takes c as the connection of the stream and says whether it crosses the link.
func (t *Stream) name(c net.Conn) bool {
	local := linkgate.Local(c.RemoteAddr())
	t.local.Store(local)
	return !local
}

// MarkFirstByte notes that the first byte of the answer came now, for a wrapper that sees it before
// the body, as the headers of an HTTP response.
func (t *Stream) MarkFirstByte() {
	t.first.CompareAndSwap(0, max(int64(time.Since(t.start)), 1))
}

// Held returns the time that the pace held the bytes back, in [linksched.Grant.Wait]: a limit of
// the caller that counts a stalled link leaves it out.
// A Wait in progress counts up to now, so a window that ends inside a wait for the pace reads the
// time that the pace held it.
func (t *Stream) Held() time.Duration {
	t.hmu.Lock()
	defer t.hmu.Unlock()
	h := t.held
	if !t.waitAt.IsZero() {
		h += time.Since(t.waitAt)
	}
	return h
}

// Usage returns what the stream moved until now.
func (t *Stream) Usage() linksched.Usage {
	return linksched.Usage{
		BytesSent:     t.sent.Load(),
		BytesReceived: t.recv.Load(),
		Duration:      time.Since(t.start),
		FirstByte:     time.Duration(t.first.Load()),
	}
}

// Done ends the work and gives its place back; it reports the usage to the scheduler. It returns
// true for the call that ended it, false for every later one.
func (t *Stream) Done() bool {
	if t.done.Swap(true) {
		return false
	}
	if sm := t.smp.Load(); sm != nil {
		sm.flush(t) // a short transfer gives its sample at its end
	}
	t.g.Done(t.Usage())
	return true
}

// Lost reports a lost connection of the group, once per stream. One event that breaks many
// streams is one sample: the group gets at most one per second, or per round trip when that is
// longer. A stream on a local connection reports none.
func (t *Stream) Lost() {
	if t.local.Load() || t.lost.Swap(true) {
		return
	}
	linkgate.Lost(t.s, t.group)
}

// Broken says whether err means that the connection broke: reset, aborted, timed out by the
// operating system, or ended in the middle of a message. The end of a stream, a cancel, a
// deadline of the caller and a connection that the caller closed are not broken.
func Broken(err error) bool {
	switch {
	case err == nil, errors.Is(err, io.EOF), errors.Is(err, context.Canceled),
		errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded),
		errors.Is(err, net.ErrClosed), errors.Is(err, linksched.ErrClosed):
		return false
	}
	for _, e := range [...]error{
		io.ErrUnexpectedEOF, syscall.ECONNRESET, syscall.ECONNABORTED, syscall.EPIPE,
		syscall.ETIMEDOUT, syscall.EHOSTUNREACH, syscall.ENETUNREACH,
	} {
		if errors.Is(err, e) {
			return true
		}
	}
	for _, e := range brokenErrnos() {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// do moves p with op: in chunks with a Wait before each when the stream is paced, all of p when
// all is set (a writer), else one op (a reader). recv says that the bytes came over the link.
func (t *Stream) do(ctx context.Context, p []byte, op func([]byte) (int, error), recv, all bool) (int, error) {
	n := 0
	for {
		q, err := t.chunk(ctx, p[n:])
		if err != nil {
			if t.sent.Load() > 0 || t.recv.Load() > 0 {
				err = Started(err) // bytes went: the outcome is not known
			}
			return n, err
		}
		k, err := op(q)
		n += k
		t.count(int64(k), recv)
		if err != nil {
			if Broken(err) {
				t.Lost()
			}
			return n, err
		}
		if !all || n >= len(p) {
			return n, nil
		}
		if k < len(q) {
			return n, io.ErrShortWrite
		}
	}
}

// chunk returns the part of q that may go now: all of it when the stream is not paced, else at
// most one chunk, after a Wait for it.
func (t *Stream) chunk(ctx context.Context, q []byte) ([]byte, error) {
	if !t.paced || len(q) == 0 {
		return q, nil
	}
	if c := t.g.ChunkSize(); c > 0 && int64(len(q)) > c {
		q = q[:c]
	}
	return q, t.wait(ctx, int64(len(q)))
}

// wait asks the grant for budget for n bytes. A wait that fails ends the stream: its context
// ended, so the grant gave its place back for good, and a transfer that went on would run without
// one (the package doc of linksched: a wrapper stops the transfer when Wait fails). A paced stream
// that has ended moves no more bytes: the error is [linksched.ErrDone].
func (t *Stream) wait(ctx context.Context, n int64) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	st := time.Now()
	t.hmu.Lock()
	t.waitAt = st
	t.hmu.Unlock()
	err := t.g.Wait(ctx, n)
	t.hmu.Lock()
	t.held += time.Since(st)
	t.waitAt = time.Time{}
	t.hmu.Unlock()
	if err != nil {
		t.Done()
	}
	return err
}

func (t *Stream) count(k int64, recv bool) {
	if k <= 0 {
		return
	}
	if recv {
		if t.recv.Add(k) == k {
			t.MarkFirstByte()
		}
	} else {
		t.sent.Add(k)
	}
	if sm := t.smp.Load(); sm != nil {
		sm.note(t, k)
	}
}

type reader struct {
	t    *Stream
	r    io.Reader
	recv bool
}

func (r *reader) Read(p []byte) (int, error) { return r.t.do(r.t.ctx, p, r.r.Read, r.recv, false) }

type writer struct {
	t    *Stream
	w    io.Writer
	recv bool
}

func (w *writer) Write(p []byte) (int, error) { return w.t.do(w.t.ctx, p, w.w.Write, w.recv, true) }
