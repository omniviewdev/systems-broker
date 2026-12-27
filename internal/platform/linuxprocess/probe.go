package linuxprocess

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func descriptor() *v1.Descriptor {
	return &v1.Descriptor{
		Id:          "processes",
		Version:     "1",
		Domain:      "processes",
		Description: "Native Linux process snapshots and typed pidfd signals; EXECUTE is denied by server policy unless explicitly authorized",
		Platforms:   []string{"linux"},
		Operations:  []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_EXECUTE},
		Mode:        "poll",
		Facilities:  []string{"procfs", "ELF AT_CLKTCK", "pidfd_open", "pidfd_send_signal"},
		Privileges: []string{
			"caller-scoped procfs visibility",
			"signal permission for EXECUTE; server authorization disabled by default",
		},
		Cost:           "bounded sequential procfs scan; explicit optional enrichment",
		Sensitivity:    "process identities; executable paths and arguments only when explicitly requested; never environment",
		DefaultEnabled: true,
		Fallback:       "No PID-only action fallback; unsupported native facilities return explicit failures",
		OperationCapabilities: []*v1.OperationCapabilityDeclaration{{
			Id: "process.list", Operation: v1.Operation_WATCH,
			Scope:    v1.CapabilityEvidenceScope_CAPABILITY_EVIDENCE_SCOPE_STREAM,
			Coverage: v1.CapabilityCoverage_CAPABILITY_COVERAGE_NATIVE_VISIBLE,
		}},
	}
}

type fieldSet struct {
	executable, arguments, read, write, cgroup, cpu bool
	// subtree selects processes by their cgroup v2 group; empty selects every process.
	subtree string
}

func requestedFields(request *v1.Request) (fieldSet, error) {
	var fields fieldSet
	if request == nil {
		return fields, nil
	}
	fields.subtree = request.GetFilter().GetCgroupSubtree()
	for _, name := range request.GetFields() {
		switch name {
		case "executable":
			fields.executable = true
		case "arguments":
			fields.arguments = true
		case "read_bytes":
			fields.read = true
		case "write_bytes":
			fields.write = true
		case "cgroup":
			fields.cgroup = true
		case "cpu_cores":
			fields.cpu = true
		case "ref",
			"parent",
			"parent_pid",
			"name",
			"state",
			"user_id",
			"group_id",
			"cpu_user_ns",
			"cpu_system_ns",
			"rss_bytes",
			"virtual_bytes",
			"threads",
			"start_unix_nano":
		default:
			return fields, extension.Status(v1.Code_INVALID_ARGUMENT, "unsupported process field %q", name)
		}
	}
	return fields, nil
}
