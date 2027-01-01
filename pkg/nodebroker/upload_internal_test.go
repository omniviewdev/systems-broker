package nodebroker

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
)

func uploadFailure(kind bootstrap.FailureKind, sent int64) error {
	return startFailure("node1", &bootstrap.Error{Stage: "upload", Err: &bootstrap.Failure{
		Kind: kind, Sent: sent, Total: 6_200_000, Elapsed: 62 * time.Second, Limit: 30 * time.Second,
	}})
}

// requireHidden fails when text holds any of the node's words that must not reach a person.
func requireHidden(t *testing.T, text string, hidden ...string) {
	t.Helper()
	for _, word := range hidden {
		if word != "" && strings.Contains(text, word) {
			t.Errorf("the node's text %q reached the person:\n%s", word, text)
		}
	}
}

// The words follow the cause that was proved. Advice about noexec or free
// space is given only for the causes where the node said so, and no text of
// the node reaches the person.
func TestFailureWordsFollowTheProvedCause(t *testing.T) {
	t.Parallel()
	const hostile = "noexec free space no space left on device"
	cases := []struct {
		name         string
		err          error
		want         []string
		hidden       string
		noexec, room bool
	}{
		{
			name: "stalled link",
			err: startFailure("node1", &bootstrap.Error{Stage: "upload", Err: &bootstrap.Failure{
				Kind: bootstrap.FailStalled, Sent: 1_900_000, Total: 6_200_000, Elapsed: 62 * time.Second,
				Limit: 94 * time.Second, Block: 262_144,
			}}),
			want: []string{
				"stalled",
				"no complete block (262144 bytes) reached the node within 1m34s",
				"1.9 MB of 6.2 MB",
				"1m2s",
				"slow or was interrupted",
			},
		},
		{
			name: "broker ended",
			err: startFailure("node1", &bootstrap.Error{Stage: "start", Err: &bootstrap.Failure{
				Kind: bootstrap.FailBrokerExited, ExitStatus: 1, StderrTail: "cannot open the socket",
			}}),
			want: []string{
				"The broker on node1 ended before it answered with exit status 1; its last words are in the log",
			},
			hidden: "cannot open the socket",
		},
		{
			name: "too slow", err: uploadFailure(bootstrap.FailTooSlow, 5_000_000),
			want: []string{"did not finish within 30s", "5.0 MB of 6.2 MB"},
		},
		{
			name: "connection lost",
			err: startFailure("node1", &bootstrap.Error{Stage: "upload", Err: &bootstrap.Failure{
				Kind:    bootstrap.FailConnectionLost,
				Sent:    100,
				Total:   6_200_000,
				Elapsed: time.Second,
				Err:     errors.New(hostile),
			}}),
			want: []string{"connection to node1 ended", "100 B of 6.2 MB"},
		},
		{
			name:   "no exec directory",
			err:    uploadFailure(bootstrap.FailNoDeployDir, 0),
			noexec: true,
			want:   []string{"run programs"},
		},
		{
			name: "no space",
			err:  uploadFailure(bootstrap.FailNoSpace, 3_000_000),
			room: true,
			want: []string{"no space left", "3.0 MB of 6.2 MB"},
		},
		{name: "integrity", err: uploadFailure(bootstrap.FailIntegrity, 6_200_000), want: []string{"checksum"}},
		{
			name: "missing tool",
			err: startFailure(
				"node1",
				&bootstrap.Error{
					Stage: "prepare",
					Err:   &bootstrap.Failure{Kind: bootstrap.FailMissingTool, Tool: "wc"},
				},
			),
			want: []string{"lacks a tool", "wc"},
		},
		{
			// Without a proved cause there is no advice about either.
			name: "unknown end of the script",
			err:  startFailure("node1", &bootstrap.Error{Stage: "prepare", Err: errors.New("EOF"), Stderr: hostile}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failure, _ := errors.AsType[*sshaccess.Error](tc.err)
			text := failure.Message + "\n" + failure.Suggestion
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("missing %q in:\n%s", want, text)
				}
			}
			if got := strings.Contains(text, "noexec"); got != tc.noexec {
				t.Errorf("noexec advice %v, want %v in:\n%s", got, tc.noexec, text)
			}
			if got := strings.Contains(strings.ToLower(text), "free space") ||
				strings.Contains(text, "no space"); got != tc.room {
				t.Errorf("space words %v, want %v in:\n%s", got, tc.room, text)
			}
			requireHidden(t, text, tc.hidden, hostile)
		})
	}
}

// Link failures pass by the back-off; every refusal that a retry would only
// repeat waits for the person, the cache budget and the local integrity check
// included.
func TestLinkFailuresPassAndDeterministicRefusalsWait(t *testing.T) {
	t.Parallel()
	passes := []error{
		uploadFailure(bootstrap.FailStalled, 1),
		uploadFailure(bootstrap.FailTooSlow, 1),
		uploadFailure(bootstrap.FailConnectionLost, 1),
		startFailure("node1", &bootstrap.Error{Stage: "start", Err: errors.New("closed")}),
		startFailure("node1", &bootstrap.Error{Stage: "transport", Err: errors.New("closed")}),
		startFailure("node1", &bootstrap.Error{Stage: "remote integrity", Err: context.DeadlineExceeded}),
	}
	waits := []error{
		uploadFailure(bootstrap.FailNoDeployDir, 0),
		uploadFailure(bootstrap.FailNoSpace, 1),
		uploadFailure(bootstrap.FailIntegrity, 1),
		uploadFailure(bootstrap.FailWrite, 1),
		uploadFailure(bootstrap.FailMissingTool, 0),
		uploadFailure(bootstrap.FailCheckSlow, 6_200_000),
		startFailure(
			"node1",
			&bootstrap.Error{Stage: "cache", Err: errors.New("artifact exceeds per-slot cache byte budget")},
		),
		startFailure(
			"node1",
			&bootstrap.Error{Stage: "local integrity", Err: errors.New("local artifact SHA256 mismatch")},
		),
		startFailure(
			"node1",
			&bootstrap.Error{Stage: "artifact", Err: errors.New("artifact exceeds MaxArtifactBytes")},
		),
	}
	for _, err := range passes {
		if !passing(err) {
			t.Errorf("waits for the person: %v", err)
		}
	}
	for _, err := range waits {
		if passing(err) {
			t.Errorf("tried again by itself: %v", err)
		}
	}
}

// A page must not start a large upload again and again: after two failed
// uploads in a row the node waits for the person, though each failure was the
// link's. Another node is not blocked, a failure before the upload does not
// count, and the person's Retry starts at once.
func TestTwoFailedUploadsWaitForThePerson(t *testing.T) {
	t.Parallel()
	e, c := uploadingEnv(t, uploadFailure(bootstrap.FailStalled, 1_000_000))
	acquire := func(node string) {
		_, _ = e.b.Acquire(context.Background(), node)
	}
	acquire("node1")
	if s := e.b.Status("node1"); s.NeedsRetry || s.RetryAt.IsZero() {
		t.Fatalf("after one failed upload: %+v, want a retry by the back-off", s)
	}
	c.Add(10 * time.Second)
	acquire("node1")
	if s := e.b.Status("node1"); !s.NeedsRetry {
		t.Fatalf("after two failed uploads: %+v, want the person's retry", s)
	}
	opens := e.opens.Load()
	for range 3 {
		c.Add(time.Hour)
		acquire("node1")
	}
	if e.opens.Load() != opens {
		t.Fatalf("%d more starts after the wait began", e.opens.Load()-opens)
	}
	acquire("node2")
	if s := e.b.Status("node2"); s.NeedsRetry || e.opens.Load() != opens+1 {
		t.Fatalf("another node: %+v with %d starts", s, e.opens.Load()-opens)
	}
	e.b.Retry("node1")
	acquire("node1")
	if e.opens.Load() != opens+2 {
		t.Fatal("the person's Retry did not start at once")
	}
	if s := e.b.Status("node1"); s.NeedsRetry {
		t.Fatalf("Retry did not reset the count: %+v", s)
	}
}

// uploadingEnv is a failingEnv whose start has begun to send data when it fails.
func uploadingEnv(t *testing.T, failure error) (*brokerEnv, *clock) {
	t.Helper()
	e, c := failingEnv(t, failure)
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (conn, string, error) {
		e.opens.Add(1)
		reportProgress(ctx, bootstrap.Progress{Phase: bootstrap.PhaseUploading, Total: 100})
		return nil, "", failure
	}
	return e, c
}

// The rule is one: a start that began to send data and ended in no usable
// broker is a failed upload, whatever stopped it after the first byte: the
// node's slow check, or a handshake that failed after a good upload. After two
// the node waits for the person. A suspended computer does not count.
func TestEveryEndOfAnUploadingStartCountsAsAFailedUpload(t *testing.T) {
	t.Parallel()
	for name, failure := range map[string]error{
		"check slower than its limit":   uploadFailure(bootstrap.FailCheckSlow, 6_200_000),
		"handshake after a good upload": startFailure("node1", io.EOF),
		"handshake deadline":            startFailure("node1", context.DeadlineExceeded),
		"integrity":                     uploadFailure(bootstrap.FailIntegrity, 6_200_000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, c := uploadingEnv(t, failure)
			_, _ = e.b.Acquire(context.Background(), "node1")
			c.Add(time.Hour)
			_, _ = e.b.Acquire(context.Background(), "node1")
			if s := e.b.Status("node1"); !s.NeedsRetry {
				t.Fatalf("after two failed uploads: %+v", s)
			}
		})
	}
	e, c := uploadingEnv(t, uploadFailure(bootstrap.FailSuspended, 100))
	for range 4 {
		_, _ = e.b.Acquire(context.Background(), "node1")
		c.Add(time.Hour)
	}
	if s := e.b.Status("node1"); s.NeedsRetry {
		t.Fatalf("a suspended computer waits for the person: %+v", s)
	}
}

// A node whose gzip broke the upload gets its uploads raw afterwards.
func TestABrokenGzipMakesLaterUploadsRaw(t *testing.T) {
	t.Parallel()
	failure := startFailure("node1", &bootstrap.Error{Stage: "remote integrity", Err: &bootstrap.Failure{
		Kind: bootstrap.FailIntegrity, Compressed: true, Sent: 6, Total: 6,
	}})
	e, _ := uploadingEnv(t, failure)
	_, _ = e.b.Acquire(context.Background(), "node1")
	e.b.mu.Lock()
	raw := e.b.nodes["node1"].raw
	other := e.b.nodes["node2"] != nil
	e.b.mu.Unlock()
	if !raw || other {
		t.Fatalf("node1 raw %v, node2 touched %v", raw, other)
	}
}

func TestFailuresBeforeTheUploadDoNotCountAsFailedUploads(t *testing.T) {
	t.Parallel()
	e, c := failingEnv(t, startFailure("node1", &bootstrap.Error{Stage: "transport", Err: errors.New("closed")}))
	for range 4 {
		_, _ = e.b.Acquire(context.Background(), "node1")
		if s := e.b.Status("node1"); s.NeedsRetry {
			t.Fatalf("a failure before any upload waits for the person: %+v", s)
		}
		c.Add(time.Hour)
	}
}

// The start's own deadline no longer bounds the upload: a start that makes
// progress runs on past startTimeout, and only its steps have limits.
func TestAStartThatMakesProgressIsNotCutByStartTimeout(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	// The dial has a limit that is long beside any scheduling delay; the
	// upload runs past it, by the clock of the test and by no machine speed.
	e.b.startLimit = time.Second
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (conn, string, error) {
		if _, limited := ctx.Deadline(); limited {
			return nil, "", errors.New("the start has a deadline")
		}
		began := time.Now()
		for time.Since(began) < 1500*time.Millisecond {
			reportProgress(ctx, bootstrap.Progress{Phase: bootstrap.Phase(PhaseUploading), Sent: 1, Total: 5})
			select {
			case <-time.After(50 * time.Millisecond):
			case <-ctx.Done():
				return nil, "", ctx.Err()
			}
		}
		return newFakeBroker(), "v-test", nil
	}
	lease := acquireBroker(t, e.b, "node1")
	defer lease.Release()
	if s := e.b.Status("node1"); s.State != Ready || s.Phase != "" || s.BytesSent != 0 || s.BytesTotal != 0 {
		t.Fatalf("status after the start: %+v", s)
	}
}

// Status shows the phase and the bytes that arrived while a start runs, and
// the estimate follows; it can be read while the upload reports.
func TestStatusShowsTheProgressOfAStart(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	reported, release := make(chan struct{}), make(chan struct{})
	e.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (conn, string, error) {
		reportProgress(ctx, bootstrap.Progress{
			Phase: bootstrap.Phase(PhaseUploading), Sent: 2_000_000, Total: 6_000_000, Rate: 500_000, Compressed: true,
		})
		close(reported)
		var wg sync.WaitGroup
		for i := range 4 {
			wg.Go(func() {
				for j := range 200 {
					reportProgress(ctx, bootstrap.Progress{
						Phase: bootstrap.Phase(
							PhaseUploading,
						),
						Sent:  2_000_000 + int64(i*200+j),
						Total: 6_000_000,
						Rate:  500_000,
					})
				}
			})
		}
		wg.Wait()
		<-release
		return newFakeBroker(), "v-test", nil
	}
	done := make(chan *Lease, 1)
	go func() { done <- acquireBroker(t, e.b, "node1") }()
	<-reported
	var s Status
	for range 50 {
		if s = e.b.Status("node1"); s.State != Starting || s.Phase != PhaseUploading {
			t.Fatalf("status during the start: %+v", s)
		}
	}
	if s.BytesTotal != 6_000_000 || s.BytesSent < 2_000_000 || s.BytesSent > 2_000_800 {
		t.Fatalf("bytes %d of %d", s.BytesSent, s.BytesTotal)
	}
	if got := s.Estimate(); got < 7*time.Second || got > 9*time.Second {
		t.Fatalf("estimate %v for %d bytes at %.0f B/s", got, s.BytesTotal-s.BytesSent, s.Rate)
	}
	close(release)
	(<-done).Release()
	if s = e.b.Status("node1"); s.State != Ready || s.Estimate() != 0 || s.BytesTotal != 0 {
		t.Fatalf("status after the start: %+v", s)
	}
}

// deploy takes the node's raw flag into the deployment's options; a gzip that
// failed once is not used again.
func TestDeployOptionsHonourARawNode(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	ctx := context.Background()
	options, _ := e.b.deployOptions(ctx, "node1", &Bundle{}, "owner-owner", nil, Grants{}, nil, nil, nil)
	if options.NoCompression {
		t.Fatal("compression is off for a node with no failure")
	}
	e.b.mu.Lock()
	e.b.node("node1").raw = true
	e.b.mu.Unlock()
	options, _ = e.b.deployOptions(ctx, "node1", &Bundle{}, "owner-owner", nil, Grants{}, nil, nil, nil)
	if !options.NoCompression {
		t.Fatal("a node whose gzip failed still gets gzip")
	}
	if other, _ := e.b.deployOptions(
		ctx,
		"node2",
		&Bundle{},
		"owner-owner",
		nil,
		Grants{},
		nil,
		nil,
		nil,
	); other.NoCompression {
		t.Fatal("another node got the raw flag")
	}
}

// A slow check of a kept copy costs no upload: it passes by the back-off and
// is not a failed upload.
func TestSlowCheckOfAKeptCopyMayPass(t *testing.T) {
	t.Parallel()
	err := startFailure("node1", &bootstrap.Error{Stage: "remote integrity", Err: &bootstrap.Failure{
		Kind: bootstrap.FailKeptSlow, Limit: 2 * time.Minute,
	}})
	if !passing(err) {
		t.Fatal("a slow check of a kept copy waits for the person")
	}
	failure, _ := errors.AsType[*sshaccess.Error](err)
	if strings.Contains(failure.Message, "arrived") || !strings.Contains(failure.Message, "kept") {
		t.Fatalf("words: %s", failure.Message)
	}
	e, c := failingEnv(t, err)
	for range 3 {
		_, _ = e.b.Acquire(context.Background(), "node1")
		c.Add(time.Hour)
	}
	if s := e.b.Status("node1"); s.NeedsRetry {
		t.Fatalf("%+v", s)
	}
}

// A start that waits for its place among the uploads ends at once when its
// connection ends, as a passing failure that is not a failed upload.
func TestWaitForAnUploadPlaceEndsWithTheConnection(t *testing.T) {
	t.Parallel()
	e := newBrokerEnv(t)
	e.b.uploads <- struct{}{} // every place is taken
	ended := make(chan struct{})
	options, _ := e.b.deployOptions(
		context.Background(),
		"node1",
		&Bundle{},
		"owner-owner",
		nil,
		Grants{},
		nil,
		nil,
		ended,
	)
	done := make(chan error, 1)
	go func() {
		_, err := options.BeforeUpload(context.Background())
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the wait ended with no cause: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(ended)
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the wait went on after the connection ended")
	}
	failure, ok := errors.AsType[*bootstrap.Failure](err)
	if !ok || failure.Kind != bootstrap.FailConnectionLost || !failure.Link() {
		t.Fatalf("%v", err)
	}
	// Waiting is not uploading: tried again by the back-off, never counted.
	lost := startFailure("node1", &bootstrap.Error{Stage: "upload", Err: failure})
	env, clock := failingEnv(t, lost)
	env.b.open = func(ctx, _ context.Context, _ string, _ *sshaccess.Lease) (conn, string, error) {
		env.opens.Add(1)
		reportProgress(ctx, bootstrap.Progress{Phase: bootstrap.Phase(PhaseWaiting)})
		return nil, "", lost
	}
	for range 4 {
		_, _ = env.b.Acquire(context.Background(), "node1")
		clock.Add(time.Hour)
	}
	if s := env.b.Status("node1"); s.NeedsRetry {
		t.Fatalf("a lost connection while waiting waits for the person: %+v", s)
	}
}
