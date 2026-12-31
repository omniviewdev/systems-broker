package bootstrap

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// runGzipUpload sends payload as the gzip form that the node asked for, and
// returns the status lines until the script ends, with its exit error.
func runGzipUpload(t *testing.T, fixture, payload []byte, prefix string) ([]string, string, error) {
	t.Helper()
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	o := localOptions(t, base)
	token := strings.Repeat("a", 64)
	d := prepareLocalScript(t, o, token, fixture, int64(len(payload)), homePrefix(t)+prefix)
	line, err := statusLine(d.stdout)
	want := "SB1 UPLOAD " + token + " gzip " + strconv.Itoa(len(payload))
	if err != nil || line != want {
		text, _ := d.stderr.snapshot()
		t.Fatalf("status %q, want %q: %v %s", line, want, err, text)
	}
	lines := []string{line}
	go func() {
		_, _ = d.stdin.Write(framed(payload))
		_ = d.stdin.Close()
	}()
	for {
		line, err = statusLine(d.stdout)
		if err != nil {
			break
		}
		lines = append(lines, line)
	}
	exit := d.cmd.Wait()
	d.waited = true
	return lines, base, exit
}

// homePrefix sets HOME to an empty private home for the script, so that the
// home of whoever runs the tests is never read.
func homePrefix(t *testing.T) string {
	t.Helper()
	return "HOME=" + shellQuote(keptHome(t)) + "\nexport HOME\n"
}

func requireNoStage(t *testing.T, base string) {
	t.Helper()
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 0 {
		t.Errorf("the node left %v in its deployment directory (%v)", entries, err)
	}
}

// A decompression bomb stops at the artifact's size: the file system limit of
// the script's shell would kill an unbounded writer, so the failure must be the
// checksum, not a write error.
func TestScriptStopsADecompressionBomb(t *testing.T) {
	t.Parallel()
	zeros := make([]byte, 64<<20)
	bomb := gzipBytes(t, zeros)
	if len(bomb) > 200<<10 {
		t.Fatalf("test bomb too big: %d", len(bomb))
	}
	lines, base, exit := runGzipUpload(t, []byte(echoFixture), bomb, "ulimit -f 512\n")
	token := strings.Repeat("a", 64)
	if exit == nil || lines[len(lines)-1] != "SB1 FAIL "+token+" INTEGRITY" {
		t.Errorf("a bomb ended as %v after %q, want an integrity failure", exit, lines)
	}
	requireNoStage(t, base)
}

func TestScriptRefusesATruncatedGzipStream(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("# padding of the stand-in broker\n"), 2000)
	fixture := append([]byte(echoFixture), data...)
	whole := gzipBytes(t, fixture)
	lines, base, exit := runGzipUpload(t, fixture, whole[:len(whole)/2], "")
	token := strings.Repeat("a", 64)
	if exit == nil || lines[len(lines)-1] != "SB1 FAIL "+token+" INTEGRITY" {
		t.Errorf("a cut stream ended as %v after %q, want an integrity failure", exit, lines)
	}
	requireNoStage(t, base)
}

// The artifact's SHA-256 is of the unpacked bytes: another program's gzip
// stream of the same size is refused.
func TestScriptRefusesAnotherUnpackedArtifact(t *testing.T) {
	t.Parallel()
	other := bytes.Repeat([]byte("x"), len(echoFixture))
	lines, base, exit := runGzipUpload(t, []byte(echoFixture), gzipBytes(t, other), "")
	token := strings.Repeat("a", 64)
	if exit == nil || lines[len(lines)-1] != "SB1 FAIL "+token+" INTEGRITY" {
		t.Errorf("another artifact ended as %v after %q", exit, lines)
	}
	requireNoStage(t, base)
}

// Concatenated members that unpack to the artifact are the artifact.
func TestScriptAcceptsConcatenatedGzipMembers(t *testing.T) {
	t.Parallel()
	fixture := []byte(echoFixture)
	payload := append(gzipBytes(t, fixture[:10]), gzipBytes(t, fixture[10:])...)
	lines, _, _ := runGzipUpload(t, fixture, payload, "")
	token := strings.Repeat("a", 64)
	if len(lines) < 2 || lines[len(lines)-1] != "SB1 RUN "+token {
		t.Errorf("concatenated members ended after %q, want the start", lines)
	}
}

// A progress line is only sent for bytes that are in the file on the node.
func TestScriptReportsProgressByChunk(t *testing.T) {
	t.Parallel()
	data := make([]byte, 3*testFrame+100)
	for i := range data {
		data[i] = byte(i*7 + i>>8)
	}
	fixture := append([]byte(echoFixture), data...)
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("c", 64)
	d := prepareLocalScript(t, localOptions(t, base), token, fixture, 0, homePrefix(t))
	if line, err := statusLine(d.stdout); err != nil ||
		line != "SB1 UPLOAD "+token+" raw "+strconv.Itoa(len(fixture)) {
		t.Fatalf("status %q: %v", line, err)
	}
	// Half a chunk is sent: nothing is reported.
	if _, err := d.stdin.Write(append(frameHeader('D', testFrame), fixture[:testFrame/2]...)); err != nil {
		t.Fatal(err)
	}
	reported := make(chan string, 16)
	go func() {
		for {
			line, err := statusLine(d.stdout)
			if err != nil {
				close(reported)
				return
			}
			reported <- line
		}
	}()
	select {
	case line := <-reported:
		t.Fatalf("progress %q for half a chunk", line)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := d.stdin.Write(
		append(fixture[testFrame/2:testFrame:testFrame], framed(fixture[testFrame:])...),
	); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"SB1 PROGRESS " + token + " " + strconv.Itoa(testFrame),
		"SB1 PROGRESS " + token + " " + strconv.Itoa(2*testFrame),
		"SB1 PROGRESS " + token + " " + strconv.Itoa(3*testFrame),
		"SB1 PROGRESS " + token + " " + strconv.Itoa(len(fixture)),
		"SB1 RUN " + token,
	}
	for _, line := range want {
		select {
		case got := <-reported:
			if got != line {
				t.Fatalf("status %q, want %q", got, line)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q within 5s", line)
		}
	}
	_ = d.stdin.Close()
}

// A frozen process (suspended computer, SIGSTOP) is not a stalled link: the
// time it was frozen is forgiven. A stall of the same length with the watchdog
// running is not.
func TestWatchdogForgivesAFrozenProcess(t *testing.T) {
	t.Parallel()
	base := time.Now()
	var shift atomic.Int64
	now := func() time.Time { return base.Add(time.Duration(shift.Load())).Add(time.Since(base)) }
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	watch := newWatchdog(cancel, now, 5*time.Millisecond)
	defer watch.close()
	errStalled := errors.New("stalled")
	// A limit well above the sleeps below, so that a loaded or coarse-timer
	// machine cannot reach it before the clock jumps.
	watch.arm(time.Second, func() error { return errStalled })
	time.Sleep(30 * time.Millisecond)
	shift.Store(int64(time.Hour)) // the clock jumps: the process was frozen
	time.Sleep(80 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatalf("a frozen process ended the upload: %v", context.Cause(ctx))
	}
	if !watch.frozen.Load() {
		t.Error("the freeze was not noted, so a node's stall code would count as a slow link")
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("a real stall after the freeze did not end the upload")
	}
	if !errors.Is(context.Cause(ctx), errStalled) {
		t.Errorf("cause %v", context.Cause(ctx))
	}
}

func TestWatchdogHeldClockDoesNotRun(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	watch := newWatchdog(cancel, time.Now, 5*time.Millisecond)
	defer watch.close()
	watch.arm(100*time.Millisecond, func() error { return errors.New("idle") })
	watch.hold()
	time.Sleep(400 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("a held clock ended the upload")
	}
	watch.release()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a released clock never ended the upload")
	}
}

func TestStaleGzipTemporaryFilesGoAtTheNextCompression(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := bytes.Repeat([]byte("# the broker\n"), 5000)
	manifest := testManifest(data)
	artifact := &manifest.Artifacts[0]
	path := filepath.Join(dir, artifact.Name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	old, fresh := filepath.Join(dir, gzipCacheName+"tmp-old"), filepath.Join(dir, gzipCacheName+"tmp-fresh")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("cut"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, time.Now().Add(-48*time.Hour), time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	raw, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = compressedArtifact(t.Context(), dir, artifact, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(old); err == nil {
		t.Error("a two-day-old temporary file stayed")
	}
	if _, err = os.Stat(fresh); err != nil {
		t.Error("a fresh temporary file, which may be a compression in progress, was removed")
	}
}

func TestWatchdogProgressRenewsTheIdleLimitButNotTheAbsoluteOne(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	watch := newWatchdog(cancel, time.Now, 5*time.Millisecond)
	defer watch.close()
	errIdle, errAbsolute := errors.New("idle"), errors.New("absolute")
	watch.arm(5*time.Second, func() error { return errIdle })
	watch.absolute(600*time.Millisecond, func() error { return errAbsolute })
	began := time.Now()
	for time.Since(began) < 400*time.Millisecond {
		watch.touch()
		time.Sleep(20 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatalf("progress did not renew the idle limit: %v", context.Cause(ctx))
		}
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("the absolute limit did not end a steady upload")
	}
	if !errors.Is(context.Cause(ctx), errAbsolute) || time.Since(began) > 3*time.Second {
		t.Errorf("cause %v after %s", context.Cause(ctx), time.Since(began))
	}
}

// The compressed form is made once, kept next to the artifact, and used only
// while it unpacks to the artifact.
// requireKeptMode checks that the kept form is private where there are mode bits.
func requireKeptMode(t *testing.T, kept string) {
	t.Helper()
	info, err := os.Stat(kept)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("kept form: %v %v", info, err)
	}
}

// requireWritableByOthersRefused checks that a kept form that others can write
// is not trusted. Windows has no such mode bits.
func requireWritableByOthersRefused(t *testing.T, dir, kept string, artifact *Artifact) {
	t.Helper()
	if runtime.GOOS == "windows" {
		return
	}
	if err := os.Chmod(kept, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, ok := readKeptGzip(mustRoot(t, dir), gzipCacheName+artifact.SHA256, artifact); ok {
		t.Error("a world-writable kept form was used")
	}
}

func TestCompressedArtifactIsKeptAndChecked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := bytes.Repeat([]byte("# the broker\n"), 5000)
	manifest := testManifest(data)
	artifact := &manifest.Artifacts[0]
	if err := os.WriteFile(filepath.Join(dir, artifact.Name), data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.Open(filepath.Join(dir, artifact.Name))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	first, err := compressedArtifact(t.Context(), dir, artifact, raw)
	if err != nil || len(first) == 0 || len(first) >= len(data) || !unpacksTo(first, artifact) {
		t.Fatalf("compressed form: %d bytes, %v", len(first), err)
	}
	kept := filepath.Join(dir, gzipCacheName+artifact.SHA256)
	requireKeptMode(t, kept)
	// A crash that cut the kept file, and a file that another program wrote.
	for name, damage := range map[string][]byte{
		"truncated":  first[:len(first)/2],
		"other data": gzipBytes(t, bytes.Repeat([]byte("x"), len(data))),
		"empty":      nil,
	} {
		if err = os.WriteFile(kept, damage, 0o600); err != nil {
			t.Fatal(err)
		}
		again, againErr := compressedArtifact(t.Context(), dir, artifact, raw)
		if againErr != nil || !unpacksTo(again, artifact) {
			t.Errorf("%s: the damaged kept form was used: %v", name, againErr)
		}
		if healed, _ := os.ReadFile(kept); !unpacksTo(healed, artifact) {
			t.Errorf("%s: the kept form was not made anew", name)
		}
	}
	requireWritableByOthersRefused(t, dir, kept, artifact)
	// A directory that cannot take it still gives the form, in memory.
	if err = os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if err = os.Remove(kept); err == nil {
		t.Skip("directory permissions do not bind this user")
	}
	memory, err := compressedArtifact(t.Context(), dir, artifact, raw)
	if err != nil || !unpacksTo(memory, artifact) {
		t.Errorf("no form from a read-only directory: %v", err)
	}
}

func mustRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

// Data that does not shrink is sent as it is.
func TestCompressedArtifactSkipsWhatDoesNotShrink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := make([]byte, 64<<10)
	state := uint64(88172645463325252)
	for i := range data {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		data[i] = byte(state)
	}
	manifest := testManifest(data)
	artifact := &manifest.Artifacts[0]
	path := filepath.Join(dir, artifact.Name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	packed, err := compressedArtifact(t.Context(), dir, artifact, raw)
	if err != nil {
		t.Fatal(err)
	}
	if packed != nil {
		t.Errorf("a form of %d of %d bytes was offered", len(packed), artifact.Size)
	}
	if _, err = raw.Seek(0, io.SeekCurrent); err != nil {
		t.Errorf("raw file closed: %v", err)
	}
}

// A forgiven freeze ends when data reaches the node again, so a later stall
// is not worded as a suspended computer.
func TestFrozenEndsWhenDataArrivesAgain(t *testing.T) {
	t.Parallel()
	watch := newWatchdog(func(error) {}, time.Now, time.Second)
	defer watch.close()
	u := &upload{
		c:       &Connection{wd: watch},
		o:       &normalizedOptions{VerifyTimeout: time.Minute, MinLinkRate: defaultMinLinkRate},
		total:   100,
		release: func() {},
	}
	u.entered.Store(100)
	watch.frozen.Store(true)
	if !u.advance(100) {
		t.Fatal("progress refused")
	}
	if watch.frozen.Load() {
		t.Fatal("the freeze stayed after data arrived")
	}
}

type recordedStdin struct {
	mu   sync.Mutex
	data []byte
}

func (r *recordedStdin) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.data = append(r.data, p...)
	return len(p), nil
}
func (r *recordedStdin) Close() error { return nil }
func (r *recordedStdin) bytes() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.data...)
}

// The framer writes frames and signs of life and nothing after the last
// frame, not a K: the node hands its input to the broker then.
func TestFramerSendsNothingAfterTheLastFrame(t *testing.T) {
	t.Parallel()
	stdin := &recordedStdin{}
	watch := newWatchdog(func(error) {}, time.Now, time.Second)
	defer watch.close()
	u := &upload{
		c:     &Connection{wd: watch, stdin: stdin},
		o:     &normalizedOptions{MinLinkRate: defaultMinLinkRate},
		total: 40000,
	}
	u.nextFrame.Store(firstFrameBytes)
	f := &framer{u: u, remaining: 40000, born: time.Now()}
	stop, ended := make(chan struct{}), make(chan struct{})
	go f.alive(10*time.Millisecond, stop, ended) // a sign of life every 5 ms
	time.Sleep(30 * time.Millisecond)            // some K before the first frame
	data := bytes.Repeat([]byte{7}, 40000)
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond) // many ticks after the last frame
	close(stop)
	<-ended
	// Parse: K headers, then D frames, and not a byte more.
	stream, sent := stdin.bytes(), 0
	sawFrame := false
	for len(stream) > 0 {
		if len(stream) < frameHeaderBytes {
			t.Fatalf("a cut header of %d bytes", len(stream))
		}
		header := string(stream[:frameHeaderBytes])
		stream = stream[frameHeaderBytes:]
		switch header[0] {
		case 'K':
			if sawFrame && sent == 40000 {
				t.Fatal("a sign of life after the last frame")
			}
		case 'D':
			n, err := strconv.Atoi(header[1:])
			if err != nil || n <= 0 || n > len(stream) {
				t.Fatalf("frame header %q with %d bytes left", header, len(stream))
			}
			stream, sent, sawFrame = stream[n:], sent+n, true
		default:
			t.Fatalf("header %q", header)
		}
	}
	if sent != 40000 {
		t.Fatalf("%d bytes in frames, want 40000", sent)
	}
}

// The next frame follows how long the last took: small on a slow link, big on
// a fast one, within the limits.
func TestFrameSizeFollowsTheLink(t *testing.T) {
	t.Parallel()
	u := &upload{}
	now := time.Now()
	u.lastReport = now
	u.sizeNextFrame(16<<10, now.Add(2*time.Second)) // 8 kB/s
	if got := u.nextFrame.Load(); got != 8<<10 {
		t.Errorf("after a slow frame: %d", got)
	}
	u.sizeNextFrame(8<<10, now.Add(2*time.Second+time.Hour)) // a stall
	if got := u.nextFrame.Load(); got != minFrameBytes {
		t.Errorf("after a very slow frame: %d", got)
	}
	u.lastReport = now
	u.sizeNextFrame(16<<10, now.Add(time.Millisecond)) // a local pipe
	if got := u.nextFrame.Load(); got != 64<<10 {
		t.Errorf("after a fast frame: %d (at most four times the last)", got)
	}
	u.sizeNextFrame(maxFrameBytes, now.Add(2*time.Millisecond))
	if got := u.nextFrame.Load(); got != maxFrameBytes {
		t.Errorf("limit: %d", got)
	}
}

// The limit counts one block, not the whole window that the channel holds: a
// dead node is noticed within the idle limit and one biggest block's time.
func TestLimitCountsOneBlockNotTheWindow(t *testing.T) {
	t.Parallel()
	watch := newWatchdog(func(error) {}, time.Now, time.Second)
	defer watch.close()
	u := &upload{
		c: &Connection{wd: watch},
		o: &normalizedOptions{UploadIdleTimeout: 30 * time.Second, MinLinkRate: defaultMinLinkRate},
	}
	u.entered.Store(2 << 20)
	if got, want := u.limitNow(), 30*time.Second+64*time.Second; got != want {
		t.Errorf("limit %s with 2 MiB in the window, want %s", got, want)
	}
}
