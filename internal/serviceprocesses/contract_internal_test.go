package serviceprocesses

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
)

func TestSelectedMembershipRejectsUnqualifiedAndReusedRows(t *testing.T) {
	t.Parallel()
	req := &v1.ServiceProcessesRequest{
		Manager:           "systemd",
		Scope:             "system",
		Name:              "selected.service",
		ManagerGeneration: strings.Repeat("1", 32) + "/:1.2",
	}
	parent := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Pid: 10, StartToken: 30}
	child := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "pid:[1]", Pid: 12, StartToken: 50}
	out := &v1.ServiceProcessesSnapshot{
		Manager:            req.GetManager(),
		Scope:              req.GetScope(),
		Name:               req.GetName(),
		ManagerGeneration:  req.GetManagerGeneration(),
		Source:             SystemdCgroup,
		SampledMonotonicNs: 100,
		Cgroup: &v1.ServiceProcessCgroup{
			Generation:         "cgroup:" + strings.Repeat("a", 64),
			CpuTimeNs:          new(uint64(55)),
			MemoryCurrentBytes: new(uint64(80)),
		},
		Processes: []*v1.ServiceProcessMember{
			{
				Ref:           parent,
				Name:          "parent",
				RowId:         resourceid.Process(parent),
				CpuTimeNs:     new(uint64(0)),
				ResidentBytes: new(uint64(30)),
			},
			{
				Ref:           child,
				Name:          "worker",
				RowId:         resourceid.Process(child),
				Parent:        parent,
				ParentRowId:   resourceid.Process(parent),
				CpuTimeNs:     new(uint64(0)),
				ResidentBytes: new(uint64(25)),
			},
		},
	}
	if !ValidSnapshot(req, out) {
		t.Fatal("complete membership with measured zero CPU was rejected")
	}
	for name, alter := range map[string]func(*v1.ServiceProcessesSnapshot){
		"reused process row": func(s *v1.ServiceProcessesSnapshot) { s.Processes[0].Ref.StartToken++ },
		"reused parent ref":  func(s *v1.ServiceProcessesSnapshot) { s.Processes[1].Parent.StartToken++ },
		"unqualified totals": func(s *v1.ServiceProcessesSnapshot) { s.Cgroup.Generation = "" },
		"wrong generation":   func(s *v1.ServiceProcessesSnapshot) { s.ManagerGeneration = strings.Repeat("1", 32) + "/:1.3" },
		"silent CPU absence": func(s *v1.ServiceProcessesSnapshot) { s.Processes[1].CpuTimeNs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := proto.CloneOf(out)
			alter(bad)
			if ValidSnapshot(req, bad) {
				t.Fatalf("accepted unqualified membership: %v", bad)
			}
		})
	}
}
