//go:build integration && (darwin || linux)

package integration

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestNativeSelectedServiceProcesses(t *testing.T) {
	name, path := os.Getenv("BROKER_TEST_SERVICE_PROCESSES_NAME"), os.Getenv("BROKER_TEST_LOCAL_BINARY")
	if name == "" || path == "" {
		t.Skip("set BROKER_TEST_SERVICE_PROCESSES_NAME and BROKER_TEST_LOCAL_BINARY for a native service fixture")
	}
	pids := strings.Split(os.Getenv("BROKER_TEST_SERVICE_PROCESSES_PIDS"), ",")
	want := make([]uint32, 0, len(pids))
	for _, raw := range pids {
		pid, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || pid == 0 {
			t.Fatalf("BROKER_TEST_SERVICE_PROCESSES_PIDS must list the fixture's main PID first, then workers: %q", raw)
		}
		want = append(want, uint32(pid))
	}
	ctx := testContext(t)
	broker, err := client.Local(ctx, path, &client.LocalOptions{AllowServiceProcesses: true, AllowProcessDetail: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	req := &v1.ServiceProcessesRequest{Manager: "systemd", Scope: "system", Name: name}
	source := v1.ServiceProcessSource_SERVICE_PROCESS_SOURCE_SYSTEMD_CGROUP
	if runtime.GOOS == "darwin" {
		req.Manager, req.Scope = "launchd", fmt.Sprintf("user/%d", os.Getuid())
		source = v1.ServiceProcessSource_SERVICE_PROCESS_SOURCE_LAUNCHD_MAIN
	} else {
		unit, lookupErr := broker.Call(ctx, &v1.Request{Probe: "service-units", Operation: v1.Operation_GET, Id: name})
		if lookupErr != nil || len(unit.GetRecords()) != 1 ||
			unit.GetRecords()[0].GetServiceUnit().GetManagerGeneration() == "" {
			t.Fatalf("could not pin selected unit generation: %v, %v", unit, lookupErr)
		}
		req.ManagerGeneration = unit.GetRecords()[0].GetServiceUnit().GetManagerGeneration()
		wrong := proto.CloneOf(req)
		wrong.ManagerGeneration = "0" + req.GetManagerGeneration()[1:]
		if wrong.ManagerGeneration == req.GetManagerGeneration() {
			wrong.ManagerGeneration = "1" + req.GetManagerGeneration()[1:]
		}
		if stale, staleErr := broker.ServiceProcesses(
			ctx,
			wrong,
		); stale != nil ||
			!serviceProcessesErrorCode(staleErr, v1.Code_STALE_IDENTITY) {
			t.Fatalf("stale manager generation disclosed membership: %v, %v", stale, staleErr)
		}
	}
	withoutGrant, err := client.Local(ctx, path, &client.LocalOptions{AllowProcessDetail: true})
	if err != nil {
		t.Fatal(err)
	}
	_, denied := withoutGrant.ServiceProcesses(ctx, req)
	_ = withoutGrant.Close()
	if !serviceProcessesErrorCode(denied, v1.Code_POLICY_DENIED) {
		t.Fatalf("process detail grant authorized service membership: %v", denied)
	}
	out, err := broker.ServiceProcesses(ctx, req)
	if err != nil || out.GetSource() != source || out.GetPartial() || out.GetSampledMonotonicNs() == 0 {
		t.Fatalf("invalid native membership result: %v, %v", out, err)
	}
	if len(out.GetProcesses()) != len(want) || (runtime.GOOS == "darwin") != (out.GetCgroup() == nil) {
		t.Fatalf("wrong membership extent: %v", out)
	}
	if group := out.GetCgroup(); group != nil {
		if group.CpuTimeNs == nil || group.MemoryCurrentBytes == nil || group.GetMemoryCurrentBytes() == 0 {
			t.Fatalf("cgroup counters unavailable: %v", group)
		}
		t.Logf(
			"group=%s cpu_ns=%d charged_bytes=%d",
			group.GetGeneration(),
			group.GetCpuTimeNs(),
			group.GetMemoryCurrentBytes(),
		)
	}
	for _, member := range out.GetProcesses() {
		ref := member.GetRef()
		if !slices.Contains(want, ref.GetPid()) || member.CpuTimeNs == nil || member.ResidentBytes == nil ||
			member.GetResidentBytes() == 0 {
			t.Fatalf("unrelated lifetime or absent counters: %v", member)
		}
		if ref.GetPid() != want[0] && member.GetParent().GetPid() != want[0] {
			t.Fatalf("worker has no verified selected parent: %v", member)
		}
		// The ordinary process stream must mint the very same row and lifetime.
		cut, listErr := broker.Call(
			ctx,
			&v1.Request{Probe: "processes", Operation: v1.Operation_LIST, Filter: &v1.Filter{Pid: ref.GetPid()}},
		)
		if listErr != nil || len(cut.GetRecords()) != 1 || cut.GetRecords()[0].GetId() != member.GetRowId() ||
			!proto.Equal(cut.GetRecords()[0].GetProcess().GetRef(), ref) {
			t.Fatalf("inspector did not recognize member %s: %v, %v", member.GetRowId(), cut, listErr)
		}
		detail, detailErr := broker.ProcessDetail(ctx, ref)
		if detailErr != nil || !proto.Equal(detail.GetProcessDetail().GetRef(), ref) {
			t.Fatalf("member could not open selected process inspection: %v, %v", detail, detailErr)
		}
		t.Logf("pid=%d birth=%d ppid=%d name=%q cpu_ns=%d resident_bytes=%d", ref.GetPid(), ref.GetStartToken(),
			member.GetParent().GetPid(), member.GetName(), member.GetCpuTimeNs(), member.GetResidentBytes())
	}
	if decoy := os.Getenv("BROKER_TEST_SERVICE_PROCESSES_DECOY"); decoy != "" {
		other, otherErr := broker.ServiceProcesses(
			ctx,
			&v1.ServiceProcessesRequest{Manager: req.GetManager(), Scope: req.GetScope(), Name: decoy,
				ManagerGeneration: req.GetManagerGeneration()},
		)
		if otherErr != nil || len(other.GetProcesses()) != 1 ||
			slices.Contains(want, other.GetProcesses()[0].GetRef().GetPid()) ||
			other.GetCgroup().GetGeneration() == out.GetCgroup().GetGeneration() {
			t.Fatalf("adjacent service was not kept separate: %v, %v", other, otherErr)
		}
		t.Logf("decoy group=%s pid=%d", other.GetCgroup().GetGeneration(), other.GetProcesses()[0].GetRef().GetPid())
	}
	t.Logf(
		"source=%s sampled_monotonic_ns=%d manager_generation=%q",
		out.GetSource(),
		out.GetSampledMonotonicNs(),
		out.GetManagerGeneration(),
	)
}

func serviceProcessesErrorCode(err error, code v1.Code) bool {
	status, ok := errors.AsType[*client.Error](err)
	return ok && status.Code == code
}
