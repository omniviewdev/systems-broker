package bootstrap_test

// Upload by progress, run through the real POSIX script against local
// processes (see hostile_linux_test.go for the node model).
//
//	go test ./pkg/bootstrap/ -run Upload -v

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

func newUploadEnv(t *testing.T, chroot *hostileChroot) *hostileEnv {
	t.Helper()
	requireHostileTools(t)
	if chroot != nil {
		if reason := needChroot(nil); reason != "" {
			t.Skip(reason)
		}
	}
	return newHostileEnv(t, hostileLayouts[0], chroot)
}

func uploadFailure(t *testing.T, err error) *bootstrap.Failure {
	t.Helper()
	failure, ok := errors.AsType[*bootstrap.Failure](err)
	if !ok {
		t.Fatalf("want a bootstrap.Failure, got %v", err)
	}
	return failure
}

// nodePathWithout is a PATH of the tools that the deployment needs, with the
// named tools left out or replaced by a shim script.
func nodePathWithout(t *testing.T, shims map[string]string, leave ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{
		"sh", "uname", "find", "mkdir", "chmod", "mv", "rm", "wc", "head", "timeout", "ps", "sha256sum", "cat",
		"df", "sleep", "ln", "gzip", "date", "dd", "rmdir",
	} {
		if text, shimmed := shims[tool]; shimmed {
			if err := os.WriteFile(filepath.Join(dir, tool), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if slices.Contains(leave, tool) {
			continue
		}
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not on this machine", tool)
		}
		if err = os.Symlink(path, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type countWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countWriter) Write(p []byte) (int, error) {
	c.n.Add(int64(len(p)))
	return c.w.Write(p)
}

// A stalled link is told from a slow one by bytes that ARRIVE: the client's
// writes go on being accepted into the send window, but nothing reaches the
// node, and the start fails at the idle limit with the bytes that arrived.
func TestUploadStallsWithNoByteOnTheNode(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	big := e.large()
	tr := e.transport()
	// 64 KiB arrive; everything after only enters the window.
	tr.through = 64<<10 + 8
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = time.Second
		o.UploadTimeout = time.Minute
		o.BootstrapTimeout = 10 * time.Second
	}
	began := time.Now()
	got := e.runOnce(tr, big)
	took := time.Since(began)
	if got != outcomeRefused {
		t.Fatalf("outcome %s over a stalled link", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailStalled {
		t.Errorf("kind %q, want stalled: %v", failure.Kind, e.lastErr)
	}
	// A head that writes in blocks shows a little less than what arrived.
	if failure.Sent <= 0 || failure.Sent > tr.through || failure.Total != big.wire() {
		t.Errorf("stalled at %d of %d bytes, want some of the %d that arrived of %d",
			failure.Sent, failure.Total, tr.through, big.wire())
	}
	if took < time.Second || took > 8*time.Second {
		t.Errorf("failed after %s with a 1s idle limit", took)
	}
	for _, advice := range []string{"noexec", "free space", "no space"} {
		if strings.Contains(strings.ToLower(e.lastErr.Error()), advice) {
			t.Errorf("a stalled link is worded as %q: %v", advice, e.lastErr)
		}
	}
	e.check()
}

// A slow link that moves bytes steadily passes: only a stop ends it.
func TestUploadSlowButSteadyPasses(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	big := e.large()
	tr := e.transport()
	tr.onUpload = func(int64) { time.Sleep(150 * time.Millisecond) }
	e.options = func(o *bootstrap.ExecOptions) {
		// The whole upload takes longer than the idle limit; no single wait does.
		o.UploadIdleTimeout = 500 * time.Millisecond
		o.UploadTimeout = time.Minute
	}
	began := time.Now()
	if got := e.runOnce(tr, big); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	if took := time.Since(began); took < 500*time.Millisecond {
		t.Errorf("the upload took only %s; it must exceed the idle limit to prove anything", took)
	}
	e.check()
}

func TestUploadIsGzipWhenTheNodeHasGzip(t *testing.T) {
	t.Parallel()
	requireLocalGzip(t)
	e := newUploadEnv(t, nil)
	big := e.large()
	var progress []bootstrap.Progress
	e.options = func(o *bootstrap.ExecOptions) {
		o.OnProgress = func(p bootstrap.Progress) { progress = append(progress, p) }
	}
	tr := e.transport()
	conn, err := e.start(e.t.Context(), tr, big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	if !conn.Compressed || conn.Uploaded != big.wire() || conn.Uploaded >= big.size {
		t.Errorf("uploaded %d bytes (compressed %v), want the %d byte gzip form of %d", conn.Uploaded, conn.Compressed,
			big.wire(), big.size)
	}
	e.closeConnection(conn)
	var last bootstrap.Progress
	phases := make(map[bootstrap.Phase]bool)
	for _, p := range progress {
		if p.Sent > p.Total || p.Sent < last.Sent && p.Phase == bootstrap.PhaseUploading {
			t.Errorf("progress went wrong: %+v after %+v", p, last)
		}
		phases[p.Phase] = true
		last = p
	}
	if !phases[bootstrap.PhaseConnecting] || !phases[bootstrap.PhaseUploading] || !phases[bootstrap.PhaseVerifying] ||
		last.Sent != big.wire() {
		t.Errorf("phases %v, last %+v", phases, last)
	}
	e.check()
}

func TestUploadIsRawWithoutGzip(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, nil, "gzip")
	big := e.large()
	conn, err := e.start(e.t.Context(), e.transport(), big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	if conn.Compressed || conn.Uploaded != big.size {
		t.Errorf("uploaded %d bytes (compressed %v), want the %d raw bytes", conn.Uploaded, conn.Compressed, big.size)
	}
	e.closeConnection(conn)
	e.check()
}

// A gzip that cannot do a round trip is not used: the raw bytes go, and the
// words say nothing about gzip.
func TestUploadIsRawWithBrokenGzip(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, map[string]string{"gzip": "#!/bin/sh\nprintf 'garbage'\n"})
	big := e.large()
	conn, err := e.start(e.t.Context(), e.transport(), big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	if conn.Compressed || conn.Uploaded != big.size {
		t.Errorf("uploaded %d bytes (compressed %v), want the %d raw bytes", conn.Uploaded, conn.Compressed, big.size)
	}
	e.closeConnection(conn)
	e.check()
}

// A node that has no space says so: the cause is no space, not the link and
// not noexec.
func TestUploadToAFullDiskIsNoSpace(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, &hostileChroot{size: "256k"})
	huge := e.artifact("huge", 1<<20)
	if got := e.runOnce(e.transport(), huge); got != outcomeRefused {
		t.Fatalf("outcome %s on a full disk", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailNoSpace {
		t.Errorf("kind %q, want no_space: %v", failure.Kind, e.lastErr)
	}
	if failure.Total == 0 || failure.Sent >= failure.Total {
		t.Errorf("no space after %d of %d bytes", failure.Sent, failure.Total)
	}
	e.check()
}

// A node where every deployment directory is noexec says so by its code.
func TestUploadWithNoExecDirectoryIsNamed(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, &hostileChroot{size: "4m", homeNoexec: true})
	e.options = func(o *bootstrap.ExecOptions) { o.RemoteDirs = []string{e.nodeHome} }
	if got := e.runOnce(e.transport(), e.good); got != outcomeRefused {
		t.Fatalf("outcome %s with only a noexec directory", got)
	}
	if failure := uploadFailure(t, e.lastErr); failure.Kind != bootstrap.FailNoDeployDir || failure.Total != 0 {
		t.Errorf("failure %+v, want no_deploy_dir before any upload: %v", failure, e.lastErr)
	}
	e.check()
}

// A missing tool is named from the fixed list, with no upload.
func TestUploadWithoutAToolNamesIt(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, nil, "wc")
	if got := e.runOnce(e.transport(), e.good); got != outcomeRefused {
		t.Fatalf("outcome %s without wc", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailMissingTool || failure.Tool != "wc" || failure.Total != 0 {
		t.Errorf("failure %+v, want missing wc: %v", failure, e.lastErr)
	}
	e.check()
}

// A pacing writer's own wait is not the link's silence: a writer that holds
// the first chunk for longer than the idle limit does not end the upload as
// stalled, and a cancel ends its wait.
func TestUploadPacingWaitIsNotAStall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	big := e.large()
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 500 * time.Millisecond
		o.UploadTimeout = time.Minute
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer {
			// Longer than the idle limit, before the first byte.
			return &pausingWriter{w: w, pause: 800 * time.Millisecond}
		}
	}
	if got := e.runOnce(e.transport(), big); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// pausingWriter waits once, after `after` bytes have passed.
type pausingWriter struct {
	w      io.Writer
	pause  time.Duration
	after  int64
	passed atomic.Int64
	once   atomic.Bool
}

func (p *pausingWriter) Write(b []byte) (int, error) {
	if p.passed.Load() >= p.after && p.once.CompareAndSwap(false, true) {
		time.Sleep(p.pause)
	}
	p.passed.Add(int64(len(b)))
	return p.w.Write(b)
}

// Every byte arrived and the node's check takes longer than its limit: the
// words say so, with all bytes sent, and the upload is no stall.
func TestUploadCheckSlowerThanItsLimitIsNamed(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	realTool, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("no sha256sum")
	}
	e.nodePath = nodePathWithout(
		t,
		map[string]string{"sha256sum": "#!/bin/sh\nsleep 3\nexec " + realTool + " \"$@\"\n"},
	)
	e.options = func(o *bootstrap.ExecOptions) { o.VerifyTimeout = time.Second }
	big := e.large()
	if got := e.runOnce(e.transport(), big); got != outcomeRefused {
		t.Fatalf("outcome %s with a slow check", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailCheckSlow || failure.Sent != failure.Total || failure.Total != big.wire() {
		t.Errorf("failure %+v: %v", failure, e.lastErr)
	}
	e.check()
}

// The search for a directory that fails for lack of space says so, not noexec.
func TestUploadFullDiskInTheSearchIsNoSpace(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, &hostileChroot{size: "4k"})
	if got := e.runOnce(e.transport(), e.good); got != outcomeRefused {
		t.Fatalf("outcome %s on a full disk", got)
	}
	if failure := uploadFailure(t, e.lastErr); failure.Kind != bootstrap.FailNoSpace {
		t.Errorf("kind %q, want no_space: %v", failure.Kind, e.lastErr)
	}
	e.check()
}

func TestUploadNoCompressionSendsTheRawBytes(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) { o.NoCompression = true }
	big := e.large()
	conn, err := e.start(e.t.Context(), e.transport(), big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	if conn.Compressed || conn.Uploaded != big.size {
		t.Errorf("uploaded %d bytes (compressed %v), want the %d raw bytes", conn.Uploaded, conn.Compressed, big.size)
	}
	e.closeConnection(conn)
	e.check()
}

// The writer hook sees the artifact stream and nothing else, and can pace it.
func TestUploadWriterHookSeesTheUploadOnly(t *testing.T) {
	t.Parallel()
	requireLocalGzip(t)
	e := newUploadEnv(t, nil)
	big := e.large()
	var seen atomic.Int64
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer { return countWriter{w: w, n: &seen} }
	}
	conn, err := e.start(e.t.Context(), e.transport(), big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	e.closeConnection(conn)
	if got := seen.Load(); got != big.wire() {
		t.Errorf("the hook saw %d bytes, want the %d of the upload", got, big.wire())
	}
	e.check()
}

// arrivalWriter records the counts of the node that the upload passes to a writer that wants them.
type arrivalWriter struct {
	w    io.Writer
	mu   sync.Mutex
	seen []int64
}

func (a *arrivalWriter) Write(p []byte) (int, error) { return a.w.Write(p) }

func (a *arrivalWriter) Arrived(sent int64) {
	a.mu.Lock()
	a.seen = append(a.seen, sent)
	a.mu.Unlock()
}

// A writer of the hook that has Arrived is told each count of the node, growing, up to the
// whole upload: that is what the link delivered.
func TestUploadWriterIsToldTheCountsOfTheNode(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	big := e.large()
	aw := &arrivalWriter{}
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer { aw.w = w; return aw }
	}
	conn, err := e.start(e.t.Context(), e.transport(), big)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, big)
	e.closeConnection(conn)
	aw.mu.Lock()
	seen := slices.Clone(aw.seen)
	aw.mu.Unlock()
	if len(seen) == 0 || seen[len(seen)-1] != big.wire() || !slices.IsSorted(seen) {
		t.Fatalf("counts %v, want growing counts up to %d", seen, big.wire())
	}
	e.check()
}

// A pacing writer that holds the upload back, in the middle of it, for longer
// than the idle limit is no stall: the client knows that it waits, so its clock
// stands, and the node's own limit is only for a client that is gone.
func TestUploadPacingLongerThanTheNodesLimitIsNoStall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 500 * time.Millisecond // the node waits 1 s for a frame or a sign of life
		o.UploadTimeout = time.Minute
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer {
			return &pausingWriter{w: w, pause: 2500 * time.Millisecond, after: 100_000}
		}
	}
	if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// The same for the wait for a place among the uploads, which happens after
// the node asked for the artifact.
func TestUploadWaitForAPlaceLongerThanTheNodesLimitIsNoFailure(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 500 * time.Millisecond
		o.UploadTimeout = time.Minute
		o.BeforeUpload = func(ctx context.Context) (func(), error) {
			select {
			case <-time.After(2500 * time.Millisecond):
				return func() {}, nil
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			}
		}
	}
	if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// The context that the writer hook gets ends with the start, so that a
// throttling writer can stop on cancel.
func TestUploadWriterContextEndsOnCancel(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	ended := make(chan bool, 1)
	waiting := make(chan struct{})
	var once sync.Once
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadWriter = func(ctx context.Context, w io.Writer) io.Writer {
			return writerFunc(func(p []byte) (int, error) {
				once.Do(func() { close(waiting) })
				select {
				case <-ctx.Done():
					ended <- true
					return 0, context.Cause(ctx)
				case <-time.After(5 * time.Second):
					ended <- false
					return w.Write(p)
				}
			})
		}
	}
	ctx, cancel := context.WithCancel(e.t.Context())
	go func() { <-waiting; cancel() }()
	if _, err := e.start(ctx, e.transport(), e.large()); err == nil {
		t.Fatal("a cancelled start went on")
	}
	select {
	case ok := <-ended:
		if !ok {
			t.Fatal("the writer's context did not end on cancel")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the writer never ran")
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A slow check of a kept copy has its own kind: no upload was made or lost.
func TestKeptCopyCheckSlowerThanItsLimitIsNamed(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	realTool, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("no sha256sum")
	}
	e.seedEntry(e.good.data, 0o700)
	e.nodePath = nodePathWithout(
		t,
		map[string]string{"sha256sum": "#!/bin/sh\nsleep 3\nexec " + realTool + " \"$@\"\n"},
	)
	e.options = func(o *bootstrap.ExecOptions) { o.VerifyTimeout = time.Second }
	if got := e.runOnce(e.transport(), e.good); got != outcomeRefused {
		t.Fatalf("outcome %s with a slow check", got)
	}
	if failure := uploadFailure(t, e.lastErr); failure.Kind != bootstrap.FailKeptSlow || failure.Total != 0 {
		t.Errorf("failure %+v: %v", failure, e.lastErr)
	}
	e.check()
}

// A gzip that round-trips two bytes but unpacks a big stream to something else
// makes a consistent, wrong compressed form: the node says INTEGRITY, and the
// kept form is forgotten so that the next start makes it again.
func TestUploadIntegrityFailureForgetsTheKeptGzip(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	realTool, err := exec.LookPath("gzip")
	if err != nil {
		t.Skip("no gzip")
	}
	shim := "#!/bin/sh\nif [ \"$1\" = -dc ]; then\n  f=\"$0.tmp.$$\"; cat > \"$f\"\n  if [ \"$(wc -c < \"$f\")\" -lt 100 ]; then " + realTool + " -dc < \"$f\"; r=$?; rm -f \"$f\"; exit $r; fi\n  rm -f \"$f\"; printf wrong; exit 0\nfi\nexec " + realTool + " \"$@\"\n"
	e.nodePath = nodePathWithout(t, map[string]string{"gzip": shim})
	big := e.large()
	if got := e.runOnce(e.transport(), big); got != outcomeRefused {
		t.Fatalf("outcome %s", got)
	}
	if failure := uploadFailure(t, e.lastErr); failure.Kind != bootstrap.FailIntegrity || !failure.Compressed {
		t.Fatalf("failure %+v", failure)
	}
	matches, _ := filepath.Glob(filepath.Join(big.dir, ".sb-gzip-v1-*"))
	if len(matches) != 0 {
		t.Fatalf("the wrong compressed form is still kept: %v", matches)
	}
	e.check()
}

// readAheadHead is a head that reads ahead on a pipe, as busybox and BSD do:
// for a small read it takes a whole 4 KiB block that is there and gives back
// only what was asked for. A big read it does exactly.
func readAheadHead(t *testing.T) string {
	t.Helper()
	head, err := exec.LookPath("head")
	if err != nil {
		t.Skip("no head")
	}
	dd, err := exec.LookPath("dd")
	if err != nil {
		t.Skip("no dd")
	}
	return "#!/bin/sh\nif [ \"$1\" = -c ] && [ \"$#\" -eq 2 ] && [ \"$2\" -le 4096 ]; then\n  f=\"$0.$$\"\n" +
		"  " + dd + " bs=4096 count=1 of=\"$f\" 2>/dev/null\n" +
		"  " + head + " -c \"$2\" \"$f\"; rc=$?; rm -f \"$f\"; exit $rc\nfi\nexec " + head + " \"$@\"\n"
}

// overReadingHead is a head that takes whole 64 KiB chunks from a pipe until it
// holds the bytes asked for, and gives back the first ones: it takes more than
// it is asked for whenever more is there.
func overReadingHead(t *testing.T) string {
	t.Helper()
	head, err := exec.LookPath("head")
	if err != nil {
		t.Skip("no head")
	}
	dd, err := exec.LookPath("dd")
	if err != nil {
		t.Skip("no dd")
	}
	return "#!/bin/sh\nif [ \"$1\" = -c ] && [ \"$#\" -eq 2 ] && [ \"$2\" -gt 4096 ]; then\n  f=\"$0.$$\"\n  : > \"$f\"\n" +
		"  while [ \"$(wc -c < \"$f\")\" -lt \"$2\" ]; do\n    before=$(wc -c < \"$f\")\n" +
		"    " + dd + " bs=65536 count=1 2>/dev/null >> \"$f\"\n" +
		"    [ \"$(wc -c < \"$f\")\" -gt \"$before\" ] || break\n  done\n" +
		"  " + head + " -c \"$2\" \"$f\"; rc=$?; rm -f \"$f\"; exit $rc\nfi\nexec " + head + " \"$@\"\n"
}

// The invariant holds for a head that takes more than it is asked for, too.
func TestUploadWithAHeadThatReadsPastTheArtifactStillWorks(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, map[string]string{"head": overReadingHead(t)})
	if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// requireLocalGzip skips a test that needs a gzip on the machine that plays the node.
func requireLocalGzip(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("gzip"); err != nil {
		t.Skip("no gzip on this machine")
	}
}
