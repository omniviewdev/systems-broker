package sshroute

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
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
// run concurrently for the addresses of both IP families. A deadline of the
// caller's ctx is shared among the addresses by the dialer: a check that
// outlasts the share of one address ends that address with the deadline,
// not with a refusal.
type AddressCheck func(ctx context.Context, address netip.AddrPort) error

// AddressRefusedError is the failure of a direct dial for which the
// AddressCheck refused at least one address. Refused names those; Dialled
// names the addresses the check allowed, and Err is why connecting to them
// failed. When Dialled is empty, no connection was attempted.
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
	// Err is the failure of the connection to the addresses of Dialled: the
	// dialer's error, or [ErrDialTimeout] when the time limit of the route
	// ended the dial. It is nil when Dialled is empty, and when the dialer
	// reported only the refusal of the first address it tried, which hides
	// why the others failed.
	Err error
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
	text += "; connecting to " + strings.Join(dialled, ", ") + " failed"
	if e.Err != nil {
		text += ": " + e.Err.Error()
	}
	return text
}

// Unwrap returns the errors of the check, one for each refused address, and
// Err.
func (e *AddressRefusedError) Unwrap() []error {
	errs := make([]error, 0, len(e.Refused)+1)
	for _, r := range e.Refused {
		errs = append(errs, r.Err)
	}
	if e.Err != nil {
		errs = append(errs, e.Err)
	}
	return errs
}

// ThisComputerError is the refusal of [RefuseThisComputer]: the address
// is one of this computer.
type ThisComputerError struct {
	Address netip.Addr
	// Reason says why, in words that follow the address, such as "is a
	// loopback address of this computer".
	Reason string
}

func (e *ThisComputerError) Error() string {
	return "sshroute: " + e.Address.String() + " " + e.Reason
}

// ErrOwnAddressesUnknown is wrapped by the refusal of [RefuseThisComputer]
// when the addresses of this computer's interfaces cannot be read. It may
// pass at the next try.
var ErrOwnAddressesUnknown = errors.New("sshroute: the addresses of this computer cannot be read")

// RefuseThisComputer is an [AddressCheck] that refuses a loopback address,
// the unspecified address and every address of this computer's network
// interfaces, also in the IPv4-mapped IPv6 form; an IPv6 link-local address
// only on the interface its zone names, or on any interface without a zone.
// Other ways back to this computer, such as AnyIP routes, anycast, or a port
// forward of another address to it, are not known to it. A caller sets it
// where a host comes from a source that it does not trust to name a node, so
// that this computer's own SSH server does not answer as that host. When the
// interface addresses cannot be read, it refuses every address that is not
// loopback or unspecified with [ErrOwnAddressesUnknown].
func RefuseThisComputer(_ context.Context, address netip.AddrPort) error {
	return refuseThisComputer(address, interfaceAddresses)
}

// refuseThisComputer is RefuseThisComputer with the addresses of this
// computer from own.
func refuseThisComputer(address netip.AddrPort, own func(zone string) ([]netip.Addr, error)) error {
	addr := address.Addr().Unmap()
	if !zoned(addr) {
		addr = addr.WithZone("")
	}
	switch {
	case addr.IsLoopback():
		return &ThisComputerError{Address: addr, Reason: "is a loopback address of this computer"}
	case addr.IsUnspecified():
		return &ThisComputerError{Address: addr, Reason: "is the unspecified address, which reaches this computer"}
	}
	mine, err := own(addr.Zone())
	if err != nil {
		return fmt.Errorf("%w, so %s is not dialled: %w", ErrOwnAddressesUnknown, addr, err)
	}
	for _, m := range mine {
		if m == addr.WithZone("") {
			return &ThisComputerError{Address: addr, Reason: "is an address of a network interface of this computer"}
		}
	}
	return nil
}

// zoned reports whether a needs a zone to name one interface.
func zoned(a netip.Addr) bool {
	return a.Is6() && (a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast())
}

// interfaceAddresses lists the addresses, without zones, of the interface
// that zone names, by name or index, or of every interface when zone is
// empty. Every interface is read in one call.
func interfaceAddresses(zone string) ([]netip.Addr, error) {
	var (
		addrs []net.Addr
		err   error
	)
	if zone == "" {
		addrs, err = net.InterfaceAddrs()
	} else {
		var iface *net.Interface
		if index, numeric := strconv.Atoi(zone); numeric == nil {
			iface, err = net.InterfaceByIndex(index)
		} else {
			iface, err = net.InterfaceByName(zone)
		}
		if err == nil {
			addrs, err = iface.Addrs()
		}
	}
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(addrs))
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, addr.Unmap().WithZone(""))
		}
	}
	return out, nil
}

// addressGuard runs an AddressCheck in the dialer's ControlContext and
// remembers what it decided, for the error of a failed dial.
type addressGuard struct {
	check AddressCheck
	// address is the host and port that are dialled.
	address string
	mu      sync.Mutex
	refused []RefusedAddress
	dialled []netip.AddrPort
}

// refusal marks the error of an address that the check refused.
type refusal struct{ err error }

func (r *refusal) Error() string { return r.err.Error() }
func (r *refusal) Unwrap() error { return r.err }

// control is the dialer's ControlContext: it runs after the socket of one
// candidate address exists and before it connects. The dialer runs it again
// for an address it retries; each address is recorded once.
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
		if !slices.ContainsFunc(g.refused, func(r RefusedAddress) bool { return r.Address == addr }) {
			g.refused = append(g.refused, RefusedAddress{Address: addr, Err: err})
		}
		return &refusal{err: err}
	}
	if !slices.Contains(g.dialled, addr) {
		g.dialled = append(g.dialled, addr)
	}
	return nil
}

// failure is the error of a dial that failed with err. Without a refusal it
// is err. Otherwise it is an *AddressRefusedError that names the refused and
// the dialled addresses, with err as the failure of the dialled ones unless
// err is only the refusal.
func (g *addressGuard) failure(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.refused) == 0 {
		return err
	}
	e := &AddressRefusedError{Address: g.address, Refused: slices.Clone(g.refused), Dialled: slices.Clone(g.dialled)}
	if _, onlyRefusal := errors.AsType[*refusal](err); len(e.Dialled) > 0 && !onlyRefusal {
		e.Err = err
	}
	return e
}

// dialFailure is the error of the direct dial with guard that failed with
// err. When ctx ended, the time limit of the route is the failure of the
// dialled addresses; a dial that its caller ended keeps the caller's error.
func dialFailure(ctx context.Context, guard *addressGuard, err error) error {
	if guard == nil {
		return err
	}
	if ctx.Err() != nil {
		cause := context.Cause(ctx)
		if !errors.Is(cause, ErrDialTimeout) {
			return err
		}
		err = cause
	}
	return guard.failure(err)
}
