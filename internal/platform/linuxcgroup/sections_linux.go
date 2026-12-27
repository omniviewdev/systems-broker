//go:build linux

package linuxcgroup

import (
	"bytes"
	"cmp"
	"errors"
	"slices"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
)

const statusOK = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK

// Per-group cgroup.pressure states.
const (
	pressureUnread int8 = iota
	pressureEnabled
	pressureHidden
	pressureSwitchAbsent
)

func (f fieldSet) anyMemory() bool { return f.memory || f.memoryStat || f.memoryEvents || f.swap }

// optional returns a counter as an optional field value.
func (g *group) optional(counter Counter) *uint64 {
	if !counter.Present {
		return nil
	}
	return g.u64(counter.Value)
}

func (g *group) cpu() *v1.ResourceGroupCPU {
	out := &v1.ResourceGroupCPU{}
	raw, err := g.read("cpu.stat")
	var stat CPUStat
	if err == nil {
		stat, err = ParseCPUStat(raw)
		if err == nil && (!stat.UsageUsec.Present || !stat.UserUsec.Present || !stat.SystemUsec.Present) {
			err = ErrMalformed
		}
	}
	out.StatStatus = g.status(err, 0)
	if out.GetStatStatus() == statusOK {
		out.UsageUsec, out.UserUsec, out.SystemUsec = g.optional(stat.UsageUsec), g.optional(stat.UserUsec),
			g.optional(stat.SystemUsec)
	}
	throttling := [...]bool{stat.Periods.Present, stat.Throttled.Present, stat.ThrottledUsec.Present}
	switch {
	case out.GetStatStatus() != statusOK:
		out.ThrottlingStatus = out.GetStatStatus()
	case throttling == [3]bool{true, true, true}:
		out.ThrottlingStatus = statusOK
		out.NrPeriods, out.NrThrottled, out.ThrottledUsec = g.optional(stat.Periods), g.optional(stat.Throttled),
			g.optional(stat.ThrottledUsec)
		if stat.Bursts.Present && stat.BurstUsec.Present {
			out.NrBursts, out.BurstUsec = g.optional(stat.Bursts), g.optional(stat.BurstUsec)
		}
	case throttling != [3]bool{}:
		out.ThrottlingStatus = g.status(ErrMalformed, 0)
	default:
		// The kernel prints these keys only while the cpu controller is enabled.
		out.ThrottlingStatus = g.absence(controllerCPU)
	}
	out.Max = &v1.ResourceGroupLimit{}
	raw, err = g.read("cpu.max")
	if err == nil {
		var quota, period uint64
		quota, out.Max.Unlimited, period, err = ParseCPUMax(trimValue(raw))
		if err == nil {
			out.PeriodUsec = g.u64(period)
			if !out.GetMax().GetUnlimited() {
				out.Max.Value = g.u64(quota)
			}
		}
	}
	out.Max.Status = g.status(err, controllerCPU)
	return out
}

func (g *group) memory(fields fieldSet) *v1.ResourceGroupMemory {
	out := &v1.ResourceGroupMemory{}
	if fields.memory {
		out.CurrentStatus, out.CurrentBytes = g.value("memory.current", controllerMemory)
		out.PeakStatus, out.PeakBytes = g.value("memory.peak", controllerMemory)
		out.Min = g.limit("memory.min", controllerMemory)
		out.Low = g.limit("memory.low", controllerMemory)
		out.High = g.limit("memory.high", controllerMemory)
		out.Max = g.limit("memory.max", controllerMemory)
	}
	if fields.memoryStat {
		out.StatStatus, out.Stat = g.memoryStat()
	}
	if fields.memoryEvents {
		out.EventsStatus, out.Events = g.memoryEvents()
	}
	if fields.swap {
		out.SwapCurrentStatus, out.SwapCurrentBytes = g.value("memory.swap.current", controllerMemory)
		out.SwapPeakStatus, out.SwapPeakBytes = g.value("memory.swap.peak", controllerMemory)
		out.SwapMax = g.limit("memory.swap.max", controllerMemory)
	}
	return out
}

func (g *group) memoryStat() (v1.ResourceGroupFieldStatus, *v1.ResourceGroupMemoryStat) {
	raw, err := g.read("memory.stat")
	var stat memoryStat
	if err == nil {
		err = parseKeyed(raw, &stat)
		// anon and file are printed by every cgroup v2 memory.stat.
		if err == nil && (!stat.anon.Present || !stat.file.Present) {
			err = ErrMalformed
		}
	}
	status := g.status(err, controllerMemory)
	if err != nil {
		return status, nil
	}
	return status, &v1.ResourceGroupMemoryStat{
		AnonBytes:        g.optional(stat.anon),
		FileBytes:        g.optional(stat.file),
		KernelBytes:      g.optional(stat.kernel),
		KernelStackBytes: g.optional(stat.kernelStack),
		PagetablesBytes:  g.optional(stat.pagetables),
		SockBytes: g.optional(
			stat.sock,
		),
		ShmemBytes:             g.optional(stat.shmem),
		FileMappedBytes:        g.optional(stat.fileMapped),
		FileDirtyBytes:         g.optional(stat.fileDirty),
		FileWritebackBytes:     g.optional(stat.fileWriteback),
		SwapcachedBytes:        g.optional(stat.swapcached),
		SlabReclaimableBytes:   g.optional(stat.slabReclaimable),
		SlabUnreclaimableBytes: g.optional(stat.slabUnreclaimable),
		Pgfault:                g.optional(stat.pgfault),
		Pgmajfault:             g.optional(stat.pgmajfault),
		WorkingsetRefaultAnon:  g.optional(stat.workingsetRefaultAnon),
		WorkingsetRefaultFile:  g.optional(stat.workingsetRefaultFile),
	}
}

func (g *group) memoryEvents() (v1.ResourceGroupFieldStatus, *v1.ResourceGroupMemoryEvents) {
	raw, err := g.read("memory.events")
	var events MemoryEvents
	if err == nil {
		events, err = ParseMemoryEvents(raw)
		// Every cgroup v2 kernel prints these keys; oom_group_kill is newer.
		required := [...]Counter{events.Low, events.High, events.Max, events.OOM, events.OOMKill}
		if err == nil && slices.ContainsFunc(required[:], func(c Counter) bool { return !c.Present }) {
			err = ErrMalformed
		}
	}
	status := g.status(err, controllerMemory)
	if err != nil {
		return status, nil
	}
	return status, &v1.ResourceGroupMemoryEvents{
		Low: g.optional(events.Low), High: g.optional(events.High), Max: g.optional(events.Max),
		Oom: g.optional(events.OOM), OomKill: g.optional(events.OOMKill), OomGroupKill: g.optional(events.OOMGroupKill),
	}
}

func (g *group) pids() *v1.ResourceGroupPids {
	out := &v1.ResourceGroupPids{}
	out.CurrentStatus, out.Current = g.value("pids.current", controllerPids)
	out.PeakStatus, out.Peak = g.value("pids.peak", controllerPids)
	out.Max = g.limit("pids.max", controllerPids)
	raw, err := g.read("pids.events")
	var events pidsEvents
	if err == nil {
		err = parseKeyed(raw, &events)
		if err == nil && !events.max.Present {
			err = ErrMalformed
		}
	}
	out.EventsStatus = g.status(err, controllerPids)
	if err == nil {
		out.EventsMax = g.optional(events.max)
	}
	return out
}

func (g *group) io() *v1.ResourceGroupIO {
	out := &v1.ResourceGroupIO{}
	raw, err := g.read("io.stat")
	var devices []ioDevice
	if err == nil {
		devices, err = parseIOStat(raw, g.c.io[:0])
		g.c.io = devices[:0]
		if errors.Is(err, errIOLimit) {
			err = errBudget
		}
	}
	out.Status = g.status(err, controllerIO)
	if err != nil {
		return out
	}
	slices.SortFunc(devices, func(a, b ioDevice) int {
		return cmp.Or(cmp.Compare(a.major, b.major), cmp.Compare(a.minor, b.minor))
	})
	out.Devices = make([]*v1.ResourceGroupIODevice, len(devices))
	for i := range devices {
		d := &devices[i]
		out.Devices[i] = &v1.ResourceGroupIODevice{
			Major: d.major, Minor: d.minor,
			ReadBytes: g.optional(d.rbytes), WriteBytes: g.optional(d.wbytes), ReadIos: g.optional(d.rios),
			WriteIos: g.optional(d.wios), DiscardBytes: g.optional(d.dbytes), DiscardIos: g.optional(d.dios),
		}
	}
	return out
}

func (g *group) pressureStats(readCPUFull bool) *v1.ResourceGroupPressure {
	out := &v1.ResourceGroupPressure{}
	out.CpuStatus, out.Cpu = g.pressureFile("cpu.pressure", readCPUFull)
	out.MemoryStatus, out.Memory = g.pressureFile("memory.pressure", true)
	out.IoStatus, out.Io = g.pressureFile("io.pressure", true)
	return out
}

func (g *group) pressureFile(name string, readFull bool) (v1.ResourceGroupFieldStatus, *v1.Pressure) {
	raw, err := g.read(name)
	var value *v1.Pressure
	if err == nil {
		value = procfs.ParsePressure(string(raw), readFull)
		if value.GetSome() == nil {
			value, err = nil, ErrMalformed
		}
	}
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PRESSURE_DISABLED, nil
	case errors.Is(err, unix.ENOENT):
		g.absent = true
		if g.pressureDisabled() {
			return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PRESSURE_DISABLED, nil
		}
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MISSING, nil
	default:
		return g.status(err, 0), value
	}
}

// pressureDisabled reports whether pressure files are hidden by cgroup.pressure
// (Linux 6.5 and later) or the kernel exposes no PSI at all.
func (g *group) pressureDisabled() bool {
	if g.pressure == pressureUnread {
		raw, err := g.read("cgroup.pressure")
		switch {
		case err == nil && bytes.Equal(bytes.TrimSpace(raw), []byte("0")):
			g.pressure = pressureHidden
		case err == nil:
			g.pressure = pressureEnabled
		default:
			g.pressure = pressureSwitchAbsent
		}
	}
	return g.pressure == pressureHidden || g.pressure == pressureSwitchAbsent && !g.c.kernelPressure()
}

// kernelPressure reports whether /proc/pressure exists. Without it the kernel was
// booted with psi=0 or built without PSI, and no group exposes pressure files.
func (c *collector) kernelPressure() bool {
	if c.hostPressure == 0 {
		var stat unix.Stat_t
		c.hostPressure = -1
		if unix.Fstatat(c.session.root, "proc/pressure/cpu", &stat, 0) == nil {
			c.hostPressure = 1
		}
	}
	return c.hostPressure == 1
}
