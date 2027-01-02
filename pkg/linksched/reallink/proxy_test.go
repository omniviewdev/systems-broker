package reallink_test

import (
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// dirLink is one direction of the emulated link: a rate and a delay.
type dirLink struct {
	mu   sync.Mutex
	next time.Time
	bps  float64 // bytes per second
	lat  time.Duration
	tot  atomic.Int64 // bytes that went through
	busy atomic.Int64 // nanoseconds in which the link was sending
}

// setRate changes the rate of the link from now on.
func (l *dirLink) setRate(bps float64) {
	l.mu.Lock()
	l.bps = bps
	l.mu.Unlock()
}

// schedule returns the time at which n more bytes arrive.
func (l *dirLink) schedule(n int) time.Time {
	l.tot.Add(int64(n))
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	send := time.Duration(float64(n) / l.bps * float64(time.Second))
	l.busy.Add(int64(send))
	l.next = l.next.Add(send)
	return l.next.Add(l.lat)
}

type pkt struct {
	b  []byte
	at time.Time
}

// proxy is a TCP proxy that delays and rate-limits both directions. Each
// connection direction holds at most `inflight` bytes: the buffer of the link.
type proxy struct {
	up, down *dirLink
	rtt      time.Duration
	inflight int
	ln       net.Listener
	mu       sync.Mutex
	conns    []net.Conn
	held     []*held // bytes in the buffer, per connection and direction
}

// newProxy listens on a local port and forwards to target through the emulated link.
func newProxy(target string, rtt time.Duration, mbit float64, bufBytes int) *proxy {
	bps := mbit * 1e6 / 8
	p := &proxy{
		up:       &dirLink{bps: bps, lat: rtt / 2},
		down:     &dirLink{bps: bps, lat: rtt / 2},
		rtt:      rtt,
		inflight: bufBytes,
	}
	p.ln, _ = net.Listen("tcp", "127.0.0.1:0")
	go p.serve(target)
	return p
}

// setRTT changes the delay of both directions from now on.
func (p *proxy) setRTT(rtt time.Duration) {
	for _, l := range []*dirLink{p.up, p.down} {
		l.mu.Lock()
		l.lat = rtt / 2
		l.mu.Unlock()
	}
}

// latency is the delay of one direction now.
func (l *dirLink) latency() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lat
}

// rttNow is the round trip of the link without a queue.
func (p *proxy) rttNow() time.Duration {
	p.up.mu.Lock()
	defer p.up.mu.Unlock()
	return 2 * p.up.lat
}

// setMbit changes the rate of both directions.
func (p *proxy) setMbit(mbit float64) {
	p.up.setRate(mbit * 1e6 / 8)
	p.down.setRate(mbit * 1e6 / 8)
}

func (p *proxy) addr() string { return p.ln.Addr().String() }

func (p *proxy) close() {
	p.ln.Close()
	p.mu.Lock()
	for _, c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
}

func (p *proxy) serve(target string) {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		go p.handle(c, target)
	}
}

func (p *proxy) handle(c net.Conn, target string) {
	t, err := net.Dial("tcp", target)
	if err != nil {
		c.Close()
		return
	}
	p.mu.Lock()
	p.conns = append(p.conns, c, t)
	up, down := p.up, p.down
	n := len(p.conns) / 2
	hu, hd := &held{name: fmt.Sprintf("c%d^", n)}, &held{name: fmt.Sprintf("c%dv", n)}
	p.held = append(p.held, hu, hd)
	p.mu.Unlock()
	start := time.Now().Add(p.rtt) // the handshake takes one round trip
	var once sync.Once
	closeBoth := func() { c.Close(); t.Close() }
	go p.pipe(c, t, up, hu, start, func() { once.Do(closeBoth) })
	go p.pipe(t, c, down, hd, start, func() { once.Do(closeBoth) })
}

// pipe copies one direction through the link: it stamps each piece with its
// arrival time, and a second goroutine delivers it then.
func (p *proxy) pipe(src, dst net.Conn, l *dirLink, h *held, start time.Time, closeBoth func()) {
	defer closeBoth()
	ch := make(chan pkt, 4096)
	sem := make(chan struct{}, p.inflight/1460+1)
	go func() {
		defer closeBoth()
		deliver(ch, sem, dst, h)
	}()
	buf := make([]byte, 1460)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			sem <- struct{}{}
			h.bytes.Add(int64(n))
			at := l.schedule(n)
			if at.Before(start) {
				at = start.Add(l.latency())
			}
			ch <- pkt{append([]byte(nil), buf[:n]...), at}
		}
		if rerr != nil {
			close(ch)
			return
		}
	}
}

// deliver writes the pieces at their time and frees their room in the buffer.
func deliver(ch chan pkt, sem chan struct{}, dst net.Conn, h *held) {
	for pk := range ch {
		time.Sleep(time.Until(pk.at))
		_, werr := dst.Write(pk.b)
		h.bytes.Add(-int64(len(pk.b)))
		<-sem
		if werr != nil {
			for range ch {
				<-sem
			}
			return
		}
	}
}
