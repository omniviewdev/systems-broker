package sshaccess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess/internal/accesstest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// floodServer is an SSH server whose sessions stream output without end.
func floodServer(t *testing.T, authorized ssh.PublicKey) (ssh.Signer, string) {
	t.Helper()
	host, _ := accesstest.Key(t, accesstest.PrivateDir(t))
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), authorized.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("key not authorized")
		},
	}
	config.AddHostKey(host)
	listener := listenTCP(t)
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			go flood(raw, config)
		}
	}()
	return host, listener.Addr().String()
}

func flood(raw net.Conn, config *ssh.ServerConfig) {
	conn, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(requests)
	for nc := range channels {
		channel, reqs, acceptErr := nc.Accept()
		if acceptErr != nil {
			continue
		}
		go func() {
			for r := range reqs {
				_ = r.Reply(true, nil)
				if r.Type == "exec" {
					go func() { _, _ = io.Copy(channel, zeroes{}) }()
				}
			}
		}()
	}
}

type zeroes struct{}

func (zeroes) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	var config net.ListenConfig
	listener, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

// throttle forwards to backend and passes what the server sends at rate
// bytes per second, as a slow link does.
func throttle(t *testing.T, backend string, rate int) uint16 {
	t.Helper()
	listener := listenTCP(t)
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			var dialer net.Dialer
			server, err := dialer.DialContext(context.Background(), "tcp", backend)
			if err != nil {
				_ = client.Close()
				continue
			}
			go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
			go slowCopy(client, server, rate)
		}
	}()
	port, _ := strconv.ParseUint(listener.Addr().(*net.TCPAddr).AddrPort().String()[len("127.0.0.1:"):], 10, 16)
	return uint16(port)
}

func slowCopy(to, from net.Conn, rate int) {
	defer func() { _ = to.Close() }()
	buf := make([]byte, 4096)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			if _, writeErr := to.Write(buf[:n]); writeErr != nil {
				return
			}
			time.Sleep(time.Duration(n) * time.Second / time.Duration(rate))
		}
		if err != nil {
			return
		}
	}
}

// A connection that is receiving data is alive: a second shell on a busy
// slow link takes it without a probe, and the busy shell goes on.
func TestABusyConnectionOnASlowLinkTakesAnotherLease(t *testing.T) {
	t.Parallel()
	dir := accesstest.PrivateDir(t)
	signer, keyPath := accesstest.Key(t, dir)
	host, backend := floodServer(t, signer.PublicKey())
	port := throttle(t, backend, 100*1024)
	known := filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize("127.0.0.1:" + strconv.Itoa(int(port)))}, host.PublicKey())
	if err := os.WriteFile(known, []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newManager(t, &Config{Texts: testTexts(), Resolver: &fakeAPI{}, Section: &sshsection.Section{
		User: "root", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{known},
		Nodes: map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: port}},
	}})
	m.probeAfter, m.probeTimeout = 300*time.Millisecond, time.Second
	first := acquire(t, m, "pve1")
	defer first.Release()
	session, err := first.Client().NewSession()
	if err != nil {
		t.Fatal(err)
	}
	var got atomic.Int64
	session.Stdout = writerFunc(func(p []byte) (int, error) { got.Add(int64(len(p))); return len(p), nil })
	if err = session.Start("flood"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second) // past probeAfter, the link full
	started := time.Now()
	second, err := m.Acquire(context.Background(), "pve1")
	if err != nil {
		t.Fatalf("second lease after %v: %v", time.Since(started), err)
	}
	second.Release()
	if took := time.Since(started); took > 500*time.Millisecond {
		t.Errorf("the second lease waited %v", took)
	}
	if first.Err() != nil {
		t.Fatalf("the second lease ended the busy first one: %v", first.Err())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A probe that gets no answer is the new caller's answer alone: the
// connection and its leases stay until the keepalive rule decides.
func TestAFailedProbeLeavesTheConnectionToTheKeepalives(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	e.m.probeAfter, e.m.probeTimeout = 0, 300*time.Millisecond
	old := acquire(t, e.m, "pve1")
	defer old.Release()
	e.srv.Freeze()
	started := time.Now()
	_, err := e.m.Acquire(context.Background(), "pve1")
	if got := errorOf(
		t,
		err,
	); got.Class != ClassNotAnswering || !got.Retryable ||
		!strings.Contains(got.Message, "pve1") {
		t.Fatalf("got %s %q", got.Class, got.Message)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Fatalf("the caller waited %v", took)
	}
	if old.Err() != nil || e.srv.Accepted() != 1 {
		t.Fatalf("the probe ended the connection (%v) or dialled again (%d)", old.Err(), e.srv.Accepted())
	}
}

// A connection that answers is used without a second dial.
func TestAProbeKeepsALiveConnection(t *testing.T) {
	t.Parallel()
	e := newEnv(t, true)
	e.m.probeAfter = 0
	acquire(t, e.m, "pve1").Release()
	acquire(t, e.m, "pve1").Release()
	if e.srv.Accepted() != 1 {
		t.Fatalf("accepted %d connections", e.srv.Accepted())
	}
}

// A connection that ends as a probe starts is no "not answering": the
// caller waits for the end and gets a new connection.
func TestAConnectionThatEndsAsTheProbeStartsIsDialledAgain(t *testing.T) {
	t.Parallel()
	for range 30 {
		e := newEnv(t, true)
		e.m.probeAfter = 0
		first := acquire(t, e.m, "pve1")
		e.srv.Drop()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		lease, err := e.m.Acquire(ctx, "pve1")
		cancel()
		if err != nil {
			t.Fatalf("Acquire after the connection ended: %v", err)
		}
		lease.Release()
		first.Release()
		e.m.Close()
	}
}
