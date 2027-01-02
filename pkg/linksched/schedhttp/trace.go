package schedhttp

import (
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

// tracer turns the events of one request into samples of its group. The hooks may run on other
// goroutines of the transport, also after RoundTrip returned: a dial that the request did not use
// ends later.
type tracer struct {
	t     *Transport
	st    *schedstream.Stream
	req   *http.Request
	group linksched.Group

	dir    atomic.Int32 // dirDirect, dirProxy, or zero while not known
	connAt atomic.Int64 // when the last dial began, in ns since epoch
	tlsAt  atomic.Int64 // when the last TLS handshake began
	gotAt  atomic.Int64 // when the request got its connection
	got    atomic.Bool  // the request got a connection: a broken one afterwards is a lost connection
	local  atomic.Bool  // the connection does not cross the link: no sample at all
	sock   atomic.Bool  // the socket gives round trips: a first byte adds nothing
}

// hooks returns the trace of the request. [httptrace.WithClientTrace] calls the hooks of a trace
// that the caller put into the context as well.
func (c *tracer) hooks() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		ConnectStart:         c.connectStart,
		ConnectDone:          c.connectDone,
		TLSHandshakeStart:    c.tlsStart,
		TLSHandshakeDone:     c.tlsDone,
		GotConn:              c.gotConn,
		GotFirstResponseByte: c.firstByte,
	}
}

// The answers of tracer.direct that it keeps; zero is not known yet.
const (
	dirDirect int32 = iota + 1
	dirProxy
)

// since returns the time since at, a time of the transport's epoch in ns.
func (c *tracer) since(at int64) time.Duration { return time.Since(c.t.epoch) - time.Duration(at) }

// stamp keeps now in a, in ns since the transport's epoch.
func (c *tracer) stamp(a *atomic.Int64) { a.Store(int64(time.Since(c.t.epoch))) }

// direct says, once per request, whether its connection goes to its host and not to a proxy.
func (c *tracer) direct() bool {
	switch c.dir.Load() {
	case dirDirect:
		return true
	case dirProxy:
		return false
	}
	d := c.t.direct(c.req)
	v := dirProxy
	if d {
		v = dirDirect
	}
	c.dir.Store(v)
	return d
}

func (c *tracer) connectStart(_, _ string) { c.stamp(&c.connAt) }

// connectDone reports the TCP handshake, one round trip, unless the connection goes to a proxy or
// does not cross the link.
func (c *tracer) connectDone(_, addr string, err error) {
	if linkgate.LocalAddress(addr) {
		c.local.Store(true)
		return
	}
	if at := c.connAt.Load(); err == nil && at != 0 && c.direct() {
		linkgate.RoundTrip(c.t.s, c.group, c.since(at))
	}
}

func (c *tracer) tlsStart() { c.stamp(&c.tlsAt) }

// tlsDone reports the TLS handshake as an upper bound of the round trip: it holds the work of the
// server and one or two round trips.
func (c *tracer) tlsDone(_ tls.ConnectionState, err error) { //nolint:gocritic // the signature of httptrace.ClientTrace
	if at := c.tlsAt.Load(); err == nil && at != 0 && !c.local.Load() {
		linkgate.Observe(c.t.s, c.group, linksched.Sample{Kind: linksched.SampleFirstByte, Time: c.since(at)})
	}
}

// gotConn names the connection to the stream of the request: the stream reads its round trip
// once the bytes of the request went over it, and a lost connection is reported once per
// connection.
func (c *tracer) gotConn(info httptrace.GotConnInfo) {
	c.stamp(&c.gotAt)
	c.got.Store(true)
	if info.Conn == nil {
		return
	}
	if linkgate.Local(info.Conn.RemoteAddr()) {
		c.local.Store(true)
		c.st.Socket(info.Conn) // names it local: the stream reports no loss of it either
		return
	}
	if !c.direct() {
		return
	}
	c.st.Socket(info.Conn)
	_, ok := schedstream.RoundTrip(info.Conn)
	c.sock.Store(ok)
}

// firstByte reports the time from the connection to the first byte of the answer, an upper bound of
// the round trip, where the socket gives none.
func (c *tracer) firstByte() {
	c.st.MarkFirstByte()
	if at := c.gotAt.Load(); at != 0 && !c.sock.Load() && !c.local.Load() && c.t.sampleDue() {
		linkgate.Observe(c.t.s, c.group, linksched.Sample{Kind: linksched.SampleFirstByte, Time: c.since(at)})
	}
}
