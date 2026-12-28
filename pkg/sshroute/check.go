package sshroute

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"syscall"
)

// AddressCheck decides whether this computer may connect to address. A
// direct dial of a hop asks it for every candidate address of the hop's host,
// after name resolution and just before the connection to that address is
// opened, so it sees the address that is really dialled. An error refuses
// that address: no connection to it is opened, and the dial goes on with the
// next candidate, if any. The check must return soon and honour ctx; it may
// run concurrently for the addresses of both IP families.
type AddressCheck func(ctx context.Context, address netip.AddrPort) error

// AddressRefusedError is the failure of a direct dial whose AddressCheck
// refused the first address tried, or refused addresses while no other
// address got as far as a connection attempt (its socket could not be made,
// as for IPv6 on a computer without it). Dialled holds the addresses that
// the check allowed; connecting to each of them failed too. When Dialled is
// empty, no connection was attempted.
type AddressRefusedError struct {
	// Address is the host and port that the hop dialled, as its Target names
	// them.
	Address string
	// Refused are the refused addresses with the check's error, in the
	// order they were tried.
	Refused []RefusedAddress
	// Dialled are the addresses the check allowed, in the order they were
	// tried.
	Dialled []netip.AddrPort
}

// RefusedAddress is an address that an AddressCheck refused, and why.
type RefusedAddress struct {
	Address netip.AddrPort
	Err     error
}

func (e *AddressRefusedError) Error() string {
	refused := make([]string, len(e.Refused))
	for i, r := range e.Refused {
		refused[i] = r.Address.String() + " (" + r.Err.Error() + ")"
	}
	text := "sshroute: the address check refused " + strings.Join(refused, ", ") + " of " + e.Address
	if len(e.Dialled) == 0 {
		return text + "; no connection was opened"
	}
	dialled := make([]string, len(e.Dialled))
	for i, a := range e.Dialled {
		dialled[i] = a.String()
	}
	return text + "; connecting to " + strings.Join(dialled, ", ") + " failed"
}

// Unwrap returns the errors of the check, one for each refused address.
func (e *AddressRefusedError) Unwrap() []error {
	errs := make([]error, len(e.Refused))
	for i, r := range e.Refused {
		errs[i] = r.Err
	}
	return errs
}

// ThisComputerError is the refusal of [RefuseThisComputer]: the address
// reaches this computer.
type ThisComputerError struct {
	Address netip.Addr
	// Reason says why, in words that follow the address, such as "is a
	// loopback address of this computer".
	Reason string
}

func (e *ThisComputerError) Error() string {
	return "sshroute: " + e.Address.String() + " " + e.Reason
}

// RefuseThisComputer is an [AddressCheck] that refuses every address that
// reaches this computer: a loopback address, the unspecified address and an
// address of one of its network interfaces, also in the IPv4-mapped IPv6
// form. A caller sets it where a host comes from a source that should never
// name this computer, so that its own SSH server cannot answer as that host.
// When the interface addresses cannot be read, it refuses every address.
func RefuseThisComputer(_ context.Context, address netip.AddrPort) error {
	return refuseThisComputer(address, net.InterfaceAddrs)
}

// refuseThisComputer is RefuseThisComputer with the interface addresses
// from interfaceAddrs.
func refuseThisComputer(address netip.AddrPort, interfaceAddrs func() ([]net.Addr, error)) error {
	addr := address.Addr().Unmap().WithZone("")
	switch {
	case addr.IsLoopback():
		return &ThisComputerError{Address: addr, Reason: "is a loopback address of this computer"}
	case addr.IsUnspecified():
		return &ThisComputerError{Address: addr, Reason: "is the unspecified address, which reaches this computer"}
	}
	own, err := interfaceAddrs()
	if err != nil {
		return fmt.Errorf(
			"sshroute: the addresses of this computer cannot be read, so %s is not dialled: %w",
			addr,
			err,
		)
	}
	for _, a := range own {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if mine, ok := netip.AddrFromSlice(ip); ok && mine.Unmap() == addr {
			return &ThisComputerError{Address: addr, Reason: "is an address of a network interface of this computer"}
		}
	}
	return nil
}

// addressGuard runs an AddressCheck in the dialer's ControlContext and
// remembers what it decided, for the error of a failed dial.
type addressGuard struct {
	check   AddressCheck
	mu      sync.Mutex
	refused []RefusedAddress
	dialled []netip.AddrPort
}

// refusal marks the error of an address that the check refused.
type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }

// control is the dialer's ControlContext: it runs after the socket of one
// candidate address exists and before it connects.
func (g *addressGuard) control(ctx context.Context, _, address string, _ syscall.RawConn) error {
	addr, err := netip.ParseAddrPort(address)
	if err == nil {
		err = g.check(ctx, addr)
	} else {
		err = fmt.Errorf("sshroute: %q cannot be checked: %w", address, err)
	}
	if err != nil && ctx.Err() != nil {
		// The dial ended, which is no refusal.
		return ctx.Err()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		g.refused = append(g.refused, RefusedAddress{Address: addr, Err: err})
		return &refusal{err: err}
	}
	g.dialled = append(g.dialled, addr)
	return nil
}

// failure is the error of a failed dial of address. The dialer returns the
// error of the first address it tried. When the check refused that one, or
// refused addresses and allowed none, the error says what the check refused
// and what it allowed; otherwise it is the dialer's own, the failure of an
// address that was dialled. A dial whose ctx ended keeps its own error.
func (g *addressGuard) failure(ctx context.Context, address string, err error) error {
	_, firstRefused := errors.AsType[*refusal](err)
	g.mu.Lock()
	defer g.mu.Unlock()
	if ctx.Err() != nil || len(g.refused) == 0 || !firstRefused && len(g.dialled) > 0 {
		return err
	}
	return &AddressRefusedError{Address: address, Refused: slices.Clone(g.refused), Dialled: slices.Clone(g.dialled)}
}
