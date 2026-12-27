package protocol

import (
	"context"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// A caller's deadline beyond what the broker accepts is cut to the limit, so
// a long host deadline (an SDK's ten minutes) never turns a request into
// "request exceeds limits".
func TestLongDeadlineIsCutToTheProtocolLimit(t *testing.T) {
	t.Parallel()
	for _, wait := range []time.Duration{10 * time.Minute, 300*time.Second + time.Millisecond, 1000 * time.Hour} {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		request, err := requestWithDeadline(ctx, &v1.Request{Probe: "host.metrics"})
		cancel()
		if err != nil || request.GetTimeoutMs() != MaxRequestTimeoutMs {
			t.Fatalf("%v: timeout %d, err %v", wait, request.GetTimeoutMs(), err)
		}
	}
}

func TestShortDeadlineAndShorterTimeoutStay(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := requestWithDeadline(ctx, &v1.Request{Probe: "host.metrics"})
	if err != nil || request.GetTimeoutMs() == 0 || request.GetTimeoutMs() > 10000 {
		t.Fatalf("timeout %d, err %v", request.GetTimeoutMs(), err)
	}
	request, err = requestWithDeadline(ctx, &v1.Request{Probe: "host.metrics", TimeoutMs: 500})
	if err != nil || request.GetTimeoutMs() != 500 {
		t.Fatalf("own timeout %d, err %v", request.GetTimeoutMs(), err)
	}
	request, err = requestWithDeadline(context.Background(), &v1.Request{Probe: "host.metrics"})
	if err != nil || request.GetTimeoutMs() != 0 {
		t.Fatalf("no deadline %d, err %v", request.GetTimeoutMs(), err)
	}
}
