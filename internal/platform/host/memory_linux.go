//go:build linux

package host

import (
	"bufio"
	"context"
	"io"
	"os"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	memoryTotal = iota
	memoryAvailable
	swapTotal
	swapFree
)

const maxMeminfoBytes = 64 << 10

func collectMemory(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		limitation(m, "native physical memory and swap counters unavailable")
		return
	}
	defer closeNativeFile(f, m)
	r := &io.LimitedReader{R: f, N: maxMeminfoBytes + 1}
	s := bufio.NewScanner(r)
	values, valid := scanMemoryCounters(ctx, s)
	if s.Err() != nil || r.N <= 0 {
		limitation(m, "native memory scan incomplete")
	}
	if valid&(1<<memoryTotal|1<<memoryAvailable) == 1<<memoryTotal|1<<memoryAvailable &&
		values[memoryTotal] > 0 && values[memoryAvailable] <= values[memoryTotal] {
		h.MemoryTotalBytes, h.MemoryAvailableBytes = values[memoryTotal], values[memoryAvailable]
	} else {
		limitation(m, "native physical memory counters unavailable or invalid")
	}
	if valid&(1<<swapTotal|1<<swapFree) == 1<<swapTotal|1<<swapFree && values[swapFree] <= values[swapTotal] {
		h.SwapTotalBytes, h.SwapFreeBytes = values[swapTotal], values[swapFree]
	} else {
		limitation(m, "native swap counters unavailable or invalid")
	}
}

func scanMemoryCounters(ctx context.Context, s *bufio.Scanner) ([4]uint64, uint8) {
	var values [4]uint64
	var seen, valid uint8
	for s.Scan() && ctx.Err() == nil {
		key, raw, _ := strings.Cut(s.Text(), ":")
		var index int
		switch key {
		case "MemTotal":
			index = memoryTotal
		case "MemAvailable":
			index = memoryAvailable
		case "SwapTotal":
			index = swapTotal
		case "SwapFree":
			index = swapFree
		default:
			continue
		}
		bit := uint8(1) << index
		if seen&bit != 0 {
			valid &^= bit
			continue
		}
		seen |= bit
		fields := strings.Fields(raw)
		if len(fields) != 2 || fields[1] != "kB" {
			continue
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		size, ok := multiply(kb, 1024)
		if err == nil && ok {
			values[index] = size
			valid |= bit
		}
	}
	return values, valid
}
