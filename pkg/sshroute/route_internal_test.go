package sshroute

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshshell"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

const (
	testPassword    = "test password"
	testWait        = 5 * time.Second
	shortInterval   = 100 * time.Millisecond
	shortDialLimit  = 300 * time.Millisecond
	slowAnswerDelay = 3 * shortDialLimit
	// x/crypto queues 64 writes during a key exchange before writers block.
	maxPendingWrites = 64
)

func testSettings() settings {
	return settings{limit: defaultDialLimit, keepalive: shortInterval, misses: keepaliveMisses}
}

type promptFunc func(context.Context, sshauth.Prompt) (string, error)

func (ask promptFunc) Ask(ctx context.Context, prompt sshauth.Prompt) (string, error) {
	return ask(ctx, prompt)
}

// passwordHop starts a password-only server and builds its hop with prompter.
func passwordHop(t *testing.T, prompter sshauth.Prompter) Hop {
	t.Helper()
	host := sshtest.NewSigner(t)
	server := sshtest.Start(t, &sshtest.Options{HostKey: host, User: "test", Password: testPassword})
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	trust := filepath.Join(directory, "known_hosts")
	line := knownhosts.Line([]string{server.Address()}, host.PublicKey()) + "\n"
	if err := os.WriteFile(trust, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	target := &sshtarget.Target{
		Name: "password-node", Host: "127.0.0.1", Port: server.Port(), User: "test", AgentSocket: "none",
		IdentityFiles: []string{}, CertificateFiles: []string{}, KnownHostsFiles: []string{trust},
	}
	config, credentials, err := sshauth.Build(t.Context(), target, prompter)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = credentials.Close() })
	return Hop{Target: target, Config: config, Credentials: credentials}
}

func TestPromptTimeDoesNotCountAgainstTheDialLimit(t *testing.T) {
	t.Parallel()
	hop := passwordHop(t, promptFunc(func(ctx context.Context, _ sshauth.Prompt) (string, error) {
		select {
		case <-time.After(slowAnswerDelay):
			return testPassword, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}))
	conn, err := dial(
		t.Context(),
		&Route{Target: hop},
		settings{limit: shortDialLimit, keepalive: time.Hour, misses: 1},
	)
	if err != nil {
		t.Fatalf("slow typing exhausted the dial limit: %v", err)
	}
	_ = conn.Close()
}

func TestDialEndClosesOpenPrompts(t *testing.T) {
	t.Parallel()
	asked, ended := make(chan struct{}), make(chan error, 1)
	hop := passwordHop(t, promptFunc(func(ctx context.Context, _ sshauth.Prompt) (string, error) {
		close(asked)
		<-ctx.Done()
		ended <- ctx.Err()
		return "", ctx.Err()
	}))
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		conn, err := dial(ctx, &Route{Target: hop}, testSettings())
		if conn != nil {
			_ = conn.Close()
		}
		result <- err
	}()
	select {
	case <-asked:
	case <-time.After(testWait):
		t.Fatal("password prompt never opened")
	}
	cancel()
	if err := <-result; !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "password-node") {
		t.Fatalf("canceled dial: %v", err)
	}
	select {
	case <-ended:
	case <-time.After(testWait):
		t.Fatal("the prompt stayed open after the dial ended")
	}
}

// keyedRoute dials one key-authenticated server directly.
func keyedRoute(t *testing.T, s settings) (*Conn, *sshtest.Server) {
	t.Helper()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	server := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	target := &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: server.Port(), User: "test"}
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	conn, err := dial(t.Context(), &Route{Target: Hop{Target: target, Config: config}}, s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn, server
}

func TestKeepaliveClosesAStalledConnection(t *testing.T) {
	t.Parallel()
	conn, server := keyedRoute(t, testSettings())
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	shell, err := sshshell.Start(t.Context(), conn.Client(), &sshshell.Options{
		Stdin: input, Output: io.Discard, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Freeze()
	waited := make(chan error, 1)
	go func() { waited <- conn.Wait() }()
	select {
	case err = <-waited:
		if !errors.Is(err, ErrKeepaliveTimeout) || !errors.Is(err, ErrConnectionLost) {
			t.Fatalf("stalled connection: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("keepalive never closed the stalled connection")
	}
	if _, err = shell.Wait(); !errors.Is(err, sshshell.ErrConnectionLost) {
		t.Fatalf("session on the stalled connection: %v", err)
	}
}

func TestKeepaliveToleratesALateAnswer(t *testing.T) {
	t.Parallel()
	conn, server := keyedRoute(t, testSettings())
	// One interval of silence, as after a laptop resumes, is one miss, not three.
	server.Freeze()
	time.Sleep(shortInterval + shortInterval/2)
	server.Thaw()
	time.Sleep(keepaliveMisses * 2 * shortInterval)
	if _, _, err := conn.Client().SendRequest("keepalive@openssh.com", true, nil); err != nil {
		t.Fatalf("a late keepalive answer closed a healthy connection: %v", err)
	}
	if server.GlobalRequests() < 2 {
		t.Fatal("no keepalive was sent")
	}
}

func TestCloseWithAStalledParentIsBounded(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	node := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	guest := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	// A tiny rekey threshold makes writes on the stalled parent wait for a key exchange.
	config.RekeyThreshold = 1
	quiet := settings{limit: defaultDialLimit, keepalive: time.Hour, misses: 1}
	parent, err := dial(t.Context(), &Route{Target: Hop{
		Target: &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: node.Port(), User: "test"}, Config: config,
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	child, err := dial(t.Context(), &Route{Parent: parent.Client(), Target: Hop{
		Target: &sshtarget.Target{Name: "guest", Host: "127.0.0.1", Port: guest.Port(), User: "test"}, Config: config,
	}}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	node.Freeze()
	t.Cleanup(node.Thaw)
	go func() {
		for range 4 * maxPendingWrites {
			_, _, _ = parent.Client().SendRequest("noop@test", false, make([]byte, 512))
		}
	}()
	time.Sleep(shortDialLimit)
	closed := make(chan error, 1)
	go func() { closed <- child.Close() }()
	select {
	case <-closed:
	case <-time.After(2 * closeTimeout):
		t.Fatal("Close waited on the stalled parent connection")
	}
}

// TestKeepaliveThroughAStalledParentEndsWaitAndSessions covers a parent whose
// network dies silently: the child's keepalive must end its Wait and sessions.
func TestKeepaliveThroughAStalledParentEndsWaitAndSessions(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	node := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	guest := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	parent, err := dial(t.Context(), &Route{Target: Hop{
		Target: &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: node.Port(), User: "test"}, Config: config,
	}}, settings{limit: defaultDialLimit, keepalive: time.Hour, misses: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	child, err := dial(t.Context(), &Route{Parent: parent.Client(), Target: Hop{
		Target: &sshtarget.Target{Name: "guest", Host: "127.0.0.1", Port: guest.Port(), User: "test"}, Config: config,
	}}, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Close() })
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })
	shell, err := sshshell.Start(t.Context(), child.Client(), &sshshell.Options{
		Stdin: input, Output: io.Discard, Rows: 24, Columns: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	node.Freeze()
	t.Cleanup(node.Thaw)
	waited := make(chan error, 1)
	go func() { waited <- child.Wait() }()
	select {
	case err = <-waited:
		if !errors.Is(err, ErrKeepaliveTimeout) {
			t.Fatalf("child through a stalled parent: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("Wait did not end after the keepalive timeout through a stalled parent")
	}
	ended := make(chan error, 1)
	go func() {
		_, waitErr := shell.Wait()
		ended <- waitErr
	}()
	select {
	case err = <-ended:
		if !errors.Is(err, sshshell.ErrConnectionLost) {
			t.Fatalf("session on the lost child: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("a session on the lost child did not end")
	}
}

// TestReceivedDataCountsAsLife covers a server that ignores keepalives while
// data still arrives, as on a slow link whose answers queue behind data.
func TestReceivedDataCountsAsLife(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	streamFor := 8 * shortInterval * keepaliveMisses
	server := sshtest.Start(t, &sshtest.Options{
		HostKey: host, ClientKey: user.PublicKey(), User: "test",
		Gate: func(ctx context.Context, event string) {
			if event == "global" {
				<-ctx.Done()
			}
		},
		Exec: func(ctx context.Context, _ string, channel ssh.Channel, _ <-chan string) uint32 {
			stop := time.After(streamFor)
			for {
				select {
				case <-ctx.Done():
					return 1
				case <-stop:
					return 0
				case <-time.After(shortInterval / 4):
					if _, err := channel.Write([]byte{'.'}); err != nil {
						return 1
					}
				}
			}
		},
	})
	target := &sshtarget.Target{Name: "slow", Host: "127.0.0.1", Port: server.Port(), User: "test"}
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	conn, err := dial(t.Context(), &Route{Target: Hop{Target: target, Config: config}}, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	session, err := conn.Client().NewSession()
	if err != nil {
		t.Fatal(err)
	}
	before := conn.Received()
	if err = session.Run("stream"); err != nil {
		t.Fatalf("a connection with arriving data was closed: %v", err)
	}
	if conn.Received() <= before {
		t.Fatalf("Received stayed at %d while data arrived", before)
	}
	// Idle and silent, a server that ignores keepalives is treated as dead.
	waited := make(chan error, 1)
	go func() { waited <- conn.Wait() }()
	select {
	case err = <-waited:
		if !errors.Is(err, ErrKeepaliveTimeout) {
			t.Fatalf("idle silent server: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("an idle server that ignores keepalives was kept forever")
	}
}

// TestWaitEndsThroughAStalledParentWithJumps closes a route of jumps behind a
// stalled borrowed parent: Wait must end although every write on it blocks.
func TestWaitEndsThroughAStalledParentWithJumps(t *testing.T) {
	t.Parallel()
	for _, jumps := range []int{1, 2} {
		t.Run(strconv.Itoa(jumps), func(t *testing.T) {
			t.Parallel()
			closeBehindStalledParent(t, jumps)
		})
	}
}

func closeBehindStalledParent(t *testing.T, jumps int) {
	t.Helper()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	start := func() *sshtest.Server {
		return sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	}
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)},
		HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	hop := func(name string, server *sshtest.Server) Hop {
		return Hop{
			Target: &sshtarget.Target{Name: name, Host: "127.0.0.1", Port: server.Port(), User: "test"},
			Config: config,
		}
	}
	stalled := *config
	// A tiny rekey threshold makes writes on the stalled parent wait for a key exchange.
	stalled.RekeyThreshold = 1
	node := start()
	quiet := settings{limit: defaultDialLimit, keepalive: time.Hour, misses: 1}
	parentHop := hop("node", node)
	parentHop.Config = &stalled
	parent, err := dial(t.Context(), &Route{Target: parentHop}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	route := &Route{Parent: parent.Client(), Target: hop("guest", start())}
	for index := range jumps {
		route.Jumps = append(route.Jumps, hop("jump-"+strconv.Itoa(index), start()))
	}
	child, err := dial(t.Context(), route, quiet)
	if err != nil {
		t.Fatal(err)
	}
	node.Freeze()
	t.Cleanup(node.Thaw)
	go func() {
		for range 4 * maxPendingWrites {
			_, _, _ = parent.Client().SendRequest("noop@test", false, make([]byte, 512))
		}
	}()
	time.Sleep(shortDialLimit)
	_ = child.Close()
	waited := make(chan error, 1)
	go func() { waited <- child.Wait() }()
	select {
	case err = <-waited:
		if err != nil {
			t.Fatalf("Wait after Close: %v", err)
		}
	case <-time.After(testWait):
		t.Fatal("Wait hung on the stalled parent")
	}
}

// TestCloseThroughAParentWithJumpsIsClean closes a healthy route of jumps
// behind a borrowed parent: closing its pipes first is not a failure.
func TestCloseThroughAParentWithJumpsIsClean(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	hop := func(name string) Hop {
		server := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
		return Hop{
			Target: &sshtarget.Target{Name: name, Host: "127.0.0.1", Port: server.Port(), User: "test"},
			Config: config,
		}
	}
	quiet := settings{limit: defaultDialLimit, keepalive: time.Hour, misses: 1}
	parent, err := dial(t.Context(), &Route{Target: hop("node")}, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	for range 5 {
		child, dialErr := dial(
			t.Context(),
			&Route{Parent: parent.Client(), Jumps: []Hop{hop("jump")}, Target: hop("guest")},
			quiet,
		)
		if dialErr != nil {
			t.Fatal(dialErr)
		}
		if err = child.Close(); err != nil {
			t.Fatalf("a clean close reported %v", err)
		}
	}
}
