//go:build linux

package linuxprocess //nolint:testpackage // Injects procfs lifetime and group changes between native reads.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
)

type serviceMembershipChange struct {
	name   string
	change func(*testing.T, string)
}

func serviceMembershipChanges() []serviceMembershipChange {
	return []serviceMembershipChange{
		{"PID moved", func(t *testing.T, root string) {
			fixtureWrite(t, root, "proc/42/cgroup", "0::/system.slice/unrelated.service\n")
		}},
		{"PID reused", func(t *testing.T, root string) {
			old := filepath.Join(root, "proc/previous-lifetime")
			if err := os.Rename(filepath.Join(root, "proc/42"), old); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(old, "stat")); err != nil {
				t.Fatal(err)
			}
			fixtureProcess(t, root, 42, 421)
			fixtureWrite(t, root, "proc/42/cgroup", "0::/system.slice/unrelated.service\n")
		}},
	}
}

// checkServiceMembershipRejectsChange verifies a stable member, then applies
// change while its cgroup file is read and verifies that no stale row is published.
func checkServiceMembershipRejectsChange(t *testing.T, group string, change func(*testing.T, string)) {
	t.Helper()
	p, root := fixtureProbe(t, 42)
	fixtureWrite(t, root, "proc/42/cgroup", "0::"+group+"\n")
	proc, err := os.OpenRoot(filepath.Join(root, "proc"))
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	identity := facts{host: fixtureHost, boot: fixtureBoot, namespace: fixtureNamespace}
	candidates := map[uint32]serviceCgroupLocation{42: {path: group}}
	var stable v1.ServiceProcessesSnapshot
	members := newScan(t.Context(), p).serviceMembers(proc, identity, serviceCgroupRoot{}, candidates, &stable)
	if len(members) != 1 || stable.GetPartial() || members[0].GetCpuTimeNs() != 1_800_000_000 ||
		members[0].GetResidentBytes() != 20480 || members[0].GetRef().GetStartToken() != 420 {
		t.Fatalf("stable descendant membership: %v, %v", members, stable.GetLimitations())
	}
	changed := false
	p.readFile = func(ctx context.Context, target *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		data, readNativeErr := readNative(ctx, target, name, limit, buffer)
		if readNativeErr == nil && name == "cgroup" && !changed {
			changed = true
			change(t, root)
		}
		return data, readNativeErr
	}
	var partial v1.ServiceProcessesSnapshot
	members = newScan(t.Context(), p).serviceMembers(proc, identity, serviceCgroupRoot{}, candidates, &partial)
	if len(members) != 0 || !partial.GetPartial() {
		t.Fatalf("stale membership published: %v, %v", members, partial.GetLimitations())
	}
	if member, serviceMemberErr := newScan(
		t.Context(),
		p,
	).serviceMember(proc, identity, serviceCgroupRoot{}, 42, candidates[42], candidates); member != nil ||
		!errors.Is(serviceMemberErr, errChanged) {
		t.Fatalf("accepted a PID already outside the enumerated group: %v, %v", member, serviceMemberErr)
	}
}

func TestServiceCgroupProcessRejectsMigrationAndReuse(t *testing.T) {
	t.Parallel()
	const group = "/system.slice/selected.service/worker"
	for _, run := range serviceMembershipChanges() {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			checkServiceMembershipRejectsChange(t, group, run.change)
		})
	}
}

func TestServiceCgroupWalkDoesNotReadSiblingsAndBoundsDescendants(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureWrite(t, root, "other/cgroup.procs", "9999\n")
	fixtureWrite(t, root, "selected/cgroup.procs", "45\n")
	fixtureWrite(t, root, "selected/child/cgroup.procs", "46\n")
	fixtureWrite(t, root, "selected/cgroup.type", "domain\n")
	fixtureWrite(t, root, "selected/child/cgroup.type", "domain\n")
	fixtureWrite(t, root, "selected/unavailable/marker", "not a membership file")
	walk := func() cgroupPIDWalk {
		t.Helper()
		group, err := os.Open(filepath.Join(root, "selected"))
		if err != nil {
			t.Fatal(err)
		}
		defer group.Close()
		out := cgroupPIDWalk{ctx: t.Context(), candidates: make(map[uint32]serviceCgroupLocation)}
		if err = out.walk(group, "/selected", 0); err != nil {
			t.Fatal(err)
		}
		return out
	}
	observed := walk()
	if !observed.incomplete || observed.limited || len(observed.candidates) != 2 ||
		observed.candidates[45].path != "/selected" ||
		observed.candidates[46].path != "/selected/child" {
		t.Fatalf(
			"wrong subtree or unreadable descendant hidden: %v, incomplete=%t",
			observed.candidates,
			observed.incomplete,
		)
	}
	var pids strings.Builder
	for pid := range serviceprocesses.MaxMembers + 5 {
		fmt.Fprintln(&pids, pid+100)
	}
	fixtureWrite(t, root, "selected/child/cgroup.procs", pids.String())
	if bounded := walk(); !bounded.limited || len(bounded.candidates) != serviceprocesses.MaxMembers {
		t.Fatalf(
			"descendant did not share the aggregate row bound: %d, limited=%t",
			len(bounded.candidates),
			bounded.limited,
		)
	}
}

func TestServiceCgroupThreadedDomainVerifiesLeaderBelowPinnedRoot(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42, 43, 44)
	fixtureWrite(t, root, "selected/cgroup.type", "domain threaded\n")
	fixtureWrite(t, root, "selected/cgroup.procs", "42\n43\n44\n")
	fixtureWrite(t, root, "selected/worker/cgroup.type", "threaded\n")
	fixtureLink(t, root, "selected/not-a-child", "../other")
	fixtureWrite(t, root, "other/cgroup.type", "domain\n")
	fixtureWrite(t, root, "proc/42/cgroup", "0::/selected/worker\n")
	fixtureWrite(t, root, "proc/43/cgroup", "0::/selected-other/worker\n")
	fixtureWrite(t, root, "proc/44/cgroup", "0::/selected/not-a-child\n")
	group, err := os.Open(filepath.Join(root, "selected"))
	if err != nil {
		t.Fatal(err)
	}
	defer group.Close()
	proc, err := os.OpenRoot(filepath.Join(root, "proc"))
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	walker := cgroupPIDWalk{ctx: t.Context(), candidates: make(map[uint32]serviceCgroupLocation)}
	if err = walker.walk(group, "/selected", 0); err != nil || walker.incomplete || len(walker.candidates) != 3 {
		t.Fatalf("threaded domain membership reader treated its child's missing cgroup.procs as a gap: %v", err)
	}
	var out v1.ServiceProcessesSnapshot
	identity := facts{host: fixtureHost, boot: fixtureBoot, namespace: fixtureNamespace}
	members := newScan(
		t.Context(),
		p,
	).serviceMembers(proc, identity, serviceCgroupRoot{group, "/selected"}, walker.candidates, &out)
	if len(members) != 1 || members[0].GetRef().GetPid() != 42 || !out.GetPartial() {
		t.Fatalf("threaded leader omitted or out-of-tree candidate accepted: %v", members)
	}
}

func TestServiceCgroupUnreadableRootDoesNotReturnEmptyCoverage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	fixtureWrite(t, root, "selected/cgroup.type", "domain\n")
	fixtureWrite(t, root, "foreign/cgroup.procs", "54321\n")
	fixtureLink(t, root, "selected/cgroup.procs", "../foreign/cgroup.procs")
	group, err := os.Open(filepath.Join(root, "selected"))
	if err != nil {
		t.Fatal(err)
	}
	defer group.Close()
	walker := cgroupPIDWalk{ctx: t.Context(), candidates: make(map[uint32]serviceCgroupLocation)}
	if err = walker.walk(group, "/selected", 0); err == nil || len(walker.candidates) != 0 {
		t.Fatalf("unreadable native root treated as empty or followed an alias: %v, %v", walker.candidates, err)
	}
}

func TestServiceBusPeerPIDNamespaceMustMatch(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	proc, err := os.OpenRoot(filepath.Join(root, "proc"))
	if err != nil {
		t.Fatal(err)
	}
	defer proc.Close()
	fixtureWrite(t, root, "proc/42/status", "NSpid:\t42\t1\n")
	if err = newScan(t.Context(), p).verifyNamespacePID(proc, "42/status", 42); !errors.Is(err, errProcPIDNamespace) {
		t.Fatalf("accepted a system bus peer running in a descendant PID namespace: %v", err)
	}
}
