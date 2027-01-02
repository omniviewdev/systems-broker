package sshaccess

import "time"

// The samples of a link come from traffic that runs anyway; the one exception is one keepalive
// after a dial through a jump host (see watchLink).

// SampleKind says what a LinkSample measured.
type SampleKind uint8

// The kinds of LinkSample.
const (
	// SampleConnect is the TCP connect to a node that this computer dialed itself over a network:
	// one round trip of the path. A connect through a jump host is not reported: it would be the
	// first hop only.
	SampleConnect SampleKind = iota + 1
	// SampleKeepalive is the answer time of a keepalive that the connection sends anyway, every
	// 15 seconds, or that a lease sends to a quiet connection. A keepalive waits behind the bytes
	// that the connection carries, so its time shows a queue of the link too.
	SampleKeepalive
	// SampleLost is a connection that was lost: it broke, or stopped answering keepalives. A close
	// by the manager (Close, the idle limit) is none.
	SampleLost
	// SampleSocket is the round trip that the operating system keeps for the TCP connection of a
	// direct dial (Linux, macOS), read about once a second while the connection moves bytes. It
	// costs no traffic, and it rises with a queue that a transfer builds on the link.
	SampleSocket
)

// clockStep is the round trip that a measurement of zero gives: it was below the step of the clock
// (up to about 15 ms on Windows).
const clockStep = time.Millisecond

// socketEvery is how often the manager reads the round trip of a socket that moves bytes.
const socketEvery = time.Second

// LinkSample is one measurement of a node's link, from work that ran anyway.
type LinkSample struct {
	Kind SampleKind
	// Time is the round trip of SampleConnect, SampleSocket and SampleKeepalive, at least 1 ms
	// (a round trip below the step of the clock, as on Windows, is a fast link); zero for
	// SampleLost.
	Time time.Duration
}

// sample gives s of node to the callback of the config, if there is one. A round trip of zero was
// below the step of the clock (Windows): it is given as clockStep, a fast link.
func (m *Manager) sample(node string, s LinkSample) {
	if s.Kind != SampleLost {
		s.Time = max(s.Time, clockStep)
	}
	if m.samples != nil {
		m.samples(node, s)
	}
}

// watchLink gives the samples of a new connection that the dial did not give: for a direct one
// the round trip of its socket while it moves bytes; through a jump host, where no connect is a
// round trip of the path, the answer time of one keepalive at once, so that the state of the link
// is known in one round trip and not at the first keepalive 15 seconds later. Where the system
// gives no round trip of a socket (Windows), a direct connection returns at once. While nothing
// moves it sleeps until the next byte. It runs while c lasts. The caller runs it on m.wg when m
// has a Samples callback.
func (m *Manager) watchLink(node string, c *connection) {
	if c.conn.Local() && !m.sampleLocal {
		return
	}
	if c.conn.ConnectTime() == 0 {
		sent := time.Now()
		if _, _, err := c.conn.Client().SendRequest(keepaliveRequest, true, nil); err == nil {
			m.sample(node, LinkSample{Kind: SampleKeepalive, Time: time.Since(sent)})
		}
		return
	}
	after := func() <-chan time.Time { return time.After(socketEvery) }
	watchSocket(c.conn, c.ended, m.ctx.Done(), after, func(rtt time.Duration) {
		m.sample(node, LinkSample{Kind: SampleSocket, Time: rtt})
	})
}

// socketConn is what watchSocket reads of a connection; *sshroute.Conn has it.
type socketConn interface {
	Sent() uint64
	Received() uint64
	Moved() <-chan struct{}
	SocketRTT() (time.Duration, bool)
}

// watchSocket reports the round trip of c's socket at most once an interval (a value of after),
// and only after bytes moved since the last report: while nothing moves it sleeps on c.Moved, and
// a signal without new bytes reads nothing. It returns at once where the system gives no round
// trip, and when ended or stop is closed.
func watchSocket(
	c socketConn, ended, stop <-chan struct{}, after func() <-chan time.Time, report func(time.Duration),
) {
	if _, ok := c.SocketRTT(); !ok {
		return
	}
	var sent, received uint64
	for {
		select {
		case <-ended:
			return
		case <-stop:
			return
		case <-c.Moved():
		}
		select {
		case <-ended:
			return
		case <-stop:
			return
		case <-after():
		}
		s, r := c.Sent(), c.Received()
		if s == sent && r == received {
			continue // the signal came before the last read took its bytes
		}
		sent, received = s, r
		if rtt, ok := c.SocketRTT(); ok {
			report(rtt)
		}
	}
}

// sampleOf gives s of node's connection c, unless c goes to a loopback address of this computer
// (a forward, a local proxy), whose times and losses say nothing of a link.
func (m *Manager) sampleOf(node string, c *connection, s LinkSample) {
	if c.conn.Local() && !m.sampleLocal {
		return
	}
	m.sample(node, s)
}
