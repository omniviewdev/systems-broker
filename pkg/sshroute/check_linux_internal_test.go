//go:build linux

package sshroute

import (
	"errors"
	"net"
	"net/netip"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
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
