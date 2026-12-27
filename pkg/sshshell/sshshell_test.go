package sshshell_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshshell"
)

const shellTimeout = 10 * time.Second

type fixture struct {
	server *sshtest.Server
	client *ssh.Client
}

func newFixture(t *testing.T, execute sshtest.ExecFunc) *fixture {
	t.Helper()
	return newServerFixture(t, &sshtest.Options{Exec: execute})
}

// newServerFixture completes options with fresh keys and connects a client.
func newServerFixture(t *testing.T, options *sshtest.Options) *fixture {
	t.Helper()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	options.HostKey, options.ClientKey, options.User = host, user.PublicKey(), "test"
	server := sshtest.Start(t, options)
	ctx, cancel := context.WithTimeout(t.Context(), shellTimeout)
	defer cancel()
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", server.Address())
	if err != nil {
		t.Fatal(err)
	}
	connection, channels, requests, err := ssh.NewClientConn(raw, server.Address(), &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	})
	if err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	client := ssh.NewClient(connection, channels, requests)
	t.Cleanup(func() { _ = client.Close() })
	return &fixture{server: server, client: client}
}

type terminal struct {
	session *sshshell.Session
	input   *io.PipeWriter
	output  *bufio.Reader
}

func (f *fixture) start(ctx context.Context, t *testing.T) *terminal {
	t.Helper()
	input, writer := io.Pipe()
	reader, output := io.Pipe()
	session, err := sshshell.Start(ctx, f.client, &sshshell.Options{
		Stdin: input, Output: output, Term: "vt100", Rows: 30, Columns: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = session.Close()
		_ = writer.Close()
		_ = reader.Close()
	})
	return &terminal{session: session, input: writer, output: bufio.NewReader(reader)}
}

func (s *terminal) exchange(t *testing.T, line, want string) {
	t.Helper()
	if _, err := io.WriteString(s.input, line+"\n"); err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() {
		text, _ := s.output.ReadString('\n')
		got <- text
	}()
	select {
	case text := <-got:
		if text != want+"\n" {
			t.Fatalf("terminal answered %q, want %q", text, want)
		}
	case <-time.After(shellTimeout):
		t.Fatalf("terminal did not answer %q", line)
	}
}

func (s *terminal) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(s.input, line+"\n"); err != nil {
		t.Fatal(err)
	}
}

func (s *terminal) wait(t *testing.T) (sshshell.Exit, error) {
	t.Helper()
	type result struct {
		exit sshshell.Exit
		err  error
	}
	done := make(chan result, 1)
	go func() {
		exit, err := s.session.Wait()
		done <- result{exit, err}
	}()
	select {
	case r := <-done:
		return r.exit, r.err
	case <-time.After(2 * shellTimeout):
		t.Fatal("terminal session did not end")
		return sshshell.Exit{}, nil
	}
}

func TestLoginShellTerminalResizeAndExitStatus(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	shell := f.start(t.Context(), t)
	shell.exchange(t, "hello", "echo hello")
	if term, rows, columns := f.server.Terminal(); term != "vt100" || rows != 30 || columns != 100 {
		t.Fatalf("terminal request = %q %dx%d", term, rows, columns)
	}
	if err := shell.session.Resize(40, 120); err != nil {
		t.Fatal(err)
	}
	// Window changes need no reply, so wait until the server applied it.
	deadline := time.Now().Add(shellTimeout)
	for _, rows, columns := f.server.Terminal(); rows != 40 || columns != 120; _, rows, columns = f.server.Terminal() {
		if time.Now().After(deadline) {
			t.Fatalf("server terminal size = %dx%d", rows, columns)
		}
		time.Sleep(10 * time.Millisecond)
	}
	shell.exchange(t, "size", "size 40x120")
	if err := shell.session.Resize(0, 120); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("zero rows: %v", err)
	}
	shell.send(t, "exit 3")
	exit, err := shell.wait(t)
	if err != nil || exit.Signaled() || exit.Status != 3 {
		t.Fatalf("exit = %+v, %v", exit, err)
	}
	if commands := f.server.Commands(); len(commands) != 0 {
		t.Fatalf("login shell sent exec commands %q", commands)
	}
	// Ending a session leaves the shared client usable.
	again := f.start(t.Context(), t)
	again.exchange(t, "still", "echo still")
}

func TestExitZeroAndSignalAreDistinct(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	shell := f.start(t.Context(), t)
	shell.send(t, "exit 0")
	exit, err := shell.wait(t)
	if err != nil || exit.Signaled() || exit.Status != 0 {
		t.Fatalf("exit 0 = %+v, %v", exit, err)
	}
	shell = f.start(t.Context(), t)
	shell.send(t, "signal TERM")
	exit, err = shell.wait(t)
	if err != nil || !exit.Signaled() || exit.Signal != "TERM" {
		t.Fatalf("signal = %+v, %v", exit, err)
	}
}

func TestLostTransportAndMissingStatusAreDistinct(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	shell := f.start(t.Context(), t)
	shell.send(t, "noexit")
	exit, err := shell.wait(t)
	if !errors.Is(err, sshshell.ErrNoExitStatus) || exit != (sshshell.Exit{}) {
		t.Fatalf("missing status on a live connection = %+v, %v", exit, err)
	}
	shell = f.start(t.Context(), t)
	shell.exchange(t, "before", "echo before")
	f.server.Drop()
	exit, err = shell.wait(t)
	if !errors.Is(err, sshshell.ErrConnectionLost) || exit != (sshshell.Exit{}) {
		t.Fatalf("lost transport = %+v, %v", exit, err)
	}
}

func TestCloseAndCancellationEndOnlyTheSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	shell := f.start(t.Context(), t)
	shell.exchange(t, "one", "echo one")
	if err := shell.session.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := shell.wait(t); !errors.Is(err, sshshell.ErrClosed) {
		t.Fatalf("closed session: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	shell = f.start(ctx, t)
	shell.exchange(t, "two", "echo two")
	cancel()
	if _, err := shell.wait(t); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled session: %v", err)
	}
	f.server.WaitSessions(t, 0)
	f.start(t.Context(), t).exchange(t, "three", "echo three")
}

// TestCommandArgumentsReachEveryShellAsData runs a generated corpus of hostile
// arguments under each POSIX, fish, and csh family shell found on this host,
// as an SSH server would run the command line, and compares the exact argv.
func TestCommandArgumentsReachEveryShellAsData(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("remote login shells are POSIX, fish, or csh family shells")
	}
	// An external printf, not a shell builtin, writes each argument unchanged.
	printf, err := exec.LookPath("printf")
	if err != nil {
		t.Skip("printf unavailable")
	}
	corpus := hostileArguments()
	found := 0
	for _, name := range []string{"sh", "bash", "dash", "ksh", "mksh", "zsh", "fish", "csh", "tcsh"} {
		shell, lookErr := exec.LookPath(name)
		if lookErr != nil {
			t.Logf("%s is not installed; not checked", name)
			continue
		}
		found++
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, func(ctx context.Context, command string, channel ssh.Channel, _ <-chan string) uint32 {
				process := exec.CommandContext(ctx, shell, "-c", command)
				process.Stdout, process.Stderr = channel, channel.Stderr()
				if process.Run() != nil {
					return 1
				}
				return 0
			})
			for batch := range slices.Chunk(corpus, argumentBatch) {
				requireArgv(t, f, append([]string{printf, "%s" + argumentEnd}, batch...))
			}
		})
	}
	if found == 0 {
		t.Skip("no supported shell is installed")
	}
}

const (
	// printf turns this escape into the byte that ends each argument.
	argumentEnd   = "\\001"
	argumentBatch = 48
	corpusSize    = 600
	maxCorpusArg  = 16
)

func requireArgv(t *testing.T, f *fixture, argv []string) {
	t.Helper()
	var output strings.Builder
	session, err := sshshell.Start(t.Context(), f.client, &sshshell.Options{
		Stdin: strings.NewReader(""), Output: &output, Command: argv, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := (&terminal{session: session}).wait(t)
	if want := strings.Join(argv[2:], "\x01") + "\x01"; err != nil || exit.Status != 0 || output.String() != want {
		for _, argument := range argv[2:] {
			if !strings.Contains(output.String(), argument) {
				t.Errorf("argument %q did not arrive intact", argument)
			}
		}
		t.Fatalf("shell interpreted arguments: exit %+v %v; got %q, want %q", exit, err, output.String(), want)
	}
}

// hostileArguments returns fixed shell metacharacter cases and a seeded
// random corpus over every byte except NUL, CR, and LF, plus multibyte text.
func hostileArguments() []string {
	corpus := []string{
		"", "foo\\", "\\", "'", "''", "\\'", "'\\", "\\\\", "!", "!!", "a!b", "!$", "!-1", "^a^b",
		"$HOME", "${HOME}", "`id`", "$(id)", ";id", "|id", "&&id", "*", "?", "[a]", "{a,b}", "~", "~root",
		"#x", "a#b", "%", "%1", "&", "<x", ">x", "\t", "  ", " x ", "-n", "-e", "--", "\x01", "\x1b[31m",
		"\x7f", `"`, `"'"`, `$"x"`, `$'x'`, "a\\'b", "a\\!b", "(x)", "{x}", "=x", "\xff", "\xc3", "é€ß\u200b",
		"foo\\", "; touch pwned #",
	}
	alphabet := make([]string, 0, 260)
	for value := 1; value < 256; value++ {
		if value != '\n' && value != '\r' {
			alphabet = append(alphabet, string([]byte{byte(value)}))
		}
	}
	alphabet = append(alphabet, "é", "€", "\u200b", "中", "\ufffd")
	random := rand.New(rand.NewPCG(1, 2))
	for range corpusSize {
		var argument strings.Builder
		for range random.IntN(maxCorpusArg) {
			argument.WriteString(alphabet[random.IntN(len(alphabet))])
		}
		// Random bytes can form a character above U+FFFF, which Start refuses.
		if !strings.ContainsFunc(argument.String(), func(char rune) bool { return char > 0xFFFF }) {
			corpus = append(corpus, argument.String())
		}
	}
	return corpus
}

func TestStartRejectsUnsafeInput(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	cases := map[string]*sshshell.Options{
		"newline":   {Command: []string{"echo", "a\nb"}},
		"astral":    {Command: []string{"echo", "a\U0001F600b"}},
		"nul":       {Command: []string{"echo", "a\x00b"}},
		"empty":     {Command: []string{}},
		"program":   {Command: []string{"", "x"}},
		"term":      {Term: "xterm\n"},
		"size":      {Rows: 0, Columns: 80},
		"no-output": {},
	}
	for name, options := range cases {
		if options.Rows == 0 && name != "size" {
			options.Rows = 24
		}
		options.Columns = 80
		options.Stdin = strings.NewReader("")
		if name != "no-output" {
			options.Output = io.Discard
		}
		if _, err := sshshell.Start(t.Context(), f.client, options); !errors.Is(err, os.ErrInvalid) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if f.server.Sessions() != 0 || len(f.server.Commands()) != 0 {
		t.Fatal("rejected input reached the server")
	}
}

func TestWindowsServerRefusesCommandLines(t *testing.T) {
	t.Parallel()
	f := newServerFixture(t, &sshtest.Options{Version: "SSH-2.0-OpenSSH_for_Windows_9.5"})
	_, err := sshshell.Start(t.Context(), f.client, &sshshell.Options{
		Stdin: strings.NewReader(""), Output: io.Discard, Command: []string{"whoami"}, Rows: 24, Columns: 80,
	})
	if !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Windows command line: %v", err)
	}
	if f.server.Sessions() != 0 || len(f.server.Commands()) != 0 {
		t.Fatal("refused command reached the server")
	}
}

// gated releases the server's answer to one event when the test says so.
type gated struct {
	event   string
	reached chan struct{}
	release chan struct{}
	once    atomic.Bool
}

func newGated(event string) *gated {
	return &gated{event: event, reached: make(chan struct{}), release: make(chan struct{})}
}

func (g *gated) pass(ctx context.Context, event string) {
	if event != g.event || !g.once.CompareAndSwap(false, true) {
		return
	}
	close(g.reached)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
}

func (g *gated) await(t *testing.T) {
	t.Helper()
	select {
	case <-g.reached:
	case <-time.After(shellTimeout):
		t.Fatalf("server never received %s", g.event)
	}
}

func startAsync(ctx context.Context, f *fixture, command []string) <-chan error {
	result := make(chan error, 1)
	go func() {
		session, err := sshshell.Start(ctx, f.client, &sshshell.Options{
			Stdin: strings.NewReader(""), Output: io.Discard, Command: command, Rows: 24, Columns: 80,
		})
		if session != nil {
			_ = session.Close()
			err = errors.New("canceled start returned a session")
		}
		result <- err
	}()
	return result
}

func TestCanceledStartNeverSendsTheCommand(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"session", "pty-req"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			gate := newGated(stage)
			f := newServerFixture(
				t,
				&sshtest.Options{
					Gate: gate.pass,
					Exec: func(context.Context, string, ssh.Channel, <-chan string) uint32 {
						return 0
					},
				},
			)
			ctx, cancel := context.WithCancel(t.Context())
			result := startAsync(ctx, f, []string{"touch", "late"})
			gate.await(t)
			cancel()
			err := <-result
			if !errors.Is(err, context.Canceled) || errors.Is(err, sshshell.ErrOutcomeUnknown) {
				t.Fatalf("cancel before the command: %v", err)
			}
			close(gate.release)
			f.server.WaitSettled(t, 1)
			for _, request := range f.server.Requests() {
				if request == "exec" || request == "shell" {
					t.Fatalf("canceled start still sent %s", request)
				}
			}
		})
	}
}

func TestCancelAfterCommandSentReportsUnknownOutcome(t *testing.T) {
	t.Parallel()
	gate := newGated("exec")
	f := newServerFixture(
		t,
		&sshtest.Options{Gate: gate.pass, Exec: func(context.Context, string, ssh.Channel, <-chan string) uint32 {
			return 0
		}},
	)
	ctx, cancel := context.WithCancel(t.Context())
	result := startAsync(ctx, f, []string{"touch", "maybe"})
	gate.await(t)
	cancel()
	if err := <-result; !errors.Is(err, sshshell.ErrOutcomeUnknown) || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel after the command was sent: %v", err)
	}
	close(gate.release)
	f.server.WaitSessions(t, 0)
}

func TestExitZeroWithUnreadInputIsZero(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	// The terminal exits after the first line; the rest of the input is never read.
	input := io.MultiReader(strings.NewReader("exit 0\n"), endless{})
	session, err := sshshell.Start(t.Context(), f.client, &sshshell.Options{
		Stdin: input, Output: io.Discard, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	exit, err := (&terminal{session: session}).wait(t)
	if err != nil || exit != (sshshell.Exit{}) {
		t.Fatalf("exit 0 with unread input = %+v, %v", exit, err)
	}
}

type endless struct{}

func (endless) Read(data []byte) (int, error) {
	for index := range data {
		data[index] = 'x'
	}
	return len(data), nil
}

var errOutputFull = errors.New("output sink failed")

type failingOutput struct{}

func (failingOutput) Write([]byte) (int, error) { return 0, errOutputFull }

func TestOutputFailureEndsTheSession(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	session, err := sshshell.Start(t.Context(), f.client, &sshshell.Options{
		Stdin: input, Output: failingOutput{}, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The terminal echoes, so the first output write fails; the remote never exits.
	if _, err = io.WriteString(writer, "hello\n"); err != nil {
		t.Fatal(err)
	}
	if _, err = (&terminal{session: session}).wait(t); !errors.Is(err, errOutputFull) {
		t.Fatalf("output failure: %v", err)
	}
	f.server.WaitSessions(t, 0)
}

func TestWaitResultNeverChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	shell := f.start(t.Context(), t)
	shell.send(t, "exit 5")
	if err := shell.session.Close(); err != nil {
		t.Fatal(err)
	}
	first, firstErr := shell.wait(t)
	f.server.WaitSessions(t, 0)
	time.Sleep(50 * time.Millisecond)
	second, secondErr := shell.wait(t)
	if first != second || !errors.Is(secondErr, firstErr) || !errors.Is(firstErr, secondErr) {
		t.Fatalf("Wait changed from %+v %v to %+v %v", first, firstErr, second, secondErr)
	}
}

// TestMissingStatusOnUnresponsiveServerIsNotLost shows that a live server
// that is slow to answer connection requests is not reported as lost.
func TestMissingStatusOnUnresponsiveServerIsNotLost(t *testing.T) {
	t.Parallel()
	f := newServerFixture(t, &sshtest.Options{Gate: func(ctx context.Context, event string) {
		if event == "global" {
			<-ctx.Done()
		}
	}})
	shell := f.start(t.Context(), t)
	shell.send(t, "noexit")
	started := time.Now()
	if _, err := shell.wait(t); !errors.Is(err, sshshell.ErrNoExitStatus) {
		t.Fatalf("missing status on a slow server: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("missing status took %v", elapsed)
	}
}

func TestLostConnectionAfterCommandSentReportsUnknownOutcome(t *testing.T) {
	t.Parallel()
	gate := newGated("exec")
	f := newServerFixture(
		t,
		&sshtest.Options{Gate: gate.pass, Exec: func(context.Context, string, ssh.Channel, <-chan string) uint32 {
			return 0
		}},
	)
	result := startAsync(t.Context(), f, []string{"touch", "maybe"})
	gate.await(t)
	f.server.Drop()
	if err := <-result; !errors.Is(err, sshshell.ErrOutcomeUnknown) {
		t.Fatalf("lost connection after the command was sent: %v", err)
	}
}

func TestRefusedCommandIsNotAnUnknownOutcome(t *testing.T) {
	t.Parallel()
	f := newServerFixture(t, &sshtest.Options{
		Exec:   func(context.Context, string, ssh.Channel, <-chan string) uint32 { return 0 },
		Reject: func(string) bool { return true },
	})
	err := <-startAsync(t.Context(), f, []string{"touch", "refused"})
	if err == nil || errors.Is(err, sshshell.ErrOutcomeUnknown) {
		t.Fatalf("explicitly refused command: %v", err)
	}
}

// TestOutputFailingDuringStartEndsTheSession fails the first output write
// while Start may still be running: the server writes as soon as the command
// starts. The write error must be the result, and no channel or remote
// process may stay.
func TestOutputFailingDuringStartEndsTheSession(t *testing.T) {
	t.Parallel()
	var running atomic.Int64
	f := newFixture(t, func(ctx context.Context, _ string, channel ssh.Channel, _ <-chan string) uint32 {
		running.Add(1)
		defer running.Add(-1)
		_, _ = channel.Write([]byte("output at once\n"))
		<-ctx.Done()
		return 0
	})
	const starts, workers = 1000, 8
	var group sync.WaitGroup
	failures := make(chan error, starts)
	for range workers {
		group.Go(func() {
			for range starts / workers {
				input, writer := io.Pipe()
				session, err := sshshell.Start(t.Context(), f.client, &sshshell.Options{
					Stdin: input, Output: failingOutput{}, Command: []string{"true"}, Rows: 24, Columns: 80,
				})
				if err != nil {
					failures <- err
				} else if _, err = session.Wait(); !errors.Is(err, errOutputFull) {
					failures <- fmt.Errorf("wait reported %w, not the output error", err)
				}
				_ = writer.Close()
			}
		})
	}
	group.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	f.server.WaitSessions(t, 0)
	deadline := time.Now().Add(shellTimeout)
	for running.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("%d remote commands still run", running.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
}
