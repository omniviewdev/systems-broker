// Package linkgate is the one place where the wrappers report round trips and lost connections.
// One event that fails many pieces of work at once (a reset of a pooled connection, a restart of
// the server, a flush of a NAT table) is one bad sample of the contract, not one per piece: the
// gate passes at most one lost connection per group and second, or per round trip of the group
// when that is longer. A server that restarts drops its connections over about a second, and the
// end of one connection reaches several wrappers (a command and the SSH manager): each is one
// event. It also tells connections that do not cross the link (loopback, Unix sockets), which give
// no sample at all.
//
// The gate keeps a little state per scheduler and group, shared by all wrappers of the process:
// the wrappers take only the scheduler, and the scheduler keeps no state of theirs. It is bounded:
// an entry goes when its scheduler was collected, or when it was not used for idleAfter.
package linkgate

import (
	"net"
	"sync"
	"time"
	"weak"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

type key struct {
	s weak.Pointer[linksched.Scheduler]
	g linksched.Group
}

type state struct {
	rtt    time.Duration // the last round trip reported through the gate
	lostAt time.Time
	used   time.Time
}

// minGap is the shortest gap between two lost connections of a group.
const minGap = time.Second

// pruneAt is the number of entries from which a new one removes the entries of collected
// schedulers and those not used for idleAfter.
const pruneAt = 64

// idleAfter is the time after which an entry that was not used goes. It holds a round trip of the
// group, which only lengthens the gap between two losses beyond a second: the next round trip
// sets it again.
const idleAfter = 10 * time.Minute

// clockStep is the round trip that a measurement of zero reports: it was below the step of the
// clock (up to about 15 ms on Windows), so the link is fast, and a link that is fast must be able
// to become Normal there too.
const clockStep = time.Millisecond

type registry struct {
	mu     sync.Mutex
	m      map[key]*state
	pruned time.Time // when the last cleaning ran: at most once a pruneEvery
}

// pruneEvery bounds how often a new entry cleans the registry: a cleaning walks every entry under
// the lock that all wrappers take, so a stream of new groups must not walk it each time.
const pruneEvery = time.Minute

// gates is the state of the gates of the process.
//
//nolint:gochecknoglobals // One gate for all wrappers of a scheduler, whose APIs take only the scheduler; bounded (see the package doc).
var gates = &registry{m: map[key]*state{}}

// entry returns the state of g under s; the caller holds the lock.
func (r *registry) entry(s *linksched.Scheduler, g linksched.Group, now time.Time) *state {
	k := key{s: weak.Make(s), g: g}
	st := r.m[k]
	if st == nil {
		if len(r.m) >= pruneAt && now.Sub(r.pruned) >= pruneEvery {
			r.pruned = now
			for k2, st2 := range r.m {
				if k2.s.Value() == nil || now.Sub(st2.used) >= idleAfter {
					delete(r.m, k2)
				}
			}
		}
		st = &state{}
		r.m[k] = st
	}
	st.used = now
	return st
}

// Observe gives smp of group g to s: the one way of the wrappers to the scheduler. A measurement
// build (tag linkmeasure) sees each sample first, through Tap.
func Observe(s *linksched.Scheduler, g linksched.Group, smp linksched.Sample) {
	tap(g, smp)
	s.Observe(g, smp)
}

// RoundTrip reports a round trip of group g and keeps it as the interval of the gate. A round trip
// of zero was below the step of the clock: it is reported as clockStep.
func RoundTrip(s *linksched.Scheduler, g linksched.Group, d time.Duration) {
	if d <= 0 {
		d = clockStep
	}
	gates.mu.Lock()
	gates.entry(s, g, time.Now()).rtt = d
	gates.mu.Unlock()
	Observe(s, g, linksched.Sample{Kind: linksched.SampleRoundTrip, Time: d})
}

// Lost reports a lost connection of group g, unless one was reported less than a second, or a
// round trip of the group when that is longer, ago. It returns whether the sample went to the
// scheduler.
func Lost(s *linksched.Scheduler, g linksched.Group) bool {
	now := time.Now()
	gates.mu.Lock()
	st := gates.entry(s, g, now)
	gap := max(st.rtt, minGap)
	skip := !st.lostAt.IsZero() && now.Sub(st.lostAt) < gap
	if !skip {
		st.lostAt = now
	}
	gates.mu.Unlock()
	if skip {
		return false
	}
	Observe(s, g, linksched.Sample{Kind: linksched.SampleConnectionLost})
	return true
}

// Local says whether a connection with the remote address a does not cross the link: a Unix
// socket, or a TCP connection to a loopback address (a local proxy, an ssh -L forward).
func Local(a net.Addr) bool {
	switch v := a.(type) {
	case *net.UnixAddr:
		return true
	case *net.TCPAddr:
		return v != nil && v.IP.IsLoopback()
	case nil:
		return false
	}
	return LocalAddress(a.String())
}

// LocalAddress is Local for a "host:port" or a host.
func LocalAddress(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
