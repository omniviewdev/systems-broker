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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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
	cases := []struct {
		name      string
		discovery io.Reader
		lifecycle func(token string) io.Reader
		// stalled makes the node stop reading the upload.
		stalled bool
		stage   string
		words   string
		// sent is the most artifact bytes the client may send; -1 is all.
		sent     int64
		accepted bool
		skip     string
	}{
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
			name: "start-status-over-limit", sent: -1, stage: "remote integrity", words: "status exceeds limit",
			lifecycle: func(token string) io.Reader {
				return strings.NewReader("SB1 UPLOAD " + token + "\nSB1 RUN " + strings.Repeat("b", 8000) + "\n")
			},
		},
		{
			name: "silent-after-upload", sent: -1, stage: "remote integrity", words: "deadline exceeded",
			lifecycle: func(token string) io.Reader { return strings.NewReader("SB1 UPLOAD " + token + "\n") },
		},
		{
			name: "stops-reading-the-upload", sent: -1, stage: "upload", words: "deadline exceeded", stalled: true,
			lifecycle: func(token string) io.Reader { return strings.NewReader("SB1 UPLOAD " + token + "\n") },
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
		{
			name: "claimed-size-beyond-limit",
			skip: "today's protocol has no size from the node; the progress lines of the contract " +
				"(BytesSent, BytesTotal) must be bounded and checked here once they exist",
		},
	}
	dir, manifest := fakeNodeArtifact(t)
	for _, tc := range cases {
		t.Run("C8-node."+tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.skip != "" {
				t.Skip(tc.skip)
			}
			node := &fakeNode{stalled: tc.stalled, lifecycle: tc.lifecycle, discovery: tc.discovery}
			if node.discovery == nil {
				node.discovery = strings.NewReader(discovery)
			}
			const deadline = time.Second
			options := &bootstrap.ExecOptions{
				Open:     func(context.Context) (bootstrap.ExecTransport, error) { return node, nil },
				Manifest: manifest, ArtifactDir: dir, ExpectedOS: "linux", ExpectedArch: arch,
				OwnerID: "hostile-harness", BootstrapTimeout: deadline, CleanupTimeout: 200 * time.Millisecond,
				Cache: bootstrap.CacheOptions{Enabled: true},
			}
			began := time.Now()
			conn, err := bootstrap.ConnectExec(t.Context(), options)
			took := time.Since(began)
			if took > deadline+time.Second {
				t.Errorf("start took %s with a %s deadline", took, deadline)
			}
			if tc.accepted {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				if !conn.Cached {
					t.Error("a claimed hit was not reported as cached")
				}
				_ = conn.Close()
			} else {
				if conn != nil {
					_ = conn.Close()
					t.Fatal("hostile answer accepted")
				}
				failure, ok := errors.AsType[*bootstrap.Error](err)
				if !ok || failure.Stage != tc.stage || !strings.Contains(err.Error(), tc.words) {
					t.Errorf("want stage %q with %q, got %v", tc.stage, tc.words, err)
				}
			}
			if !node.isClosed() {
				t.Error("transport left open")
			}
			if sent := node.sent.Load(); tc.sent >= 0 && sent > tc.sent {
				t.Errorf("sent %d artifact bytes before a valid upload request", sent)
			}
			if tc.stage == "discovery" && node.starts.Load() > 1 {
				t.Error("deployment started after a hostile discovery answer")
			}
		})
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
	s.stdout = io.MultiReader(n.lifecycle(token), &blockUntil{closed})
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
