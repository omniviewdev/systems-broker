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
	// Two receive chunks (64 KiB) arrive; everything after only enters the window.
	tr.through = 16<<10 + 8 // the first frame arrives whole, the rest only enters the window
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
	if failure.Sent != 16<<10 || failure.Total != big.wire() {
		t.Errorf("stalled at %d of %d bytes, want %d of %d", failure.Sent, failure.Total, 16<<10, big.wire())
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
			// Longer than the idle limit, shorter than the node's own
			// receive limit of twice that.
			return &pausingWriter{w: w, pause: 800 * time.Millisecond}
		}
	}
	if got := e.runOnce(e.transport(), big); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

type pausingWriter struct {
	w     io.Writer
	pause time.Duration
	once  atomic.Bool
}

func (p *pausingWriter) Write(b []byte) (int, error) {
	if p.once.CompareAndSwap(false, true) {
		time.Sleep(p.pause)
	}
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

// A pacing writer that waits longer than the node's own limit is no stall: the
// client sends a sign of life while it waits, so the node's limit stays short.
func TestUploadPacingLongerThanTheNodesLimitIsNoStall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = 500 * time.Millisecond // the node waits 1 s for a frame or a sign of life
		o.UploadTimeout = time.Minute
		o.UploadWriter = func(_ context.Context, w io.Writer) io.Writer {
			return &pausingWriter{w: w, pause: 2500 * time.Millisecond}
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

// A slow link gets small frames: with an idle limit of a second and 60 kB/s,
// one frame of the biggest size would be silent for longer than the limit.
func TestUploadSlowLinkGetsSmallFrames(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	big := e.large()
	tr := e.transport()
	tr.beforeUpload = func(n int) { time.Sleep(time.Duration(n) * time.Second / 60_000) }
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = time.Second
		o.UploadTimeout = time.Minute
	}
	reports := 0
	prev := e.options
	e.options = func(o *bootstrap.ExecOptions) {
		prev(o)
		o.OnProgress = func(p bootstrap.Progress) {
			if p.Phase == bootstrap.PhaseUploading {
				reports++
			}
		}
	}
	if got := e.runOnce(tr, big); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	if reports < 8 {
		t.Errorf("%d progress reports for %d bytes at 60 kB/s: the frames are too big", reports, big.wire())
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

// A link that falls by a factor of 30 or more while a biggest block is on its
// way is no stall: a block has the idle limit and its size at the slowest link.
func TestUploadDropInTheMiddleOfABiggestBlockIsNoStall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	huge := e.artifact("drop", 1<<20)
	tr := e.transport()
	tr.trickle = func(sent int64) int64 {
		// Fast until 400 kB, so that blocks grow to their biggest, then 100 kB/s.
		if sent > 400<<10 {
			return 100_000
		}
		return 0
	}
	e.options = func(o *bootstrap.ExecOptions) {
		o.NoCompression = true
		o.UploadIdleTimeout = time.Second
		o.MinLinkRate = 50_000 // a 256 KiB block has 1 s + 5.2 s
		o.UploadTimeout = time.Minute
	}
	if got := e.runOnce(tr, huge); got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	e.check()
}

// A block that takes a little less than its limit passes; one that takes a
// little more is a stall, worded with its size and the time.
func TestUploadBlockJustBelowAndJustAboveItsLimit(t *testing.T) {
	t.Parallel()
	// The first block is 16 KiB: 2 s + 16384/50000 s = 2.33 s (the node's own limit
	// is 4 s + 0.33 s + 1 s, later than the client's).
	for name, tc := range map[string]struct {
		delay time.Duration
		stall bool
	}{
		"below": {delay: 1000 * time.Millisecond},
		"above": {delay: 3200 * time.Millisecond, stall: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newUploadEnv(t, nil)
			tr := e.transport()
			var once atomic.Bool
			tr.beforeUpload = func(int) {
				if once.CompareAndSwap(false, true) {
					time.Sleep(tc.delay)
				}
			}
			e.options = func(o *bootstrap.ExecOptions) {
				o.NoCompression = true
				o.UploadIdleTimeout = 2 * time.Second
				o.MinLinkRate = 50_000
				o.UploadTimeout = time.Minute
			}
			got := e.runOnce(tr, e.large())
			if !tc.stall {
				if got != outcomeUploaded {
					t.Fatalf("outcome %s: %v", got, e.lastErr)
				}
				e.check()
				return
			}
			failure := uploadFailure(t, e.lastErr)
			if failure.Kind != bootstrap.FailStalled || failure.Block != 16<<10 ||
				!strings.Contains(failure.Error(), "no complete block of 16384 bytes arrived within") {
				t.Fatalf("failure %+v: %v", failure, e.lastErr)
			}
			e.check()
		})
	}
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

// shortDD is a dd that does not know iflag=fullblock and so returns what one
// read gave, as a dd without the flag does on a pipe.
func shortDD(t *testing.T) string {
	t.Helper()
	dd, err := exec.LookPath("dd")
	if err != nil {
		t.Skip("no dd")
	}
	return "#!/bin/sh\nn=$#\nwhile [ \"$n\" -gt 0 ]; do a=$1; shift; " +
		"[ \"$a\" = iflag=fullblock ] || set -- \"$@\" \"$a\"; n=$((n - 1)); done\nexec " + dd + " \"$@\"\n"
}

// statusLines runs one start and returns the node's status lines.
func statusLines(t *testing.T, e *hostileEnv) (hostileOutcome, []string) {
	t.Helper()
	tr := e.transport()
	var mu sync.Mutex
	var lines []string
	tr.onLine = func(line string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, line)
	}
	outcome := e.runOnce(tr, e.large())
	mu.Lock()
	defer mu.Unlock()
	return outcome, slices.Clone(lines)
}

// A head that reads ahead is not used between frames: the node finds a dd that
// reads exactly and the upload goes by frames, with progress.
func TestUploadWithAHeadThatReadsAheadUsesAnExactReader(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, map[string]string{"head": readAheadHead(t)})
	got, lines := statusLines(t, e)
	if got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	text := strings.Join(lines, "\n")
	if strings.Contains(text, " stream") || !strings.Contains(text, "SB1 PROGRESS") {
		t.Errorf("the upload was not framed:\n%s", text)
	}
	e.check()
}

// With no reader that can be proven exact the node says "stream", and the
// upload is one unframed stream that one reader takes, as it always was.
func TestUploadWithNoExactReaderIsOneStream(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = nodePathWithout(t, map[string]string{"head": readAheadHead(t), "dd": shortDD(t)})
	got, lines := statusLines(t, e)
	if got != outcomeUploaded {
		t.Fatalf("outcome %s: %v", got, e.lastErr)
	}
	text := strings.Join(lines, "\n")
	if !strings.Contains(text, " stream") || strings.Contains(text, "SB1 PROGRESS") {
		t.Errorf("the upload was not a stream:\n%s", text)
	}
	e.check()
}

// A node whose timeout does not work (macOS has none) sets no limit of its
// own, and one that wants the old busybox order (-t seconds) gets it.
func TestUploadAdaptsToTheNodesTimeout(t *testing.T) {
	t.Parallel()
	realTimeout, err := exec.LookPath("timeout")
	if err != nil {
		t.Skip("no timeout")
	}
	for name, shim := range map[string]string{
		"broken":            "#!/bin/sh\nexit 1\n",
		"old-busybox-order": "#!/bin/sh\n[ \"$1\" = -t ] || exit 1\nshift\nexec " + realTimeout + " \"$@\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newUploadEnv(t, nil)
			e.nodePath = nodePathWithout(t, map[string]string{"timeout": shim})
			if got := e.runOnce(e.transport(), e.large()); got != outcomeUploaded {
				t.Fatalf("outcome %s: %v", got, e.lastErr)
			}
			e.check()
		})
	}
}

// requireLocalGzip skips a test that needs a gzip on the machine that plays the node.
func requireLocalGzip(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("gzip"); err != nil {
		t.Skip("no gzip on this machine")
	}
}
