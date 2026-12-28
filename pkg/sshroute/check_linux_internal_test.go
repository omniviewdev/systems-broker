//go:build linux

package sshroute

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// silentListener is a TCP listener on address whose accept queue is full, so
// that a new connection gets no answer, as a host that drops packets. Linux
// drops the SYN of a listener whose accept queue is full.
func silentListener(t *testing.T, address netip.Addr) (uint16, bool) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if syscall.Bind(fd, &syscall.SockaddrInet4{Addr: address.As4()}) != nil || syscall.Listen(fd, 0) != nil {
		return 0, false
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(name.(*syscall.SockaddrInet4).Port)
	target := net.JoinHostPort(address.String(), strconv.Itoa(int(port)))
	for range 16 {
		conn, dialErr := net.DialTimeout("tcp", target, 200*time.Millisecond)
		if dialErr != nil {
			return port, true
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	return 0, false
}

// When the check refuses the first address and the allowed one is silent
// until the time limit of the route, the error names both and is the time
// limit's.
func TestRefusedFirstAndSilentRestUntilTheTimeLimitSaysBoth(t *testing.T) {
	t.Parallel()
	allowed, refusedAddr := netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.1")
	port, ok := silentListener(t, allowed)
	if !ok {
		t.Skip("no silent listener on 127.0.0.2")
	}
	c, err := listenCounter(t, net.JoinHostPort(refusedAddr.String(), strconv.Itoa(int(port))))
	if err != nil {
		t.Skip("the port of the silent listener is taken on 127.0.0.1")
	}
	l := &twoLoopbacks{allowed: allowed, refused: refusedAddr, port: port, counter: c, host: sshtest.NewSigner(t)}
	dns := fakeDNS{"mixed.example.test": {refusedAddr, allowed}}
	r := &recording{allowed: allowed}
	s := settingsWith(dns.resolver())
	s.limit = shortDialLimit
	_, err = dial(t.Context(), &Route{Target: l.hop("mixed.example.test", r.check)}, s)
	if !errors.Is(err, ErrDialTimeout) {
		t.Fatalf("dial = %v, want the time limit", err)
	}
	refused, isRefused := errors.AsType[*AddressRefusedError](err)
	if !isRefused || len(refused.Dialled) != 1 || refused.Dialled[0].Addr() != allowed || len(refused.Refused) != 1 ||
		refused.Refused[0].Address.Addr() != refusedAddr {
		t.Fatalf("dial = %v, want both addresses", err)
	}
	if c.accepted.Load() != 0 {
		t.Fatalf("the refused address got %d connections", c.accepted.Load())
	}
}

// netnsMarker tells the test binary that it runs in its own network
// namespace, started by TestAnyIPRoutesAreRefused.
const netnsMarker = "SSHROUTE_TEST_IN_NETNS"

// AnyIP ranges deliver addresses of no interface to this computer: a range
// on lo, and a local route. Neither reaches this computer's SSH server with
// RefuseThisComputer: the range of lo is refused before the connect, the
// local route after it, before any host key. The test runs in a network
// namespace of its own, made without root by unshare.
func TestAnyIPRoutesAreRefused(t *testing.T) {
	t.Parallel()
	if os.Getenv(netnsMarker) == "" {
		inNamespace(t)
		return
	}
	anyIPRoutesAreRefused(t)
}

// inNamespace runs TestAnyIPRoutesAreRefused again in a network namespace of
// its own.
func inNamespace(t *testing.T) {
	t.Helper()
	unshare, err := exec.LookPath("unshare")
	if err != nil {
		t.Skip("no unshare")
	}
	if _, err = exec.LookPath("ip"); err != nil {
		t.Skip("no ip")
	}
	if exec.CommandContext(t.Context(), unshare, "-rn", "true").Run() != nil {
		t.Skip("this computer does not allow a network namespace without root")
	}
	cmd := exec.CommandContext(
		t.Context(),
		unshare,
		"-rn",
		os.Args[0],
		"-test.run=^TestAnyIPRoutesAreRefused$",
		"-test.v",
	)
	cmd.Env = append(os.Environ(), netnsMarker+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestAnyIPRoutesAreRefused") {
		t.Fatalf("in the namespace: %v\n%s", err, out)
	}
}

// anyIPRoutesAreRefused is TestAnyIPRoutesAreRefused in its namespace.
func anyIPRoutesAreRefused(t *testing.T) {
	t.Helper()
	for _, args := range [][]string{
		{"link", "set", "lo", "up"},
		{"addr", "add", "10.99.0.1/16", "dev", "lo"},
		{"route", "add", "local", "10.98.0.0/24", "dev", "lo"},
	} {
		if out, err := exec.CommandContext(t.Context(), "ip", args...).CombinedOutput(); err != nil {
			t.Fatalf("ip %v: %v %s", args, err, out)
		}
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	sshServer(t, listener, sshtest.NewSigner(t))
	port := netip.MustParseAddrPort(listener.Addr().String()).Port()
	for _, host := range []string{"10.99.0.5", "10.98.0.7"} {
		callback, offered := hostKeyCalls()
		hop := Hop{
			Target:       &sshtarget.Target{Name: "node", Host: host, Port: port, User: "test"},
			Config:       &ssh.ClientConfig{User: "test", HostKeyCallback: callback},
			CheckAddress: RefuseThisComputer,
		}
		conn, dialErr := dial(t.Context(), &Route{Target: hop}, testSettings())
		if dialErr == nil {
			_ = conn.Close()
		}
		err = dialErr
		if _, ok := errors.AsType[*ThisComputerError](err); !ok {
			t.Errorf("%s: dial = %v", host, err)
		}
		if offered.Load() != 0 {
			t.Errorf("%s: a host key was offered", host)
		}
	}
}
