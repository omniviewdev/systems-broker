package host

import (
	"context"
	"slices"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	maxTopologyLanes     = 4096
	maxPerformanceLevels = 32
)

type cpuTopologySource struct {
	host, boot, namespace, collector string
}

// The stdio broker builds a new probe per connection. Its native metrics gate
// serializes access, including the capability cut that may populate this cache.
// Published topology is immutable; neither cache replacement nor a new cut
// changes an earlier host snapshot.
type cpuTopologyCache struct {
	source       cpuTopologySource
	ids, scratch []uint32
	topology     *v1.CPUTopology
}

func (c *cpuTopologyCache) attach(ctx context.Context, h *v1.Host, m *v1.Metadata,
	read func(context.Context, []uint32) *v1.CPUTopology,
) {
	n := h.GetLogicalCpus()
	if n == 0 || n > maxTopologyLanes || !m.GetEnumerationComplete() || ctx.Err() != nil {
		return
	}
	from := cpuTopologySource{m.GetHostId(), m.GetBootId(), m.GetNamespace(), m.GetSource()}
	ids := slices.Grow(c.scratch[:0], int(n))
	for _, lane := range h.GetCpus() {
		if lane.GetIndex() != AggregateCPUIndex {
			ids = append(ids, lane.GetIndex())
		}
	}
	c.scratch = ids
	if len(ids) != int(n) {
		return
	}
	slices.Sort(ids)
	for i := 1; i < len(ids); i++ {
		if ids[i-1] == ids[i] {
			return
		}
	}
	if c.source != from || !slices.Equal(c.ids, ids) {
		topology := read(ctx, ids)
		if ctx.Err() != nil {
			return
		}
		c.source, c.ids, c.scratch, c.topology = from, ids, c.ids, topology
	}
	h.CpuTopology = c.topology
}
