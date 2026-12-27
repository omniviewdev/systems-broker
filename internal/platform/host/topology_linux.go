package host

import (
	"context"
	"math"
	"path/filepath"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func readCPUTopology(ctx context.Context, ids []uint32) *v1.CPUTopology {
	return linuxCPUTopology(ctx, "/sys/devices/system/cpu", ids)
}

// walkCPUList handles the kernel's sorted, inclusive ranges without expanding
// untrusted ranges into an allocation. The visit callback can stop early.
func walkCPUList(raw string, visit func(first, last uint32) bool) bool {
	var previous uint64
	for raw != "" {
		item, rest, more := strings.Cut(raw, ",")
		lo, hi, rangeItem := strings.Cut(item, "-")
		first, err := strconv.ParseUint(lo, 10, 32)
		if err != nil || first < previous || first == AggregateCPUIndex {
			return false
		}
		last := first
		if rangeItem {
			last, err = strconv.ParseUint(hi, 10, 32)
			if err != nil || last < first || last == AggregateCPUIndex {
				return false
			}
		}
		if !visit(uint32(first), uint32(last)) {
			return false
		}
		if !more {
			return true
		}
		previous, raw = last+1, rest
	}
	return false
}

func onlineMatches(raw string, ids []uint32) bool {
	return walkCPUList(raw, func(first, last uint32) bool {
		count := uint64(last) - uint64(first) + 1
		if count > uint64(len(ids)) {
			return false
		}
		// count <= len(ids) was checked above, so every index below is in range.
		for i := range count {
			if uint64(ids[i]) != uint64(first)+i {
				return false
			}
		}
		ids = ids[count:]
		return true
	}) && len(ids) == 0
}

func linuxCPUTopology(ctx context.Context, root string, ids []uint32) *v1.CPUTopology {
	online := filepath.Join(root, "online")
	before, err := readSmall(online)
	if err != nil || !onlineMatches(before, ids) {
		return nil
	}
	logical := len(ids)
	if logical > math.MaxInt32 {
		return nil
	}
	t := &v1.CPUTopology{LogicalCpus: new(uint32(logical)), Lanes: make([]*v1.CPUTopologyLane, 0, len(ids))}
	cores := make(map[string]struct{}, len(ids))
	maskComplete := true
	for _, index := range ids {
		if ctx.Err() != nil {
			return nil
		}
		dir := filepath.Join(root, "cpu"+strconv.FormatUint(uint64(index), 10), "topology")
		readID := func(name string) *int32 {
			raw, readSmallErr := readSmall(filepath.Join(dir, name))
			if readSmallErr != nil {
				return nil
			}
			id, readSmallErr := strconv.ParseInt(raw, 10, 32)
			if readSmallErr != nil || id < 0 {
				return nil
			}
			return new(int32(id))
		}
		lane := &v1.CPUTopologyLane{
			Index: index, PackageId: readID("physical_package_id"), DieId: readID("die_id"),
			ClusterId: readID("cluster_id"), CoreId: readID("core_id"),
		}
		if lane.PackageId != nil || lane.DieId != nil || lane.ClusterId != nil || lane.CoreId != nil {
			t.Lanes = append(t.Lanes, lane)
		}
		mask, readSmallErr := readSmall(filepath.Join(dir, "core_cpus_list"))
		if readSmallErr != nil {
			mask, readSmallErr = readSmall(filepath.Join(dir, "thread_siblings_list"))
		}
		contains := false
		if readSmallErr != nil || !walkCPUList(mask, func(first, last uint32) bool {
			contains = contains || first <= index && index <= last
			return true
		}) || !contains {
			maskComplete = false
		} else {
			cores[mask] = struct{}{}
		}
	}
	// If the online set changed during the scan, no lane mapping is proven.
	if after, readSmallErr := readSmall(online); readSmallErr != nil || before != after {
		return nil
	}
	if maskComplete {
		t.PhysicalCores = new(
			uint32(min(len(cores), logical)),
		) // Every core owns a lane, so the count is at most logical.
	}
	return t
}
