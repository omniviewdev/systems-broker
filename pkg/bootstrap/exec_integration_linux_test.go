package bootstrap_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// TestRealExecDeployment runs on a Linux target under its unprivileged account.
// Only native process and pipe operations implement the owner's exec lane.
func TestRealExecDeployment(t *testing.T) {
	t.Parallel()
	artifactDir, manifest := realExecArtifact(t)
	for _, mode := range []string{"normal-close", "context-cancel", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			transport := new(processExecTransport)
			options := realExecOptions(t, transport, artifactDir, manifest)
			connection, err := bootstrap.ConnectExec(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = connection.Close() })
			broker, err := client.Dial(ctx, connection, client.Options{})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = broker.Close() })
			var system unix.Sysinfo_t
			if err = unix.Sysinfo(&system); err != nil {
				t.Fatal(err)
			}
			got, want := verifyLinuxHostMemory(ctx, t, broker), system.Totalram*uint64(system.Unit)
			if got != want {
				t.Fatalf("broker memory total %d does not match target sysinfo %d", got, want)
			}
			endExecSession(t, mode, cancel, broker, transport)
			requireExecSessionEnd(t, mode, connection, waitIntegrationBroker(t, connection))
			assertPrivateStageRemoved(t, options.RemoteDirs[0])
		})
	}
}

// endExecSession ends a live deployment the way that mode names.
func endExecSession(
	t *testing.T, mode string, cancel context.CancelFunc, broker *client.Client, transport *processExecTransport,
) {
	t.Helper()
	switch mode {
	case "normal-close":
		if err := broker.Close(); err != nil {
			t.Fatal(err)
		}
	case "context-cancel":
		cancel()
	case "disconnect":
		transport.lost.Store(true)
		_ = transport.Close()
	}
}

// requireExecSessionEnd checks how the broker ended and then closes the connection when it is still open.
func requireExecSessionEnd(t *testing.T, mode string, connection *bootstrap.Connection, waitErr error) {
	t.Helper()
	if mode == "disconnect" {
		if !errors.Is(waitErr, errExecDisconnected) {
			t.Fatalf("owner exec disconnect lost its transport error: %v", waitErr)
		}
		return
	}
	if mode == "normal-close" && waitErr != nil {
		t.Fatal(waitErr)
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRealExecRejectsUnsafeDeployment(t *testing.T) {
	t.Parallel()
	artifactDir, manifest := realExecArtifact(t)
	cases := []struct {
		name, stage, diagnostic string
		configure               func(*bootstrap.ExecOptions, *processExecTransport)
	}{
		{
			"mutated signature",
			"",
			"signed manifest was modified",
			func(o *bootstrap.ExecOptions, _ *processExecTransport) {
				o.Manifest.Artifacts = slices.Clone(o.Manifest.Artifacts)
				o.Manifest.Artifacts[0].Version += "-changed"
				o.Open = func(context.Context) (bootstrap.ExecTransport, error) {
					return nil, errors.New("unverified manifest reached owner exec")
				}
			},
		},
		{
			"wrong architecture",
			"discovery",
			"does not match expected OS or architecture",
			func(o *bootstrap.ExecOptions, _ *processExecTransport) {
				o.ExpectedArch = "amd64"
				if runtime.GOARCH == "amd64" {
					o.ExpectedArch = "arm64"
				}
			},
		},
		{
			"artifact budget",
			"artifact",
			"artifact exceeds MaxArtifactBytes",
			func(o *bootstrap.ExecOptions, _ *processExecTransport) {
				o.MaxArtifactBytes = 1
			},
		},
		{
			"no writable directory",
			"prepare",
			"no trusted writable executable deployment directory",
			func(o *bootstrap.ExecOptions, _ *processExecTransport) {
				o.RemoteDirs = []string{filepath.Join(o.RemoteDirs[0], "absent")}
			},
		},
		{
			"corrupt upload",
			"remote integrity",
			"remote artifact size or SHA256 mismatch",
			func(_ *bootstrap.ExecOptions, transport *processExecTransport) {
				transport.corrupt = true
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			transport := new(processExecTransport)
			options := realExecOptions(t, transport, artifactDir, manifest)
			base := options.RemoteDirs[0]
			tc.configure(options, transport)
			connection, err := bootstrap.ConnectExec(t.Context(), options)
			if connection != nil {
				_ = connection.Close()
				t.Fatal("unsafe deployment launched")
			}
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("missing deployment diagnostic %q: %v", tc.diagnostic, err)
			}
			requireStage(t, err, tc.stage)
			assertPrivateStageRemoved(t, base)
		})
	}
}

func realExecArtifact(t *testing.T) (string, bootstrap.Manifest) {
	t.Helper()
	dir := os.Getenv("BROKER_EXEC_ARTIFACT_DIR")
	if dir == "" {
		t.Skip("set BROKER_EXEC_ARTIFACT_DIR on an unprivileged Linux target for native exec tests")
	}
	if os.Geteuid() == 0 {
		t.Fatal("native exec test must use an unprivileged Linux account")
	}
	manifest := readIntegrationManifest(t, filepath.Join(dir, "manifest.json"),
		filepath.Join(dir, "manifest.pub"), filepath.Join(dir, "manifest.sig"))
	if !manifest.SignatureVerified() {
		t.Fatal("native exec test requires a verified signed manifest")
	}
	return dir, manifest
}

func realExecOptions(
	t *testing.T,
	transport *processExecTransport,
	dir string,
	manifest bootstrap.Manifest,
) *bootstrap.ExecOptions {
	t.Helper()
	base := t.TempDir()
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	return &bootstrap.ExecOptions{
		Open:    func(context.Context) (bootstrap.ExecTransport, error) { return transport, nil },
		OwnerID: "native-exec-test", Manifest: manifest, ArtifactDir: dir,
		RequireSignature: true, ExpectedOS: "linux", ExpectedArch: runtime.GOARCH,
		RemoteDirs: []string{base}, DisableReconcile: true,
	}
}

// requireStage checks a failure's bootstrap stage when one is wanted; a
// discovery failure of a running target is a platform mismatch.
func requireStage(t *testing.T, err error, stage string) {
	t.Helper()
	if stage == "" {
		return
	}
	failure, ok := errors.AsType[*bootstrap.Error](err)
	if !ok || failure.Stage != stage {
		t.Fatalf("wanted bootstrap stage %q: %v", stage, err)
	}
	if stage == "discovery" && !errors.Is(err, bootstrap.ErrUnsupportedTarget) {
		t.Fatalf("a platform mismatch is not ErrUnsupportedTarget: %v", err)
	}
}

func assertPrivateStageRemoved(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temporary broker deployment remains: %v", entries)
	}
}

var errExecDisconnected = errors.New("owner exec lane disconnected")

type processExecTransport struct {
	mu       sync.Mutex
	sessions []*processExecSession
	closed   bool
	lost     atomic.Bool
	corrupt  bool
}

func (transport *processExecTransport) Start(
	ctx context.Context,
	argv []string,
	stderr io.Writer,
) (bootstrap.ExecSession, error) {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if transport.closed {
		return nil, errExecDisconnected
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// Own stdout independently of cmd.Wait so unread frames survive a normal exit.
	stdout, output, err := os.Pipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	defer output.Close()
	cmd.Stdout, cmd.Stderr = output, stderr
	if err = cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, err
	}
	session := &processExecSession{cmd: cmd, stdin: stdin, stdout: stdout, done: make(chan struct{})}
	if transport.corrupt && len(transport.sessions) != 0 {
		session.stdin = &corruptUpload{WriteCloser: stdin}
	}
	transport.sessions = append(transport.sessions, session)
	go func() {
		session.exitErr = cmd.Wait()
		if transport.lost.Load() {
			session.exitErr = errors.Join(errExecDisconnected, session.exitErr)
		}
		close(session.done)
	}()
	return session, nil
}

func (transport *processExecTransport) Close() error {
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if !transport.closed {
		transport.closed = true
		for _, session := range transport.sessions {
			_ = session.Close()
		}
	}
	return nil
}

type processExecSession struct {
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *os.File
	done      chan struct{}
	closeOnce sync.Once
	exitErr   error
}

func (session *processExecSession) Stdin() io.WriteCloser { return session.stdin }
func (session *processExecSession) Stdout() io.Reader     { return session.stdout }
func (session *processExecSession) Wait() error {
	<-session.done
	return session.exitErr
}

func (session *processExecSession) Close() error {
	session.closeOnce.Do(func() {
		_ = session.stdin.Close()
		_ = session.stdout.Close()
		select {
		case <-session.done:
		default:
			_ = session.cmd.Process.Signal(unix.SIGTERM)
		}
	})
	return nil
}

type corruptUpload struct {
	io.WriteCloser

	written bool
}

func (upload *corruptUpload) Write(data []byte) (int, error) {
	if upload.written || len(data) == 0 {
		return upload.WriteCloser.Write(data)
	}
	upload.written = true
	n, err := upload.WriteCloser.Write([]byte{data[0] ^ 0xff})
	if err != nil {
		return n, err
	}
	next, err := upload.WriteCloser.Write(data[1:])
	return n + next, err
}
