package linuxcgroup

import (
	"slices"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Probe is the resource-group probe ID.
const Probe = "resource-groups"

// Selection bounds.
const (
	MaxRoots     = 16
	MaxRootBytes = 1024
	MaxDepth     = 32
	MaxGroups    = 4096
)

// Field projection names. A request without fields reads identity and cgroup.events only.
const (
	FieldCPU          = "cpu"
	FieldMemory       = "memory"
	FieldMemoryStat   = "memory.stat"
	FieldMemoryEvents = "memory.events"
	FieldSwap         = "swap"
	FieldPids         = "pids"
	FieldIO           = "io"
	FieldPressure     = "pressure"
)

type fieldSet struct {
	cpu, memory, memoryStat, memoryEvents, swap, pids, io, pressure bool
}

type selection struct {
	roots     []string
	depth     int
	maxGroups int
	fields    fieldSet
}

// ValidSelection reports whether a selection is complete and within every bound.
// It does not grant access to any group.
func ValidSelection(s *v1.ResourceGroupSelection) bool {
	if s == nil || len(s.ProtoReflect().GetUnknown()) != 0 || len(s.GetRoots()) == 0 ||
		len(s.GetRoots()) > MaxRoots || s.GetDepth() > MaxDepth || s.GetMaxGroups() == 0 ||
		s.GetMaxGroups() > MaxGroups {
		return false
	}
	for i, root := range s.GetRoots() {
		if !validRoot(root) || slices.Contains(s.GetRoots()[:i], root) {
			return false
		}
	}
	return true
}

// validRoot accepts "." or a clean relative path with no empty, "." or ".." component.
func validRoot(root string) bool {
	if root == "." {
		return true
	}
	if root == "" || len(root) > MaxRootBytes || !utf8.ValidString(root) || strings.ContainsRune(root, 0) {
		return false
	}
	for component := range strings.SplitSeq(root, "/") {
		if component == "" || component == "." || component == ".." {
			return false
		}
	}
	return true
}

// ValidSubtree reports whether a process selector names a group as a selection root does.
func ValidSubtree(subtree string) bool { return validRoot(subtree) }

// InSubtree reports whether the cgroup v2 line ("0::/path") of a process's cgroup file is the
// group subtree or a group below it, on whole path components. Cgroup v1 lines never match.
func InSubtree(cgroup, subtree string) bool {
	for line := range strings.SplitSeq(cgroup, "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		if subtree == "." {
			return strings.HasPrefix(path, "/")
		}
		rest, ok := strings.CutPrefix(path, "/"+subtree)
		return ok && (rest == "" || rest[0] == '/')
	}
	return false
}

func parseRequest(request *v1.Request) (selection, error) {
	filter := request.GetFilter()
	if filter.GetPid() != 0 || filter.GetPort() != 0 || filter.GetProtocol() != "" || filter.GetAddress() != "" ||
		filter.GetState() != "" || filter.GetNamespace() != "" {
		return selection{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"resource groups support only the resource_groups filter",
		)
	}
	groups := filter.GetResourceGroups()
	if !ValidSelection(groups) {
		return selection{}, extension.Status(v1.Code_INVALID_ARGUMENT,
			"resource groups require 1-16 distinct relative roots, depth 0-32 and max_groups 1-4096")
	}
	out := selection{roots: groups.GetRoots(), depth: int(groups.GetDepth()), maxGroups: int(groups.GetMaxGroups())}
	for _, name := range request.GetFields() {
		switch name {
		case FieldCPU:
			out.fields.cpu = true
		case FieldMemory:
			out.fields.memory = true
		case FieldMemoryStat:
			out.fields.memoryStat = true
		case FieldMemoryEvents:
			out.fields.memoryEvents = true
		case FieldSwap:
			out.fields.swap = true
		case FieldPids:
			out.fields.pids = true
		case FieldIO:
			out.fields.io = true
		case FieldPressure:
			out.fields.pressure = true
		default:
			return selection{}, extension.Status(v1.Code_INVALID_ARGUMENT, "unsupported resource group field %q", name)
		}
	}
	return out, nil
}

func descriptor() *v1.Descriptor {
	declaration := func(id string) *v1.OperationCapabilityDeclaration {
		return &v1.OperationCapabilityDeclaration{
			Id: id, Operation: v1.Operation_WATCH,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}
	}
	return &v1.Descriptor{
		Id:      Probe,
		Version: "1",
		Domain:  "resource-groups",
		Description: "Linux cgroup v2 groups below explicit roots: identity, state, CPU, memory, " +
			"tasks, per-device I/O and pressure",
		Platforms:  []string{"linux"},
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
		Mode:       "poll",
		Facilities: []string{"cgroup2 filesystem", "openat2", "name_to_handle_at", "procfs mountinfo"},
		Privileges: []string{"read access to the selected cgroup files; no cgroup file is ever written"},
		Cost: "bounded walk of at most 4096 held group directories and about 25 small kernel files per group; " +
			"memory.stat reads flush memory statistics",
		Sensitivity:    "cgroup paths can name services, users, containers and virtual machines",
		DefaultEnabled: true,
		Fallback: "No cgroup v1 or hybrid fallback; those layouts, disabled controllers, disabled pressure, " +
			"missing files and denied reads are reported separately",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{
			declaration("cgroup.groups"), declaration("cgroup.io"), declaration("cgroup.pressure"),
		},
	}
}
