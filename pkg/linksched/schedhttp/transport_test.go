package schedhttp_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedhttp"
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

// client returns a client whose transport runs under s, strict about classes, and its base.
func client(t *testing.T, s *linksched.Scheduler, opts *schedhttp.Options) (*http.Client, *http.Transport) {
	t.Helper()
	o := *opts
	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	if o.Default.Group == "" {
		o.Default.Group, o.Default.Key = group, "api"
	}
	return &http.Client{Transport: schedhttp.New(s, base, o)}, base
}

func with(ctx context.Context, c linksched.Class) context.Context {
	return linksched.WithRequest(ctx, linksched.Request{Class: c, Group: group, Key: "api"})
}

func get(
	t *testing.T,
	cl *http.Client,
	ctx context.Context, //nolint:revive // the test first, as in every helper
	u string,
) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// free says whether an Interactive request gets a place of the group within d.
func free(s *linksched.Scheduler, d time.Duration) bool {
	g, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassInteractive, Group: group, Key: "probe", MaxWait: d,
	})
	if err != nil {
		return false
	}
	g.Done(linksched.Usage{})
	return true
}

func running(s *linksched.Scheduler) int {
	n := 0
	for _, g := range s.Snapshot().Groups {
		for _, v := range g.Running {
			n += v
		}
	}
	return n
}

func sized(n int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(n))
		_, _ = w.Write(make([]byte, n))
	}
}

// closeCount is a request body that counts its Close.
type closeCount struct {
	io.Reader

	n atomic.Int32
}

func (c *closeCount) Close() error { c.n.Add(1); return nil }

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBodyDroppedWithoutCloseEndsItsGrantWhenCollected(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	srv := httptest.NewServer(sized(64))
	defer srv.Close()
	var told atomic.Int32
	cl, _ := client(t, s, &schedhttp.Options{Strict: true, BodyNotClosed: func(linksched.Request) { told.Add(1) }})
	func() {
		resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
		runtime.GC()
		if free(s, 50*time.Millisecond) {
			t.Error("the place was free while the body was still reachable")
		}
		runtime.KeepAlive(resp) // dropped from here on: neither read nor closed
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !free(s, 10*time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the place of a collected body was never freed")
		}
		runtime.GC()
	}
	for told.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if n := told.Load(); n != 1 {
		t.Fatalf("BodyNotClosed was called %d times, want 1", n)
	}
}

func TestBodyClosedEarlyFreesThePlace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	srv := httptest.NewServer(sized(1 << 20))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
	if _, err := io.ReadFull(resp.Body, make([]byte, 10)); err != nil {
		t.Fatal(err)
	}
	if free(s, 20*time.Millisecond) {
		t.Fatal("the place was free while the body was open")
	}
	_ = resp.Body.Close()
	_ = resp.Body.Close() // twice: no second Done
	if !free(s, time.Second) {
		t.Fatal("closing the body did not free the place")
	}
	if n := running(s); n != 0 {
		t.Fatalf("%d pieces still run", n)
	}
}

func TestErrorBeforeHeadersEndsTheGrantAndClosesTheBody(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	boom := errors.New("refused")
	base := rtFunc(func(r *http.Request) (*http.Response, error) {
		_ = r.Body.Close() // as a transport does
		return nil, boom
	})
	rt := schedhttp.New(s, base, schedhttp.Options{Strict: true, Default: linksched.Request{Group: group}})
	body := &closeCount{Reader: strings.NewReader("x")}
	req, _ := http.NewRequestWithContext(
		with(context.Background(), linksched.ClassView),
		http.MethodPost,
		"http://x/",
		body,
	)
	if _, err := rt.RoundTrip(req); !errors.Is(err, boom) {
		t.Fatalf("error %v, want the transport's", err)
	}
	if body.n.Load() != 1 {
		t.Fatalf("the body was closed %d times", body.n.Load())
	}
	if !free(s, time.Second) {
		t.Fatal("the place was not freed")
	}
}

func TestWaitThatFailsClosesTheBodyAndIsNoTimeoutOfTheTarget(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	hold, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Done(linksched.Usage{})
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	body := &closeCount{Reader: strings.NewReader("x")}
	ctx := linksched.WithRequest(context.Background(), linksched.Request{
		Class: linksched.ClassView, Group: group, MaxWait: 20 * time.Millisecond,
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:1/", body)
	_, err = cl.Do(req)
	if !errors.Is(err, linksched.ErrLinkWait) {
		t.Fatalf("error %v, want ErrLinkWait", err)
	}
	var ue *url.Error
	if !errors.As(err, &ue) || ue.Timeout() {
		t.Fatalf("a wait for the link looks like a timeout of the target: %v", err)
	}
	if body.n.Load() == 0 {
		t.Fatal("the request body was not closed")
	}
}

func TestCancelWhileQueuedReturnsTheErrorOfTheContext(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	hold, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Done(linksched.Usage{})
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	ctx, cancel := context.WithCancel(with(context.Background(), linksched.ClassView))
	time.AfterFunc(50*time.Millisecond, cancel)
	body := &closeCount{Reader: strings.NewReader("x")}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:1/", body)
	_, err = cl.Do(req)
	if !errors.Is(err, context.Canceled) || errors.Is(err, linksched.ErrLinkWait) {
		t.Fatalf("error %v, want context.Canceled only", err)
	}
	if body.n.Load() == 0 {
		t.Fatal("the request body was not closed")
	}
}

func TestCancelDuringTheBodyFreesThePlaceAtOnce(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(make([]byte, 1024))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	ctx, cancel := context.WithCancel(with(context.Background(), linksched.ClassView))
	resp := get(t, cl, ctx, srv.URL)
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 1024)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if !free(s, time.Second) {
		t.Fatal("a cancel during the body did not free the place")
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the body went on after the cancel")
	}
}

func TestRedirectTakesOnePlacePerHop(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	var got sync.Map
	mux := http.NewServeMux()
	mux.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.Store("/a", string(b))
		http.Redirect(w, r, "/b", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/b", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got.Store("/b", string(b))
		_, _ = io.WriteString(w, "done")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	ctx, cancel := context.WithTimeout(with(context.Background(), linksched.ClassInteractive), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/a", bytes.NewReader([]byte("payload")))
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(b) != "done" {
		t.Fatalf("body %q", b)
	}
	for _, p := range []string{"/a", "/b"} {
		if v, _ := got.Load(p); v != "payload" {
			t.Fatalf("%s got body %q", p, v)
		}
	}
	if resp.Request.URL.Path != "/b" {
		t.Fatalf("the response names %s", resp.Request.URL)
	}
	if !free(s, time.Second) {
		t.Fatal("a hop kept its place")
	}
}

// closeSecondOfFirst answers requests on the connections of ln, and closes the first connection
// without an answer when its second request arrives.
func closeSecondOfFirst(ln net.Listener, conns *atomic.Int32) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		first := conns.Add(1) == 1
		go func() {
			defer c.Close()
			br := bufio.NewReader(c)
			for i := 0; ; i++ {
				if _, rerr := http.ReadRequest(br); rerr != nil {
					return
				}
				if first && i == 1 {
					return // closes the kept connection without an answer
				}
				_, _ = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok")
			}
		}()
	}
}

// TestRetryOfTheTransportStaysInOneGrant: the server closes a kept connection when the second
// request arrives; the transport sends it again on a new connection, inside one RoundTrip.
func TestRetryOfTheTransportStaysInOneGrant(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var conns atomic.Int32
	go closeSecondOfFirst(ln, &conns)
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	for range 2 {
		resp := get(t, cl, with(context.Background(), linksched.ClassView), "http://"+ln.Addr().String()+"/")
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != "ok" {
			t.Fatalf("body %q", b)
		}
	}
	if n := conns.Load(); n != 2 {
		t.Fatalf("%d connections: the transport did not retry on a new one", n)
	}
	if !free(s, time.Second) {
		t.Fatal("the retry left a place taken")
	}
}

func TestKeptConnectionsAreReused(t *testing.T) {
	t.Parallel()
	s := newSched(t, 4, nil)
	var conns atomic.Int32
	srv := httptest.NewUnstartedServer(sized(100))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	for range 20 {
		resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if n := conns.Load(); n != 1 {
		t.Fatalf("%d connections for 20 requests in a row, want 1", n)
	}
}

func TestCallsNestedInAnActionDoNotWait(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	srv := httptest.NewServer(sized(10))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	action, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer action.Done(linksched.Usage{})
	ctx, cancel := context.WithTimeout(with(action.Context(), linksched.ClassInteractive), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			resp := get(t, cl, ctx, srv.URL)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		})
	}
	wg.Wait()
	// The nested bodies are closed: the place is still the action's.
	if free(s, 20*time.Millisecond) {
		t.Fatal("nested work gave back the place of its action")
	}
}

func TestJoinedReadsMakeOneRequest(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	var hits atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		<-release
		_, _ = io.WriteString(w, "state")
	}))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	read := func() (string, error) {
		r := linksched.Request{Class: linksched.ClassView, Group: group, Key: "api"}
		return linksched.Do(context.Background(), s, r, "GET /state", func(ctx context.Context) (string, error) {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			resp, err := cl.Do(req)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			b, err := io.ReadAll(resp.Body)
			return string(b), err
		})
	}
	var wg sync.WaitGroup
	res := make([]string, 2)
	wg.Go(func() { res[0], _ = read() })
	<-started
	wg.Go(func() { res[1], _ = read() })
	time.Sleep(50 * time.Millisecond) // the second caller joins the running read
	close(release)
	wg.Wait()
	if hits.Load() != 1 || res[0] != "state" || res[1] != "state" {
		t.Fatalf("%d requests, results %q", hits.Load(), res)
	}
}

func TestMissingClassIsAnErrorWhenStrictAndBackgroundElse(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	srv := httptest.NewServer(sized(10))
	defer srv.Close()
	strict, _ := client(t, s, &schedhttp.Options{Strict: true})
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if _, err := strict.Do(req); !errors.Is(err, linksched.ErrInvalidRequest) {
		t.Fatalf("error %v, want ErrInvalidRequest", err)
	}
	lax, _ := client(t, s, &schedhttp.Options{})
	resp := get(t, lax, context.Background(), srv.URL)
	defer resp.Body.Close()
	snap := s.Snapshot()
	if len(snap.Groups) != 1 || snap.Groups[0].Running[linksched.ClassBackground] != 1 {
		t.Fatalf("a request without class does not run as Background: %+v", snap.Groups)
	}
}

func TestUpgradeAndLongStreamHoldNoPlace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/ws", func(w http.ResponseWriter, _ *http.Request) {
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: echo\r\nConnection: Upgrade\r\n\r\n")
		_ = brw.Flush()
		_, _ = io.Copy(c, brw)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "event\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	req, _ := http.NewRequestWithContext(
		with(context.Background(), linksched.ClassInteractive),
		http.MethodGet,
		srv.URL+"/ws",
		nil,
	)
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "echo")
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	rw, ok := resp.Body.(io.ReadWriteCloser)
	if resp.StatusCode != http.StatusSwitchingProtocols || !ok {
		t.Fatalf("status %d, writable body %v", resp.StatusCode, ok)
	}
	defer rw.Close()
	if _, err = rw.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	if b := make([]byte, 2); !okRead(rw, b) || string(b) != "hi" {
		t.Fatal("the upgraded stream does not echo")
	}
	if !free(s, time.Second) {
		t.Fatal("an upgraded stream holds a place")
	}
	ctx, cancel := context.WithCancel(schedhttp.WithLongStream(with(context.Background(), linksched.ClassView)))
	defer cancel()
	ev := get(t, cl, ctx, srv.URL+"/events")
	defer ev.Body.Close()
	if !free(s, time.Second) {
		t.Fatal("a long stream holds a place")
	}
}

func okRead(r io.Reader, b []byte) bool { _, err := io.ReadFull(r, b); return err == nil }

// A long stream outlives the end of its grant and its RunTimeout: they end with the headers.
func TestLongStreamIsNotCutByItsGrant(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for {
			if _, err := io.WriteString(w, "e"); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}))
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	ctx, cancel := context.WithCancel(schedhttp.WithLongStream(linksched.WithRequest(context.Background(),
		linksched.Request{Class: linksched.ClassView, Group: group, RunTimeout: 50 * time.Millisecond})))
	defer cancel()
	resp := get(t, cl, ctx, srv.URL)
	defer resp.Body.Close()
	time.Sleep(200 * time.Millisecond) // past the RunTimeout
	if !okRead(resp.Body, make([]byte, 5)) {
		t.Fatal("the long stream was cut with its grant")
	}
	if !free(s, time.Second) {
		t.Fatal("the long stream holds a place")
	}
}

func TestMissingClassIsToldOnce(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	srv := httptest.NewServer(sized(10))
	defer srv.Close()
	var told atomic.Int32
	cl, _ := client(t, s, &schedhttp.Options{NoClass: func() { told.Add(1) }})
	for range 3 {
		resp := get(t, cl, context.Background(), srv.URL)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if n := told.Load(); n != 1 {
		t.Fatalf("NoClass was called %d times, want 1", n)
	}
}

// TestFastLinkAddsNoRoundTripAndFewAllocations compares the wrapped transport with the plain one on
// a local server: the same connections, and a bounded number of allocations per request.
//
//nolint:paralleltest // AllocsPerRun counts the allocations of the whole process.
func TestFastLinkAddsNoRoundTripAndFewAllocations(t *testing.T) {
	s := newSched(t, 8, nil)
	var conns, reqs atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reqs.Add(1)
		_, _ = io.WriteString(w, "ok")
	}))
	srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	defer srv.Close()
	plainBase := &http.Transport{}
	defer plainBase.CloseIdleConnections()
	plain := &http.Client{Transport: plainBase}
	wrapped, _ := client(t, s, &schedhttp.Options{Strict: true})
	ctx := with(context.Background(), linksched.ClassView)
	one := func(cl *http.Client) func() {
		return func() {
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
			resp, err := cl.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	one(plain)()
	one(wrapped)()
	base := testing.AllocsPerRun(200, one(plain))
	wrap := testing.AllocsPerRun(200, one(wrapped))
	t.Logf("allocations per request: plain %.0f, wrapped %.0f", base, wrap)
	if wrap-base > 40 {
		t.Fatalf("the wrapper adds %.0f allocations per request", wrap-base)
	}
	// AllocsPerRun runs its function once more to warm up: 2 + 2 × 201 requests.
	if c, r := conns.Load(), reqs.Load(); c != 2 || r != 404 {
		t.Fatalf("%d connections and %d requests, want 2 and 404", c, r)
	}
}
