package reallink_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// profile is one emulated link with the sizes and times of the work on it.
type profile struct {
	name      string
	rtt       time.Duration
	mbit      float64
	buf       int // bytes in flight per connection direction
	places    int
	conns     int // connections the HTTP transport may open to the host
	item      int // bytes of one page read
	poll      int // bytes of one poll
	upload    int // bytes of the upload
	polls     int // pollers
	pollEvery time.Duration
	pages     []time.Duration // start of each page, from the start of the run
	actionAt  time.Duration   // start of the action of a person
	speedUpAt time.Duration   // the link becomes faster then; zero: never
	speedX    float64         // how much faster; zero: ten times
	oneSample bool            // after the speed-up, one transfer sample only: a wrapper that samples once per connection
	stale     bool            // after the speed-up, a connection with an old high round trip reports it, falling
	fastRTT   time.Duration   // the round trip of the link after the speed-up; zero: as before
	naive     bool            // the wrapper reports the throughput of the paced transfer, waits included
	blind     bool            // the wrapper reports no round trip: its pings go over a link of their own
	sample    time.Duration   // period of the round-trip pings and of the delivery-rate sampler
	max       time.Duration   // bound of one run
	source    int             // bytes per second that the source of the upload delivers; zero: at once
	tune      linksched.Tuning
}

// sendBuffer is the socket send buffer of the connections of the harness.
const sendBuffer = 64 << 10

type mode int

const (
	modeNone mode = iota
	modeSched
)

// ---- the server behind the link ----

func startServer() (string, func()) {
	mux := http.NewServeMux()
	mux.HandleFunc("/get", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		_, _ = w.Write(make([]byte, n))
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "%d", n)
	})
	mux.HandleFunc("/watch", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("."))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: time.Minute}
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().String(), func() { _ = srv.Close() }
}

// ---- the HTTP wrapper under test: a minimal schedhttp ----

type schedRT struct {
	s     *linksched.Scheduler
	base  http.RoundTripper
	naive bool
	e     *env
}

type meterBody struct {
	io.ReadCloser

	g     *linksched.Grant
	once  sync.Once
	n     atomic.Int64
	sent  int64
	start time.Time
	lt    *linkTrace
	id    string
}

func (m *meterBody) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	m.n.Add(int64(n))
	if err != nil {
		m.finish()
	}
	return n, err
}

func (m *meterBody) Close() error { err := m.ReadCloser.Close(); m.finish(); return err }

func (m *meterBody) finish() {
	m.once.Do(func() {
		m.g.Done(linksched.Usage{BytesSent: m.sent, BytesReceived: m.n.Load(), Duration: time.Since(m.start)})
		m.lt.logf("done %s %dB", m.id, m.n.Load())
	})
}

// pacedReader asks the grant for budget in chunks before it reads. A naive
// wrapper also reports the throughput of the transfer to the scheduler, with the
// time that it waited for budget counted in: the mistake that the contract warns of.
type pacedReader struct {
	r     io.Reader
	g     *linksched.Grant
	ctx   context.Context
	s     *linksched.Scheduler
	sent  *atomic.Int64
	total *atomic.Int64 // of all uploads, for the trace
	naive bool
	since time.Time
	bytes int64
}

const naiveReport = 16 << 10

func (p *pacedReader) Read(b []byte) (int, error) {
	n := min(int64(len(b)), p.g.ChunkSize())
	if err := p.g.Wait(p.ctx, n); err != nil {
		return 0, err
	}
	k, err := p.r.Read(b[:n])
	p.sent.Add(int64(k))
	p.total.Add(int64(k))
	if p.naive {
		p.report(int64(k))
	}
	return k, err
}

func (p *pacedReader) report(k int64) {
	if p.since.IsZero() {
		p.since = time.Now()
	}
	p.bytes += k
	if p.bytes < naiveReport {
		return
	}
	p.s.Observe("link", linksched.Sample{Kind: linksched.SampleTransfer, Time: time.Since(p.since), Bytes: p.bytes})
	p.since, p.bytes = time.Now(), 0
}

func (t *schedRT) RoundTrip(req *http.Request) (*http.Response, error) {
	r, ok := linksched.RequestFrom(req.Context())
	if !ok {
		r = linksched.Request{Class: linksched.ClassView, Group: "link", Key: "k"}
	}
	g, err := t.s.Acquire(req.Context(), r)
	if err != nil {
		return nil, err
	}
	id := readID(&r)
	t.e.lt.logf("grant %s %v", id, r.Class)
	var sent atomic.Int64
	if r.Class == linksched.ClassBulk && req.Body != nil {
		req = req.Clone(req.Context())
		pr := &pacedReader{
			r: req.Body, g: g, ctx: req.Context(), s: t.s, sent: &sent, total: &t.e.upSent, naive: t.naive,
		}
		req.Body = io.NopCloser(pr)
	}
	start := time.Now()
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		g.Done(linksched.Usage{BytesSent: sent.Load(), Duration: time.Since(start)})
		return nil, err
	}
	t.e.lt.logf("first %s", id)
	resp.Body = &meterBody{ReadCloser: resp.Body, g: g, sent: sent.Load(), start: start, lt: t.e.lt, id: id}
	return resp, nil
}

// ---- one run environment: a link, a client, and with modeSched a scheduler ----

type env struct {
	prof        profile
	mode        mode
	px          *proxy
	base        string
	tr          *http.Transport
	cl          *http.Client
	s           *linksched.Scheduler
	ctx         context.Context
	stop        context.CancelFunc
	srv         func()
	lt          *linkTrace
	upSent      atomic.Int64 // bytes that uploads handed to the link
	fastAt      atomic.Int64 // unix nanoseconds of the speed-up of the link, zero before
	sampledFast atomic.Bool  // a transfer sample was taken after the speed-up
}

func newEnv(t *testing.T, p *profile, m mode) *env {
	t.Helper()
	e := &env{prof: *p, mode: m, lt: newLinkTrace(t, m)}
	e.ctx, e.stop = context.WithTimeout(context.Background(), p.max)
	var addr string
	addr, e.srv = startServer()
	e.px = newProxy(addr, p.rtt, p.mbit, p.buf)
	e.base = "http://" + e.px.addr()
	// A wrapper bounds the bytes that the kernel holds unsent: otherwise a transfer that gives way
	// "within one chunk" still holds its place until megabytes of a socket buffer have drained.
	dialer := &net.Dialer{}
	e.tr = &http.Transport{
		MaxConnsPerHost: p.conns, MaxIdleConnsPerHost: p.conns, DisableCompression: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			c, err := dialer.DialContext(ctx, network, addr)
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetWriteBuffer(sendBuffer)
			}
			return c, err
		},
	}
	var rt http.RoundTripper = e.tr
	if m == modeSched {
		s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return p.places }, Tuning: p.tune})
		if err != nil {
			t.Fatal(err)
		}
		e.s = s
		rt = &schedRT{s: s, base: e.tr, naive: p.naive, e: e}
		e.startSamples()
	}
	e.cl = &http.Client{Transport: rt}
	e.watchLink()
	return e
}

func (e *env) close() {
	e.stop()
	e.tr.CloseIdleConnections()
	if e.s != nil {
		_ = e.s.Close()
	}
	e.px.close()
	e.srv()
	e.lt.close()
}

func (e *env) get(
	ctx context.Context,
	class linksched.Class,
	key linksched.Key,
	res []linksched.Resource,
	path string,
) (time.Duration, error) {
	lr := linksched.Request{Class: class, Group: "link", Key: key, Resources: res}
	c := linksched.WithRequest(ctx, lr)
	e.lt.logf("ask %s %v", readID(&lr), class)
	st := time.Now()
	rq, err := http.NewRequestWithContext(c, http.MethodGet, e.base+path, nil)
	if err != nil {
		return 0, err
	}
	resp, err := e.cl.Do(rq)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return time.Since(st), err
}

func (e *env) upload(n int) (time.Duration, error) {
	c := linksched.WithRequest(e.ctx, linksched.Request{
		Class: linksched.ClassBulk, Group: "link", Key: "upload", EstimatedBytes: int64(n),
	})
	st := time.Now()
	var body io.Reader = bytes.NewReader(make([]byte, n))
	if e.prof.source > 0 {
		body = &slowSource{r: body, rate: e.prof.source, start: time.Now()}
	}
	rq, err := http.NewRequestWithContext(c, http.MethodPost, e.base+"/upload", io.NopCloser(body))
	if err != nil {
		return 0, err
	}
	rq.ContentLength = int64(n)
	resp, err := e.cl.Do(rq)
	if err != nil {
		return time.Since(st), err
	}
	_, err = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return time.Since(st), err
}

// slowSource delivers its bytes at a rate, as a disk or a pipe that is slower than the link.
type slowSource struct {
	r     io.Reader
	rate  int
	start time.Time
	n     int
}

func (s *slowSource) Read(p []byte) (int, error) {
	p = p[:min(len(p), max(s.rate/20, 1))] // a piece of 50 ms
	if due := s.start.Add(time.Duration(float64(s.n) / float64(s.rate) * float64(time.Second))); time.Until(due) > 0 {
		time.Sleep(time.Until(due))
	}
	n, err := s.r.Read(p)
	s.n += n
	return n, err
}
