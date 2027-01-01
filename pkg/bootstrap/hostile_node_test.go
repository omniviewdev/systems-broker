package bootstrap_test

// C8-node of the kept-broker contract: hostile node answers. Part of the
// hostile harness (see hostile_linux_test.go); run with
//
//	go test ./pkg/bootstrap/ -run Hostile -v
//
// The node here is a fake in Go that answers with hostile bytes. The client
// must refuse within its deadline, send no artifact byte before a valid
// upload request, read no more than its status bound, and close the
// transport.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

var errFakeNodeClosed = errors.New("fake node channel closed")

func TestHostileNodeAnswers(t *testing.T) {
	t.Parallel()
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		arch = "amd64"
	}
	discovery := "SB_DISCOVERY_V1\nlinux\n" + arch + "\n6.1.0-hostile\n"
	text := func(s string) func(string) io.Reader {
		return func(string) io.Reader { return strings.NewReader(s) }
	}
	other := strings.Repeat("e", 64)
	cases := []hostileNodeCase{
		{
			name: "status-line-over-limit", sent: 0, stage: "prepare", words: "status exceeds limit",
			lifecycle: func(string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + strings.Repeat("a", 300) + "\n")
			},
		},
		{
			name: "endless-line-without-newline", sent: 0, stage: "prepare", words: "buffer full",
			lifecycle: func(string) io.Reader { return endless('A') },
		},
		{
			name: "upload-request-of-another-session", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: text("SB1 UPLOAD " + other + "\n"),
		},
		{
			name: "run-before-upload", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader { return strings.NewReader("SB1 RUN " + token + "\n") },
		},
		{
			name: "control-bytes-in-status", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + "\x00\x1b[2J\n")
			},
		},
		{
			name: "start-status-of-another-session", sent: -1, stage: "remote integrity",
			words: "unexpected bootstrap start status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + "\nSB1 RUN " + other + "\n")
			},
		},
		{
			name: "start-status-over-limit", sent: -1, stage: "remote integrity|upload", words: "status exceeds limit",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + "\nSB1 RUN " + strings.Repeat("b", 8000) + "\n")
			},
		},
		{
			// Every byte arrived and the node says nothing more: the check
			// after the upload ends with its own words, not as a stalled link.
			name: "silent-after-upload", sent: -1, stage: "remote integrity|upload",
			words: "all bytes arrived", kind: bootstrap.FailCheckSlow,
			lifecycle: func(token string) io.Reader { return strings.NewReader("SB1 UPLOAD " + token + "\n") },
		},
		{
			// The node's own stall code carries the node's own limit, twice
			// the idle limit, not zero.
			name: "node-stall-code-has-its-limit", sent: -1, stage: "upload", words: "within 2s", stalled: true,
			kind: bootstrap.FailStalled,
			lifecycle: func(token string) io.Reader {
				return &paced{gap: 100 * time.Millisecond, lines: []string{
					"SB1 UPLOAD " + token + " raw 81920", "SB1 FAIL " + token + " STALL",
				}}
			},
		},
		{
			// The node names its own limit and block; the words use them, not
			// what the client had in flight.
			name: "node-stall-names-its-block", sent: -1, stage: "upload", stalled: true,
			words: "no complete block of 262144 bytes arrived within 1m34s", kind: bootstrap.FailStalled,
			lifecycle: func(token string) io.Reader {
				return &paced{gap: 100 * time.Millisecond, lines: []string{
					"SB1 UPLOAD " + token + " raw 81920", "SB1 FAIL " + token + " STALL 94 262144",
				}}
			},
		},
		{
			name: "stops-reading-the-upload", sent: -1, stage: "upload", words: "upload stalled", stalled: true,
			idle: 300 * time.Millisecond, kind: bootstrap.FailStalled,
			lifecycle: func(token string) io.Reader { return strings.NewReader("SB1 UPLOAD " + token + "\n") },
		},
		{
			// A size beyond what the client can send, or that is not its
			// artifact's, is refused before a byte leaves.
			name: "claimed-size-beyond-artifact", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 999999999999\n")
			},
		},
		{
			name: "claimed-size-of-another-artifact", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81921\n")
			},
		},
		{
			name:  "claimed-gzip-size-of-another-stream",
			sent:  0,
			stage: "prepare",
			words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " gzip 5\n")
			},
		},
		{
			name: "claimed-size-negative", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw -5\n")
			},
		},
		{
			name: "claimed-size-overflows", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 99999999999999999999\n")
			},
		},
		{
			name: "claimed-unknown-encoding", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " xz 81920\n")
			},
		},
		{
			name:    "progress-above-total",
			sent:    -1,
			stage:   "upload",
			words:   "unexpected bootstrap progress",
			stalled: true,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81920\nSB1 PROGRESS " + token + " 81921\n")
			},
		},
		{
			// The client has handed the channel at most one buffer: a node
			// that claims more has made it up.
			name: "progress-above-what-was-sent", sent: -1, stage: "upload", words: "unexpected bootstrap progress",
			stalled: true,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81920\nSB1 PROGRESS " + token + " 81920\n")
			},
		},
		{
			name:    "progress-decreasing",
			sent:    -1,
			stage:   "upload",
			words:   "unexpected bootstrap progress",
			stalled: true,
			lifecycle: func(token string) io.Reader {
				return &paced{gap: 200 * time.Millisecond, lines: []string{
					"SB1 UPLOAD " + token + " raw 81920",
					"SB1 PROGRESS " + token + " 20", "SB1 PROGRESS " + token + " 10",
				}}
			},
		},
		{
			name:    "progress-not-a-number",
			sent:    -1,
			stage:   "remote integrity",
			words:   "unexpected bootstrap start status",
			stalled: true,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81920\nSB1 PROGRESS " + token + " 12x\n")
			},
		},
		{
			name: "progress-of-another-session", sent: -1, stage: "remote integrity",
			words: "unexpected bootstrap start status", stalled: true,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81920\nSB1 PROGRESS " + other + " 10\n")
			},
		},
		{
			name: "start-before-all-arrived", sent: -1, stage: "remote integrity",
			words: "unexpected bootstrap start status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + " raw 81920\nSB1 RUN " + token + "\n")
			},
		},
		{
			name: "failure-with-unknown-code", sent: 0, stage: "prepare", words: "the node's deployment stopped",
			kind: bootstrap.FailRemote,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 FAIL " + token + " ZZZZ\n")
			},
		},
		{
			// Text after a code, control bytes, and a tool outside the list
			// are not failures of a known shape.
			name: "failure-with-injected-text", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 FAIL " + token + " NOSPACE\x1b[2Jfree your disk\n")
			},
		},
		{
			name: "failure-with-unlisted-tool", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 FAIL " + token + " TOOL rm -rf\n")
			},
		},
		{
			name: "failure-of-another-session", sent: 0, stage: "prepare", words: "unexpected bootstrap status",
			lifecycle: func(string) io.Reader { return strings.NewReader("SB1 FAIL " + other + " NOSPACE\n") },
		},
		{
			// A node whose file grows one byte at a time is a link of 10 bytes a
			// second: it keeps the idle clock alive and meets the absolute limit.
			name: "progress-in-one-byte-steps", sent: -1, stage: "upload",
			words: "upload did not finish within", stalled: true, kind: bootstrap.FailTooSlow,
			idle: 400 * time.Millisecond, absolute: 1200 * time.Millisecond, minRate: 100_000_000,
			lifecycle: func(token string) io.Reader {
				lines := append([]string{"SB1 UPLOAD " + token + " raw 81920"}, progressLines(token, 100)...)
				return &paced{lines: lines, gap: 100 * time.Millisecond}
			},
		},
		{
			name: "stall-after-progress", sent: -1, stage: "upload", words: "upload stalled", stalled: true,
			kind: bootstrap.FailStalled, sentMax: 16384, idle: 400 * time.Millisecond,
			lifecycle: func(token string) io.Reader {
				return &paced{gap: 100 * time.Millisecond, lines: []string{
					"SB1 UPLOAD " + token + " raw 81920", "SB1 PROGRESS " + token + " 16384",
				}}
			},
		},
		{
			// The node account runs the deployment script, so a node that
			// lies about its cache already controls what runs there. The
			// client cannot tell; this pins that it sends nothing then.
			name: "claims-a-cache-hit", sent: 0, accepted: true,
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 CACHE " + token + "\nSB1 RUN " + token + "\n")
			},
		},
		{
			name: "discovery-over-limit", sent: 0, stage: "discovery", words: "output exceeds limit",
			discovery: endless('\n'),
		},
		{
			name: "discovery-kernel-over-limit", sent: 0, stage: "discovery", words: "invalid discovery response",
			discovery: strings.NewReader("SB_DISCOVERY_V1\nlinux\n" + arch + "\n" + strings.Repeat("k", 300) + "\n"),
		},
		{
			name: "discovery-escape-bytes", sent: 0, stage: "discovery", words: "invalid discovery response",
			discovery: strings.NewReader("SB_DISCOVERY_V1\nlinux\n" + arch + "\n\x1b]0;owned\x07\n"),
		},
	}
	dir, manifest := fakeNodeArtifact(t)
	for _, tc := range cases {
		t.Run("C8-node."+tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			tc.run(t, dir, manifest, arch, discovery)
		})
	}
}

// hostileNodeCase is one hostile answer of a fake node and what a start must do.
type hostileNodeCase struct {
	name      string
	discovery io.Reader
	lifecycle func(token string) io.Reader
	// stalled makes the node stop reading the upload.
	stalled bool
	// stage is the stage of the failure; "a|b" allows either, where the
	// start races the upload.
	stage string
	words string
	// idle and absolute set the upload limits; zero keeps the test's.
	idle, absolute time.Duration
	// minRate is the slowest link that must not stall; the absolute limit is at least the
	// time that the upload takes at it. Zero keeps the default.
	minRate int64
	// kind is the failure kind that is wanted; sentMax bounds Failure.Sent.
	kind    bootstrap.FailureKind
	sentMax int64
	// sent is the most artifact bytes the client may send; -1 is all.
	sent     int64
	accepted bool
	skip     string
}

// run starts a deployment against the fake node and checks the refusal.
func (tc *hostileNodeCase) run(t *testing.T, dir string, manifest bootstrap.Manifest, arch, discovery string) {
	t.Helper()
	node := &fakeNode{stalled: tc.stalled, lifecycle: tc.lifecycle, discovery: tc.discovery}
	if node.discovery == nil {
		node.discovery = strings.NewReader(discovery)
	}
	const deadline = time.Second
	options := &bootstrap.ExecOptions{
		Open:     func(context.Context) (bootstrap.ExecTransport, error) { return node, nil },
		Manifest: manifest, ArtifactDir: dir, ExpectedOS: "linux", ExpectedArch: arch,
		OwnerID: "hostile-harness", BootstrapTimeout: deadline, CleanupTimeout: 200 * time.Millisecond,
		UploadIdleTimeout: cmp.Or(tc.idle, deadline), UploadTimeout: cmp.Or(tc.absolute, 5*time.Second),
		VerifyTimeout: deadline, MinLinkRate: tc.minRate,
	}
	began := time.Now()
	conn, err := bootstrap.ConnectExec(t.Context(), options)
	took := time.Since(began)
	if took > deadline+time.Second {
		t.Errorf("start took %s with a %s deadline", took, deadline)
	}
	tc.judge(t, conn, err)
	if !node.isClosed() {
		t.Error("transport left open")
	}
	if sent := node.sent.Load(); tc.sent >= 0 && sent > tc.sent {
		t.Errorf("sent %d artifact bytes before a valid upload request", sent)
	}
	if tc.stage == "discovery" && node.starts.Load() > 1 {
		t.Error("deployment started after a hostile discovery answer")
	}
}

// judge checks the outcome of a start against the case.
func (tc *hostileNodeCase) judge(t *testing.T, conn *bootstrap.Connection, err error) {
	t.Helper()
	if tc.accepted {
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
		if !conn.Cached {
			t.Error("a claimed hit was not reported as cached")
		}
		_ = conn.Close()
		return
	}
	if conn != nil {
		_ = conn.Close()
		t.Fatal("hostile answer accepted")
	}
	failure, ok := errors.AsType[*bootstrap.Error](err)
	if !ok || !slices.Contains(strings.Split(tc.stage, "|"), failure.Stage) ||
		!strings.Contains(err.Error(), tc.words) {
		t.Errorf("want stage %q with %q, got %v", tc.stage, tc.words, err)
	}
	if tc.kind != "" {
		tc.judgeKind(t, err)
	}
}

// judgeKind checks the typed failure of a refusal.
func (tc *hostileNodeCase) judgeKind(t *testing.T, err error) {
	t.Helper()
	typed, ok := errors.AsType[*bootstrap.Failure](err)
	switch {
	case !ok || typed.Kind != tc.kind:
		t.Errorf("want failure kind %q, got %v", tc.kind, err)
	case typed.Total > 0 && (typed.Sent > typed.Total || tc.sentMax > 0 && typed.Sent > tc.sentMax):
		t.Errorf("failure reports %d of %d bytes sent", typed.Sent, typed.Total)
	}
}

func fakeNodeArtifact(t *testing.T) (string, bootstrap.Manifest) {
	t.Helper()
	dir := t.TempDir()
	data := bytes.Repeat([]byte("hostile fake broker\n"), 4096)
	if err := os.WriteFile(filepath.Join(dir, "broker"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	arch := runtime.GOARCH
	if arch != "amd64" && arch != "arm64" {
		arch = "amd64"
	}
	return dir, bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{{
		Name: "broker", Platform: "linux", Arch: arch, Version: "0.0.0-hostile",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)),
		Protocol: bootstrap.ProtocolRange{Min: 1, Max: 1},
	}}}
}

// paced sends its first line at once and each next one after gap, then waits
// for the end of the test.
type paced struct {
	lines []string
	gap   time.Duration
	buf   []byte
	first bool
}

func (t *paced) Read(p []byte) (int, error) {
	if len(t.buf) == 0 {
		if len(t.lines) == 0 {
			time.Sleep(10 * time.Second)
			return 0, io.EOF
		}
		if t.first {
			time.Sleep(t.gap)
		}
		t.first = true
		t.buf, t.lines = []byte(t.lines[0]+"\n"), t.lines[1:]
	}
	n := copy(p, t.buf)
	t.buf = t.buf[n:]
	return n, nil
}

// progressLines are n lines of growing progress, one byte more each.
func progressLines(token string, n int) []string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = "SB1 PROGRESS " + token + " " + strconv.Itoa(i+1)
	}
	return lines
}

type endless byte

func (b endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(b)
	}
	return len(p), nil
}

var fakeNodeToken = regexp.MustCompile(`token='([0-9a-f]{64})'`)

// fakeNode answers discovery with its discovery bytes and the deployment
// script with lifecycle(token). Its channels end when the client closes them.
type fakeNode struct {
	discovery io.Reader
	lifecycle func(token string) io.Reader
	stalled   bool

	starts atomic.Int32
	sent   atomic.Int64
	once   sync.Once
	closed chan struct{}
	mu     sync.Mutex
}

func (n *fakeNode) channel() chan struct{} {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closed == nil {
		n.closed = make(chan struct{})
	}
	return n.closed
}

func (n *fakeNode) isClosed() bool {
	select {
	case <-n.channel():
		return true
	default:
		return false
	}
}

func (n *fakeNode) Start(ctx context.Context, argv []string, _ io.Writer) (bootstrap.ExecSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if n.isClosed() {
		return nil, errFakeNodeClosed
	}
	closed := n.channel()
	s := &fakeSession{closed: closed, eof: make(chan struct{})}
	if n.starts.Add(1) == 1 {
		s.stdout = n.discovery
		s.stdin = &fakeStdin{session: s}
		s.exitOnEOF = true
		return s, nil
	}
	token := ""
	if m := fakeNodeToken.FindStringSubmatch(strings.Join(argv, " ")); m != nil {
		token = m[1]
	}
	if n.lifecycle == nil {
		return nil, errors.New("fake node has no deployment answer")
	}
	// The node's answers reach the client through a pipe that a closed
	// channel breaks, as a closed SSH channel does, even in a paced answer.
	reader, writer := io.Pipe()
	source := io.MultiReader(n.lifecycle(token), &blockUntil{closed})
	go func() {
		_, copyErr := io.Copy(writer, source)
		_ = writer.CloseWithError(copyErr)
	}()
	go func() {
		<-closed
		_ = reader.CloseWithError(errFakeNodeClosed)
	}()
	s.stdout = reader
	s.stdin = &fakeStdin{session: s, sent: &n.sent, stalled: n.stalled}
	return s, nil
}

func (n *fakeNode) Close() error {
	closed := n.channel()
	n.once.Do(func() { close(closed) })
	return nil
}

type fakeSession struct {
	stdout    io.Reader
	stdin     *fakeStdin
	closed    chan struct{}
	eof       chan struct{}
	eofOnce   sync.Once
	exitOnEOF bool
}

func (s *fakeSession) Stdin() io.WriteCloser { return s.stdin }
func (s *fakeSession) Stdout() io.Reader     { return s.stdout }

// Wait ends discovery at its stdin EOF, and the deployment when the channel
// closes or its stdin ends, as a broker exits at EOF.
func (s *fakeSession) Wait() error {
	select {
	case <-s.eof:
		return nil
	case <-s.closed:
		return errFakeNodeClosed
	}
}

func (s *fakeSession) Close() error { return nil }

type fakeStdin struct {
	session *fakeSession
	sent    *atomic.Int64
	stalled bool
}

func (w *fakeStdin) Write(p []byte) (int, error) {
	if w.stalled {
		<-w.session.closed
		return 0, errFakeNodeClosed
	}
	select {
	case <-w.session.closed:
		return 0, errFakeNodeClosed
	default:
	}
	if w.sent != nil {
		w.sent.Add(int64(len(p)))
	}
	return len(p), nil
}

func (w *fakeStdin) Close() error {
	w.session.eofOnce.Do(func() { close(w.session.eof) })
	return nil
}

type blockUntil struct{ closed chan struct{} }

func (b *blockUntil) Read([]byte) (int, error) {
	<-b.closed
	return 0, io.EOF
}
