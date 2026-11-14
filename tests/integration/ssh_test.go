//go:build integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

type sshEnvironment struct {
	address    string
	user       string
	key        string
	knownHosts string
	broker     string
	workload   string
}

func remoteEnvironment(t testing.TB) sshEnvironment {
	t.Helper()
	if os.Getenv("BROKER_INTEGRATION") != "1" {
		t.Skip("set BROKER_INTEGRATION=1 or use tests/integration/run.sh")
	}
	env := sshEnvironment{
		address:    os.Getenv("BROKER_TEST_SSH_ADDR"),
		user:       os.Getenv("BROKER_TEST_SSH_USER"),
		key:        os.Getenv("BROKER_TEST_SSH_KEY"),
		knownHosts: os.Getenv("BROKER_TEST_KNOWN_HOSTS"),
		broker:     os.Getenv("BROKER_TEST_REMOTE_BINARY"),
		workload:   os.Getenv("BROKER_TEST_REMOTE_WORKLOAD"),
	}
	if env.address == "" || env.user == "" || env.user == "root" || env.key == "" || env.knownHosts == "" ||
		env.broker == "" ||
		env.workload == "" {
		t.Fatal("integration requires non-root SSH user, address, key, pinned known_hosts, broker and workload paths")
	}
	return env
}

func (env sshEnvironment) config(t testing.TB) *ssh.ClientConfig {
	t.Helper()
	key, err := os.ReadFile(env.key)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	hostKey, err := knownhosts.New(env.knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	return &ssh.ClientConfig{
		User:            env.user,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: hostKey,
		Timeout:         10 * time.Second,
	}
}

func (env sshEnvironment) connect(t testing.TB, ctx context.Context) *ssh.Client {
	t.Helper()
	config := env.config(t)
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", env.address)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	if until, ok := ctx.Deadline(); ok && until.Before(deadline) {
		deadline = until
	}
	if err := conn.SetDeadline(deadline); err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	connection, channels, requests, err := ssh.NewClientConn(conn, env.address, config)
	if err != nil {
		_ = conn.Close()
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	return ssh.NewClient(connection, channels, requests)
}

// boundedLog keeps diagnostics bounded even if a broken remote executable floods stderr.
type boundedLog struct {
	mu        sync.Mutex
	data      bytes.Buffer
	truncated bool
}

func (log *boundedLog) Write(data []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	n := len(data)
	remaining := max(0, 16*1024-log.data.Len())
	if n > remaining {
		log.truncated = true
	}
	_, _ = log.data.Write(data[:min(remaining, n)])
	return n, nil
}

func (log *boundedLog) String() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.truncated {
		return log.data.String() + "\n[stderr truncated at 16384 bytes]"
	}
	return log.data.String()
}

type sshTransport struct {
	reader     io.Reader
	writer     io.Writer
	connection *ssh.Client
	once       sync.Once
	done       chan struct{}
}

func (transport *sshTransport) Read(data []byte) (int, error) {
	return transport.reader.Read(data)
}

func (transport *sshTransport) Write(data []byte) (int, error) {
	return transport.writer.Write(data)
}
func (transport *sshTransport) Close() error {
	transport.once.Do(func() {
		// This transport owns the whole SSH connection, not a half-close.
		// Closing it directly releases writes without queuing an SSH EOF.
		_ = transport.connection.Close()
		close(transport.done)
	})
	return nil
}

func remoteClient(t testing.TB, ctx context.Context, env sshEnvironment) (*client.Client, *sshTransport) {
	t.Helper()
	connection := env.connect(t, ctx)
	session, err := connection.NewSession()
	if err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		_ = connection.Close()
		t.Fatal(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		_ = connection.Close()
		t.Fatal(err)
	}
	log := new(boundedLog)
	session.Stderr = log
	transport := &sshTransport{reader: stdout, writer: stdin, connection: connection, done: make(chan struct{})}
	t.Cleanup(func() {
		_ = transport.Close()
		if output := log.String(); output != "" {
			t.Logf("broker stderr: %s", output)
		}
	})
	if err := session.Start(shellQuote(env.broker)); err != nil {
		_ = transport.Close()
		t.Fatal(err)
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = transport.Close()
		case <-transport.done:
		}
	}()
	broker, err := client.Dial(ctx, transport, client.Options{})
	if err != nil {
		_ = transport.Close()
		t.Fatalf("SDK handshake: %v; stderr: %s", err, log.String())
	}
	t.Cleanup(func() { _ = broker.Close() })
	return broker, transport
}

type workloadInfo struct {
	PID      int   `json:"pid"`
	UID      int   `json:"uid"`
	Port     int   `json:"port"`
	Children []int `json:"children"`
	Sockets  int   `json:"sockets"`
}

type remoteWorkload struct {
	info       workloadInfo
	stdin      io.WriteCloser
	session    *ssh.Session
	connection *ssh.Client
	log        *boundedLog
	done       chan struct{}
	once       sync.Once
	err        error
}

func startWorkload(
	t testing.TB,
	ctx context.Context,
	env sshEnvironment,
	sockets, children int,
	churn bool,
) *remoteWorkload {
	t.Helper()
	connection := env.connect(t, ctx)
	session, err := connection.NewSession()
	if err != nil {
		_ = connection.Close()
		t.Fatal(err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		_ = session.Close()
		_ = connection.Close()
		t.Fatal(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		_ = session.Close()
		_ = connection.Close()
		t.Fatal(err)
	}
	work := &remoteWorkload{
		stdin:      stdin,
		session:    session,
		connection: connection,
		log:        new(boundedLog),
		done:       make(chan struct{}),
	}
	session.Stderr = work.log
	args := fmt.Sprintf(" -sockets %d -children %d -churn=%t -duration 45s", sockets, children, churn)
	if err := session.Start(shellQuote(env.workload) + args); err != nil {
		_ = session.Close()
		_ = connection.Close()
		t.Fatal(err)
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = session.Close()
			_ = connection.Close()
		case <-work.done:
		}
	}()
	t.Cleanup(func() {
		if err := work.stop(); err != nil {
			t.Errorf("workload cleanup: %v; stderr: %s", err, work.log.String())
		}
	})
	if err := json.NewDecoder(io.LimitReader(stdout, 4096)).Decode(&work.info); err != nil {
		t.Fatalf("workload ready: %v; stderr: %s", err, work.log.String())
	}
	if work.info.PID <= 0 || work.info.UID == 0 || work.info.Port <= 0 || len(work.info.Children) != children ||
		work.info.Sockets != sockets*2+1 {
		t.Fatalf("invalid native workload readiness: %+v", work.info)
	}
	return work
}

func (work *remoteWorkload) stop() error {
	work.once.Do(func() {
		_ = work.stdin.Close()
		finished := make(chan error, 1)
		go func() { finished <- work.session.Wait() }()
		select {
		case work.err = <-finished:
		case <-time.After(5 * time.Second):
			_ = work.session.Close()
			_ = work.connection.Close()
			work.err = fmt.Errorf("workload failed to exit after stdin EOF")
		}
		_ = work.connection.Close()
		close(work.done)
	})
	return work.err
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func remoteBrokerPID(t testing.TB, ctx context.Context, broker *client.Client, executable string) uint32 {
	t.Helper()
	records, _, err := listAll(ctx, broker, &v1.Request{Probe: "processes", Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	var pid uint32
	for _, record := range records {
		process := record.GetProcess()
		if process == nil || process.Ref == nil {
			continue
		}
		if process.Name != path.Base(executable) && process.GetExecutable() != executable {
			continue
		}
		if pid != 0 {
			t.Fatalf("multiple broker processes remain alive: %d and %d", pid, process.Ref.Pid)
		}
		pid = process.Ref.Pid
	}
	if pid == 0 {
		t.Fatal("native process snapshot omitted broker itself")
	}
	return pid
}

func assertRemoteGone(t testing.TB, ctx context.Context, env sshEnvironment, pid uint32) {
	t.Helper()
	connection := env.connect(t, ctx)
	defer connection.Close()
	session, err := connection.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	log := new(boundedLog)
	session.Stdout = log
	session.Stderr = log
	stop := context.AfterFunc(ctx, func() { _ = connection.Close() })
	defer stop()
	command := shellQuote(env.workload) + " -assert-gone " + strconv.FormatUint(uint64(pid), 10) + " -duration 5s"
	if err := session.Run(command); err != nil {
		t.Fatalf("broker cleanup: %v; remote: %s", err, log.String())
	}
}
