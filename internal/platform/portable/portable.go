// Package portable provides native Darwin and Windows process and network probes.
// Linux uses its dedicated platform probes instead.
package portable

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxCollectionTime = 10 * time.Second
	maxLimitations    = 32
	stringSlotBytes   = 2 * strconv.IntSize / 8
	processProbe      = "processes"
	interfaceProbe    = "network.interfaces"
	socketProbe       = "network.sockets"
	routeProbe        = "network.routes"
	neighborProbe     = "network.neighbors"
)

type probe struct {
	id     string
	native nativeCollector
	cpu    processCPUHistory
}

type nativeIdentity struct {
	host        string
	boot        string
	namespace   string
	limitations []string
}

type limitations struct {
	values              []string
	enumerationComplete *bool
}

func (l *limitations) add(value string) {
	if slices.Contains(l.values, value) {
		return
	}
	if len(l.values) < maxLimitations {
		l.values = append(l.values, value)
	} else {
		l.values[len(l.values)-1] = "additional native limitation details omitted by the metadata bound"
	}
}

func (l *limitations) metadata(identity nativeIdentity, source string, observed int64) *v1.Metadata {
	return &v1.Metadata{
		HostId:              identity.host,
		BootId:              identity.boot,
		Namespace:           identity.namespace,
		ObservedUnixNano:    observed,
		Source:              source,
		Partial:             len(l.values) > 0,
		Limitations:         l.values,
		EnumerationComplete: l.enumerationComplete,
	}
}

// Processes returns a sampled, read-only native process probe.
func Processes() extension.Probe { return &probe{id: processProbe} }

// Network returns native interface, socket, route, and neighbor probes.
func Network() []extension.Probe {
	return []extension.Probe{
		&probe{id: interfaceProbe},
		&probe{id: socketProbe},
		&probe{id: routeProbe},
		&probe{id: neighborProbe},
	}
}

func (p *probe) Descriptor() *v1.Descriptor {
	domain := "network"
	if p.id == processProbe {
		domain = "process"
	}
	d := &v1.Descriptor{
		Id: p.id, Version: "1", Description: "Native sampled " + p.id,
		Domain: domain, Platforms: []string{"darwin", "windows"},
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:       "poll", Facilities: nativeFacilities(p.id),
		Cost:           "bounded native snapshot; shared polling supplied by runtime",
		Sensitivity:    "system metadata; process arguments require explicit field selection",
		DefaultEnabled: true,
		Fallback:       "none; inaccessible native data is reported as partial or unsupported",
	}
	if p.id == processProbe {
		d.OperationCapabilities = []*v1.OperationCapabilityDeclaration{{
			Id: "process.list", Operation: v1.Operation_WATCH,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}}
	} else if p.id == interfaceProbe {
		d.OperationCapabilities = []*v1.OperationCapabilityDeclaration{{
			Id: "network.io", Operation: v1.Operation_LIST,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}}
	}
	return d
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	ctx, cancel := context.WithTimeout(ctx, maxCollectionTime)
	defer cancel()
	status, reason := nativeCapability(ctx, p.id)
	return &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      status,
		Reason:      reason,
		Source:      runtime.GOOS + "/native",
		Remediation: "Use an account with native read access; no privilege escalation is attempted.",
	}
}

func (p *probe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	if request == nil {
		request = &v1.Request{}
	}
	if request.GetOperation() != v1.Operation_LIST && request.GetOperation() != v1.Operation_GET &&
		request.GetOperation() != v1.Operation_WATCH {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "portable probes expose sampled read-only snapshots")
	}
	for _, field := range request.GetFields() {
		name := strings.TrimPrefix(strings.ToLower(field), "process.")
		if strings.Contains(name, "environment") || name == "env" || name == "environ" {
			return nil, extension.Status(v1.Code_POLICY_DENIED, "process environment collection is not exposed")
		}
	}
	budget := maxCollectionTime
	if request.GetTimeoutMs() > 0 && time.Duration(request.GetTimeoutMs())*time.Millisecond < budget {
		budget = time.Duration(request.GetTimeoutMs()) * time.Millisecond
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, contextStatus(err)
	}
	started := time.Now().UnixNano()
	identity, records, notes, err := p.snapshot(ctx, request)
	if err != nil {
		return nil, contextStatus(err)
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, contextStatus(contextErr)
	}
	for _, note := range identity.limitations {
		notes.add(note)
	}
	filtered := records[:0]
	for _, record := range records {
		if request.GetId() != "" && record.GetId() != request.GetId() {
			continue
		}
		if !matches(record, request.GetFilter(), identity.namespace) {
			continue
		}
		filtered = append(filtered, record)
	}
	slices.SortFunc(filtered, func(a, b *v1.Record) int { return strings.Compare(a.GetId(), b.GetId()) })
	ended := time.Now().UnixNano()
	state := v1.SyncState_SYNCHRONIZED
	if len(notes.values) > 0 {
		state = v1.SyncState_PARTIAL
	}
	return &v1.Batch{
		Metadata: notes.metadata(identity, runtime.GOOS+"/native/"+p.id, ended),
		Records:  filtered, Kind: v1.EventKind_SNAPSHOT, SyncState: state,
		CollectionStartUnixNano: started, CollectionEndUnixNano: ended, SourceType: "native-snapshot",
	}, nil
}

func capabilityErrorStatus(err error) v1.CapabilityStatus {
	if status, ok := errors.AsType[*extension.Error](err); ok {
		switch status.Code {
		case v1.Code_PERMISSION_DENIED:
			return v1.CapabilityStatus_CAP_PERMISSION_DENIED
		case v1.Code_POLICY_DENIED:
			return v1.CapabilityStatus_CAP_POLICY_DENIED
		case v1.Code_UNSUPPORTED:
			return v1.CapabilityStatus_UNSUPPORTED_KERNEL
		case v1.Code_RESOURCE_EXHAUSTED:
			return v1.CapabilityStatus_RESOURCE_LIMIT
		case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE,
			v1.Code_STALE_IDENTITY, v1.Code_DEADLINE_EXCEEDED, v1.Code_CANCELLED, v1.Code_INTERNAL,
			v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
			return v1.CapabilityStatus_FAILED
		}
	}
	return v1.CapabilityStatus_FAILED
}

func contextStatus(err error) error {
	if errors.Is(err, context.Canceled) {
		return extension.Status(v1.Code_CANCELLED, "native collection cancelled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "native collection deadline exceeded")
	}
	return err
}

func wants(request *v1.Request, field string) bool {
	for _, selected := range request.GetFields() {
		if selected == field || selected == "process."+field {
			return true
		}
	}
	return false
}

func processEnrichmentBytes(process *v1.Process) int {
	// Count string slots as well as payload, including empty arguments.
	size := len(process.GetName()) + len(process.GetUserId()) + len(process.GetGroupId()) +
		stringSlotBytes*len(process.GetArguments()) + len(process.GetExecutable())
	for _, argument := range process.GetArguments() {
		size += len(argument)
	}
	return size
}

func resourceID(kind string, parts ...string) string {
	hash := sha256.New()
	for _, part := range parts {
		hash.Write([]byte(strconv.Itoa(len(part))))
		hash.Write([]byte{':'})
		hash.Write([]byte(part))
	}
	return kind + ":" + hex.EncodeToString(hash.Sum(nil))
}

func processRef(identity nativeIdentity, pid uint32, token uint64) *v1.ProcessRef {
	return &v1.ProcessRef{
		HostId:     identity.host,
		BootId:     identity.boot,
		Namespace:  identity.namespace,
		Pid:        pid,
		StartToken: token,
	}
}

func processID(ref *v1.ProcessRef) string {
	return resourceID("process", ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(),
		strconv.FormatUint(uint64(ref.GetPid()), 10), strconv.FormatUint(ref.GetStartToken(), 10))
}

func processRecord(process *v1.Process) *v1.Record {
	return &v1.Record{Id: processID(process.GetRef()), Value: &v1.Record_Process{Process: process}}
}

func attachParents(records []*v1.Record) {
	parents := make(map[uint32]*v1.ProcessRef, len(records))
	for _, record := range records {
		p := record.GetProcess()
		if p != nil {
			parents[p.GetRef().GetPid()] = p.GetRef()
		}
	}
	for _, record := range records {
		p := record.GetProcess()
		if p == nil {
			continue
		}
		if parent := parents[p.GetParentPid()]; parent != nil && parent.GetPid() != p.GetRef().GetPid() &&
			parent.GetStartToken() <= p.GetRef().GetStartToken() {
			p.Parent = parent
		}
	}
}

func matches(record *v1.Record, filter *v1.Filter, namespace string) bool {
	if filter == nil {
		return true
	}
	if filter.GetNamespace() != "" && filter.GetNamespace() != namespace {
		return false
	}
	if process := record.GetProcess(); process != nil {
		return (filter.GetPid() == 0 || filter.GetPid() == process.GetRef().GetPid()) &&
			(filter.GetState() == "" || strings.EqualFold(filter.GetState(), process.GetState()))
	}
	if socket := record.GetSocket(); socket != nil {
		return matchesSocket(socket, filter)
	}
	return true
}

func matchesSocket(socket *v1.Socket, filter *v1.Filter) bool {
	if filter.GetPort() != 0 && filter.GetPort() != socket.GetLocalPort() &&
		filter.GetPort() != socket.GetRemotePort() {
		return false
	}
	if filter.GetProtocol() != "" && !strings.EqualFold(filter.GetProtocol(), socket.GetProtocol()) {
		return false
	}
	if filter.GetState() != "" && !strings.EqualFold(filter.GetState(), socket.GetState()) {
		return false
	}
	if filter.GetAddress() != "" && filter.GetAddress() != socket.GetLocalAddress() &&
		filter.GetAddress() != socket.GetRemoteAddress() {
		return false
	}
	if filter.GetPid() == 0 {
		return true
	}
	return slices.ContainsFunc(socket.GetOwners(), func(owner *v1.ProcessRef) bool {
		return owner.GetPid() == filter.GetPid()
	})
}

func socketRecord(identity nativeIdentity, socket *v1.Socket, nativeKey string) *v1.Record {
	socket.Namespace = identity.namespace
	slices.SortFunc(socket.GetOwners(), func(a, b *v1.ProcessRef) int {
		if order := cmp.Compare(a.GetPid(), b.GetPid()); order != 0 {
			return order
		}
		return cmp.Compare(a.GetStartToken(), b.GetStartToken())
	})
	return &v1.Record{
		Id:    resourceID("socket", identity.host, identity.boot, identity.namespace, nativeKey),
		Value: &v1.Record_Socket{Socket: socket},
	}
}
