// Package serviceprocesses defines the bounded selected-service wire contract.
package serviceprocesses

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	Probe            = "service-processes"
	RequestField     = 24
	BatchField       = 24
	MaxMembers       = 128
	MaxRequestBytes  = 2 << 10
	MaxResponseBytes = 256 << 10

	requestProbeField     = 1
	requestOperationField = 2
	requestTimeoutField   = 12
	batchInstanceField    = 6
	shortIDHexLength      = 32
	groupIDHexLength      = 64
	minOwnerBytes         = 2
	maxOwnerBytes         = 254

	SystemdCgroup = v1.ServiceProcessSource_SERVICE_PROCESS_SOURCE_SYSTEMD_CGROUP
	LaunchdMain   = v1.ServiceProcessSource_SERVICE_PROCESS_SOURCE_LAUNCHD_MAIN
)

func ValidSelector(req *v1.ServiceProcessesRequest) bool {
	if req == nil || len(req.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	name, scope, generation := req.GetName(), req.GetScope(), req.GetManagerGeneration()
	switch req.GetManager() {
	case "systemd":
		return scope == "system" && validSystemdService(name) &&
			(generation == "" || validManagerGeneration(generation))
	case "launchd":
		return generation == "" && (scope == "system" || validLaunchdUserScope(scope)) &&
			name != "" && len(name) <= 1024 && utf8.ValidString(name) && strings.IndexFunc(name, unicode.IsControl) < 0
	default:
		return false
	}
}

func validSystemdService(name string) bool {
	prefix, ok := strings.CutSuffix(name, ".service")
	if !ok || prefix == "" || len(name) > servicecontrol.MaxUnitNameBytes ||
		prefix[0] == '@' || prefix[len(prefix)-1] == '@' {
		return false
	}
	return strings.IndexFunc(prefix, func(c rune) bool {
		return (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') &&
			!strings.ContainsRune(":-_.\\@", c)
	}) == -1
}

func validLaunchdUserScope(scope string) bool {
	uid, ok := strings.CutPrefix(scope, "user/")
	if !ok || uid == "" || len(uid) > 10 || uid[0] == '0' && len(uid) != 1 {
		return false
	}
	_, err := strconv.ParseUint(uid, 10, 32)
	return err == nil
}

func validManagerGeneration(generation string) bool {
	id, owner, ok := strings.Cut(generation, "/:")
	return ok && hexString(id, shortIDHexLength) && len(owner) >= minOwnerBytes && len(owner) <= maxOwnerBytes &&
		strings.IndexFunc(owner, func(c rune) bool { return c != '.' && (c < '0' || c > '9') }) < 0
}

func hexString(value string, digits int) bool {
	if len(value) != digits || strings.IndexFunc(value, func(c rune) bool {
		return c < '0' || c > '9' && (c < 'a' || c > 'f')
	}) >= 0 {
		return false
	}
	return true
}

// ValidRequest permits one unary selector and the ordinary request deadline.
func ValidRequest(req *v1.Request, size int) bool {
	return req.GetProbe() == Probe && req.GetOperation() == v1.Operation_OPERATION_SERVICE_PROCESSES &&
		size <= MaxRequestBytes && ValidSelector(req.GetServiceProcesses()) &&
		onlyFields(req.ProtoReflect(), requestProbeField, requestOperationField, requestTimeoutField, RequestField)
}

// ValidBatch rejects telemetry envelopes and requires the exact selected service.
func ValidBatch(batch *v1.Batch, size int, req *v1.ServiceProcessesRequest) bool {
	return size <= MaxResponseBytes && batch.GetInstanceId() != "" &&
		onlyFields(
			batch.ProtoReflect(),
			batchInstanceField,
			BatchField,
		) && ValidSnapshot(req, batch.GetServiceProcesses())
}

func onlyFields(message protoreflect.Message, allowed ...protoreflect.FieldNumber) bool {
	if len(message.GetUnknown()) != 0 {
		return false
	}
	var unexpected bool
	message.Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		for _, number := range allowed {
			if field.Number() == number {
				return true
			}
		}
		unexpected = true
		return false
	})
	return !unexpected
}

// ValidSnapshot verifies native scope and lifetime relationships, not grants.
func ValidSnapshot(req *v1.ServiceProcessesRequest, out *v1.ServiceProcessesSnapshot) bool {
	if !ValidSelector(req) || out == nil || len(out.ProtoReflect().GetUnknown()) != 0 ||
		out.GetManager() != req.GetManager() || out.GetScope() != req.GetScope() || out.GetName() != req.GetName() ||
		out.GetSampledMonotonicNs() == 0 || len(out.GetProcesses()) > MaxMembers || len(out.GetLimitations()) > 8 ||
		out.GetPartial() != (len(out.GetLimitations()) != 0) {
		return false
	}
	for _, note := range out.GetLimitations() {
		if note == "" || len(note) > 256 || !utf8.ValidString(note) {
			return false
		}
	}
	if req.GetManager() == "systemd" {
		if !validSystemdScope(req, out) {
			return false
		}
	} else if out.GetSource() != LaunchdMain || out.GetCgroup() != nil || out.GetManagerGeneration() != "" ||
		len(out.GetProcesses()) > 1 {
		return false
	}
	return validMembers(out)
}

func validSystemdScope(req *v1.ServiceProcessesRequest, out *v1.ServiceProcessesSnapshot) bool {
	group := out.GetCgroup()
	if out.GetSource() != SystemdCgroup || !validManagerGeneration(out.GetManagerGeneration()) ||
		req.GetManagerGeneration() != "" && out.GetManagerGeneration() != req.GetManagerGeneration() ||
		group == nil && len(out.GetProcesses()) != 0 {
		return false
	}
	if group == nil {
		return true
	}
	id, ok := strings.CutPrefix(group.GetGeneration(), "cgroup:")
	return ok && hexString(id, groupIDHexLength) && len(group.ProtoReflect().GetUnknown()) == 0 &&
		(out.GetPartial() || group.CpuTimeNs != nil && group.MemoryCurrentBytes != nil)
}

func validMembers(out *v1.ServiceProcessesSnapshot) bool {
	members := out.GetProcesses()
	var previous uint32
	for _, member := range members {
		if !validMember(member, members[0].GetRef(), out.GetSource(), out.GetPartial()) ||
			member.GetRef().GetPid() <= previous {
			return false
		}
		previous = member.GetRef().GetPid()
	}
	for _, member := range members {
		if member.GetParent() == nil {
			continue
		}
		// Rows are sorted by PID, and the candidate must match the full lifetime.
		parent := member.GetParent()
		lo, found := slices.BinarySearchFunc(
			members,
			parent.GetPid(),
			func(row *v1.ServiceProcessMember, pid uint32) int {
				return cmp.Compare(row.GetRef().GetPid(), pid)
			},
		)
		if !found || members[lo].GetRowId() != member.GetParentRowId() || !proto.Equal(members[lo].GetRef(), parent) {
			return false
		}
	}
	return true
}

func validMember(
	member *v1.ServiceProcessMember,
	first *v1.ProcessRef,
	source v1.ServiceProcessSource,
	partial bool,
) bool {
	ref := member.GetRef()
	if !processinventory.ValidRef(ref) || len(member.ProtoReflect().GetUnknown()) != 0 ||
		ref.GetHostId() != first.GetHostId() || ref.GetBootId() != first.GetBootId() || ref.GetNamespace() != first.GetNamespace() ||
		member.GetRowId() != resourceid.Process(
			ref,
		) || len(member.GetName()) > 255 || !utf8.ValidString(member.GetName()) ||
		!partial && (member.CpuTimeNs == nil || member.ResidentBytes == nil) {
		return false
	}
	parent := member.GetParent()
	if source == LaunchdMain {
		return ref.GetNamespace() == "host" && parent == nil && member.GetParentRowId() == ""
	}
	return processinventory.IsLinuxNamespace(ref.GetNamespace()) &&
		(parent == nil && member.GetParentRowId() == "" || processinventory.ValidRef(parent) &&
			parent.GetPid() != ref.GetPid() && parent.GetStartToken() <= ref.GetStartToken())
}
