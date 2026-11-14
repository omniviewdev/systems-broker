//go:build darwin

package host

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/shirou/gopsutil/v4/cpu"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	machProcessorCPULoadInfo = 2
	machHostCPULoadInfo      = 3
	machHostVMInfo           = 2
	machHostVMInfoCount      = 15
	machCPUStateCount        = 4
)

// These fields preserve host_cpu_load_info_data_t and vm_statistics_data_t.
// Mach counts both buffers in natural_t (32-bit) elements, not bytes.
type machCPULoad struct {
	ticks [machCPUStateCount]uint32
}

type machVMStatistics struct {
	free     uint32
	_        uint32 // Active pages occupy this native ABI slot but are not part of this metric.
	inactive uint32
	_        uint32                          // Wired pages occupy this native ABI slot.
	_        [machHostVMInfoCount - 4]uint32 // Preserve unconsumed native counters.
}

type machAPI struct {
	handle         uintptr
	host, task     uint32
	hostSelf       func() uint32
	taskSelf       func() uint32
	statistics     func(uint32, int32, *uint32, *uint32) int32
	processors     func(uint32, int32, *uint32, **machCPULoad, *uint32) int32
	pageSize       func(uint32, *uint64) int32
	deallocate     func(uint32, unsafe.Pointer, uintptr) int32
	deallocatePort func(uint32, uint32) int32
}

func openMach() (*machAPI, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	m := &machAPI{handle: handle}
	for _, binding := range []struct {
		name   string
		target any
	}{
		{"mach_host_self", &m.hostSelf},
		{"mach_task_self", &m.taskSelf},
		{"host_statistics", &m.statistics},
		{"host_processor_info", &m.processors},
		{"host_page_size", &m.pageSize},
		{"vm_deallocate", &m.deallocate},
		{"mach_port_deallocate", &m.deallocatePort},
	} {
		if bindErr := bindNative(handle, binding.name, binding.target); bindErr != nil {
			return nil, errors.Join(bindErr, m.close())
		}
	}
	m.host, m.task = m.hostSelf(), m.taskSelf()
	if m.host == 0 || m.task == 0 {
		return nil, errors.Join(errors.New("native Mach host or task port unavailable"), m.close())
	}
	return m, nil
}

func (m *machAPI) close() error {
	var portErr error
	if m.host != 0 && m.task != 0 {
		if status := m.deallocatePort(m.task, m.host); status != 0 {
			portErr = fmt.Errorf("mach host port release status %d", status)
		}
	}
	return errors.Join(portErr, purego.Dlclose(m.handle))
}

func (m *machAPI) closeInto(metadata *v1.Metadata) {
	if err := m.close(); err != nil {
		limitation(metadata, "native Mach resources close failed: "+err.Error())
	}
}

func nativeCPUTimes(ctx context.Context, perCPU bool, metadata *v1.Metadata) ([]cpu.TimesStat, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m, err := openMach()
	if err != nil {
		return nil, err
	}
	defer m.closeInto(metadata)
	if perCPU {
		return m.cpuTimes(ctx, metadata)
	}
	var load machCPULoad
	count := uint32(machCPUStateCount)
	if status := m.statistics(m.host, machHostCPULoadInfo, &load.ticks[0], &count); status != 0 {
		return nil, fmt.Errorf("mach aggregate CPU status %d", status)
	}
	if count < machCPUStateCount {
		return nil, errors.New("truncated Mach aggregate CPU counters")
	}
	return []cpu.TimesStat{machCPUTimes("cpu-total", &load)}, nil
}

func (m *machAPI) cpuTimes(ctx context.Context, metadata *v1.Metadata) ([]cpu.TimesStat, error) {
	var processors, count uint32
	var loads *machCPULoad
	if status := m.processors(m.host, machProcessorCPULoadInfo, &processors, &loads, &count); status != 0 {
		return nil, fmt.Errorf("mach per-CPU status %d", status)
	}
	if loads == nil {
		return nil, errors.New("mach CPU counters unavailable")
	}
	defer m.freeCPULoads(loads, count, metadata)
	if processors == 0 || uint64(count) < uint64(processors)*machCPUStateCount {
		return nil, errors.New("truncated Mach per-CPU counters")
	}
	visible := min(processors, uint32(maxRecords-1))
	if visible != processors {
		limitation(metadata, "CPU scan reached 65536-entry cap")
	}
	// Mach owns this array until vm_deallocate; the validated element count
	// bounds every read, and all values are copied before releasing it.
	native := unsafe.Slice(loads, visible)
	result := make([]cpu.TimesStat, visible)
	for at := range result {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		result[at] = machCPUTimes("cpu"+strconv.Itoa(at), &native[at])
	}
	return result, nil
}

func (m *machAPI) freeCPULoads(loads *machCPULoad, count uint32, metadata *v1.Metadata) {
	// host_processor_info's count is the number of natural_t values in the
	// allocation, including all four counters for every logical processor.
	bytes := uintptr(count) * unsafe.Sizeof(uint32(0))
	if status := m.deallocate(m.task, unsafe.Pointer(loads), bytes); status != 0 {
		limitation(metadata, fmt.Sprintf("Mach CPU buffer release status %d", status))
	}
}

func machCPUTimes(name string, load *machCPULoad) cpu.TimesStat {
	return cpu.TimesStat{
		CPU:    name,
		User:   float64(load.ticks[0]) / cpu.ClocksPerSec,
		System: float64(load.ticks[1]) / cpu.ClocksPerSec,
		Idle:   float64(load.ticks[2]) / cpu.ClocksPerSec,
		Nice:   float64(load.ticks[3]) / cpu.ClocksPerSec,
	}
}

func nativePhysicalMemory(ctx context.Context, metadata *v1.Metadata) (uint64, uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, err
	}
	m, err := openMach()
	if err != nil {
		return 0, 0, err
	}
	defer m.closeInto(metadata)
	var statistics machVMStatistics
	count := uint32(machHostVMInfoCount)
	if status := m.statistics(m.host, machHostVMInfo, &statistics.free, &count); status != 0 {
		return 0, 0, fmt.Errorf("mach memory status %d", status)
	}
	if count < machHostVMInfoCount {
		return 0, 0, errors.New("truncated Mach memory counters")
	}
	var pageSize uint64
	if status := m.pageSize(m.host, &pageSize); status != 0 || pageSize == 0 {
		return 0, 0, fmt.Errorf("mach page size status %d", status)
	}
	total, totalErr := unix.SysctlUint64("hw.memsize")
	if totalErr != nil {
		return 0, 0, totalErr
	}
	available, valid := multiply(uint64(statistics.free)+uint64(statistics.inactive), pageSize)
	if !valid || available > total {
		return 0, 0, errors.New("invalid or overflowing Mach available memory")
	}
	return total, available, nil
}
