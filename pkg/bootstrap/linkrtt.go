package bootstrap

import (
	"context"
	"time"
)

// Pinger is implemented by a transport that can time a round trip of its own
// connection. The start uses it to choose the form of the upload: on a link
// whose round trip is short the artifact goes as it is, and on any other (or
// when the transport cannot ping) it goes as gzip, when that is smaller. A wrong
// choice costs only bytes or the node's unpacking; the words and limits of the
// upload are the same.
type Pinger interface {
	// Ping returns when the other end answered a request of the connection.
	Ping(ctx context.Context) error
}

const (
	// rawRoundTrip is the round trip below which the artifact goes as it is:
	// a link that answers that fast is a local network, where the node's
	// unpacking and the compression cost more than the bytes saved.
	rawRoundTrip = 10 * time.Millisecond
	// pingCount is how many round trips are timed; the smallest counts.
	pingCount = 3
	// farRoundTrip ends the timing at once: no later answer will be local.
	farRoundTrip = 4 * rawRoundTrip
)

// smallestRoundTrip times up to pingCount round trips of the transport and
// returns the smallest, or false when the transport cannot ping or a ping fails.
func smallestRoundTrip(ctx context.Context, transport ExecTransport) (time.Duration, bool) {
	pinger, ok := transport.(Pinger)
	if !ok {
		return 0, false
	}
	return timeRoundTrips(ctx, pinger, time.Now)
}

// timeRoundTrips is smallestRoundTrip with its own clock.
func timeRoundTrips(ctx context.Context, pinger Pinger, now func() time.Time) (time.Duration, bool) {
	best := time.Duration(-1)
	for range pingCount {
		began := now()
		if err := pinger.Ping(ctx); err != nil {
			return 0, false
		}
		took := now().Sub(began)
		if best < 0 || took < best {
			best = took
		}
		if took > farRoundTrip {
			break
		}
	}
	return best, true
}

// pingBudget is all the time that the timing may take. A server that does not
// answer the request is no reason to wait: the start goes on with gzip.
const pingBudget = 2 * time.Second

// startRoundTrip times the connection while the start goes on with discovery;
// the returned func waits for the answer, for the budget at most: whether the
// artifact should go as it is. It never fails the start.
func startRoundTrip(ctx context.Context, transport ExecTransport) func() bool {
	return startRoundTripWith(ctx, transport, time.Now)
}

// startRoundTripWith is startRoundTrip with its own clock.
func startRoundTripWith(ctx context.Context, transport ExecTransport, now func() time.Time) func() bool {
	done := make(chan bool, 1)
	timing, stop := context.WithTimeout(ctx, pingBudget)
	go func() {
		defer stop()
		var best time.Duration
		pinger, ok := transport.(Pinger)
		if ok {
			best, ok = timeRoundTrips(timing, pinger, now)
		}
		done <- ok && best < rawRoundTrip
	}()
	return func() bool {
		// The answer is sent before the timing ends, so it is taken first: when
		// it and the end of the timing are both ready, a select would take
		// either, and a fast link would be sent as gzip half of the time.
		select {
		case raw := <-done:
			return raw
		default:
		}
		select {
		case raw := <-done:
			return raw
		case <-timing.Done():
			select {
			case raw := <-done:
				return raw
			default:
				return false
			}
		}
	}
}
