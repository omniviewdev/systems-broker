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
// next candidate, if any. Once connected, the dial asks it again for the
// address the connection reached, before the SSH handshake; an error then
// closes the connection, so no host key is offered, and ends the dial: the
// next address of the name is not tried. The two calls narrow the window of
// an address that becomes this computer's during the dial, but do not close
// it: an address that appears and disappears again within one dial can still
// be reached. The
// check must return soon and honour ctx; it may
// run concurrently for the addresses of both IP families. A deadline of the
// caller's ctx is shared among the addresses by the dialer: a check that
// outlasts the share of one address ends that address with the deadline,
// not with a refusal.
type AddressCheck func(ctx context.Context, address netip.AddrPort) error

// AddressRefusedError is the failure of a direct dial for which the
// AddressCheck refused at least one address. Refused names those; Dialled
// names the addresses the check allowed, and Err is why connecting to them
// failed. When Dialled is empty, no connection was attempted, except to a
// refused address whose Connected is set.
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
	// Connected is set when the refusal came after the connect: the TCP
	// connection to Address was opened and closed before the SSH handshake.
	Connected bool
}

func (e *AddressRefusedError) Error() string {
	refused := make([]string, len(e.Refused))
	connected := false
	for i, r := range e.Refused {
		refused[i] = r.Address.String() + " (" + r.Err.Error() + ")"
		if r.Connected {
			refused[i] += ", whose connection was closed before the SSH handshake"
			connected = true
		}
	}
	text := "sshroute: the address check refused " + strings.Join(refused, ", ") + " of " + e.Address
	if len(e.Dialled) == 0 {
		if connected {
			return text
		}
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

// ZoneError is the refusal of [RefuseThisComputer] of an IPv6 address whose
// zone names no interface of this computer. Such an address cannot be
// dialled.
type ZoneError struct {
	Address netip.Addr
}

func (e *ZoneError) Error() string {
	return "sshroute: " + e.Address.WithZone("").String() + ": the zone " + e.Address.Zone() +
		" names no interface of this computer"
}

// RefuseThisComputer is an [AddressCheck] that refuses a loopback address,
// the unspecified address, every address of this computer's network
// interfaces and every address in the IPv4 range of an address of a loopback
// interface (an AnyIP range on lo), also in the IPv4-mapped IPv6 form; an
// IPv6 link-local address only on the interface its zone names, or on any
// interface without a zone. A zone that names no interface is refused with a
// [*ZoneError]. A caller sets it where a host comes from a source that it
// does not trust to name a node, so that this computer's own SSH server does
// not answer as that host. When the interface addresses cannot be read, it
// refuses every address that is not loopback or unspecified with
// [ErrOwnAddressesUnknown]. With any check set, the route also refuses a
// connection whose local and remote addresses are equal (see [Hop]).
func RefuseThisComputer(_ context.Context, address netip.AddrPort) error {
	return refuseThisComputer(address, interfaceAddresses)
}

// ownAddresses are the addresses of this computer's interfaces, without
// zones, and the ranges of the addresses of its loopback interfaces.
type ownAddresses struct {
	addrs    []netip.Addr
	loopback []netip.Prefix
}

// errNoInterface is the failure of interfaceAddresses for a zone that names
// no interface.
var errNoInterface = errors.New("no such interface")

// refuseThisComputer is RefuseThisComputer with the addresses of this
// computer from own.
func refuseThisComputer(address netip.AddrPort, own func(zone string) (ownAddresses, error)) error {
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
	if errors.Is(err, errNoInterface) {
		return &ZoneError{Address: addr}
	}
	if err != nil {
		return fmt.Errorf("%w, so %s is not dialled: %w", ErrOwnAddressesUnknown, addr, err)
	}
	if slices.Contains(mine.addrs, addr.WithZone("")) {
		return &ThisComputerError{Address: addr, Reason: "is an address of a network interface of this computer"}
	}
	for _, p := range mine.loopback {
		// Linux makes the whole IPv4 range of an address on lo local, but
		// only the address itself of an IPv6 range.
		if p.Addr().Is4() && p.Contains(addr.WithZone("")) {
			return &ThisComputerError{
				Address: addr,
				Reason: "is in the range " + p.Masked().
					String() +
					" of a loopback interface, so it reaches this computer",
			}
		}
	}
	return nil
}

// zoned reports whether a needs a zone to name one interface.
func zoned(a netip.Addr) bool {
	return a.Is6() && (a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast())
}

// interfaceAddresses lists the addresses of the interface that zone names,
// by name or index, or of every interface when zone is empty, with the
// ranges of the loopback interfaces. The addresses of every interface are
// read in one call; only loopback interfaces are read one by one.
func interfaceAddresses(zone string) (ownAddresses, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return ownAddresses{}, err
	}
	if zone != "" {
		index, numeric := strconv.Atoi(zone)
		at := slices.IndexFunc(interfaces, func(i net.Interface) bool {
			return numeric == nil && i.Index == index || i.Name == zone
		})
		if at < 0 {
			return ownAddresses{}, errNoInterface
		}
		addrs, addrsErr := interfaces[at].Addrs()
		if addrsErr != nil {
			return ownAddresses{}, addrsErr
		}
		return ownAddresses{addrs: addresses(addrs)}, nil
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return ownAddresses{}, err
	}
	own := ownAddresses{addrs: addresses(addrs)}
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback == 0 {
			continue
		}
		loopback, loopbackErr := iface.Addrs()
		if loopbackErr != nil {
			return ownAddresses{}, loopbackErr
		}
		own.loopback = append(own.loopback, prefixes(loopback)...)
	}
	return own, nil
}

// addresses are the IP addresses of addrs, unmapped and without zones.
func addresses(addrs []net.Addr) []netip.Addr {
	out := make([]netip.Addr, 0, len(addrs))
	for _, p := range prefixes(addrs) {
		out = append(out, p.Addr())
	}
	return out
}

// prefixes are the IP addresses of addrs with their masks, unmapped and
// without zones.
func prefixes(addrs []net.Addr) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(addrs))
	for _, a := range addrs {
		var (
			ip   net.IP
			mask net.IPMask
		)
		switch v := a.(type) {
		case *net.IPNet:
			ip, mask = v.IP, v.Mask
		case *net.IPAddr:
			ip = v.IP
		}
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			continue
		}
		addr = addr.Unmap().WithZone("")
		bits := addr.BitLen()
		if ones, size := mask.Size(); size != 0 {
			// A mask of an IPv4 address can come in its 16-byte form.
			bits = ones - (size - addr.BitLen())
		}
		out = append(out, netip.PrefixFrom(addr, bits))
	}
	return out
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

// connected checks the connection conn once more, before the SSH handshake:
// the check runs again on the address it reached, and a connection whose
// local and remote addresses are equal is refused, because it reaches this
// computer whatever the check said before the connect (an address added to
// an interface meanwhile, or a local route). It returns nil when conn may
// be used, else the error of the dial; the caller closes conn.
func (g *addressGuard) connected(ctx context.Context, conn net.Conn) error {
	remote, local := addrPortOf(conn.RemoteAddr()), addrPortOf(conn.LocalAddr())
	err := g.check(ctx, remote)
	if err != nil && ctx.Err() != nil {
		return dialFailure(ctx, g, ctx.Err())
	}
	if same := remote.Addr().Unmap().WithZone(""); err == nil && same == local.Addr().Unmap().WithZone("") {
		err = &ThisComputerError{
			Address: same,
			Reason:  "is an address of this computer: the connection to it came from the same address",
		}
	}
	if err == nil {
		return nil
	}
	g.mu.Lock()
	g.dialled = slices.DeleteFunc(g.dialled, func(a netip.AddrPort) bool { return a == remote })
	g.refused = append(g.refused, RefusedAddress{Address: remote, Err: err, Connected: true})
	g.mu.Unlock()
	return g.failure(&refusal{err: err})
}

// addrPortOf is the IP address, unmapped, and port of a TCP address.
func addrPortOf(a net.Addr) netip.AddrPort {
	addr, _ := netip.ParseAddrPort(a.String())
	if tcp, ok := a.(*net.TCPAddr); ok {
		addr = tcp.AddrPort()
	}
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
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
