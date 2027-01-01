package bootstrap_test

import (
	"context"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

// pingingTransport is a hostile transport that can time a round trip.
type pingingTransport struct {
	*hostileTransport

	delay time.Duration
}

func (p *pingingTransport) Ping(ctx context.Context) error {
	if p.delay == 0 {
		return nil
	}
	select {
	case <-time.After(p.delay):
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// The form of the upload follows the round trip of the connection, and only the
// form: a local link sends the artifact as it is, any other gzip when it is
// smaller, a transport that cannot ping gzip too, and a node without gzip the
// artifact.
func TestUploadFormFollowsTheRoundTrip(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		delay      time.Duration
		noPing     bool
		noGzip     bool
		compressed bool
	}{
		"local":         {delay: 0, compressed: false},
		"far":           {delay: 30 * time.Millisecond, compressed: true},
		"cannot ping":   {noPing: true, compressed: true},
		"local no gzip": {delay: 0, noGzip: true, compressed: false},
		"far no gzip":   {delay: 30 * time.Millisecond, noGzip: true, compressed: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			setup := func(e *hostileEnv) {
				if tc.noGzip {
					e.nodePath = nodePathWithout(t, nil, "gzip")
				}
			}
			startAndCheckForm(t, tc.compressed, setup, func(tr *hostileTransport) bootstrap.ExecTransport {
				if tc.noPing {
					return tr
				}
				return &pingingTransport{hostileTransport: tr, delay: tc.delay}
			})
		})
	}
}

// startAndCheckForm starts the large artifact and checks which form went.
func startAndCheckForm(
	t *testing.T, compressed bool, setup func(*hostileEnv), wrap func(*hostileTransport) bootstrap.ExecTransport,
) {
	t.Helper()
	// A machine that is busy for 10 ms at the wrong moment makes a local link
	// look far: a start that is meant to be raw gets three tries, each on a
	// fresh node (a second start on the same one would find the program there).
	for try := range 3 {
		e := newUploadEnv(t, nil)
		setup(e)
		var tr *hostileTransport
		e.options = func(o *bootstrap.ExecOptions) {
			o.Open = func(context.Context) (bootstrap.ExecTransport, error) { return wrap(tr), nil }
		}
		large := e.large()
		tr = e.transport()
		conn, err := e.start(t.Context(), tr, large)
		if err != nil {
			t.Fatal(err)
		}
		if conn.Compressed != compressed && try < 2 {
			e.closeConnection(conn)
			continue
		}
		e.expectTag(conn, large)
		if conn.Compressed != compressed {
			t.Errorf("compressed %v, want %v", conn.Compressed, compressed)
		}
		want := large.size
		if compressed {
			want = large.wire()
		}
		if conn.Uploaded != want {
			t.Errorf("uploaded %d bytes, want %d", conn.Uploaded, want)
		}
		e.closeConnection(conn)
		e.check()
		return
	}
}

// The invariant holds for a head that reads ahead, as busybox and BSD do.
func TestUploadWithAHeadThatReadsAheadStillWorks(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, map[string]string{"head": readAheadHead(t)})
	if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// A server that never answers the timing request holds the start for the
// timing's budget at most, and the start then goes on as gzip.
func TestUploadGoesOnWhenTheServerNeverAnswersThePing(t *testing.T) {
	t.Parallel()
	began := time.Now()
	startAndCheckForm(t, true, func(*hostileEnv) {}, func(tr *hostileTransport) bootstrap.ExecTransport {
		return &pingingTransport{hostileTransport: tr, delay: time.Hour}
	})
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the start took %s with a server that does not answer the ping", took)
	}
}

// The time that the caller's writer holds the upload back counts into
// UploadTimeout, and the failure says how much of the time it was.
func TestTooSlowUploadNamesTheTimeTheWriterHeldItBack(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 500 * time.Millisecond // held: no stall
		o.UploadTimeout = 1200 * time.Millisecond
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer {
			return &pausingWriter{w: w, pause: 3 * time.Second}
		}
	}
	if got := e.runOnce(e.transport(), e.large()); got != outcomeRefused {
		t.Fatalf("outcome %s", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailTooSlow || failure.Held < 500*time.Millisecond || failure.Held > 2*time.Second {
		t.Errorf("failure %+v: %v", failure, e.lastErr)
	}
	e.check()
}

// The client sends nothing after the last byte until the node says RUN, so
// that a reader that reads ahead has nothing to take from the broker's input.
func TestUploadSendsNothingAfterTheLastByteUntilRun(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	tr := e.transport()
	var sent, atRun atomic.Int64
	tr.onUpload = func(n int64) { sent.Store(n) }
	tr.onLine = onceAt("SB1 RUN", func() { atRun.Store(sent.Load()) })
	if got := e.runOnce(tr, e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	if got, want := atRun.Load(), e.large().wire(); got != want {
		t.Errorf("%d bytes had gone when the node said RUN, want exactly the upload of %d", got, want)
	}
	e.check()
}

// A link that stops after a good start is a stall, with the bytes that arrived,
// not "all bytes arrived" and a slow check: the node's file is the only proof.
func TestUploadThatStopsAfterAFastStartIsAStall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	large := e.large()
	tr := e.transport()
	tr.through = large.wire() * 3 / 4 // the rest is accepted by the window and never arrives
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = time.Second
		o.VerifyTimeout = time.Second
		o.UploadTimeout = time.Minute
	}
	began := time.Now()
	if got := e.runOnce(tr, large); got != outcomeRefused {
		t.Fatalf("outcome %s", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailStalled || failure.Sent > tr.through || failure.Sent >= failure.Total {
		t.Errorf("failure %+v: %v", failure, e.lastErr)
	}
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the stall was found after %s", took)
	}
	e.check()
}

// switchingWriter gives the channel fast at first and then only rate bytes a
// second, as a link that slows down in the middle.
type switchingWriter struct {
	w      io.Writer
	fast   int
	rate   int
	passed int
}

func (s *switchingWriter) Write(p []byte) (int, error) {
	if s.passed >= s.fast {
		time.Sleep(time.Duration(len(p)) * time.Second / time.Duration(s.rate))
	}
	s.passed += len(p)
	return s.w.Write(p)
}

// A link that slows down after a fast start still passes while the file grows:
// the idle limit is the file's growth, not the window's acceptance.
func TestUploadThatSlowsDownAfterAFastStartPasses(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 3 * time.Second
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer {
			return &switchingWriter{w: w, fast: 100_000, rate: 40_000}
		}
	}
	began := time.Now()
	if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	if took := time.Since(began); took < 2*time.Second {
		t.Errorf("the upload took %s: the slow part did not slow it", took)
	}
	e.check()
}

// Cancelling the context in the middle of an upload ends the start at once and
// leaves nothing on the node.
func TestUploadCancelledInTheMiddleLeavesNothing(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	large := e.large()
	tr := e.transport()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr.onUpload = func(sent int64) {
		if sent >= large.wire()/2 {
			cancel()
		}
	}
	began := time.Now()
	if _, err := e.start(ctx, tr, large); err == nil {
		t.Fatal("a cancelled start succeeded")
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the cancel took %s to end the start", took)
	}
	e.waitQuiet(tr)
	e.check()
}
