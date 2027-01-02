package schedhttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

// Options configure a [Transport].
type Options struct {
	// Default fills what the request's context does not carry: the group, the key and the class.
	// A zero Default.Class is Background.
	Default linksched.Request
	// Strict refuses a request whose context carries no class, with an error that matches
	// [linksched.ErrInvalidRequest]. Tests of an adapter set it, so that a call that the adapter's
	// table misses fails; production leaves it off and such a call runs as Default.
	Strict bool
	// BodyNotClosed, if set, is called once for each response body that was collected without
	// being read to its end or closed; the place was held until then. It must not block.
	BodyNotClosed func(linksched.Request)
	// IdleBody is how long a response body may lie unread while other work of its group waits
	// before it gives its place back: zero is 30 seconds. See the package doc.
	IdleBody time.Duration
	// BodyIdle, if set, is called once for each body that gave its place back because it lay
	// unread while other work waited. It must not block.
	BodyIdle func(linksched.Request)
	// NoClass, if set, is called once per transport, at the first request whose context carries
	// no class and that runs as Default without Strict: the adapter's table misses a call, and it
	// runs lowered. It must not block.
	NoClass func()
}

// Transport is an [http.RoundTripper] that runs each request under a grant of a scheduler. It
// changes no header, retry, redirect, HTTP/2 setting or reuse of connections of the transport
// that it wraps. It is safe for concurrent use.
type Transport struct {
	s     *linksched.Scheduler
	base  http.RoundTripper
	tr    *http.Transport // base when it is one: its Proxy says whether a connection is the first hop only
	o     Options
	epoch time.Time    // the origin of the times of the transport's traces, with a monotonic reading
	last  atomic.Int64 // when a first-byte sample was last reported, in ns since epoch
	told  sync.Once    // NoClass
}

// sampleEvery is how often a transport reports a time to first byte at most.
const sampleEvery = 250 * time.Millisecond

// New returns a transport that runs the requests of base under grants of s.
func New(
	s *linksched.Scheduler,
	base http.RoundTripper,
	o Options, //nolint:gocritic // options by value, as a literal
) *Transport {
	t := &Transport{s: s, base: base, o: o, epoch: time.Now()}
	t.tr, _ = base.(*http.Transport)
	return t
}

type longKey struct{}

// WithLongStream marks a request whose answer is a stream that stays open, as a terminal or an
// event stream. Its grant ends with the headers: it holds no place while it stays open, and its
// bytes are not counted. The request runs under the caller's context, not under the grant's, so
// the end of the grant and its RunTimeout do not cut the stream. A 101 Switching Protocols answer
// ends its grant the same way without the mark.
func WithLongStream(ctx context.Context) context.Context {
	return context.WithValue(ctx, longKey{}, true)
}

// RoundTrip waits for a place, then runs the request. The place is held until the response body
// is read to its end, fails or is closed. It closes the request body on every error.
func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx := req.Context()
	r, err := t.request(ctx)
	if err == nil {
		var st *schedstream.Stream
		if st, err = schedstream.Start(ctx, t.s, r); err == nil {
			return t.roundTrip(ctx, req, st, r)
		}
	}
	closeBody(req)
	if req.Response != nil {
		// A redirect: the request before it went, so its refusal is no "not sent".
		err = schedstream.Started(err)
	}
	return nil, err
}

// roundTrip sends req under st.
func (t *Transport) roundTrip(
	ctx context.Context, req *http.Request, st *schedstream.Stream,
	r linksched.Request, //nolint:gocritic // the request is the core's value type
) (*http.Response, error) {
	tc := &tracer{t: t, st: st, req: req, group: r.Group}
	long := ctx.Value(longKey{}) != nil
	run := st.Context()
	if long {
		run = ctx
	}
	out := req.WithContext(httptrace.WithClientTrace(run, tc.hooks()))
	if req.Body != nil && req.Body != http.NoBody {
		out.Body = &sendBody{r: st.Outbound(req.Body), c: req.Body}
		if gb := req.GetBody; gb != nil {
			out.GetBody = func() (io.ReadCloser, error) {
				b, gerr := gb()
				if gerr != nil || b == nil || b == http.NoBody {
					return b, gerr
				}
				return &sendBody{r: st.Outbound(b), c: b}, nil
			}
		}
	}
	resp, err := t.base.RoundTrip(out)
	if err != nil {
		if tc.got.Load() && connLost(ctx, err) {
			st.Lost()
		}
		st.Done()
		return nil, err
	}
	resp.Request = req
	st.MarkFirstByte()
	if resp.Body == nil || resp.Body == http.NoBody || resp.StatusCode == http.StatusSwitchingProtocols || long {
		st.Done()
		return resp, nil
	}
	b := &body{rc: resp.Body, r: st.Reader(resp.Body), st: st}
	if r.RunTimeout == 0 { // with a RunTimeout the end of the grant ends the body: the limit bounds it
		b.w = &idler{t: t, st: st, r: r, last: time.Now()}
		b.w.start()
	}
	runtime.AddCleanup(b, collected, &leak{st: st, r: r, report: t.o.BodyNotClosed, w: b.w})
	// A copy: the wrapped transport keeps its own response alive until its body is read or closed,
	// so a body set on it could never be collected.
	cp := *resp
	cp.Body = b
	return &cp, nil
}

// request returns the request of the scheduler for ctx: what ctx carries, filled from Default.
func (t *Transport) request(ctx context.Context) (linksched.Request, error) {
	r, _ := linksched.RequestFrom(ctx)
	d := &t.o.Default
	if r.Group == "" {
		r.Group = d.Group
	}
	if r.Key == "" {
		r.Key = d.Key
	}
	if r.Class == 0 {
		if t.o.Strict {
			return r, fmt.Errorf(
				"%w: schedhttp: the context of the request carries no class",
				linksched.ErrInvalidRequest,
			)
		}
		r.Class = d.Class
		if r.Class == 0 {
			r.Class = linksched.ClassBackground
		}
		if t.o.NoClass != nil {
			t.told.Do(t.o.NoClass)
		}
	}
	return r, nil
}

// sampleDue says whether a socket or first-byte sample may be reported now, and takes the turn.
func (t *Transport) sampleDue() bool {
	now := int64(time.Since(t.epoch))
	last := t.last.Load()
	return now-last >= int64(sampleEvery) && t.last.CompareAndSwap(last, now)
}

// direct says whether the connection of req goes to its host, not to a proxy: the round trip of a
// connection to a proxy is that of the first hop only. A base that is not an [http.Transport]
// counts as direct.
func (t *Transport) direct(req *http.Request) bool {
	if t.tr == nil || t.tr.Proxy == nil {
		return true
	}
	u, err := t.tr.Proxy(req)
	return err == nil && u == nil
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
}

// sendBody is a request body that is counted, and paced for Bulk; Close closes the caller's body.
type sendBody struct {
	r io.Reader
	c io.Closer
}

// connLost says whether err of a request that got a connection is a lost connection. One that the
// transport closed after a reset gives "use of closed network connection": lost too, unless the
// caller ended the request.
func connLost(ctx context.Context, err error) bool {
	return schedstream.Broken(err) || errors.Is(err, net.ErrClosed) && ctx.Err() == nil
}

// Read reads the caller's body; an error of the scheduler while the transport reads it comes after
// the headers went, so the outcome of the request is not known.
func (b *sendBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	return n, schedstream.Started(err)
}
func (b *sendBody) Close() error { return b.c.Close() }

// body is a response body that holds the place until it is read to its end, fails or is closed,
// or until it lies unread while other work of its group waits (see idler).
type body struct {
	rc    io.ReadCloser
	r     io.Reader
	st    *schedstream.Stream
	w     *idler // nil with a RunTimeout
	ended bool   // its grant ended: later reads go to the body of the transport, unpaced and not counted
}

func (b *body) Read(p []byte) (int, error) {
	if b.ended {
		return b.rc.Read(p)
	}
	if b.w.begin() { // it gave its place back while it lay unread
		b.ended = true
		b.w.end()
		return b.rc.Read(p)
	}
	n, err := b.r.Read(p)
	b.w.end()
	if err != nil {
		b.ended = true
		b.w.stop()
		b.st.Done()
	}
	return n, schedstream.Started(err) // the answer came: the request went
}

func (b *body) Close() error {
	b.w.stop()
	err := b.rc.Close()
	b.st.Done()
	return err
}

// defaultIdleBody is the time that a body may lie unread while other work of its group waits;
// idleLook is how often an unread body looks again whether work waits.
const (
	defaultIdleBody = 30 * time.Second
	idleLook        = time.Second
)

// idler gives the place of a body back when the body lay unread for the bound (no Read in
// progress) while other work of its group waits. The body then goes on without a place, as a long
// stream does: a later Read works, unpaced and not counted. It holds no reference to the body, so
// a body that is dropped is still collected and reported. A nil idler does nothing.
type idler struct {
	t  *Transport
	st *schedstream.Stream
	r  linksched.Request

	mu       sync.Mutex
	timer    *time.Timer
	reading  bool
	last     time.Time // the end of the last Read, or the headers
	released bool      // the place was given back
	stopped  bool
}

func (w *idler) bound() time.Duration {
	if d := w.t.o.IdleBody; d > 0 {
		return d
	}
	return defaultIdleBody
}

func (w *idler) start() {
	w.mu.Lock()
	w.timer = time.AfterFunc(w.bound(), w.check)
	w.mu.Unlock()
}

// check runs on the timer: it gives the place back, or looks again later.
func (w *idler) check() {
	w.mu.Lock()
	if w.stopped || w.released {
		w.mu.Unlock()
		return
	}
	if left := w.bound() - time.Since(w.last); w.reading || left > 0 {
		w.timer.Reset(max(left, idleLook))
		w.mu.Unlock()
		return
	}
	if !w.t.waits(w.r.Group) {
		w.timer.Reset(idleLook)
		w.mu.Unlock()
		return
	}
	w.released = true
	w.mu.Unlock()
	if w.st.Done() && w.t.o.BodyIdle != nil {
		w.t.o.BodyIdle(w.r)
	}
}

// begin marks a Read in progress and says whether the place was given back.
func (w *idler) begin() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.reading = true
	return w.released
}

// end marks the end of a Read.
func (w *idler) end() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.reading, w.last = false, time.Now()
	w.mu.Unlock()
}

// stop ends the watch: the body was closed, read to its end or collected.
func (w *idler) stop() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
}

// waits says whether work of group g waits for a place.
func (t *Transport) waits(g linksched.Group) bool {
	for _, gs := range t.s.Snapshot().Groups {
		if gs.Group != g {
			continue
		}
		for _, n := range gs.Waiting {
			if n > 0 {
				return true
			}
		}
	}
	return false
}

// leak is what the cleanup of a body needs; it must not hold the body.
type leak struct {
	st     *schedstream.Stream
	r      linksched.Request
	report func(linksched.Request)
	w      *idler
}

// collected ends the grant of a body that was dropped without being read to its end or closed.
func collected(l *leak) {
	l.w.stop()
	if l.st.Done() && l.report != nil {
		l.report(l.r)
	}
}
