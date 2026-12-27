package host

import (
	"context"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestCPUTopologyCache(t *testing.T) {
	t.Parallel()
	var cache cpuTopologyCache
	reads := 0
	read := func(_ context.Context, ids []uint32) *v1.CPUTopology {
		reads++
		if ids[0] == 91 {
			return nil // Topology unavailable for this layout.
		}
		return &v1.CPUTopology{LogicalCpus: new(uint32(len(ids))), Lanes: []*v1.CPUTopologyLane{{Index: ids[0]}}}
	}
	cut := func(cache *cpuTopologyCache, boot string, complete bool, ids ...uint32) *v1.CPUTopology {
		h := &v1.Host{LogicalCpus: uint32(len(ids)), Cpus: []*v1.CPU{{Index: AggregateCPUIndex}}}
		for _, id := range ids {
			h.Cpus = append(h.Cpus, &v1.CPU{Index: id})
		}
		cache.attach(t.Context(), h, &v1.Metadata{BootId: boot, EnumerationComplete: &complete}, read)
		return h.GetCpuTopology()
	}
	first := cut(&cache, "boot", true, 17, 2)
	for range 8 {
		if cut(&cache, "boot", true, 2, 17) != first || reads != 1 {
			t.Fatalf("unchanged sparse set performed %d discovery reads", reads)
		}
	}
	if cut(&cache, "boot", false, 17) != nil || reads != 1 {
		t.Fatal("incomplete CPU cut replaced previously proven topology")
	}
	if got := cut(
		&cache,
		"boot",
		true,
		17,
		33,
	); got == first || got.GetLanes()[0].GetIndex() != 17 || reads != 2 ||
		first.GetLanes()[0].GetIndex() != 2 {
		t.Fatal("same-count hotplug reused or changed the previous published topology")
	}
	if cut(&cache, "new-boot", true, 17, 33) == nil || reads != 3 {
		t.Fatal("topology was not rediscovered for the new boot")
	}
	unavailable, repeated := cut(&cache, "new-boot", true, 91), cut(&cache, "new-boot", true, 91)
	if unavailable != nil || repeated != nil || reads != 4 {
		t.Fatal("unavailable topology was reread or labeled")
	}
	var reconnected cpuTopologyCache
	if cut(&reconnected, "new-boot", true, 91) != nil || reads != 5 {
		t.Fatal("negative discovery survived reconnection")
	}
}
