// Package linuxnetwork provides bounded Linux network snapshots.
package linuxnetwork

import (
	"context"
	"net/netip"
	"slices"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxRecords     = 65536
	maxOwnerRefs   = 262144
	maxFDEntries   = 262144
	maxNativeBytes = 64 << 20
	maxDatagram    = 256 << 10

	kindInterfaces = "interfaces"
	kindRoutes     = "routes"
	kindNeighbors  = "neighbors"
	kindSockets    = "sockets"

	socketProtocolTCP = "tcp"
	socketProtocolUDP = "udp"

	maxFilterAddressLength   = 128
	maxFilterNamespaceLength = 128
	maxFilterProtocolLength  = 8
	maxFilterStateLength     = 32
	maxSocketPort            = 1<<16 - 1
	ipv4MappedPrefixBits     = 96
)

type probe struct{ kind string }

// New returns the four network probes. On non-Linux systems they advertise
// unsupported status rather than substituting another telemetry source.
func New() []extension.Probe {
	return []extension.Probe{
		&probe{kind: kindInterfaces},
		&probe{kind: kindRoutes},
		&probe{kind: kindNeighbors},
		&probe{kind: kindSockets},
	}
}

func (p *probe) Descriptor() *v1.Descriptor {
	facility := "NETLINK_ROUTE"
	cost := "bounded native dump"
	if p.kind == kindSockets {
		facility = "NETLINK_SOCK_DIAG and procfs"
		cost = "two socket dumps and bounded visible-process descriptor scan"
	}
	d := &v1.Descriptor{
		Id:             "network." + p.kind,
		Version:        "1.0.0",
		Description:    "Current-network-namespace " + p.kind + " snapshot",
		Domain:         "network",
		Platforms:      []string{"linux"},
		Operations:     []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:           "sampled",
		Facilities:     []string{facility},
		Privileges:     []string{"socket ownership depends on procfs visibility and descriptor permissions"},
		Cost:           cost,
		Sensitivity:    "network endpoints and process ownership",
		DefaultEnabled: true,
		Fallback:       "none; namespace switching and command-output parsing are not supported",
	}
	if p.kind == kindInterfaces {
		d.OperationCapabilities = []*v1.OperationCapabilityDeclaration{{
			Id: "network.io", Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}}
	}
	return d
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	return p.capability(ctx)
}

func (p *probe) Collect(ctx context.Context, req *v1.Request) (*v1.Batch, error) {
	filter, err := compileFilter(p.kind, req.GetFilter())
	if err != nil {
		return nil, err
	}
	filter.countersOnly = p.kind == kindInterfaces &&
		slices.Contains(req.GetFields(), devicedetails.NetworkCountersField)
	if filter.countersOnly && (filter.address.IsValid() || filter.prefix.IsValid()) {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"interface counter-only reads do not support address filters",
		)
	}
	return p.collect(ctx, req, &filter)
}

type networkFilter struct {
	pid          uint32
	port         uint32
	protocol     string
	family       string
	address      netip.Addr
	prefix       netip.Prefix
	state        string
	namespace    string
	countersOnly bool
}

func compileFilter(kind string, f *v1.Filter) (networkFilter, error) {
	var out networkFilter
	if f == nil {
		return out, nil
	}
	if len(f.GetNamespace()) > maxFilterNamespaceLength || len(f.GetAddress()) > maxFilterAddressLength ||
		len(f.GetProtocol()) > maxFilterProtocolLength || len(f.GetState()) > maxFilterStateLength {
		return out, extension.Status(v1.Code_INVALID_ARGUMENT, "network filter field exceeds its size bound")
	}
	out.pid, out.port, out.namespace = f.GetPid(), f.GetPort(), f.GetNamespace()
	if out.port > maxSocketPort {
		return out, extension.Status(v1.Code_INVALID_ARGUMENT, "port exceeds 65535")
	}
	if kind != kindSockets && (out.pid != 0 || out.port != 0 || f.GetProtocol() != "") {
		return out, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"PID, port and protocol filters apply only to network.sockets",
		)
	}
	if err := out.compileProtocol(f.GetProtocol()); err != nil {
		return out, err
	}
	if err := out.compileAddress(f.GetAddress()); err != nil {
		return out, err
	}
	if err := out.compileState(kind, f.GetState()); err != nil {
		return out, err
	}
	return out, nil
}

func (f *networkFilter) compileProtocol(value string) error {
	protocol := strings.ToLower(value)
	switch protocol {
	case "":
		return nil
	case socketProtocolTCP, socketProtocolUDP:
		f.protocol = protocol
	case "tcp4", "tcp6", "udp4", "udp6":
		f.protocol = protocol[:3]
		f.family = "ipv" + protocol[3:]
	default:
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"protocol must be tcp, udp, tcp4, tcp6, udp4 or udp6",
		)
	}
	return nil
}

func (f *networkFilter) compileAddress(value string) error {
	if value == "" {
		return nil
	}
	const message = "address must be an IP address or CIDR prefix without a zone"
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return extension.Status(v1.Code_INVALID_ARGUMENT, message)
		}
		if prefix.Addr().Is4In6() && prefix.Bits() >= ipv4MappedPrefixBits {
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-ipv4MappedPrefixBits)
		}
		f.prefix = prefix.Masked()
		return nil
	}
	address, err := netip.ParseAddr(value)
	if err != nil || address.Zone() != "" {
		return extension.Status(v1.Code_INVALID_ARGUMENT, message)
	}
	f.address = address.Unmap()
	return nil
}

func (f *networkFilter) compileState(kind, value string) error {
	if value == "" {
		return nil
	}
	f.state = strings.ToUpper(strings.ReplaceAll(value, "-", "_"))
	switch kind {
	case kindSockets:
		switch f.state {
		case "ESTABLISHED", "SYN_SENT", "SYN_RECV", "FIN_WAIT1", "FIN_WAIT2", "TIME_WAIT", "CLOSE",
			"CLOSE_WAIT", "LAST_ACK", "LISTEN", "CLOSING", "NEW_SYN_RECV", "BOUND_INACTIVE", "UNCONN":
			return nil
		}
	case kindNeighbors:
		switch f.state {
		case "NONE", "INCOMPLETE", "REACHABLE", "STALE", "DELAY", "PROBE", "FAILED", "NOARP", "PERMANENT":
			return nil
		}
	default:
		return extension.Status(v1.Code_INVALID_ARGUMENT, "state filter applies only to sockets and neighbors")
	}
	return extension.Status(v1.Code_INVALID_ARGUMENT, "unknown %s state", kind)
}

func (f *networkFilter) matchesAddress(value string) bool {
	if !f.address.IsValid() && !f.prefix.IsValid() {
		return true
	}
	addr, err := netip.ParseAddr(value)
	if err != nil {
		if prefix, prefixErr := netip.ParsePrefix(value); prefixErr == nil {
			addr = prefix.Addr()
		} else {
			return false
		}
	}
	addr = addr.Unmap()
	if f.address.IsValid() {
		return f.address == addr
	}
	return f.prefix.Contains(addr)
}

func (f *networkFilter) matchesRoute(route *v1.Route) bool {
	if !f.address.IsValid() && !f.prefix.IsValid() {
		return true
	}
	if route.GetGateway() != "" && f.matchesAddress(route.GetGateway()) {
		return true
	}
	destination, err := netip.ParsePrefix(route.GetDestination())
	if err != nil {
		return false
	}
	if f.address.IsValid() {
		return destination.Contains(f.address)
	}
	return destination.Overlaps(f.prefix)
}

func (f *networkFilter) matchesSocket(s *v1.Socket) bool {
	if !f.matchesSocketFields(s) {
		return false
	}
	return f.pid == 0 || slices.ContainsFunc(s.GetOwners(), func(owner *v1.ProcessRef) bool {
		return owner.GetPid() == f.pid
	})
}

func (f *networkFilter) matchesSocketFields(s *v1.Socket) bool {
	if f.protocol != "" && f.protocol != s.GetProtocol() || f.family != "" && f.family != s.GetFamily() {
		return false
	}
	if f.port != 0 && f.port != s.GetLocalPort() && f.port != s.GetRemotePort() {
		return false
	}
	if f.state != "" && f.state != s.GetState() {
		return false
	}
	if !f.matchesAddress(s.GetLocalAddress()) && !f.matchesAddress(s.GetRemoteAddress()) {
		return false
	}
	return f.namespace == "" || f.namespace == s.GetNamespace()
}
