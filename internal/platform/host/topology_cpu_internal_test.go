//go:build linux

package host

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxCPUTopologySparseSMT(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(path, contents string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("online", "0,17,91")
	for _, cpu := range []string{"cpu0", "cpu17", "cpu91"} {
		base := cpu + "/topology/"
		write(base+"physical_package_id", "0")
		write(base+"die_id", "-1")
		write(base+"core_id", "0") // Not a unique physical ID across clusters.
		if cpu == "cpu91" {
			write(base+"cluster_id", "9")
			write(base+"core_cpus_list", "91")
		} else {
			write(base+"cluster_id", "0")
			write(base+"thread_siblings_list", "0,17")
		}
	}
	ids := []uint32{0, 17, 91}
	got := linuxCPUTopology(t.Context(), root, ids)
	lane := got.GetLanes()[2]
	if got.GetLogicalCpus() != 3 || got.GetPhysicalCores() != 2 || lane.GetIndex() != 91 || lane.GetClusterId() != 9 ||
		lane.PackageId == nil || lane.GetPackageId() != 0 || lane.DieId != nil {
		t.Fatalf("sparse SMT layout or unavailable die misread: %v", got)
	}
	write("cpu91/topology/core_cpus_list", "0,17")
	if innerGot := linuxCPUTopology(t.Context(), root, ids); innerGot == nil || innerGot.PhysicalCores != nil {
		t.Fatalf("inconsistent sibling mask fabricated a physical count: %v", innerGot)
	}
	write("online", "0,33,91")
	if innerGot := linuxCPUTopology(t.Context(), root, ids); innerGot != nil {
		t.Fatalf("lane map published across a same-count hotplug: %v", innerGot)
	}
}
