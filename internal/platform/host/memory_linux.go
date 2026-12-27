//go:build linux

package host

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const bytesPerKiB = 1024 // /proc/meminfo reports kibibytes.

// Value slots of the /proc/meminfo lines this collector reads.
const (
	memoryTotal = iota
	memoryAvailable
	swapTotal
	swapFree
	memoryFree
	memoryBuffers
	memoryCached
	memorySwapCached
	memoryDirty
	memoryWriteback
	memoryAnon
	memoryMapped
	memoryShmem
	memorySlabReclaimable
	memorySlabUnreclaimable
	memoryKernelStack
	memoryPageTables
	memoryUnevictable
	memoryCommitLimit
	memoryCommitted
	memoryAnonHuge
	memoryHugeTotal
	memoryHugeFree
	memoryHugeReserved
	memoryHugeSurplus
	memoryHugeSize
	memoryHugeTLB
	memorySlotCount
)

// Value slots of the /proc/vmstat counters this collector reads.
const (
	vmSwapIn = iota
	vmSwapOut
	vmOOMKill
	vmMajorFault
	vmScanKswapd
	vmScanDirect
	vmStealKswapd
	vmStealDirect
	vmRefaultAnon
	vmRefaultFile
	vmAllocStall
	vmSlotCount
)

const maxMeminfoBytes = 64 << 10

// counterTable holds the values of one native counter file by slot. A slot is valid
// only when its line was seen exactly once and parsed.
type counterTable[T ~uint16 | ~uint32] struct {
	values      [memorySlotCount]uint64
	seen, valid T
}

func (t *counterTable[T]) set(slot int, value uint64, ok bool) {
	bit := T(1) << slot
	if t.seen&bit != 0 {
		t.valid &^= bit // A repeated line is ambiguous.
		return
	}
	t.seen |= bit
	if ok {
		t.values[slot], t.valid = value, t.valid|bit
	}
}

func (t *counterTable[T]) has(slot int) bool { return t.valid&(T(1)<<slot) != 0 }

func (t *counterTable[T]) get(slot int) *uint64 {
	if !t.has(slot) {
		return nil
	}
	return new(t.values[slot])
}

func collectMemory(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	collectHostPressure(h)
	collectVmstat(ctx, h)
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		limitation(m, "native physical memory counters unavailable")
		limitation(m, "swap counters unavailable")
		return
	}
	defer closeNativeFile(f, m)
	r := &io.LimitedReader{R: f, N: maxMeminfoBytes + 1}
	s := bufio.NewScanner(r)
	table := scanMeminfo(ctx, s)
	if s.Err() != nil || r.N <= 0 || ctx.Err() != nil {
		limitation(m, "native memory scan incomplete")
		limitation(m, "swap counters unavailable")
		return
	}
	values := &table.values
	if table.has(memoryTotal) && table.has(memoryAvailable) &&
		values[memoryTotal] > 0 && values[memoryAvailable] <= values[memoryTotal] {
		h.MemoryTotalBytes, h.MemoryAvailableBytes = values[memoryTotal], values[memoryAvailable]
	} else {
		limitation(m, "native physical memory counters unavailable or invalid")
	}
	if table.has(swapTotal) && table.has(swapFree) && values[swapFree] <= values[swapTotal] {
		h.SwapTotalBytes, h.SwapFreeBytes = values[swapTotal], values[swapFree]
	} else {
		limitation(m, "swap counters unavailable")
	}
	h.MemoryDetail = memoryDetail(&table)
}

// collectHostPressure reads host-wide PSI; CPU pressure is read with the platform
// metrics. A kernel without PSI, or booted with psi=0, leaves the fields absent.
// The irq file exists from Linux 5.18 with CONFIG_IRQ_TIME_ACCOUNTING.
func collectHostPressure(h *v1.Host) {
	h.MemoryPressure = readPressure("/proc/pressure/memory", true)
	h.IoPressure = readPressure("/proc/pressure/io", true)
	h.IrqPressure = readPressure("/proc/pressure/irq", true)
	if some := h.GetMemoryPressure().GetSome(); some != nil {
		h.MemorySomeStallUs = new(some.GetTotalUs())
	}
	if full := h.GetMemoryPressure().GetFull(); full != nil {
		h.MemoryFullStallUs = new(full.GetTotalUs())
	}
}

func memoryDetail(table *counterTable[uint32]) *v1.HostMemoryDetail {
	if table.valid&^(1<<memoryTotal|1<<memoryAvailable|1<<swapTotal|1<<swapFree) == 0 {
		return nil
	}
	return &v1.HostMemoryDetail{
		FreeBytes:              table.get(memoryFree),
		BuffersBytes:           table.get(memoryBuffers),
		CachedBytes:            table.get(memoryCached),
		SwapCachedBytes:        table.get(memorySwapCached),
		DirtyBytes:             table.get(memoryDirty),
		WritebackBytes:         table.get(memoryWriteback),
		AnonBytes:              table.get(memoryAnon),
		MappedBytes:            table.get(memoryMapped),
		ShmemBytes:             table.get(memoryShmem),
		SlabReclaimableBytes:   table.get(memorySlabReclaimable),
		SlabUnreclaimableBytes: table.get(memorySlabUnreclaimable),
		KernelStackBytes:       table.get(memoryKernelStack),
		PageTablesBytes:        table.get(memoryPageTables),
		UnevictableBytes:       table.get(memoryUnevictable),
		CommitLimitBytes:       table.get(memoryCommitLimit),
		CommittedAsBytes:       table.get(memoryCommitted),
		AnonHugePagesBytes:     table.get(memoryAnonHuge),
		HugePagesTotal:         table.get(memoryHugeTotal),
		HugePagesFree:          table.get(memoryHugeFree),
		HugePagesReserved:      table.get(memoryHugeReserved),
		HugePagesSurplus:       table.get(memoryHugeSurplus),
		HugePageSizeBytes:      table.get(memoryHugeSize),
		HugeTlbBytes:           table.get(memoryHugeTLB),
	}
}

// meminfoNames lists the /proc/meminfo keys in slot order.
func meminfoNames() [memorySlotCount]string {
	return [...]string{
		"MemTotal", "MemAvailable", "SwapTotal", "SwapFree", "MemFree", "Buffers", "Cached", "SwapCached",
		"Dirty", "Writeback", "AnonPages", "Mapped", "Shmem", "SReclaimable", "SUnreclaim", "KernelStack",
		"PageTables", "Unevictable", "CommitLimit", "Committed_AS", "AnonHugePages", "HugePages_Total",
		"HugePages_Free", "HugePages_Rsvd", "HugePages_Surp", "Hugepagesize", "Hugetlb",
	}
}

// meminfoSlot maps a /proc/meminfo key to its slot. count is true for the huge page
// pool lines, which hold a page count rather than kibibytes.
func meminfoSlot(key string) (int, bool, bool) {
	names := meminfoNames()
	for slot, name := range names {
		if name == key {
			return slot, strings.HasPrefix(key, "HugePages_"), true
		}
	}
	return 0, false, false
}

func scanMeminfo(ctx context.Context, s *bufio.Scanner) counterTable[uint32] {
	var table counterTable[uint32]
	for s.Scan() && ctx.Err() == nil {
		key, raw, _ := strings.Cut(s.Text(), ":")
		slot, count, ok := meminfoSlot(key)
		if !ok {
			continue
		}
		fields := strings.Fields(raw)
		var value uint64
		var valid bool
		switch {
		case count && len(fields) == 1:
			var err error
			value, err = strconv.ParseUint(fields[0], 10, 64)
			valid = err == nil
		case !count && len(fields) == 2 && fields[1] == "kB":
			kb, err := strconv.ParseUint(fields[0], 10, 64)
			value, valid = multiply(kb, bytesPerKiB)
			valid = valid && err == nil
		}
		table.set(slot, value, valid)
	}
	return table
}

func vmstatSlot(key []byte) (int, bool) {
	switch string(key) {
	case "pswpin":
		return vmSwapIn, true
	case "pswpout":
		return vmSwapOut, true
	case "oom_kill":
		return vmOOMKill, true
	case "pgmajfault":
		return vmMajorFault, true
	case "pgscan_kswapd":
		return vmScanKswapd, true
	case "pgscan_direct":
		return vmScanDirect, true
	case "pgsteal_kswapd":
		return vmStealKswapd, true
	case "pgsteal_direct":
		return vmStealDirect, true
	case "workingset_refault_anon":
		return vmRefaultAnon, true
	case "workingset_refault_file":
		return vmRefaultFile, true
	default:
		return 0, false
	}
}

func collectVmstat(ctx context.Context, h *v1.Host) {
	if ctx.Err() != nil {
		return
	}
	f, err := os.Open("/proc/vmstat")
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	r := &io.LimitedReader{R: f, N: maxMeminfoBytes + 1}
	s := bufio.NewScanner(r)
	table := scanVmstat(ctx, s)
	if s.Err() != nil || r.N <= 0 || ctx.Err() != nil {
		return
	}
	if pageSize := os.Getpagesize(); pageSize > 0 {
		applyVmstat(h, &table, uint64(pageSize))
	}
}

// scanVmstat reads the selected counters. The allocstall counters of every zone
// (allocstall_dma32, allocstall_normal, ...) are summed; older kernels print one.
func scanVmstat(ctx context.Context, s *bufio.Scanner) counterTable[uint16] {
	var table counterTable[uint16]
	var stalls uint64
	stallsValid, stallsSeen := true, false
	for s.Scan() && ctx.Err() == nil {
		key, rest, _ := bytes.Cut(s.Bytes(), []byte(" "))
		value, err := strconv.ParseUint(string(bytes.TrimSpace(rest)), 10, 64)
		if string(key) == "allocstall" || bytes.HasPrefix(key, []byte("allocstall_")) {
			stallsSeen = true
			sum := stalls + value
			stallsValid = stallsValid && err == nil && sum >= stalls
			stalls = sum
			continue
		}
		if slot, ok := vmstatSlot(key); ok {
			table.set(slot, value, err == nil)
		}
	}
	if stallsSeen {
		table.set(vmAllocStall, stalls, stallsValid)
	}
	return table
}

func applyVmstat(h *v1.Host, table *counterTable[uint16], pageSize uint64) {
	toBytes := func(slot int) *uint64 {
		if !table.has(slot) {
			return nil
		}
		size, ok := multiply(table.values[slot], pageSize)
		if !ok {
			return nil
		}
		return &size
	}
	h.SwapInBytes, h.SwapOutBytes = toBytes(vmSwapIn), toBytes(vmSwapOut)
	if table.valid&^(1<<vmSwapIn|1<<vmSwapOut) == 0 {
		return
	}
	h.Vmstat = &v1.HostVmstat{
		PageSizeBytes:        pageSize,
		OomKills:             table.get(vmOOMKill),
		MajorFaults:          table.get(vmMajorFault),
		ScannedKswapdPages:   table.get(vmScanKswapd),
		ScannedDirectPages:   table.get(vmScanDirect),
		ReclaimedKswapdPages: table.get(vmStealKswapd),
		ReclaimedDirectPages: table.get(vmStealDirect),
		AllocationStalls:     table.get(vmAllocStall),
		RefaultsAnon:         table.get(vmRefaultAnon),
		RefaultsFile:         table.get(vmRefaultFile),
	}
}
