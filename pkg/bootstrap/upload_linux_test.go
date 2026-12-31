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
		"df", "sleep", "ln", "gzip",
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
	tr.through = 2 * 32 << 10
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
	if failure.Sent != tr.through || failure.Total != big.wire() {
		t.Errorf("stalled at %d of %d bytes, want %d of %d", failure.Sent, failure.Total, tr.through, big.wire())
	}
	if took < time.Second || took > 8*time.Second {
		t.Errorf("failed after %s with a 1s idle limit", took)
	}
	for _, advice := range []string{"noexec", "free space", "no space"} {
		if strings.Contains(strings.ToLower(e.lastErr.Error()), advice) {
			t.Errorf("a stalled link is worded as %q: %v", advice, e.lastErr)
		}
	}
	e.verify()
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
	e.verify()
}

func TestUploadIsGzipWhenTheNodeHasGzip(t *testing.T) {
	t.Parallel()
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
	phases := map[bootstrap.Phase]bool{}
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
	e.verify()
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
	e.verify()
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
	e.verify()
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
	e.verify()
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
	e.verify()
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
	e.verify()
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
	e.verify()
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
	real, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("no sha256sum")
	}
	e.nodePath = nodePathWithout(t, map[string]string{"sha256sum": "#!/bin/sh\nsleep 3\nexec " + real + " \"$@\"\n"})
	e.options = func(o *bootstrap.ExecOptions) { o.VerifyTimeout = time.Second }
	big := e.large()
	if got := e.runOnce(e.transport(), big); got != outcomeRefused {
		t.Fatalf("outcome %s with a slow check", got)
	}
	failure := uploadFailure(t, e.lastErr)
	if failure.Kind != bootstrap.FailCheckSlow || failure.Sent != failure.Total || failure.Total != big.wire() {
		t.Errorf("failure %+v: %v", failure, e.lastErr)
	}
	e.verify()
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
	e.verify()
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
	e.verify()
}

// The writer hook sees the artifact stream and nothing else, and can pace it.
func TestUploadWriterHookSeesTheUploadOnly(t *testing.T) {
	t.Parallel()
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
	e.verify()
}
