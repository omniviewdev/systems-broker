package schedstream

import (
	"errors"
	"net"
	"sync"
	"syscall"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
)

// UnsentBytes is what a bound connection leaves unsent in the operating system: the 64 KiB of the
// contract, so that a transfer that gives way between two chunks does not hold the link with a
// socket buffer of megabytes.
const UnsentBytes = 64 << 10

// lookEvery is how many bytes a stream moves before it looks at its socket again; rttEvery is how
// often a stream reports the round trip of its socket at most.
const (
	lookEvery = 64 << 10
	rttEvery  = time.Second
)

var errNotTCP = errors.New("schedstream: not a TCP connection")

// socket is a TCP connection of which the operating system can tell something.
type socket struct{ rc syscall.RawConn }

// sockInfo is what the operating system knows of a connection. A zero field is not known.
type sockInfo struct {
	rtt        time.Duration // smoothed round trip
	acked      int64         // bytes that the peer acknowledged; -1 when not known
	rate       float64       // delivery rate in bytes per second; zero when not known
	appLimited bool          // the delivery rate was limited by the sender, not by the link
	segsOut    int64         // data segments sent; -1 when not known
	idle       bool          // the connection sent no data for longer than its retransmission timeout
}

// socketOf returns the TCP socket below c, through wrappers that offer NetConn (as *tls.Conn),
// or nil.
func socketOf(c net.Conn) *socket {
	for range 8 {
		switch v := c.(type) {
		case *net.TCPConn:
			rc, err := v.SyscallConn()
			if err != nil {
				return nil
			}
			return &socket{rc: rc}
		case interface{ NetConn() net.Conn }:
			c = v.NetConn()
		default:
			return nil
		}
	}
	return nil
}

// RoundTrip returns the round trip that the operating system keeps for the TCP connection below c
// (Linux and macOS). It reads it without traffic. ok is false where the system keeps none, for a
// connection that is not TCP or that does not cross the link (loopback), and while the value is
// zero.
func RoundTrip(c net.Conn) (time.Duration, bool) {
	if linkgate.Local(c.RemoteAddr()) {
		return 0, false
	}
	sk := socketOf(c)
	if sk == nil {
		return 0, false
	}
	inf, ok := sk.info()
	return inf.rtt, ok && inf.rtt > 0
}

// Bound limits the bytes that the operating system keeps unsent for c to [UnsentBytes]
// (TCP_NOTSENT_LOWAT on Linux and macOS). The bytes in flight are not bounded, so a wide link keeps
// its speed. Elsewhere, and for a connection that is not TCP, it does nothing and returns an error.
func Bound(c net.Conn) error {
	sk := socketOf(c)
	if sk == nil {
		return errNotTCP
	}
	return sk.bound()
}

// sampler turns what the operating system says of a stream's socket into samples.
type sampler struct {
	info    func() (sockInfo, bool) // what the system says of the socket; tests replace it
	observe func(linksched.Sample)  // takes the transfer samples; nil is the scheduler. Tests set it.

	mu      sync.Mutex
	moved   int64
	lastRT  time.Time     // when a round trip was last reported
	segs    int64         // data segments sent then, or when the socket was named
	acked   int64         // bytes acknowledged at the start of the window of the next transfer sample
	ackedAt time.Time     // that start
	held    time.Duration // Held then
	start   int64         // bytes acknowledged when the socket was named
	since   time.Time     // when the socket was named
	fresh   bool          // the connection was new or idle when it was named: it begins in slow start
	every   time.Duration // the time of a window at least: transferEvery; tests shorten it
}

// newSampler returns the sampler of a socket that info reads, named now.
func newSampler(info func() (sockInfo, bool), held time.Duration) *sampler {
	now := time.Now()
	sm := &sampler{
		info: info, acked: -1, segs: -1, ackedAt: now, since: now, held: held, fresh: true, every: transferEvery,
	}
	if inf, ok := info(); ok {
		sm.acked, sm.start, sm.segs = inf.acked, inf.acked, inf.segsOut
		sm.fresh = inf.segsOut <= 0 || inf.idle
	}
	return sm
}

// Slow start: the first throughput samples of a connection that is new, or that was idle longer
// than its retransmission timeout (the system begins its slow start again then), are those of a
// window that still grows. Such a connection gives throughput samples only after slowStartBytes
// were acknowledged or slowStartTrips round trips passed since it was named. A connection that
// was busy a moment ago, as one that a pool hands out again, has its window open: no wait.
const (
	slowStartBytes = 1 << 20
	slowStartTrips = 6
)

// renewSegs is the number of data segments that a connection sends before its round trip counts as
// measured again: the system smooths it with a gain of 1/8 per measurement, about one measurement
// for two segments, so after 32 segments less than an eighth of the old value is left. A connection
// that carries few segments (a poll) keeps a value that follows the link slowly: it is not reported.
const renewSegs = 32

// transferEvery is how long a window of a transfer sample runs at least, beside its 64 KiB.
const transferEvery = time.Second

// note counts k bytes of the stream and, every lookEvery bytes or rttEvery, reports the round trip
// and the throughput of the socket. The round trip is reported only when the connection sent
// renewSegs segments since the last report (where the system counts them): its smoothed value is
// then a measurement of now, not of the link before. The throughput follows [sampler.transfer].
func (sm *sampler) note(t *Stream, k int64) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.moved += k
	now := time.Now()
	if sm.moved < lookEvery && now.Sub(sm.lastRT) < rttEvery {
		return
	}
	sm.moved = 0
	inf, ok := sm.info()
	if !ok {
		return
	}
	renewed := inf.segsOut < 0 || sm.segs < 0 || inf.segsOut-sm.segs >= renewSegs
	if inf.rtt > 0 && now.Sub(sm.lastRT) >= rttEvery && renewed {
		sm.lastRT, sm.segs = now, inf.segsOut
		linkgate.RoundTrip(t.s, t.group, inf.rtt)
	}
	sm.transfer(t, inf, now, false)
}

// flush reports the throughput of a transfer that ends, when its last window holds 64 KiB.
func (sm *sampler) flush(t *Stream) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	if inf, ok := sm.info(); ok {
		sm.transfer(t, inf, time.Now(), true)
	}
}

// transfer reports the throughput of a window that holds 64 KiB acknowledged and, unless the
// transfer ends, a second, once a busy second. Every sample is bytes that went through over a time
// in which they did, so none reads the link faster than it is:
//
//   - the sender was not limited by its source: the delivery rate of the system, the link;
//   - it was limited, and the pace held it back for a tenth of the window or more: the bytes
//     acknowledged over the window, what was offered, which the core's probe reads to raise the
//     pace;
//   - it was limited, and the pace held nothing back: a source slower than the link, no sample.
//
// A fresh connection gives none in its slow start. The caller holds the lock.
func (sm *sampler) transfer(t *Stream, inf sockInfo, now time.Time, end bool) {
	if inf.acked < 0 {
		return
	}
	held := t.Held()
	d, el, hd := inf.acked-sm.acked, now.Sub(sm.ackedAt), held-sm.held
	if sm.acked < 0 || d < lookEvery || el <= 0 || !end && el < sm.every {
		if sm.acked < 0 {
			sm.acked, sm.start, sm.ackedAt, sm.held = inf.acked, inf.acked, now, held
		}
		return
	}
	sm.acked, sm.ackedAt, sm.held = inf.acked, now, held
	grown := !sm.fresh || inf.acked-sm.start >= slowStartBytes ||
		inf.rtt > 0 && now.Sub(sm.since) >= slowStartTrips*inf.rtt
	var smp linksched.Sample
	switch {
	case !grown:
		return
	case !inf.appLimited && inf.rate > 0:
		smp = linksched.Sample{
			Kind:  linksched.SampleTransfer,
			Bytes: d,
			Time:  time.Duration(float64(d) / inf.rate * float64(time.Second)),
		}
	case inf.appLimited && hd*10 >= el:
		smp = linksched.Sample{Kind: linksched.SampleTransfer, Bytes: d, Time: el}
	default:
		return
	}
	if sm.observe != nil {
		sm.observe(smp)
		return
	}
	linkgate.Observe(t.s, t.group, smp)
}
