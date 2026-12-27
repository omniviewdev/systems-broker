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

const (
	memoryTotal = iota
	memoryAvailable
	swapTotal
	swapFree
)

const maxMeminfoBytes = 64 << 10

func collectMemory(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	h.MemorySomeStallUs, h.MemoryFullStallUs = readMemoryCounters(
		ctx,
		"/proc/pressure/memory",
		"some",
		"full",
		psiTotal,
	)
	h.SwapInBytes, h.SwapOutBytes = readMemoryCounters(ctx, "/proc/vmstat", "pswpin", "pswpout", swapPages)
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		limitation(m, "native physical memory counters unavailable")
		limitation(m, "swap counters unavailable")
		return
	}
	defer closeNativeFile(f, m)
	r := &io.LimitedReader{R: f, N: maxMeminfoBytes + 1}
	s := bufio.NewScanner(r)
	values, valid := scanMemoryCounters(ctx, s)
	if s.Err() != nil || r.N <= 0 {
		limitation(m, "native memory scan incomplete")
		limitation(m, "swap counters unavailable")
		return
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
		limitation(m, "swap counters unavailable")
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
		size, ok := multiply(kb, bytesPerKiB)
		if err == nil && ok {
			values[index] = size
			valid |= bit
		}
	}
	return values, valid
}

// Each counter remains optional independently, even if its peer is unavailable.
func readMemoryCounters(
	ctx context.Context,
	path, first, second string,
	parse func(string) *uint64,
) (*uint64, *uint64) {
	if ctx.Err() != nil {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()
	r := &io.LimitedReader{R: f, N: maxMeminfoBytes + 1}
	s := bufio.NewScanner(r)
	in, out := scanMemoryPair(ctx, s, first, second, parse)
	if s.Err() != nil || r.N <= 0 || ctx.Err() != nil {
		return nil, nil
	}
	return in, out
}

func scanMemoryPair(
	ctx context.Context,
	s *bufio.Scanner,
	first, second string,
	parse func(string) *uint64,
) (*uint64, *uint64) {
	var values [2]*uint64
	var seen [2]bool
	for s.Scan() && ctx.Err() == nil {
		key, rest, _ := bytes.Cut(s.Bytes(), []byte(" "))
		var index int
		switch string(key) {
		case first:
			index = 0
		case second:
			index = 1
		default:
			continue
		}
		if seen[index] {
			values[index] = nil
		} else {
			seen[index], values[index] = true, parse(string(rest))
		}
	}
	return values[0], values[1]
}

func psiTotal(fields string) *uint64 {
	var total uint64
	var found bool
	for field := range strings.FieldsSeq(fields) {
		if raw, ok := strings.CutPrefix(field, "total="); ok {
			us, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || found {
				return nil
			}
			total, found = us, true
		}
	}
	if !found {
		return nil
	}
	return &total
}

func swapPages(raw string) *uint64 {
	pages, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return nil
	}
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return nil
	}
	bytes, ok := multiply(pages, uint64(pageSize))
	if !ok {
		return nil
	}
	return &bytes
}
