// Package linktest emulates a slow link for the tests of the wrappers: a TCP proxy that delays and
// rate-limits both directions. All connections through one proxy share its link, as all work of a
// group shares one bottleneck. It is used by tests only.
package linktest

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// The units of the link.
const (
	bitsPerMbit = 1e6
	bitsPerByte = 8
	mss         = 1460 // bytes of one piece of the link, and the smallest buffer
)

// Link is one direction of the emulated link: a rate and a one-way delay.
type Link struct {
	mu   sync.Mutex
	next time.Time
	bps  float64
	lat  time.Duration
	// Bytes counts the bytes that went into the link.
	Bytes atomic.Int64
}

// arrival returns the time at which n more bytes arrive at the other end.
func (l *Link) arrival(n int) time.Time {
	l.Bytes.Add(int64(n))
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / l.bps * float64(time.Second)))
	return l.next.Add(l.lat)
}

// Proxy listens on a local port and forwards every connection to a target through the link.
type Proxy struct {
	Up, Down *Link
	rtt      time.Duration
	buf      int
	ln       net.Listener
	target   string
	// Conns counts the connections that the proxy accepted.
	Conns atomic.Int64

	mu    sync.Mutex
	open  []net.Conn
	close bool
}

// New starts a proxy to target with a round trip, a rate in Mbit/s for each direction, and a
// buffer of the link in bytes per connection direction: a deep buffer holds many bytes that the
// sender has written but the link has not delivered.
func New(target string, rtt time.Duration, mbit float64, buf int) (*Proxy, error) {
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	bps := mbit * bitsPerMbit / bitsPerByte
	oneWay := rtt / 2 //nolint:mnd // half of the round trip in each direction
	p := &Proxy{
		Up: &Link{bps: bps, lat: oneWay}, Down: &Link{bps: bps, lat: oneWay},
		rtt: rtt, buf: max(buf, mss), ln: ln, target: target,
	}
	go p.serve()
	return p, nil
}

// Addr returns the address of the proxy.
func (p *Proxy) Addr() string { return p.ln.Addr().String() }

// Close stops the proxy and closes its connections.
func (p *Proxy) Close() {
	_ = p.ln.Close()
	p.mu.Lock()
	p.close = true
	for _, c := range p.open {
		_ = c.Close()
	}
	p.mu.Unlock()
}

// Cut closes every open connection, as a link that dies.
func (p *Proxy) Cut() {
	p.mu.Lock()
	for _, c := range p.open {
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0) // a reset, not an orderly end
		}
		_ = c.Close()
	}
	p.open = nil
	p.mu.Unlock()
}

func (p *Proxy) serve() {
	for {
		c, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.Conns.Add(1)
		go p.handle(c)
	}
}

func (p *Proxy) handle(c net.Conn) {
	t, err := new(net.Dialer).DialContext(context.Background(), "tcp", p.target)
	if err != nil {
		_ = c.Close()
		return
	}
	p.mu.Lock()
	if p.close {
		p.mu.Unlock()
		_ = c.Close()
		_ = t.Close()
		return
	}
	p.open = append(p.open, c, t)
	p.mu.Unlock()
	start := time.Now().Add(p.rtt) // the handshake takes one round trip
	var once sync.Once
	end := func() { once.Do(func() { _ = c.Close(); _ = t.Close() }) }
	go p.pipe(c, t, p.Up, start, end)
	go p.pipe(t, c, p.Down, start, end)
}

type piece struct {
	b  []byte
	at time.Time
}

// pipe carries one direction: each piece gets its arrival time, and a second goroutine writes it
// then. At most buf bytes are in the link at once.
func (p *Proxy) pipe(src, dst net.Conn, l *Link, start time.Time, end func()) {
	defer end()
	ch := make(chan piece, p.buf/mss+1)
	go func() {
		defer end()
		for pc := range ch {
			time.Sleep(time.Until(pc.at))
			if _, err := dst.Write(pc.b); err != nil {
				for range ch { // drain, so that the reader ends
				}
				return
			}
		}
	}()
	buf := make([]byte, mss)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			at := l.arrival(n)
			if first := start.Add(l.lat); at.Before(first) {
				at = first
			}
			ch <- piece{b: append([]byte(nil), buf[:n]...), at: at}
		}
		if err != nil {
			close(ch)
			return
		}
	}
}
