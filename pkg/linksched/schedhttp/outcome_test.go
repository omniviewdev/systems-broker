package schedhttp_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedhttp"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

// saysNotSent names the error that an adapter reads as "nothing was sent" that err matches, or "".
func saysNotSent(err error) string {
	for _, e := range []error{linksched.ErrClosed, linksched.ErrLinkWait, linksched.ErrInvalidRequest, linksched.ErrDone} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// outcomeServer counts the requests that it saw and those whose body came whole; first is closed
// at the first byte of the first body.
type outcomeServer struct {
	*httptest.Server

	seen, complete atomic.Int32
	first          chan struct{}
	once           sync.Once
	onRedirect     func() // runs in the handler of /redirect, before its answer
}

// newOutcomeServer starts a server over HTTP/1.1 or, with h2, over HTTP/2 with TLS, and a client
// whose transport runs under s.
func newOutcomeServer(t *testing.T, s *linksched.Scheduler, h2 bool) (*outcomeServer, *http.Client) {
	t.Helper()
	o := &outcomeServer{first: make(chan struct{})}
	o.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			if o.onRedirect != nil {
				o.onRedirect()
			}
			http.Redirect(w, r, "/", http.StatusTemporaryRedirect)
			return
		}
		o.seen.Add(1)
		var b [1]byte
		if _, err := io.ReadFull(r.Body, b[:]); err == nil {
			o.once.Do(func() { close(o.first) })
		}
		if r.URL.Path == "/stall" { // the request holds its place while the server reads nothing
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
		if _, err := io.Copy(io.Discard, r.Body); err == nil {
			o.complete.Add(1)
		}
	}))
	base := &http.Transport{}
	if h2 {
		o.EnableHTTP2 = true
		o.StartTLS()
		base = o.Client().Transport.(*http.Transport).Clone()
	} else {
		o.Start()
	}
	t.Cleanup(o.Close)
	t.Cleanup(base.CloseIdleConnections)
	rt := schedhttp.New(s, base, schedhttp.Options{Default: linksched.Request{Group: group, Key: "api"}, Strict: true})
	return o, &http.Client{Transport: rt}
}

// post sends a body of size bytes to path under r, with ctx.
func (o *outcomeServer) post(ctx context.Context, cl *http.Client, r *linksched.Request, path string, size int) error {
	q := *r
	q.Group, q.Key = group, "api"
	req, err := http.NewRequestWithContext(linksched.WithRequest(ctx, q), http.MethodPost, o.URL+path,
		bytes.NewReader(make([]byte, size)))
	if err != nil {
		return err
	}
	resp, err := cl.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return err
}

// paceBulk limits Bulk by a budget, so that the chunks of a body wait for their pace.
func paceBulk(s *linksched.Scheduler, paused bool) {
	s.SetBudget(group, linksched.Budget{
		Until: time.Now().Add(time.Minute),
		//nolint:exhaustive // a budget names only the classes that it limits
		PerClass: map[linksched.Class]linksched.Limit{linksched.ClassBulk: {BytesPerSecond: 64 << 10, Paused: paused}},
	})
}

// outcomeWay is a way in which the scheduler ends a request; want is the bare error that it must
// give before the first byte.
type outcomeWay struct {
	name string
	want error
	run  func(*linksched.Scheduler, *outcomeServer, *http.Client) error
}

const outcomeSize = 1 << 20

// bulkReq returns a Bulk request with a MaxWait and a RunTimeout.
func bulkReq(maxWait, runTimeout time.Duration) *linksched.Request {
	return &linksched.Request{Class: linksched.ClassBulk, MaxWait: maxWait, RunTimeout: runTimeout}
}

// waysAfterTheFirstByte are the ways in which the scheduler ends a request after its headers went.
func waysAfterTheFirstByte() []outcomeWay {
	return []outcomeWay{
		{
			name: "the scheduler closed in the body",
			run: func(s *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
				paceBulk(s, false)
				go func() { <-o.first; _ = s.Close() }()
				return o.post(context.Background(), cl, bulkReq(0, 0), "/", outcomeSize)
			},
		},
		{
			name: "a paused budget and an ended context",
			run: func(s *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
				paceBulk(s, false)
				ctx, cancel := context.WithCancel(context.Background())
				go func() {
					<-o.first
					paceBulk(s, true)
					time.Sleep(50 * time.Millisecond)
					cancel()
				}()
				return o.post(ctx, cl, bulkReq(0, 0), "/", outcomeSize)
			},
		},
		{name: "RunTimeout in the body", run: func(_ *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
			// RunTimeout counts while the work holds its place: a server that stalls holds it.
			return o.post(context.Background(), cl, bulkReq(0, 300*time.Millisecond), "/stall", outcomeSize)
		}},
		{name: "ErrLinkWait in a redirect after the request went", run: redirectAfterTheRequest},
	}
}

// redirectAfterTheRequest posts to /redirect, whose handler queues an action that takes the only
// place when the POST ends; the redirect after it waits longer than its MaxWait. The POST has no
// body (its headers went): a body chunk would give its place to the queued action, which the test
// frees only after the POST, and both would wait for each other.
func redirectAfterTheRequest(s *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
	taken := make(chan *linksched.Grant, 1)
	o.onRedirect = func() {
		o.seen.Add(1)
		go func() {
			g, err := s.Acquire(
				context.Background(),
				linksched.Request{Class: linksched.ClassInteractive, Group: group},
			)
			if err == nil {
				taken <- g
			}
		}()
		for waiting(s) == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	defer func() {
		select {
		case g := <-taken:
			g.Done(linksched.Usage{})
		case <-time.After(5 * time.Second):
		}
	}()
	return o.post(context.Background(), cl, bulkReq(100*time.Millisecond, 0), "/redirect", 0)
}

// waysBeforeTheFirstByte are the ways in which the scheduler refuses a request before it went.
func waysBeforeTheFirstByte() []outcomeWay {
	return []outcomeWay{
		{
			name: "a closed scheduler",
			want: linksched.ErrClosed,
			run: func(s *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
				_ = s.Close()
				return o.post(context.Background(), cl, bulkReq(0, 0), "/", outcomeSize)
			},
		},
		{
			name: "a wait longer than MaxWait",
			want: linksched.ErrLinkWait,
			run: func(s *linksched.Scheduler, o *outcomeServer, cl *http.Client) error {
				g, err := s.Acquire(
					context.Background(),
					linksched.Request{Class: linksched.ClassInteractive, Group: group},
				)
				if err != nil {
					return err
				}
				defer g.Done(linksched.Usage{})
				return o.post(context.Background(), cl, bulkReq(50*time.Millisecond, 0), "/", outcomeSize)
			},
		},
	}
}

// outcomeSched returns a scheduler of one place.
func outcomeSched(t *testing.T) *linksched.Scheduler {
	t.Helper()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return 1 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// Each way in which the scheduler ends a request after its first byte gives an error that no
// adapter reads as "not sent", over HTTP/1.1 and HTTP/2: the server saw the request, and a write
// must not be repeated as if it had not. Request headers count as sent. Before the first byte,
// the errors stay bare.
func TestAnErrorAfterTheFirstByteIsNoErrorOfNotSent(t *testing.T) {
	t.Parallel()
	for _, h2 := range []bool{false, true} {
		proto := map[bool]string{false: "HTTP/1.1", true: "HTTP/2"}[h2]
		for _, w := range waysAfterTheFirstByte() {
			t.Run(proto+"/"+w.name, func(t *testing.T) { t.Parallel(); endsAfterTheFirstByte(t, h2, w) })
		}
		for _, w := range waysBeforeTheFirstByte() {
			t.Run(proto+"/before the first byte: "+w.name, func(t *testing.T) { t.Parallel(); refusedBefore(t, h2, w) })
		}
	}
}

// endsAfterTheFirstByte: the server saw the request, not whole, and the error is no "not sent".
func endsAfterTheFirstByte(t *testing.T, h2 bool, w outcomeWay) {
	t.Helper()
	s := outcomeSched(t)
	o, cl := newOutcomeServer(t, s, h2)
	err := w.run(s, o, cl)
	if err == nil {
		t.Fatal("the request went through")
	}
	if o.seen.Load() != 1 || o.complete.Load() != 0 {
		t.Fatalf("the server saw %d requests, %d whole; want 1 seen, 0 whole", o.seen.Load(), o.complete.Load())
	}
	if e := saysNotSent(err); e != "" {
		t.Fatalf("an error after the first byte matches %q, which an adapter reads as not sent: %v", e, err)
	}
}

// refusedBefore: the server saw nothing, and the error is the bare one of the scheduler.
func refusedBefore(t *testing.T, h2 bool, w outcomeWay) {
	t.Helper()
	s := outcomeSched(t)
	o, cl := newOutcomeServer(t, s, h2)
	err := w.run(s, o, cl)
	if !errors.Is(err, w.want) || errors.Is(err, schedstream.ErrOutcomeUnknown) {
		t.Fatalf("error %v, want the bare %v: nothing was sent", err, w.want)
	}
	if o.seen.Load() != 0 {
		t.Fatalf("the server saw %d requests", o.seen.Load())
	}
}

// waiting counts the work that waits in the test's group.
func waiting(s *linksched.Scheduler) int {
	n := 0
	for _, g := range s.Snapshot().Groups {
		if g.Group == group {
			for _, c := range g.Waiting {
				n += c
			}
		}
	}
	return n
}

// closedAfterGotConn is a transport whose connection, given out, is closed under the request, as
// the transport of net/http reports it after a reset: "use of closed network connection".
type closedAfterGotConn struct{}

func (closedAfterGotConn) RoundTrip(req *http.Request) (*http.Response, error) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	if tr := httptrace.ContextClientTrace(req.Context()); tr != nil && tr.GotConn != nil {
		tr.GotConn(httptrace.GotConnInfo{Conn: a})
	}
	return nil, fmt.Errorf("write tcp: %w", net.ErrClosed)
}

func TestAConnectionClosedUnderARequestIsALostConnection(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	rt := schedhttp.New(
		s,
		closedAfterGotConn{},
		schedhttp.Options{Default: linksched.Request{Group: group}, Strict: true},
	)
	req, _ := http.NewRequestWithContext(
		with(context.Background(), linksched.ClassView),
		http.MethodGet,
		"http://x/",
		nil,
	)
	if _, err := rt.RoundTrip(req); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("error %v", err)
	}
	if st := s.State(group); st.Link != linksched.StateConstrained {
		t.Fatalf("a connection closed under the request was no lost connection: %+v", st)
	}
	// The caller's own cancel is no loss.
	s2 := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	rt2 := schedhttp.New(
		s2,
		closedAfterGotConn{},
		schedhttp.Options{Default: linksched.Request{Group: group}, Strict: true},
	)
	ctx, cancel := context.WithCancel(with(context.Background(), linksched.ClassView))
	cancel()
	req2, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://x/", nil)
	_, _ = rt2.RoundTrip(req2)
	if st := s2.State(group); st.Link == linksched.StateConstrained {
		t.Fatalf("a request that its caller ended gave a lost connection: %+v", st)
	}
}
