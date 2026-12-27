package sshaccess

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess/internal/accesstest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// failingResolver breaks the Resolver rule: it fails with its own error.
type failingResolver struct{ calls atomic.Int32 }

func (f *failingResolver) Directory(context.Context) (Directory, error) {
	f.calls.Add(1)
	return Directory{}, errors.New("api down")
}

// A Resolver's own error is the caller's failure, once: Acquire does not
// ask again and again.
func TestAResolverErrorIsAFailureNotARetry(t *testing.T) {
	t.Parallel()
	resolver := &failingResolver{}
	m := newManager(
		t,
		&Config{Texts: testTexts(), Section: &sshsection.Section{User: "root", Agent: new(false)}, Resolver: resolver},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := m.Acquire(ctx, "pve1")
	if got := errorOf(t, err); got.Class != ClassUnknownFailure || resolver.calls.Load() != 1 {
		t.Fatalf("got %s %q after %d calls", got.Class, got.Message, resolver.calls.Load())
	}
}

func TestAResolverIsRequired(t *testing.T) {
	t.Parallel()
	if m, err := NewManager(&Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"}}); err == nil {
		m.Close()
		t.Fatal("NewManager without a Resolver")
	}
}

// slowResolver ignores its context.
type slowResolver struct{ wait time.Duration }

func (s slowResolver) Directory(context.Context) (Directory, error) {
	time.Sleep(s.wait)
	return Directory{}, nil
}

// Close waits for a Resolver that ignores its context no longer than its
// limit.
func TestCloseDoesNotWaitForASlowResolver(t *testing.T) {
	t.Parallel()
	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root", Agent: new(false)},
		Resolver: slowResolver{wait: 3 * time.Second}})
	m.closeWait = 200 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _ = m.Acquire(ctx, "pve1")
	started := time.Now()
	m.Close()
	if took := time.Since(started); took > time.Second {
		t.Fatalf("Close took %v", took)
	}
}

func TestAnUnlistedNodeIsNamedWithoutAResolverText(t *testing.T) {
	t.Parallel()
	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"},
		Resolver: &fakeAPI{dir: Directory{Complete: true, Nodes: map[string]Address{"pve2": {Host: "10.0.0.2"}}}}})
	_, err := m.Acquire(context.Background(), "pve1")
	if got := errorOf(t, err); got.Class != ClassUnknownNode || !strings.Contains(got.Message, "pve1") {
		t.Fatalf("got %s %q", got.Class, got.Message)
	}
}

// A pin under a node name that the cluster does not have pins nothing; the
// node's state says so.
func TestAPinForNoNodeIsNoted(t *testing.T) {
	t.Parallel()
	section := &sshsection.Section{User: "root", HostKeys: map[string][]string{"bastoin": {publicKeyLine(t)}}}
	m := newManager(t, &Config{Texts: testTexts(), Section: section,
		Resolver: &fakeAPI{dir: Directory{Complete: true, Nodes: map[string]Address{"pve1": {Host: "10.0.0.1"}}}}})
	state, err := m.State(context.Background(), "pve1")
	if err != nil || state.Endpoint == nil || !strings.Contains(state.Endpoint.Note, "bastoin") {
		t.Fatalf("state %+v, %v", state.Endpoint, err)
	}
}

// preKexPeer shows no host key: it disconnects at once with text.
func preKexPeer(t *testing.T, text string) uint16 {
	t.Helper()
	listener := listenTCP(t)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go disconnectWith(conn, text)
		}
	}()
	return uint16(listener.Addr().(*net.TCPAddr).Port)
}

// disconnectWith sends an SSH banner and an unencrypted disconnect message.
func disconnectWith(conn net.Conn, text string) {
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n"))
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	_, _ = conn.Read(make([]byte, 4096))
	payload := []byte{1, 0, 0, 0, 2}
	payload = binary.BigEndian.AppendUint32(payload, uint32(len(text)))
	payload = append(payload, text...)
	payload = append(payload, 0, 0, 0, 0)
	pad := 8 - (len(payload)+5)%8
	if pad < 4 {
		pad += 8
	}
	packet := binary.BigEndian.AppendUint32(nil, uint32(len(payload)+pad+1))
	packet = append(packet, byte(pad))
	packet = append(packet, payload...)
	packet = append(packet, make([]byte, pad)...)
	_, _ = conn.Write(packet)
	time.Sleep(200 * time.Millisecond)
}

// A peer that showed no verified host key cannot choose a login failure
// with its words.
func TestServerTextBeforeTheHostKeyChoosesNoLoginClass(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"Too many authentication failures", "cannot connect to the configured native SSH agent",
		"unable to authenticate"} {
		dir := accesstest.PrivateDir(t)
		_, keyPath := accesstest.Key(t, dir)
		m := newManager(t, &Config{Texts: testTexts(), Resolver: &fakeAPI{}, Section: &sshsection.Section{
			User:            "root",
			Agent:           new(false),
			IdentityFiles:   []string{keyPath},
			KnownHostsFiles: []string{dir + "/known_hosts"},
			Nodes:           map[string]sshsection.Node{"pve1": {Address: "127.0.0.1", Port: preKexPeer(t, text)}},
		}})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err := m.Acquire(ctx, "pve1")
		cancel()
		if got := errorOf(t, err); got.Class == ClassAuth || got.Class == ClassAgent {
			t.Errorf("%q: %s %q", text, got.Class, got.Message)
		}
	}
}
