package sshaccess

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"

	"github.com/omniviewdev/systems-broker/pkg/sshaccess/internal/accesstest"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// checked is a node, pve1, whose address comes from the Resolver with a
// check, as a plugin gives the host of its API URL.
type checked struct {
	srv        *accesstest.Server
	section    *sshsection.Section
	knownHosts string
	api        *fakeAPI
}

func newChecked(t *testing.T, host string, check sshroute.AddressCheck) *checked {
	t.Helper()
	dir := accesstest.PrivateDir(t)
	signer, keyPath := accesstest.Key(t, dir)
	srv := accesstest.Start(t, signer.PublicKey())
	knownHosts := filepath.Join(dir, "known_hosts")
	line := knownhosts.Line([]string{knownhosts.Normalize(hostPort(host, srv.Port))}, srv.HostKey.PublicKey())
	sshtest.WritePrivateFile(t, knownHosts, []byte(line+"\n"))
	return &checked{
		srv:        srv,
		knownHosts: knownHosts,
		section: &sshsection.Section{
			User: "root", Agent: new(false), IdentityFiles: []string{keyPath}, KnownHostsFiles: []string{knownHosts},
			Nodes: map[string]sshsection.Node{"pve1": {Port: srv.Port}},
		},
		api: &fakeAPI{dir: Directory{Complete: true, Nodes: map[string]Address{
			"pve1": {Host: host, Source: "url", Detail: "the host of the url in clusters.yaml", Check: check},
		}}},
	}
}

func hostPort(host string, port uint16) string {
	return (&sshtarget.Target{Host: host, Port: port}).Address()
}

func (c *checked) manager(t *testing.T) *Manager {
	t.Helper()
	return newManager(t, &Config{Texts: testTexts(), Section: c.section, Resolver: c.api})
}

// allowing allows every address and records what it was asked.
type allowing struct {
	mu    sync.Mutex
	asked []netip.AddrPort
}

func (a *allowing) check(_ context.Context, address netip.AddrPort) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, address)
	return nil
}

func (a *allowing) seen() []netip.AddrPort {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]netip.AddrPort(nil), a.asked...)
}

// A host from the Resolver that is this computer is never dialled: no TCP
// connection, a failure of its own class that names the host, the address
// and where it came from, and no network failure.
func TestAddressOfThisComputerIsRefusedWithoutAConnection(t *testing.T) {
	t.Parallel()
	for _, host := range []string{"127.0.0.1", "localhost"} {
		c := newChecked(t, host, sshroute.RefuseThisComputer)
		m := c.manager(t)
		_, err := m.Acquire(context.Background(), "pve1")
		failure, ok := errors.AsType[*Error](err)
		if !ok || failure.Class != ClassAddressRefused || failure.Retryable {
			t.Fatalf("%s: Acquire = %v", host, err)
		}
		for _, want := range []string{"pve1 (root@" + hostPort(host, c.srv.Port) + ")", "loopback address of this computer",
			"the host of the url in clusters.yaml"} {
			if !strings.Contains(failure.Message, want) {
				t.Errorf("%s: the message lacks %q: %s", host, want, failure.Message)
			}
		}
		if host == "localhost" && !strings.Contains(failure.Message, "127.0.0.1") {
			t.Errorf("%s: the message names no address: %s", host, failure.Message)
		}
		if !strings.Contains(failure.Suggestion, "ssh.nodes.pve1.address") ||
			!strings.Contains(failure.Suggestion, "If this computer is the node, write its address under ssh.nodes.") {
			t.Errorf("%s: suggestion %q", host, failure.Suggestion)
		}
		if c.srv.Accepted() != 0 {
			t.Fatalf("%s: %d connections to this computer", host, c.srv.Accepted())
		}
		state, _ := m.State(context.Background(), "pve1")
		if state.State != StateFailed || state.Failure == nil || state.Failure.Class != ClassAddressRefused {
			t.Errorf("%s: state = %+v", host, state)
		}
	}
}

// An address from the ssh section is the person's own and is not checked.
func TestConfiguredAddressIsNotChecked(t *testing.T) {
	t.Parallel()
	c := newChecked(t, "127.0.0.1", sshroute.RefuseThisComputer)
	c.section.Nodes["pve1"] = sshsection.Node{Address: "127.0.0.1", Port: c.srv.Port}
	acquire(t, c.manager(t), "pve1").Release()
	if c.api.calls.Load() != 0 {
		t.Error("the Resolver was asked although the section names the address")
	}
}

// The check sees the addresses that are dialled; trust stays with the name:
// forwardFrom127002 forwards connections to 127.0.0.2 to target, so that a
// test server on 127.0.0.1 can stand for a remote host: a connection to
// 127.0.0.2 comes from 127.0.0.1. It skips the test where that is not so.
func forwardFrom127002(t *testing.T, target string) uint16 {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.2:0")
	if err != nil {
		t.Skip("this computer has no second loopback address, 127.0.0.2, to stand for a remote host")
	}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = listener.Close(); wg.Wait() })
	wg.Go(func() {
		for {
			in, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			out, dialErr := (&net.Dialer{}).DialContext(context.Background(), "tcp", target)
			if dialErr != nil {
				_ = in.Close()
				continue
			}
			wg.Go(func() { _, _ = io.Copy(out, in); _ = out.Close() })
			wg.Go(func() { _, _ = io.Copy(in, out); _ = in.Close() })
		}
	})
	probe, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	same := probe.LocalAddr().(*net.TCPAddr).IP.Equal(probe.RemoteAddr().(*net.TCPAddr).IP)
	_ = probe.Close()
	if same {
		t.Skip("this computer connects to 127.0.0.2 from 127.0.0.2, so it cannot stand for a remote host")
	}
	return netip.MustParseAddrPort(listener.Addr().String()).Port()
}

// The check sees the address that is dialled, before and after the
// connect; trust stays with the host as the node's address names it: its
// known_hosts line matches, and a changed key of it is refused.
func TestTrustStaysWithTheHostWhenTheCheckAllows(t *testing.T) {
	t.Parallel()
	check := &allowing{}
	c := newChecked(t, "127.0.0.2", check.check)
	port := forwardFrom127002(t, c.srv.Address())
	c.section.Nodes["pve1"] = sshsection.Node{Port: port}
	line := knownhosts.Line([]string{knownhosts.Normalize(hostPort("127.0.0.2", port))}, c.srv.HostKey.PublicKey())
	sshtest.WritePrivateFile(t, c.knownHosts, []byte(line+"\n"))
	acquire(t, c.manager(t), "pve1").Release()
	dialled := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.2"), port)
	if seen := check.seen(); len(seen) != 2 || seen[0] != dialled || seen[1] != dialled {
		t.Fatalf("the check saw %v, want %s before and after the connect", seen, dialled)
	}
	c.srv.SetHostKey(t)
	_, err := c.manager(t).Acquire(context.Background(), "pve1")
	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Class != ClassHostKeyChanged || failure.HostKey == nil || failure.HostKey.Host != "127.0.0.2" ||
		failure.HostKey.KnownHostsFile != c.knownHosts {
		t.Fatalf("Acquire after the key changed = %v (%+v)", err, failure)
	}
}

// A host that reaches this computer although the check allowed it, here a
// name of a loopback address with a check that allows everything, is closed
// before the SSH handshake: no host key is offered, nothing waits for
// approval.
func TestAConnectionToThisComputerOffersNoHostKey(t *testing.T) {
	t.Parallel()
	check := &allowing{}
	c := newChecked(t, "127.0.0.1", check.check)
	m := c.manager(t)
	_, err := m.Acquire(context.Background(), "pve1")
	failure, ok := errors.AsType[*Error](err)
	if !ok || failure.Class != ClassAddressRefused || failure.HostKey != nil ||
		!strings.Contains(failure.Message, "the connection to it came from the same address") ||
		!strings.Contains(failure.Message, "the connection to it was closed before the SSH handshake") {
		t.Fatalf("Acquire = %v", err)
	}
	if state, _ := m.State(context.Background(), "pve1"); state.HostKey != nil {
		t.Fatalf("a key waits for approval: %+v", state.HostKey)
	}
}

// A node behind a jump host is resolved and dialled by the jump host: its
// name needs no address here, and the check never runs for it.
func TestNodeBehindAJumpWhoseNameOnlyTheJumpResolves(t *testing.T) {
	t.Parallel()
	const name = "pve1.behind-the-jump.invalid"
	dir := accesstest.PrivateDir(t)
	signer, keyPath := accesstest.Key(t, dir)
	target := accesstest.Start(t, signer.PublicKey())
	jump := accesstest.StartJump(t, 0, signer.PublicKey())
	jump.Name(name, "127.0.0.1")
	lines := make([]string, 0, 1+len(jump.Keys))
	lines = append(lines,
		knownhosts.Line([]string{knownhosts.Normalize(hostPort(name, target.Port))}, target.HostKey.PublicKey()))
	for i := range jump.Keys {
		lines = append(lines, jump.KnownHostsLine(i))
	}
	knownHosts := filepath.Join(dir, "known_hosts")
	sshtest.WritePrivateFile(t, knownHosts, []byte(strings.Join(lines, "\n")+"\n"))
	config := filepath.Join(dir, "ssh_config")
	sshtest.WritePrivateFile(t, config, nil)
	var calls atomic.Int32
	refuse := func(context.Context, netip.AddrPort) error {
		calls.Add(1)
		return errors.New("refused by the test")
	}
	section := &sshsection.Section{
		User:            "root",
		SSHConfig:       config,
		Agent:           new(false),
		IdentityFiles:   []string{keyPath},
		KnownHostsFiles: []string{knownHosts},
		Nodes: map[string]sshsection.Node{
			"pve1": {Port: target.Port, Jump: []string{"root@" + jump.Address()}},
		},
	}
	api := &fakeAPI{
		dir: Directory{Complete: true, Nodes: map[string]Address{"pve1": {Host: name, Source: "url", Check: refuse}}},
	}
	m := newManager(t, &Config{Texts: testTexts(), Section: section, Resolver: api})
	acquire(t, m, "pve1").Release()
	if calls.Load() != 0 {
		t.Fatalf("the check ran %d times for a node behind a jump host", calls.Load())
	}
	if target.Accepted() != 1 {
		t.Fatalf("the node got %d connections", target.Accepted())
	}
}

// A caller that leaves while the check runs stops the dial: no connection,
// no failure on the node.
func TestCancelWhileTheCheckRuns(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	var once sync.Once
	c := newChecked(t, "127.0.0.1", func(ctx context.Context, _ netip.AddrPort) error {
		once.Do(func() { close(started) })
		<-ctx.Done()
		return ctx.Err()
	})
	m := c.manager(t)
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := m.Acquire(ctx, "pve1")
		result <- err
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("Acquire ended without asking the check: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the check was not asked")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Acquire = %v, want the cancel", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Acquire did not end with its context")
	}
	waitFor(t, func() bool {
		state, _ := m.State(context.Background(), "pve1")
		return state.State == StateIdle
	})
	if c.srv.Accepted() != 0 {
		t.Fatalf("%d connections", c.srv.Accepted())
	}
}

// Callers at once all get the refusal, and none reaches this computer.
func TestConcurrentCallersOfARefusedNode(t *testing.T) {
	t.Parallel()
	c := newChecked(t, "127.0.0.1", sshroute.RefuseThisComputer)
	m := c.manager(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := m.Acquire(context.Background(), "pve1"); class(err) != ClassAddressRefused {
				t.Errorf("Acquire = %v", err)
			}
		})
	}
	wg.Wait()
	if c.srv.Accepted() != 0 {
		t.Fatalf("%d connections", c.srv.Accepted())
	}
}

// refusedPlan is a node whose address came from the url, and the refusal of
// its loopback address by RefuseThisComputer.
func refusedPlan(dialled ...string) (*plan, *sshroute.AddressRefusedError) {
	p := &plan{
		endpoint: Endpoint{Source: "url", Detail: "the host of the url in clusters.yaml"},
		target:   &sshtarget.Target{Name: "pve1", Host: "pve1.example.test", Port: 22, User: "root"},
	}
	refused := &sshroute.AddressRefusedError{
		Address: "pve1.example.test:22",
		Refused: []sshroute.RefusedAddress{{
			Address: netip.MustParseAddrPort("127.0.0.1:22"),
			Err: &sshroute.ThisComputerError{
				Address: netip.MustParseAddr("127.0.0.1"),
				Reason:  "is a loopback address of this computer",
			},
		}},
	}
	for _, d := range dialled {
		refused.Dialled = append(refused.Dialled, netip.MustParseAddrPort(d))
	}
	return p, refused
}

// When the check refused an address and the addresses it allowed failed, the
// node is not reachable over the network, and the message names both, with
// the failure of the dialled ones when it is known.
func TestRefusedAndUnreachableAddressesAreANetworkFailure(t *testing.T) {
	t.Parallel()
	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"}, Resolver: &fakeAPI{}})
	for _, c := range []struct {
		cause error
		what  string
	}{
		{nil, "did not accept a connection at 192.0.2.10:22"},
		{sshroute.ErrDialTimeout, "did not answer in time at 192.0.2.10:22"},
		{&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}, "refused the connection at 192.0.2.10:22"},
	} {
		p, refused := refusedPlan("192.0.2.10:22")
		refused.Err = c.cause
		err := m.classify(context.Background(), "pve1", p, dialState{}, fmt.Errorf("sshroute: target: %w", refused))
		failure, ok := errors.AsType[*Error](err)
		if !ok || failure.Class != ClassNetwork || !failure.Retryable {
			t.Fatalf("%v: classify = %v", c.cause, err)
		}
		for _, want := range []string{
			c.what, "The plugin did not connect to its other addresses: 127.0.0.1:22 is a loopback address of this computer",
			"pve1.example.test",
		} {
			if !strings.Contains(failure.Message, want) {
				t.Errorf("%v: the message lacks %q: %s", c.cause, want, failure.Message)
			}
		}
	}
	p, refused := refusedPlan()
	if got := class(m.classify(context.Background(), "pve1", p, dialState{}, refused)); got != ClassAddressRefused {
		t.Errorf("every address refused: %s", got)
	}
}

// When the addresses of this computer could not be read, the node was not
// dialled, for a reason that may pass: the failure says so and may be tried
// again.
func TestUnknownOwnAddressesAreRetryable(t *testing.T) {
	t.Parallel()
	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"}, Resolver: &fakeAPI{}})
	p, refused := refusedPlan()
	refused.Refused = append(refused.Refused, sshroute.RefusedAddress{
		Address: netip.MustParseAddrPort("192.0.2.10:22"),
		Err:     fmt.Errorf("%w, so 192.0.2.10 is not dialled: too many open files", sshroute.ErrOwnAddressesUnknown),
	})
	failure, ok := errors.AsType[*Error](m.classify(context.Background(), "pve1", p, dialState{}, refused))
	if !ok || failure.Class != ClassAddressRefused || !failure.Retryable {
		t.Fatalf("classify = %+v", failure)
	}
	for _, want := range []string{
		"The plugin did not connect to pve1 (root@pve1.example.test:22): 127.0.0.1:22 is a loopback address of this computer; " +
			"192.0.2.10:22: the addresses of this computer could not be read.",
	} {
		if !strings.Contains(failure.Message, want) {
			t.Errorf("the message lacks %q: %s", want, failure.Message)
		}
	}
	if !strings.Contains(failure.Suggestion, "Try again") {
		t.Errorf("suggestion %q", failure.Suggestion)
	}
}

// A zone that names no interface, and the unspecified address, are refused
// in true words that are not retried.
func TestRefusalWordsOfAZoneAndTheUnspecifiedAddress(t *testing.T) {
	t.Parallel()
	m := newManager(t, &Config{Texts: testTexts(), Section: &sshsection.Section{User: "root"}, Resolver: &fakeAPI{}})
	p, refused := refusedPlan()
	refused.Refused = []sshroute.RefusedAddress{
		{
			Address: netip.MustParseAddrPort("[fe80::1%nosuch]:22"),
			Err:     sshroute.RefuseThisComputer(context.Background(), netip.MustParseAddrPort("[fe80::1%nosuch]:22")),
		},
		{
			Address: netip.MustParseAddrPort("[::]:22"),
			Err:     sshroute.RefuseThisComputer(context.Background(), netip.MustParseAddrPort("[::]:22")),
		},
	}
	failure, ok := errors.AsType[*Error](m.classify(context.Background(), "pve1", p, dialState{}, refused))
	if !ok || failure.Class != ClassAddressRefused || failure.Retryable {
		t.Fatalf("classify = %+v", failure)
	}
	want := "[fe80::1%nosuch]:22: the zone nosuch names no interface of this computer; " +
		"[::]:22 is the unspecified address, which reaches this computer."
	if !strings.Contains(failure.Message, want) || strings.Count(failure.Message, "which") != 1 {
		t.Errorf("message %q, want %q", failure.Message, want)
	}
}
