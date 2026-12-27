//go:build unix

package bootstrap_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/sshshell"
)

const (
	sharedTimeout = 10 * time.Second
	// The fixture echoes broker bytes, so a test can see the lane work.
	sharedFixture = "#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\nexec cat\n"
	// This fixture answers one line, then exits on its own.
	exitingFixture = "#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\nexec head -n 1\n"
	// A stalled upload must exceed the SSH channel window to block the writer.
	stalledArtifactBytes = 6 << 20
	stallAfterBytes      = 64 << 10
)

// sharedSSH is one loopback SSH server whose exec requests run under the
// local POSIX shell, as sshd runs them, and one client the test owns.
type sharedSSH struct {
	server  *sshtest.Server
	client  *ssh.Client
	stall   atomic.Bool
	corrupt atomic.Bool
	stalled chan struct{}
	once    sync.Once
}

func newSharedSSH(t *testing.T, options *sshtest.Options) *sharedSSH {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}
	if _, a := exec.LookPath("sha256sum"); a != nil {
		if _, b := exec.LookPath("shasum"); b != nil {
			t.Skip("remote SHA256 utility unavailable")
		}
	}
	shared := &sharedSSH{stalled: make(chan struct{})}
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	if options == nil {
		options = &sshtest.Options{}
	}
	options.HostKey, options.ClientKey, options.User, options.Exec = host, user.PublicKey(), "test", shared.run
	shared.server = sshtest.Start(t, options)
	ctx, cancel := context.WithTimeout(t.Context(), sharedTimeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", shared.server.Address())
	if err != nil {
		t.Fatal(err)
	}
	connection, channels, requests, err := ssh.NewClientConn(raw, shared.server.Address(), &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	})
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	shared.client = ssh.NewClient(connection, channels, requests)
	t.Cleanup(func() { _ = shared.client.Close() })
	return shared
}

// run executes command under the local shell the way sshd does: closing the
// channel closes the command's pipes without a signal, and a signal request
// signals the command's process.
func (s *sharedSSH) run(ctx context.Context, command string, channel ssh.Channel, signals <-chan string) uint32 {
	trace := ""
	if dir := os.Getenv("SB_TRACE_DIR"); dir != "" && strings.Contains(command, "SB1") {
		trace = filepath.Join(dir, strconv.FormatInt(time.Now().UnixNano(), 10)+".trace")
		command = "exec 2>>'" + trace + "'\nset -x\n" + command
	}
	process := exec.Command("sh", "-c", command)
	if trace != "" {
		defer func() {
			f, _ := os.OpenFile(trace, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
			_, _ = f.WriteString("\nPROCESS STATE: " + process.ProcessState.String() + "\n")
			_ = f.Close()
		}()
	}
	process.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := process.StdinPipe()
	if err != nil {
		return 1
	}
	stdout, err := process.StdoutPipe()
	if err != nil {
		return 1
	}
	stderr, err := process.StderrPipe()
	if err != nil {
		return 1
	}
	if err = process.Start(); err != nil {
		return 1
	}
	var copies sync.WaitGroup
	copies.Go(func() { _, _ = io.Copy(channel, stdout) })
	copies.Go(func() { _, _ = io.Copy(channel.Stderr(), stderr) })
	go func() {
		var input io.Reader = channel
		if strings.Contains(command, "SB1") {
			input = s.upload(ctx, channel)
		}
		_, _ = io.Copy(stdin, input)
		_ = stdin.Close()
	}()
	exited := make(chan struct{})
	go s.supervise(ctx, process.Process, signals, exited, []io.Closer{stdin, stdout, stderr})
	copies.Wait()
	err = process.Wait()
	close(exited)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if exit.ExitCode() < 0 {
			return 1
		}
		return uint32(max(exit.ExitCode(), 1))
	}
	if err != nil {
		return 1
	}
	return 0
}

// supervise delivers signals, closes the pipes when the channel closes, and
// kills a process that has not exited long after the channel closed.
func (*sharedSSH) supervise(
	ctx context.Context,
	process *os.Process,
	signals <-chan string,
	exited <-chan struct{},
	pipes []io.Closer,
) {
	for {
		select {
		case name := <-signals:
			if name == "TERM" {
				_ = process.Signal(syscall.SIGTERM)
			}
		case <-ctx.Done():
			for _, pipe := range pipes {
				_ = pipe.Close()
			}
			select {
			case <-exited:
			case <-time.After(sharedTimeout):
				_ = syscall.Kill(-process.Pid, syscall.SIGKILL)
			}
			return
		case <-exited:
			return
		}
	}
}

// upload optionally corrupts the first artifact byte or stops reading after
// stallAfterBytes until the client closes the channel.
func (s *sharedSSH) upload(ctx context.Context, channel io.Reader) io.Reader {
	if s.corrupt.Load() {
		return io.MultiReader(&flipFirst{reader: channel}, channel)
	}
	if !s.stall.Load() {
		return channel
	}
	reader, writer := io.Pipe()
	go func() {
		_, err := io.CopyN(writer, channel, stallAfterBytes)
		if err == nil {
			s.once.Do(func() { close(s.stalled) })
			<-ctx.Done()
			err = ctx.Err()
		}
		_ = writer.CloseWithError(err)
	}()
	return reader
}

type flipFirst struct {
	reader io.Reader
	done   bool
}

func (f *flipFirst) Read(data []byte) (int, error) {
	if f.done {
		return 0, io.EOF
	}
	f.done = true
	n, err := f.reader.Read(data[:1])
	if n == 1 {
		data[0] ^= 0xff
	}
	return n, err
}

func (s *sharedSSH) shell(t *testing.T) *sharedShell {
	t.Helper()
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	session, err := sshshell.Start(t.Context(), s.client, &sshshell.Options{
		Stdin: input, Output: output, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		_ = writer.Close()
		_ = reader.Close()
	})
	return &sharedShell{input: writer, output: bufio.NewReader(reader)}
}

type sharedShell struct {
	input  io.Writer
	output *bufio.Reader
	count  int
}

// requireAlive proves the shared client and its TCP connection still carry
// the interactive session.
func (s *sharedShell) requireAlive(t *testing.T) {
	t.Helper()
	s.count++
	want := "ping " + strconv.Itoa(s.count)
	if _, err := io.WriteString(s.input, want+"\n"); err != nil {
		t.Fatalf("shell input after broker teardown: %v", err)
	}
	line := make(chan string, 1)
	go func() {
		text, _ := s.output.ReadString('\n')
		line <- text
	}()
	select {
	case got := <-line:
		if got != "echo "+want+"\n" {
			t.Fatalf("shell answered %q after broker teardown", got)
		}
	case <-time.After(sharedTimeout):
		t.Fatal("shell stopped answering after broker teardown")
	}
}

type sharedRelease struct {
	directory string
	manifest  bootstrap.Manifest
	remote    string
}

func newSharedRelease(t *testing.T, payload []byte) *sharedRelease {
	t.Helper()
	directory := privateDirectory(t)
	name := "systems-broker_1.0.0_" + runtime.GOOS + "_" + runtime.GOARCH
	if err := os.WriteFile(filepath.Join(directory, name), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(payload)
	return &sharedRelease{
		directory: directory,
		remote:    privateDirectory(t),
		manifest: bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{
			{
				Name:     name,
				Platform: runtime.GOOS,
				Arch:     runtime.GOARCH,
				Version:  "1.0.0",
				SHA256:   hex.EncodeToString(digest[:]),
				Size:     int64(len(payload)),
				Protocol: bootstrap.ProtocolRange{Min: 1, Max: 1},
				Build: bootstrap.BuildMetadata{
					Commit:    "0123456789abcdef",
					Time:      "2026-11-13T00:00:00Z",
					GoVersion: "go1.27.4",
				},
			},
		}},
	}
}

// privateDirectory returns a 0700 directory whose test parent is not group
// writable under any umask, as the remote deployment chain check requires.
func privateDirectory(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(base, "private")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return directory
}

func (r *sharedRelease) options(client *ssh.Client) *bootstrap.ExecOptions {
	return &bootstrap.ExecOptions{
		Open: func(context.Context) (bootstrap.ExecTransport, error) {
			return bootstrap.NewSSHTransport(client), nil
		},
		Manifest: r.manifest, ArtifactDir: r.directory, RemoteDirs: []string{r.remote},
		OwnerID: "shared-ssh-test", BootstrapTimeout: sharedTimeout, CleanupTimeout: time.Second,
	}
}

func TestSSHTransportBrokerExitKeepsSharedClient(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"close", "context-cancel", "broker-exit"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			shared := newSharedSSH(t, nil)
			shell := shared.shell(t)
			fixture := sharedFixture
			if mode == "broker-exit" {
				fixture = exitingFixture
			}
			release := newSharedRelease(t, []byte(fixture))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			connection, err := bootstrap.ConnectExec(ctx, release.options(shared.client))
			if err != nil {
				t.Fatal(err)
			}
			requireEcho(t, connection)
			shell.requireAlive(t)
			switch mode {
			case "close":
				if err = connection.Close(); err != nil {
					t.Fatal(err)
				}
			case "context-cancel":
				cancel()
			case "broker-exit":
				if err = connection.Wait(); err != nil {
					t.Fatalf("broker exit: %v", err)
				}
			}
			waitConnection(t, connection)
			shared.server.WaitSessions(t, 1)
			shell.requireAlive(t)
			requireEmpty(t, release.remote)
		})
	}
}

func TestSSHTransportBootstrapFailureKeepsSharedClient(t *testing.T) {
	t.Parallel()
	otherArch := "amd64"
	if runtime.GOARCH == otherArch {
		otherArch = "arm64"
	}
	cases := []struct {
		configure func(*testing.T, *bootstrap.ExecOptions, *sharedRelease, *sharedSSH)
		reject    func(string) bool
		stage     string
	}{
		{stage: "discovery", configure: func(_ *testing.T, o *bootstrap.ExecOptions, _ *sharedRelease, _ *sharedSSH) {
			o.ExpectedOS, o.ExpectedArch = runtime.GOOS, otherArch
		}},
		{stage: "selection", configure: func(_ *testing.T, o *bootstrap.ExecOptions, _ *sharedRelease, _ *sharedSSH) {
			o.Manifest.Artifacts[0].Arch = otherArch
		}},
		{stage: "artifact", configure: func(_ *testing.T, o *bootstrap.ExecOptions, _ *sharedRelease, _ *sharedSSH) {
			o.MaxArtifactBytes = 1
		}},
		{
			stage: "local integrity",
			configure: func(t *testing.T, _ *bootstrap.ExecOptions, r *sharedRelease, _ *sharedSSH) {
				path := filepath.Join(r.directory, r.manifest.Artifacts[0].Name)
				if err := os.WriteFile(path, []byte(strings.ToUpper(sharedFixture)), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{stage: "start", reject: func(command string) bool { return strings.Contains(command, "SB1") }},
		{stage: "prepare", configure: func(_ *testing.T, o *bootstrap.ExecOptions, _ *sharedRelease, _ *sharedSSH) {
			o.RemoteDirs = []string{filepath.Join(o.RemoteDirs[0], "absent")}
		}},
		{
			stage: "remote integrity",
			configure: func(_ *testing.T, _ *bootstrap.ExecOptions, _ *sharedRelease, s *sharedSSH) {
				s.corrupt.Store(true)
			},
		},
	}
	for _, test := range cases {
		t.Run(test.stage, func(t *testing.T) {
			t.Parallel()
			shared := newSharedSSH(t, &sshtest.Options{Reject: test.reject})
			shell := shared.shell(t)
			release := newSharedRelease(t, []byte(sharedFixture))
			options := release.options(shared.client)
			if test.configure != nil {
				test.configure(t, options, release, shared)
			}
			connection, err := bootstrap.ConnectExec(t.Context(), options)
			if connection != nil {
				_ = connection.Close()
				t.Fatal("failed deployment returned a connection")
			}
			failure, ok := errors.AsType[*bootstrap.Error](err)
			if !ok || failure.Stage != test.stage {
				t.Fatalf("wanted bootstrap stage %q: %v", test.stage, err)
			}
			if errors.Is(err, bootstrap.ErrOutcomeUnknown) {
				t.Fatalf("a refused or completed stage reported an unknown outcome: %v", err)
			}
			shared.server.WaitSessions(t, 1)
			shell.requireAlive(t)
			requireEmpty(t, release.remote)
		})
	}
}

func TestSSHTransportCancelDuringUploadKeepsSharedClient(t *testing.T) {
	t.Parallel()
	shared := newSharedSSH(t, nil)
	shared.stall.Store(true)
	shell := shared.shell(t)
	payload := make([]byte, stalledArtifactBytes)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	release := newSharedRelease(t, payload)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		connection, err := bootstrap.ConnectExec(ctx, release.options(shared.client))
		if connection != nil {
			_ = connection.Close()
			err = errors.New("stalled upload returned a connection")
		}
		result <- err
	}()
	select {
	case <-shared.stalled:
	case <-time.After(sharedTimeout):
		t.Fatal("upload never reached the stalled server")
	}
	// Let the client fill the channel window and block in its write.
	time.Sleep(100 * time.Millisecond)
	canceled := time.Now()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled upload lost its context error: %v", err)
		}
		// Close arms a one-second cleanup deadline; allow scheduling slack.
		if elapsed := time.Since(canceled); elapsed > 3*time.Second {
			t.Fatalf("canceled upload cleanup took %v", elapsed)
		}
	case <-time.After(sharedTimeout):
		t.Fatal("canceled upload did not return")
	}
	shared.server.WaitSessions(t, 1)
	shell.requireAlive(t)
	requireEmpty(t, release.remote)
}

func TestSSHTransportRequiresClient(t *testing.T) {
	t.Parallel()
	_, err := bootstrap.NewSSHTransport(nil).Start(t.Context(), []string{"sh", "-c", "true"}, io.Discard)
	if !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("nil client: %v", err)
	}
}

func requireEcho(t *testing.T, connection *bootstrap.Connection) {
	t.Helper()
	const message = "broker bytes\n"
	if _, err := io.WriteString(connection, message); err != nil {
		t.Fatal(err)
	}
	echo := make([]byte, len(message))
	if _, err := io.ReadFull(connection, echo); err != nil || string(echo) != message {
		t.Fatalf("broker lane echoed %q: %v", echo, err)
	}
}

func waitConnection(t *testing.T, connection *bootstrap.Connection) {
	t.Helper()
	exited := make(chan error, 1)
	go func() { exited <- connection.Wait() }()
	select {
	case <-exited:
	case <-time.After(sharedTimeout):
		t.Fatal("broker did not exit")
	}
	if err := connection.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireEmpty(t *testing.T, directory string) {
	t.Helper()
	deadline := time.Now().Add(sharedTimeout)
	for {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			return
		}
		if time.Now().After(deadline) {
			_ = filepath.WalkDir(directory, func(path string, d os.DirEntry, _ error) error {
				info, _ := d.Info()
				t.Logf("left: %s %v", path, info.Mode())
				if d.Name() == ".owner" {
					data, _ := os.ReadFile(path)
					t.Logf("owner: %q", data)
				}
				return nil
			})
			t.Fatalf("temporary broker deployment remains: %v", entries)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// execGate holds the server's answer to the n-th exec request.
type execGate struct {
	reached chan struct{}
	release chan struct{}
	event   string
	n       int64
	seen    atomic.Int64
}

func newExecGate(event string, n int64) *execGate {
	return &execGate{event: event, n: n, reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *execGate) pass(ctx context.Context, event string) {
	if event != g.event || g.seen.Add(1) != g.n {
		return
	}
	close(g.reached)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
}

func (g *execGate) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(sharedTimeout):
		t.Fatalf("server never received %s %d", g.event, g.n)
	}
}

func TestSSHTransportCanceledStartNeverSendsCommand(t *testing.T) {
	t.Parallel()
	for _, stop := range []string{"context", "close"} {
		t.Run(stop, func(t *testing.T) {
			t.Parallel()
			gate := newExecGate("session", 1)
			shared := newSharedSSH(t, &sshtest.Options{Gate: gate.pass})
			transport := bootstrap.NewSSHTransport(shared.client)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			late := filepath.Join(t.TempDir(), "late")
			result := make(chan error, 1)
			go func() {
				session, err := transport.Start(ctx, []string{"sh", "-c", "touch '" + late + "'"}, io.Discard)
				if session != nil {
					_ = session.Close()
				}
				result <- err
			}()
			gate.await(t)
			if stop == "context" {
				cancel()
			} else {
				_ = transport.Close()
			}
			err := <-result
			if err == nil || errors.Is(err, bootstrap.ErrOutcomeUnknown) {
				t.Fatalf("stop before the command: %v", err)
			}
			close(gate.release)
			shared.server.WaitSettled(t, 1)
			if commands := shared.server.Commands(); len(commands) != 0 {
				t.Fatalf("stopped start still sent %q", commands)
			}
			if _, err = os.Stat(late); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("stopped command ran: %v", err)
			}
		})
	}
}

func TestSSHTransportCancelAfterLaunchSentReportsUnknownOutcome(t *testing.T) {
	t.Parallel()
	// The first exec is discovery; the second launches the deployment script.
	gate := newExecGate("exec", 2)
	shared := newSharedSSH(t, &sshtest.Options{Gate: gate.pass})
	release := newSharedRelease(t, []byte(sharedFixture))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		connection, err := bootstrap.ConnectExec(ctx, release.options(shared.client))
		if connection != nil {
			_ = connection.Close()
			err = errors.New("canceled deployment returned a connection")
		}
		result <- err
	}()
	gate.await(t)
	cancel()
	err := <-result
	if !errors.Is(err, bootstrap.ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel after the launch request: %v", err)
	}
	close(gate.release)
	shared.server.WaitSessions(t, 0)
	requireEmpty(t, release.remote)
}

func TestSSHTransportReportsLostConnection(t *testing.T) {
	t.Parallel()
	shared := newSharedSSH(t, nil)
	release := newSharedRelease(t, []byte(sharedFixture))
	connection, err := bootstrap.ConnectExec(t.Context(), release.options(shared.client))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	requireEcho(t, connection)
	shared.server.Drop()
	exited := make(chan error, 1)
	go func() { exited <- connection.Wait() }()
	select {
	case err = <-exited:
		if !errors.Is(err, bootstrap.ErrConnectionLost) {
			t.Fatalf("lost connection: %v", err)
		}
	case <-time.After(sharedTimeout):
		t.Fatal("broker wait did not end after the connection dropped")
	}
}

func TestSSHTransportPassesDriveGrants(t *testing.T) {
	t.Parallel()
	shared := newSharedSSH(t, nil)
	argsFile := filepath.Join(t.TempDir(), "args")
	release := newSharedRelease(t, []byte("#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\nprintf '%s\\n' \"$@\" > '"+
		argsFile+"'\nexec cat\n"))
	options := release.options(shared.client)
	options.AllowDriveTopology, options.AllowEnclosureQueries = true, true
	connection, err := bootstrap.ConnectExec(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	requireEcho(t, connection)
	if err = connection.Close(); err != nil {
		t.Fatal(err)
	}
	waitConnection(t, connection)
	args, err := os.ReadFile(argsFile)
	if err != nil || !strings.HasSuffix(string(args), "--allow-drive-topology\n--allow-enclosure-queries\n") {
		t.Fatalf("broker arguments over a borrowed client: %q %v", args, err)
	}
}
