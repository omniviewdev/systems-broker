package reallink_test

import (
	"io"
	"net"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// startSamples feeds the scheduler what a wrapper can see: the round trip of a
// ping on its own connection through the same link (one at once, so that the
// first work already has a state), and the delivery rate of windows in which
// the link was busy.
func (e *env) startSamples() {
	e.startPing()
	if e.prof.stale {
		go e.staleRoundTrips()
	}
	go func() {
		var lastUp, lastDown, busyUp, busyDown int64
		for e.ctx.Err() == nil {
			time.Sleep(e.prof.sample)
			u, d := e.px.up.tot.Load(), e.px.down.tot.Load()
			bu, bd := e.px.up.busy.Load(), e.px.down.busy.Load()
			// The bytes delivered over the time in which bytes were under way, as a wrapper reads it from
			// the operating system.
			for _, w := range [][2]int64{{u - lastUp, bu - busyUp}, {d - lastDown, bd - busyDown}} {
				if e.prof.oneSample && e.fastAt.Load() != 0 && e.sampledFast.Swap(true) {
					break // the wrapper sampled its connection once after the speed-up
				}
				if w[0] > 0 && w[1] > 0 {
					e.observe(linksched.Sample{Kind: linksched.SampleTransfer, Time: time.Duration(w[1]), Bytes: w[0]})
				}
			}
			lastUp, lastDown, busyUp, busyDown = u, d, bu, bd
		}
	}()
}

func (e *env) startPing() {
	eln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return
	}
	go func() {
		for {
			c, aerr := eln.Accept()
			if aerr != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c) }()
		}
	}()
	pp := newProxy(eln.Addr().String(), e.prof.rtt, e.prof.mbit, e.prof.buf)
	if !e.prof.blind { // the pings share the link, and see its queue
		pp.mu.Lock() // the proxy already accepts: it reads the links under its lock
		pp.up, pp.down = e.px.up, e.px.down
		pp.mu.Unlock()
	}
	c, err := net.Dial("tcp", pp.addr())
	if err != nil {
		return
	}
	b := make([]byte, 1)
	// The proxy holds the first bytes of a connection for the handshake; a wrapper reads the round
	// trip of an open connection, so the first echo is not a sample.
	if _, werr := c.Write([]byte{1}); werr != nil {
		return
	}
	if _, rerr := io.ReadFull(c, b); rerr != nil {
		return
	}
	ping := func() bool {
		st := time.Now()
		if _, werr := c.Write([]byte{1}); werr != nil {
			return false
		}
		if _, rerr := io.ReadFull(c, b); rerr != nil {
			return false
		}
		e.observe(linksched.Sample{Kind: linksched.SampleRoundTrip, Time: time.Since(st)})
		return true
	}
	ping()
	go func() {
		<-e.ctx.Done()
		_ = c.Close()
		pp.close()
		_ = eln.Close()
	}()
	if e.prof.blind { // pings over a link of their own: they never see the queue
		go e.pingEvery(ping)
		return
	}
	go e.kernelRTT()
}

// pingEvery pings once per sample period until the run ends or a ping fails.
func (e *env) pingEvery(ping func() bool) {
	for e.ctx.Err() == nil {
		time.Sleep(e.prof.sample)
		if !ping() {
			return
		}
	}
}

// kernelRTT gives the round trip as a wrapper reads it from the operating system for a connection
// that moves bytes: the round trip of the link and the queue before it in the direction of the
// bytes, once a second while bytes move.
func (e *env) kernelRTT() {
	every := min(time.Second, e.prof.sample)
	lastUp, lastDown := e.px.up.tot.Load(), e.px.down.tot.Load()
	for e.ctx.Err() == nil {
		time.Sleep(every)
		u, d := e.px.up.tot.Load(), e.px.down.tot.Load()
		var q time.Duration
		moved := false
		if u != lastUp {
			q, moved = e.px.up.queue(), true
		}
		if d != lastDown {
			q, moved = max(q, e.px.down.queue()), true
		}
		lastUp, lastDown = u, d
		if moved {
			e.observe(linksched.Sample{Kind: linksched.SampleRoundTrip, Time: e.px.rttNow() + q})
		}
	}
}

// observe gives a sample to the scheduler, and writes it into the link trace.
func (e *env) observe(smp linksched.Sample) {
	e.lt.logf("sample kind=%d time=%v bytes=%d", smp.Kind, smp.Time.Round(time.Millisecond), smp.Bytes)
	e.s.Observe("link", smp)
}

// staleRoundTrips reports, some time after the speed-up, the round trips of a connection whose
// kernel still holds the old high value and lowers it step by step, as a real one does.
func (e *env) staleRoundTrips() {
	for e.ctx.Err() == nil && e.fastAt.Load() == 0 {
		time.Sleep(e.prof.sample)
	}
	time.Sleep(5 * e.prof.sample)
	d := e.prof.rtt * 105 / 100
	for range 20 {
		if e.ctx.Err() != nil {
			return
		}
		e.observe(linksched.Sample{Kind: linksched.SampleRoundTrip, Time: d})
		d = d * 88 / 100
		time.Sleep(e.prof.sample / 2)
	}
}
