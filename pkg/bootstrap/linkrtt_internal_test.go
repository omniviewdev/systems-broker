package bootstrap

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

// pingSequence answers its pings after the given delays, one after the other,
// and then after the last one for ever.
type pingSequence struct {
	delays []time.Duration
	next   atomic.Int32
}

func (p *pingSequence) Start(context.Context, []string, io.Writer) (ExecSession, error) {
	return nil, context.Canceled
}
func (p *pingSequence) Close() error { return nil }

func (p *pingSequence) Ping(ctx context.Context) error {
	i := int(p.next.Add(1)) - 1
	delay := p.delays[min(i, len(p.delays)-1)]
	select {
	case <-time.After(delay):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// The smallest of the round trips counts: one slow answer among fast ones (a
// busy moment of the client) does not turn a local link into a far one.
func TestSmallestRoundTripIsTheSmallest(t *testing.T) {
	t.Parallel()
	transport := &pingSequence{delays: []time.Duration{35 * time.Millisecond, time.Millisecond, 35 * time.Millisecond}}
	best, ok := smallestRoundTrip(t.Context(), transport)
	// A busy machine may delay the fast one a little; the others took 35 ms.
	if !ok || best >= 30*time.Millisecond {
		t.Errorf("round trip %s (%v), want the fast one of 1 ms", best, ok)
	}
}

// A server that never answers the request does not hold the start: after the
// budget the answer is "not local" (gzip), not an error.
func TestRoundTripThatIsNeverAnsweredEndsWithinItsBudget(t *testing.T) {
	t.Parallel()
	transport := &pingSequence{delays: []time.Duration{time.Hour}}
	began := time.Now()
	if startRoundTrip(t.Context(), transport)() {
		t.Error("a link that never answered was taken for local")
	}
	if took := time.Since(began); took < 1900*time.Millisecond || took > 3*time.Second {
		t.Errorf("the wait took %s, want about 2 s", took)
	}
}
