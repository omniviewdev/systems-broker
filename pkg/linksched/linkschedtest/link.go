package linkschedtest

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrDropped is returned by [Link.Call] when the queue of the link is full.
// It stands for a lost or broken connection.
var ErrDropped = errors.New("linkschedtest: link queue full, call dropped")

// Profile describes a link.
type Profile struct {
	// Rate is the throughput of the bottleneck in bytes per second. It must be above zero.
	Rate int64
	// RTT is the round-trip time of an empty link.
	RTT time.Duration
	// QueueBytes bounds the bytes that wait in front of the bottleneck.
	// A call that would exceed it is dropped. Zero means no bound.
	QueueBytes int64
}

// Link is a deterministic model of one network path on a [Clock]. All bytes
// of all calls pass one first-in-first-out bottleneck of Profile.Rate, in
// both directions together. A call takes the time its bytes wait in the queue,
// plus the time to send them, plus one round trip. The model has no loss
// except a full queue, and no randomness. Its methods are safe for concurrent use.
type Link struct {
	clock *Clock

	mu        sync.Mutex
	profile   Profile
	busyUntil time.Time // the bottleneck is busy with earlier bytes until then
	moved     int64
	dropped   int
}

// NewLink returns a link with profile p on clock c.
func NewLink(c *Clock, p Profile) *Link {
	if p.Rate <= 0 {
		panic("linkschedtest: Profile.Rate must be above zero")
	}
	return &Link{clock: c, profile: p, busyUntil: c.Now()}
}

// SetProfile changes the link from now on, for example good, bad, good.
// Bytes already in the queue keep their times.
func (l *Link) SetProfile(p Profile) {
	if p.Rate <= 0 {
		panic("linkschedtest: Profile.Rate must be above zero")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.profile = p
}

// Plan books a call of sent and received bytes that starts now and returns
// what it will use. The call ends at now + Usage.Duration. It returns
// [ErrDropped] when the queue is full; a dropped call books nothing.
func (l *Link) Plan(sent, received int64) (LinkUsage, error) {
	now := l.clock.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.profile
	start := l.busyUntil
	if start.Before(now) {
		start = now
	}
	queued := bytesIn(start.Sub(now), p.Rate)
	if p.QueueBytes > 0 && queued+sent+received > p.QueueBytes {
		l.dropped++
		return LinkUsage{}, ErrDropped
	}
	wait := start.Sub(now)
	sendTime := transferTime(sent, p.Rate)
	recvTime := transferTime(received, p.Rate)
	l.busyUntil = start.Add(sendTime + recvTime)
	l.moved += sent + received
	return LinkUsage{
		BytesSent:     sent,
		BytesReceived: received,
		Duration:      wait + sendTime + recvTime + p.RTT,
		FirstByte:     wait + sendTime + p.RTT + transferTime(min(received, 1), p.Rate),
	}, nil
}

// Call books a call as [Link.Plan] does and blocks until it ends on the clock,
// or until ctx ends. Bytes of a call that was cancelled stay on the link.
func (l *Link) Call(ctx context.Context, sent, received int64) (LinkUsage, error) {
	u, err := l.Plan(sent, received)
	if err != nil {
		return u, err
	}
	t := l.clock.NewTimer(u.Duration)
	defer t.Stop()
	select {
	case <-t.C():
		return u, nil
	case <-ctx.Done():
		return LinkUsage{}, ctx.Err()
	}
}

// RoundTrip returns the round-trip time that a handshake would measure now:
// the round trip of the empty link plus the time the queue holds a byte.
// It books nothing, like the operating system's view of an open connection.
func (l *Link) RoundTrip() time.Duration {
	now := l.clock.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.profile.RTT + max(l.busyUntil.Sub(now), 0)
}

// Moved returns the bytes that calls have booked on the link.
func (l *Link) Moved() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.moved
}

// Dropped returns the number of calls dropped by a full queue.
func (l *Link) Dropped() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.dropped
}

// LinkUsage is what one call used, in the fields of the contract's Usage.
type LinkUsage struct {
	BytesSent     int64
	BytesReceived int64
	Duration      time.Duration // from the start of the call to its end
	FirstByte     time.Duration // from the start to the first byte received
}

func transferTime(n, rate int64) time.Duration {
	if n <= 0 {
		return 0
	}
	// Whole seconds first, so that large transfers do not overflow; round the
	// rest up, so that a byte never moves in zero time.
	secs, rest := n/rate, n%rate
	return time.Duration(secs)*time.Second + time.Duration((rest*int64(time.Second)+rate-1)/rate)
}

func bytesIn(d time.Duration, rate int64) int64 {
	if d <= 0 {
		return 0
	}
	secs, rest := int64(d/time.Second), int64(d%time.Second)
	return secs*rate + rest*rate/int64(time.Second)
}
