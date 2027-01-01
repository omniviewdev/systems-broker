package bootstrap

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// pingSequence answers its pings after the given delays, one after the other,
// and then after the last one for ever. It answers on a clock of its own that
// it moves by the delay, so that no timer decides.
type pingSequence struct {
	delays []time.Duration
	next   atomic.Int32
	now    atomic.Int64
}

func (p *pingSequence) Start(context.Context, []string, io.Writer) (ExecSession, error) {
	return nil, context.Canceled
}
func (p *pingSequence) Close() error { return nil }

func (p *pingSequence) Ping(ctx context.Context) error {
	i := int(p.next.Add(1)) - 1
	delay := p.delays[min(i, len(p.delays)-1)]
	if delay >= time.Minute {
		<-ctx.Done() // never answered
		return context.Cause(ctx)
	}
	p.now.Add(int64(delay))
	return nil
}

func (p *pingSequence) clock() time.Time { return time.Unix(0, p.now.Load()) }

// The smallest of the round trips counts: one slow answer among fast ones (a
// busy moment of the client) does not turn a local link into a far one.
func TestSmallestRoundTripIsTheSmallest(t *testing.T) {
	t.Parallel()
	transport := &pingSequence{delays: []time.Duration{35 * time.Millisecond, time.Millisecond, 35 * time.Millisecond}}
	best, ok := timeRoundTrips(t.Context(), transport, transport.clock)
	if !ok || best != time.Millisecond {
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

// The answer of a fast link is not lost to the end of the timing: the answer
// is there first, and the timing ends because it was given, so when the caller
// looks later both are ready. A select between them took either one, and about
// half of the fast links got gzip.
func TestRoundTripAnswerIsTakenBeforeTheEndOfTheTiming(t *testing.T) {
	t.Parallel()
	const links = 200
	results := make(chan bool, links)
	for range links {
		go func() {
			transport := &pingSequence{delays: []time.Duration{0}}
			wait := startRoundTripWith(t.Context(), transport, transport.clock)
			time.Sleep(50 * time.Millisecond) // the discovery takes longer than the ping
			results <- wait()
		}()
	}
	slow := 0
	for range links {
		if !<-results {
			slow++
		}
	}
	if slow != 0 {
		t.Errorf("%d of %d links that answered at once were taken for far", slow, links)
	}
}

// A negative MinLinkRate is ignored like the field itself.
func TestNegativeMinLinkRateIsIgnored(t *testing.T) {
	t.Parallel()
	options := testOptions()
	options.MinLinkRate = -5
	if _, err := normalize(options); err != nil {
		t.Errorf("a negative MinLinkRate was refused: %v", err)
	}
}

// The words of a failure at the absolute limit name the time that the caller
// held the upload back, when there was some.
func TestTooSlowWordsNameTheTimeTheCallerHeldTheUploadBack(t *testing.T) {
	t.Parallel()
	failure := &Failure{Kind: FailTooSlow, Limit: 15 * time.Minute, Total: 100, Sent: 40, Held: 90 * time.Second}
	if text := failure.Error(); !strings.Contains(text, "held it back for 1m30s") {
		t.Errorf("words %q", text)
	}
	failure.Held = 0
	if text := failure.Error(); strings.Contains(text, "held") {
		t.Errorf("words %q for an upload that was not held", text)
	}
}
