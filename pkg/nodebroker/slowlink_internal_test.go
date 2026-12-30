//go:build slowlink && linux

// The slow-link upload test. It documents a bug and is skipped by default:
// it builds only with the slowlink tag. Today it fails after about 30 s,
// because bootstrap's default deadline of 30 s bounds the whole upload and
// deploy sets none, and the words then advise to check noexec and free space.
// It becomes the acceptance test of the fix: it passes when a start over this
// link finishes, within the absolute limit of 15 minutes.
//
// Run (about 35 s today; a passing run takes minutes):
//
//	go test -tags slowlink ./pkg/nodebroker/ -run SlowLink -v -timeout 20m
//
// The node is local processes in a temporary HOME. The link is modelled in
// pure Go around the exec transport: 800 ms round trip, 0.9 Mbit/s each way,
// and a 2 MiB send window as SSH has, so a write returns when its bytes enter
// the window, not when they arrive on the node.
package nodebroker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

const (
	slowLinkRate   = 900_000 / 8 // bytes per second, each way
	slowLinkRTT    = 800 * time.Millisecond
	slowLinkWindow = 2 << 20
	// slowLinkBrokerBytes is the size of the bundled broker when the fault
	// was seen; the stand-in compresses with gzip -6 about as well (~0.39).
	slowLinkBrokerBytes = 15_800_000
	slowLinkAbsolute    = 15 * time.Minute
)

func TestSlowLinkUploadFinishes(t *testing.T) {
	if runtime.GOARCH != Arch {
		t.Skipf("the bundled broker targets %s/%s", Platform, Arch)
	}
	root := t.TempDir()
	home, stage := filepath.Join(root, "home"), filepath.Join(root, "stage")
	for _, dir := range []string{root, home, stage} {
		if err := os.Chmod(dir, 0o700); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	}
	dir, manifest := slowLinkArtifact(t, root)
	link := &slowLinkTransport{home: home}
	t.Cleanup(link.kill)
	// The options deploy (brokers.go) gives ConnectExec, field for field,
	// with one change: RemoteDirs keeps the session directory in the test's
	// temporary directory instead of the node's /tmp. A fix that changes
	// deploy's options must change them here too, or let deploy build them
	// in a function that this test calls.
	options := &bootstrap.ExecOptions{
		Open:         func(context.Context) (bootstrap.ExecTransport, error) { return link, nil },
		Manifest:     manifest,
		ArtifactDir:  dir,
		Protocol:     Protocol(),
		ExpectedOS:   Platform,
		ExpectedArch: Arch,
		OwnerID:      OwnerID("slowlink", "cluster", "node-a", "user"),
		RemoteDirs:   []string{stage},
	}
	began := time.Now()
	conn, err := bootstrap.ConnectExec(t.Context(), options)
	took := time.Since(began)
	arrived := link.arrived.Load()
	if err != nil {
		failure := startFailure("node-a", err)
		blame := ""
		if strings.Contains(failure.Suggestion, "noexec") || strings.Contains(failure.Suggestion, "free space") {
			blame = "\nThe words blame noexec or free space, but the node has both; the link is slow."
		}
		t.Fatalf("a start over %s round trip and %d B/s failed after %s with %d of %d bytes on the node.\n"+
			"Title: %s\nMessage: %s\nSuggestion: %s\nRetried by itself: %v\nCause: %v%s",
			slowLinkRTT, slowLinkRate, took.Round(time.Millisecond), arrived, manifest.Artifacts[0].Size,
			failure.Title, failure.Message, failure.Suggestion, passing(failure), err, blame)
	}
	if err = conn.Close(); err != nil {
		t.Error(err)
	}
	if took > slowLinkAbsolute {
		t.Errorf("the start took %s, over the absolute limit of %s", took, slowLinkAbsolute)
	}
	t.Logf("started over the slow link in %s; %d bytes arrived on the node", took.Round(time.Millisecond), arrived)
}

// slowLinkArtifact writes a stand-in broker of the bundled broker's size: a
// script that echoes its stdin, padded with comment lines of which half are
// random, so that gzip compresses it about as well as the real binary.
func slowLinkArtifact(t *testing.T, root string) (string, bootstrap.Manifest) {
	t.Helper()
	data := make([]byte, 0, slowLinkBrokerBytes)
	data = append(data, "#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\nexec cat\n"...)
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	constant := []byte("#" + strings.Repeat("systems-broker padding ", 4))[:79]
	random := rand.New(rand.NewPCG(1, 2))
	line := make([]byte, 79)
	for len(data) < slowLinkBrokerBytes {
		if random.IntN(2) == 0 {
			line[0] = '#'
			for i := 1; i < len(line); i++ {
				line[i] = alphabet[random.IntN(len(alphabet))]
			}
			data = append(data, line...)
		} else {
			data = append(data, constant...)
		}
		data = append(data, '\n')
	}
	data = data[:slowLinkBrokerBytes]
	dir := filepath.Join(root, "bundle")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "systems-broker"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return dir, bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{{
		Name: "systems-broker", Platform: Platform, Arch: Arch, Version: "0.0.0-slowlink",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data)), Protocol: Protocol(),
	}}}
}

var errSlowLinkClosed = errors.New("slow link closed")

// slowLinkTransport runs each exec as a local process behind the link model.
// Opening a session costs one round trip for the channel and one for exec.
type slowLinkTransport struct {
	home    string
	arrived atomic.Int64

	mu       sync.Mutex
	sessions []*slowLinkSession
	closed   bool
}

func (l *slowLinkTransport) Start(ctx context.Context, argv []string, stderr io.Writer) (bootstrap.ExecSession, error) {
	select {
	case <-time.After(2 * slowLinkRTT):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errSlowLinkClosed
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "HOME="+l.home, "LC_ALL=C")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Own stdout apart from cmd.Wait, which would close a StdoutPipe before
	// the link has carried the last bytes.
	stdout, output, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	cmd.Stdout = output
	err = cmd.Start()
	_ = output.Close()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	s := &slowLinkSession{cmd: cmd, stdout: stdout, done: make(chan struct{}), aborted: make(chan struct{})}
	s.up = newUplink(stdin, &l.arrived, s.aborted)
	s.down = newDownlink(stdout, s.aborted)
	go func() {
		s.exitErr = cmd.Wait()
		close(s.done)
	}()
	l.sessions = append(l.sessions, s)
	return s, nil
}

func (l *slowLinkTransport) Close() error {
	l.mu.Lock()
	l.closed = true
	sessions := l.sessions
	l.mu.Unlock()
	for _, s := range sessions {
		_ = s.Close()
	}
	return nil
}

// kill ends what the node still runs once the test is over.
func (l *slowLinkTransport) kill() {
	_ = l.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.sessions {
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
	}
}

type slowLinkSession struct {
	cmd       *exec.Cmd
	up        *uplink
	down      *io.PipeReader
	stdout    *os.File
	done      chan struct{}
	aborted   chan struct{}
	abortOnce sync.Once
	exitErr   error
}

func (s *slowLinkSession) Stdin() io.WriteCloser { return s.up }
func (s *slowLinkSession) Stdout() io.Reader     { return s.down }

func (s *slowLinkSession) Wait() error {
	select {
	case <-s.done:
		return s.exitErr
	case <-s.aborted:
		return errSlowLinkClosed
	}
}

// Close drops the channel: what is still on the link is lost and the node
// sees its stdin and stdout close.
func (s *slowLinkSession) Close() error {
	s.abortOnce.Do(func() {
		close(s.aborted)
		s.up.abort()
		_ = s.down.CloseWithError(errSlowLinkClosed)
		_ = s.stdout.Close()
	})
	return nil
}

type linkChunk struct {
	data   []byte
	arrive time.Time
	eof    bool
}

// uplink carries client writes to the node. A write waits only for room in
// the send window; bytes leave at the link rate, arrive half a round trip
// later, and their window credit returns half a round trip after that.
type uplink struct {
	dst     io.WriteCloser
	arrived *atomic.Int64
	aborted chan struct{}
	queue   chan linkChunk

	mu        sync.Mutex
	room      *sync.Cond
	inflight  int
	busyUntil time.Time
	ended     bool
}

func newUplink(dst io.WriteCloser, arrived *atomic.Int64, aborted chan struct{}) *uplink {
	u := &uplink{dst: dst, arrived: arrived, aborted: aborted, queue: make(chan linkChunk, 1024)}
	u.room = sync.NewCond(&u.mu)
	go u.deliver()
	return u
}

func (u *uplink) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		n := min(len(p), 32<<10)
		u.mu.Lock()
		for u.inflight+n > slowLinkWindow && !u.ended {
			u.room.Wait()
		}
		if u.ended {
			u.mu.Unlock()
			return written, errSlowLinkClosed
		}
		u.inflight += n
		leave := later(u.busyUntil).Add(time.Duration(n) * time.Second / slowLinkRate)
		u.busyUntil = leave
		u.mu.Unlock()
		chunk := linkChunk{data: append([]byte(nil), p[:n]...), arrive: leave.Add(slowLinkRTT / 2)}
		select {
		case u.queue <- chunk:
		case <-u.aborted:
			return written, errSlowLinkClosed
		}
		written += n
		p = p[n:]
	}
	return written, nil
}

// Close sends EOF after the bytes already on the link.
func (u *uplink) Close() error {
	u.mu.Lock()
	arrive := later(u.busyUntil).Add(slowLinkRTT / 2)
	u.mu.Unlock()
	select {
	case u.queue <- linkChunk{eof: true, arrive: arrive}:
	case <-u.aborted:
	}
	return nil
}

func (u *uplink) abort() {
	u.mu.Lock()
	u.ended = true
	u.room.Broadcast()
	u.mu.Unlock()
	_ = u.dst.Close()
}

func (u *uplink) deliver() {
	for {
		var chunk linkChunk
		select {
		case chunk = <-u.queue:
		case <-u.aborted:
			return
		}
		select {
		case <-time.After(time.Until(chunk.arrive)):
		case <-u.aborted:
			return
		}
		if chunk.eof {
			_ = u.dst.Close()
			return
		}
		if _, err := u.dst.Write(chunk.data); err != nil {
			u.abort()
			return
		}
		u.arrived.Add(int64(len(chunk.data)))
		size := len(chunk.data)
		time.AfterFunc(slowLinkRTT/2, func() {
			u.mu.Lock()
			u.inflight -= size
			u.room.Broadcast()
			u.mu.Unlock()
		})
	}
}

// newDownlink carries node output to the client half a round trip later, at
// the link rate.
func newDownlink(src io.Reader, aborted chan struct{}) *io.PipeReader {
	reader, writer := io.Pipe()
	queue := make(chan linkChunk, 1024)
	go func() {
		defer close(queue)
		busyUntil := time.Now()
		for {
			buffer := make([]byte, 32<<10)
			n, err := src.Read(buffer)
			if n > 0 {
				busyUntil = later(busyUntil).Add(time.Duration(n) * time.Second / slowLinkRate)
				queue <- linkChunk{data: buffer[:n], arrive: busyUntil.Add(slowLinkRTT / 2)}
			}
			if err != nil {
				queue <- linkChunk{eof: true, arrive: later(busyUntil).Add(slowLinkRTT / 2)}
				return
			}
		}
	}()
	go func() {
		for chunk := range queue {
			select {
			case <-time.After(time.Until(chunk.arrive)):
			case <-aborted:
				_ = writer.CloseWithError(errSlowLinkClosed)
				for range queue {
				}
				return
			}
			if chunk.eof {
				_ = writer.Close()
				continue
			}
			if _, err := writer.Write(chunk.data); err != nil {
				for range queue {
				}
				return
			}
		}
	}()
	return reader
}

// later returns now or busy, whichever is later.
func later(busy time.Time) time.Time {
	if now := time.Now(); now.After(busy) {
		return now
	}
	return busy
}
