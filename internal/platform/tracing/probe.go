// Package tracing provides explicitly activated, compiled-in native lifecycle probes.
package tracing

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	processID             = "process.lifecycle"
	networkID             = "network.lifecycle"
	tracingSource         = "linux.ebpf"
	defaultBatchRecords   = 128
	maxBatchRecords       = 512
	defaultIntervalMillis = 100
	minIntervalMillis     = 10
	maxIntervalMillis     = 1000
	maxTCPPort            = 65535
	eventSize             = 96
	eventVersion          = 1
	ringBytes             = 1 << 20
	maxTrackedConnections = 16384
	nativeFamilyIPv4      = 2
	nativeFamilyIPv6      = 10
)

const (
	processExecKind uint16 = iota + 1
	processExitKind
	tcpConnectKind
	tcpConnectErrorKind
	tcpStateKind
	tcpConnectionErrorKind
	processForkKind
)

const (
	tcpEstablished uint32 = iota + 1
	tcpSynSent
	tcpSynRecv
	tcpFinWait1
	tcpFinWait2
	tcpTimeWait
	tcpClose
	tcpCloseWait
	tcpLastAck
	tcpListen
	tcpClosing
	tcpNewSynRecv
	tcpBoundInactive
)

type probe struct {
	id      string
	enabled bool
	native  *nativeState
}

// New registers both probes without loading BPF, attaching hooks, or elevating privileges.
// Each Run owns independent native resources. The caller should share compatible streams.
func New(enabled bool) []extension.Probe {
	native := &nativeState{}
	return []extension.Probe{
		&probe{id: processID, enabled: enabled, native: native},
		&probe{id: networkID, enabled: enabled, native: native},
	}
}

func (p *probe) Descriptor() *v1.Descriptor {
	d := &v1.Descriptor{
		Id:             p.id,
		Version:        "1",
		Domain:         "tracing",
		Platforms:      []string{"linux/amd64", "linux/arm64"},
		Operations:     []v1.Operation{v1.Operation_WATCH},
		Mode:           "event",
		DefaultEnabled: false,
		Facilities:     []string{"BTF", "CO-RE", "BPF ring buffer", "raw tracepoints"},
		Privileges:     []string{"CAP_BPF and CAP_PERFMON, or legacy CAP_SYS_ADMIN; subject to kernel policy"},
		Cost:           "1 MiB ring; bounded maps; up to 512 records per batch",
		Sensitivity:    "system-wide process names and TCP endpoints",
	}
	if p.id == processID {
		d.Description = "Native process creation, exec, and last-thread exit events; explicitly activated"
		d.Fallback = "processes"
	} else {
		d.Description = "Native outbound TCP connect attempts, return errors, states, and socket errors; explicitly activated"
		d.Fallback = "network.sockets"
		d.Facilities = append(d.Facilities, "BTF fentry/fexit tcp_v4_connect and tcp_v6_connect")
		d.Cost = "1 MiB ring; at most 16384 tracked outbound sockets; up to 512 records per batch"
	}
	return d
}

func (p *probe) fallback() string {
	if p.id == processID {
		return "processes"
	}
	return "network.sockets"
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	if !p.enabled {
		return &v1.Capability{Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_DISABLED,
			Reason: "Advanced tracing is disabled; explicit activation is required", Source: tracingSource,
			Remediation: "Explicitly enable tracing, or use " + p.fallback()}
	}
	return nativeCapability(ctx, p)
}

func (p *probe) Collect(context.Context, *v1.Request) (*v1.Batch, error) {
	if !p.enabled {
		return nil, extension.Status(v1.Code_POLICY_DENIED, "tracing is disabled")
	}
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"%s supports WATCH only; use %s for snapshots",
		p.id,
		p.fallback(),
	)
}

// kernelFilter is the exact 32-byte config-map ABI shared with lifecycle.bpf.c.
type kernelFilter struct {
	PID     uint32
	Port    uint32
	Family  uint32
	State   uint32
	Address [16]byte
}

type runConfig struct {
	filter    kernelFilter
	batchSize int
	interval  time.Duration
}

func tcpStateName(state uint32) string {
	return strings.TrimPrefix(tcpStateEventKind(state), "tcp.")
}

func tcpStateEventKind(state uint32) string {
	switch state {
	case tcpEstablished:
		return "tcp.established"
	case tcpSynSent:
		return "tcp.syn_sent"
	case tcpSynRecv:
		return "tcp.syn_recv"
	case tcpFinWait1:
		return "tcp.fin_wait1"
	case tcpFinWait2:
		return "tcp.fin_wait2"
	case tcpTimeWait:
		return "tcp.time_wait"
	case tcpClose:
		return "tcp.close"
	case tcpCloseWait:
		return "tcp.close_wait"
	case tcpLastAck:
		return "tcp.last_ack"
	case tcpListen:
		return "tcp.listen"
	case tcpClosing:
		return "tcp.closing"
	case tcpNewSynRecv:
		return "tcp.new_syn_recv"
	case tcpBoundInactive:
		return "tcp.bound_inactive"
	default:
		return ""
	}
}

func validateRequest(id string, req *v1.Request) (runConfig, error) {
	config := runConfig{
		batchSize: defaultBatchRecords,
		interval:  defaultIntervalMillis * time.Millisecond,
	}
	if err := validateStreamRequest(id, req); err != nil {
		return config, err
	}
	if limit := req.GetLimit(); limit != 0 {
		config.batchSize = int(limit)
	}
	if interval := req.GetIntervalMs(); interval != 0 {
		config.interval = time.Duration(interval) * time.Millisecond
	}
	filter, err := validateKernelFilter(id, req.GetFilter())
	config.filter = filter
	return config, err
}

func validateStreamRequest(id string, req *v1.Request) error {
	var reason string
	switch {
	case req.GetOperation() != v1.Operation_WATCH:
		reason = "native lifecycle probes require WATCH"
	case req.GetProbe() != "" && req.GetProbe() != id:
		reason = "request probe does not match native lifecycle probe"
	case req.GetId() != "" || req.GetCursor() != "" || req.GetAction() != nil:
		reason = "native lifecycle streams do not accept an id, cursor, or action"
	case req.GetLimit() > maxBatchRecords:
		reason = "native lifecycle batch limit exceeds 512 records"
	case req.GetIntervalMs() != 0 &&
		(req.GetIntervalMs() < minIntervalMillis || req.GetIntervalMs() > maxIntervalMillis):
		reason = "native lifecycle batch interval must be 10..1000 milliseconds"
	default:
		return nil
	}
	return extension.Status(v1.Code_INVALID_ARGUMENT, "%s", reason)
}

func validateKernelFilter(id string, filter *v1.Filter) (kernelFilter, error) {
	native := kernelFilter{PID: filter.GetPid()}
	if filter.GetNamespace() != "" {
		return native, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"native lifecycle namespace filtering is not supported",
		)
	}
	if id == processID {
		if filter.GetPort() != 0 || filter.GetProtocol() != "" ||
			filter.GetAddress() != "" || filter.GetState() != "" {
			return native, extension.Status(v1.Code_INVALID_ARGUMENT, "process lifecycle supports only a PID filter")
		}
		return native, nil
	}
	if filter.GetPort() > maxTCPPort {
		return native, extension.Status(v1.Code_INVALID_ARGUMENT, "TCP port must be 0..65535")
	}
	native.Port = filter.GetPort()
	if filter.GetProtocol() != "" && !strings.EqualFold(filter.GetProtocol(), "tcp") {
		return native, extension.Status(v1.Code_INVALID_ARGUMENT, "network lifecycle supports only TCP")
	}
	if err := setFilterAddress(&native, filter.GetAddress()); err != nil {
		return native, err
	}
	if state := filter.GetState(); state != "" {
		for candidate := tcpEstablished; candidate <= tcpBoundInactive; candidate++ {
			if strings.EqualFold(state, tcpStateName(candidate)) {
				native.State = candidate
				return native, nil
			}
		}
		return native, extension.Status(v1.Code_INVALID_ARGUMENT, "unknown native TCP state")
	}
	return native, nil
}

func setFilterAddress(filter *kernelFilter, text string) error {
	if text == "" {
		return nil
	}
	address, err := netip.ParseAddr(text)
	if err != nil || address.Zone() != "" {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"address must be a literal IPv4 or IPv6 address without a zone",
		)
	}
	if address.Is4() {
		filter.Family = nativeFamilyIPv4
		bytes := address.As4()
		copy(filter.Address[:len(bytes)], bytes[:])
	} else {
		filter.Family = nativeFamilyIPv6
		filter.Address = address.As16()
	}
	return nil
}

type nativeCounters struct {
	RingDropped     uint64
	TrackingDropped uint64
	ReadDropped     uint64
	Emitted         uint64
	Filtered        uint64
	HighWater       uint64
}

type eventSession interface {
	Read() ([]byte, error)
	SetDeadline(time.Time)
	Counters() (nativeCounters, error)
	Interrupt() error
	Close() error
}

type sessionOpener func(context.Context, string, kernelFilter) (eventSession, error)

func (p *probe) Run(ctx context.Context, req *v1.Request, emit func(*v1.Batch) error) error {
	if !p.enabled {
		return extension.Status(v1.Code_POLICY_DENIED, "tracing is disabled")
	}
	if emit == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "native lifecycle emitter is nil")
	}
	config, err := validateRequest(p.id, req)
	if err != nil {
		return err
	}
	capability := p.Capability(ctx)
	switch capability.GetStatus() {
	case v1.CapabilityStatus_DISABLED, v1.CapabilityStatus_CAP_POLICY_DENIED:
		return extension.Status(v1.Code_POLICY_DENIED, "%s", capability.GetReason())
	case v1.CapabilityStatus_CAP_PERMISSION_DENIED:
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s", capability.GetReason())
	case v1.CapabilityStatus_UNSUPPORTED_OS, v1.CapabilityStatus_UNSUPPORTED_KERNEL:
		return extension.Status(v1.Code_UNSUPPORTED, "%s", capability.GetReason())
	case v1.CapabilityStatus_RESOURCE_LIMIT:
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s", capability.GetReason())
	case v1.CapabilityStatus_FAILED:
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		return extension.Status(v1.Code_INTERNAL, "%s", capability.GetReason())
	case v1.CapabilityStatus_AVAILABLE, v1.CapabilityStatus_DEGRADED:
		return p.run(ctx, config, emit, p.openNative)
	case v1.CapabilityStatus_CAP_NOT_ASSESSED, v1.CapabilityStatus_CAP_API_MISSING:
	}
	return extension.Status(v1.Code_INTERNAL, "native tracing capability status is unknown")
}

func sourceError(stage string, err error) error {
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return extension.Status(v1.Code_INTERNAL, "native tracing %s failed: %v", stage, err)
}

var _ extension.EventProbe = (*probe)(nil)
