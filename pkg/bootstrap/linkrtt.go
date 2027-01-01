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
	best := time.Duration(-1)
	for range pingCount {
		began := time.Now()
		if err := pinger.Ping(ctx); err != nil {
			return 0, false
		}
		took := time.Since(began)
		if best < 0 || took < best {
			best = took
		}
		if took > farRoundTrip {
			break
		}
	}
	return best, true
}

// startRoundTrip times the connection while the start goes on with discovery;
// the returned func waits for the answer: whether the artifact should go as it is.
func startRoundTrip(ctx context.Context, transport ExecTransport) func() bool {
	done := make(chan bool, 1)
	go func() {
		best, ok := smallestRoundTrip(ctx, transport)
		done <- ok && best < rawRoundTrip
	}()
	return func() bool {
		select {
		case raw := <-done:
			return raw
		case <-ctx.Done():
			return false
		}
	}
}
