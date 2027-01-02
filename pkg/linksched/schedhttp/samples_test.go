package schedhttp_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedhttp"
)

// slowSource gives its bytes at a rate, as a disk or a pipe that is slower than the link.
type slowSource struct {
	left  int
	rate  int // bytes per second
	start time.Time
	sent  int
}

func (s *slowSource) Read(p []byte) (int, error) {
	if s.left == 0 {
		return 0, io.EOF
	}
	if s.start.IsZero() {
		s.start = time.Now()
	}
	n := min(len(p), s.left, max(s.rate/20, 1)) // a piece of 50 ms
	time.Sleep(time.Until(s.start.Add(time.Duration(float64(s.sent) / float64(s.rate) * float64(time.Second)))))
	s.left -= n
	s.sent += n
	return n, nil
}

// slowReader reads in small pieces with a pause, as a caller that works on each piece.
func slowRead(r io.Reader, piece int, pause time.Duration) (int64, error) {
	var n int64
	b := make([]byte, piece)
	for {
		k, err := r.Read(b)
		n += int64(k)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		time.Sleep(pause)
	}
}

func notConstrained(t *testing.T, s *linksched.Scheduler) {
	t.Helper()
	if st := s.State(group); st.Link == linksched.StateConstrained {
		t.Fatalf("the group went Constrained on a local link: %+v", st)
	}
}

func TestSlowReaderOfABulkBodyIsNoSlowLink(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	srv := lanServer(t, sized(256<<10))
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	resp := get(t, cl, with(context.Background(), linksched.ClassBulk), srv.URL)
	defer resp.Body.Close()
	n, err := slowRead(resp.Body, 4<<10, 10*time.Millisecond)
	if err != nil || n != 256<<10 {
		t.Fatalf("read %d bytes, %v", n, err)
	}
	if !free(s, time.Second) {
		t.Fatal("the end of the body did not free the place")
	}
	notConstrained(t, s)
}

func TestSlowSourceOfAnUploadIsNoSlowLink(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, nil)
	got := make(chan int64, 1)
	srv := lanServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		got <- n
		_, _ = io.WriteString(w, strconv.FormatInt(n, 10))
	}))
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	const size = 160 << 10
	req, _ := http.NewRequestWithContext(with(context.Background(), linksched.ClassBulk), http.MethodPost, srv.URL,
		io.NopCloser(&slowSource{left: size, rate: 64 << 10}))
	req.ContentLength = size
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if n := <-got; n != size {
		t.Fatalf("the server got %d bytes", n)
	}
	notConstrained(t, s)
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
		ln, lerr := net.Listen("tcp", net.JoinHostPort(ip.IP.String(), "0"))
		if lerr == nil {
			return ln
		}
	}
	t.Skip("no address that is not loopback")
	return nil
}

// lanServer starts a test server on an address that is not loopback: its samples count.
func lanServer(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Listener = lanListener(t)
	srv.Start()
	t.Cleanup(srv.Close)
	return srv
}

// dying answers with the start of a body and breaks the connection.
func dying(w http.ResponseWriter, _ *http.Request) {
	c, brw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	_, _ = brw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100000\r\n\r\n0123456789")
	_ = brw.Flush()
	_ = c.Close()
}

// readBroken reads a body that breaks; it may run on another goroutine than the test.
func readBroken(t *testing.T, cl *http.Client, u string) {
	t.Helper()
	req, err := http.NewRequestWithContext(with(context.Background(), linksched.ClassView), http.MethodGet, u, nil)
	if err != nil {
		t.Error(err)
		return
	}
	resp, err := cl.Do(req)
	if err != nil {
		t.Error(err)
		return
	}
	_, err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("error %v, want an unexpected end", err)
	}
}

func TestConnectionThatDiesIsALostConnection(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(dying))
	srv.Listener = lanListener(t)
	srv.Start()
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	readBroken(t, cl, srv.URL)
	if st := s.State(group); st.Link != linksched.StateConstrained {
		t.Fatalf("a broken connection was not reported: %+v", st)
	}
	if !free(s, time.Second) {
		t.Fatal("the broken body kept its place")
	}
}

// A loopback connection (a local proxy, an ssh -L forward) gives no sample at all: no connect, no
// round trip of its socket, no first byte and no lost connection.
func TestLoopbackGivesNoSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2, &linksched.Tuning{BadInRow: 1})
	mux := http.NewServeMux()
	mux.HandleFunc("/die", dying)
	mux.HandleFunc("/ok", sized(100<<10))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cl, _ := client(t, s, &schedhttp.Options{Strict: true})
	readBroken(t, cl, srv.URL+"/die")
	resp := get(t, cl, with(context.Background(), linksched.ClassView), srv.URL+"/ok")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if st := s.State(group); st.Link != linksched.StateUnknown {
		t.Fatalf("a loopback connection gave a sample: %+v", st)
	}
}

// Many requests broken by one event are one lost connection: the gate lets one per group and
// round trip through. With three bad samples needed to go in from Normal, twenty broken requests
// at once leave the group Normal.
func TestOneEventThatBreaksManyRequestsIsOneSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 32, &linksched.Tuning{BadInRow: 3})
	s.Observe(group, linksched.Sample{Kind: linksched.SampleRoundTrip, Time: time.Millisecond})
	if st := s.State(group); st.Link != linksched.StateNormal {
		t.Fatalf("state %+v", st)
	}
	const n = 20
	var arrived atomic.Int32
	all := make(chan struct{})
	// Every request waits until all arrived; then all connections break at once, with no byte of
	// the body, so that no round trip of a socket comes between the losses.
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if arrived.Add(1) == n {
			close(all)
		}
		<-all
		c, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = brw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100000\r\n\r\n")
		_ = brw.Flush()
		_ = c.Close()
	}))
	srv.Listener = lanListener(t)
	srv.Start()
	defer srv.Close()
	cl, base := client(t, s, &schedhttp.Options{Strict: true})
	base.MaxIdleConnsPerHost = n
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() { readBroken(t, cl, srv.URL) })
	}
	wg.Wait()
	if st := s.State(group); st.Link != linksched.StateNormal {
		t.Fatalf("one event gave more than one lost sample: %+v", st)
	}
}
