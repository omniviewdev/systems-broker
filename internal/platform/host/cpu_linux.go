//go:build linux

package host

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
)

const cpuMinimumFields = 5

func parseCPUTicks(line string, hz uint64) (*v1.CPU, error) {
	fields := strings.Fields(line)
	if len(fields) < cpuMinimumFields {
		return nil, errors.New("short native CPU record")
	}
	index := uint32(AggregateCPUIndex)
	if fields[0] != "cpu" {
		if !strings.HasPrefix(fields[0], "cpu") {
			return nil, errors.New("invalid native CPU counter name")
		}
		var err error
		index, err = cpuIndex(fields[0])
		if err != nil {
			return nil, err
		}
	}
	// Linux already includes guest time in user and nice.
	var ns [8]uint64
	for i := range min(len(fields)-1, len(ns)) {
		ticks, err := strconv.ParseUint(fields[i+1], 10, 64)
		if err != nil {
			return nil, err
		}
		hi, lo := bits.Mul64(ticks, uint64(time.Second))
		if hi >= hz {
			return nil, errors.New("unavailable tick frequency or overflowing CPU counter")
		}
		ns[i], _ = bits.Div64(hi, lo, hz)
	}
	return &v1.CPU{
		Index: index, UserNs: ns[0], NiceNs: ns[1], SystemNs: ns[2], IdleNs: ns[3],
		IowaitNs: ns[4], IrqNs: ns[5], SoftirqNs: ns[6], StealNs: ns[7],
	}, nil
}

func collectCPUs(ctx context.Context, h *v1.Host, m *v1.Metadata) error {
	f, err := os.Open("/proc/stat")
	if err != nil {
		limitation(m, "native CPU counters and boot time unavailable")
		return nil
	}
	defer closeNativeFile(f, m)
	hz, err := procfs.ClockTicks()
	if err != nil {
		limitation(m, "ELF AT_CLKTCK unavailable; CPU counters not converted")
	}
	r := &io.LimitedReader{R: f, N: maxNativeBytes + 1}
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, nativeScanBufferBytes), maxMountTokenBytes)
	if err = scanCPUStats(ctx, s, h, m, hz); err != nil {
		return err
	}
	if r.N <= 0 {
		limitation(m, "CPU scan reached 16MiB byte cap")
	}
	if len(h.GetCpus()) != 0 {
		var clock unix.Timespec
		var valid bool
		if unix.ClockGettime(unix.CLOCK_MONOTONIC, &clock) == nil {
			h.MonotonicNs, valid = clockTimesToNS(clock.Sec, clock.Nsec)
		}
		if !valid {
			limitation(m, "monotonic CPU sample clock unavailable")
		}
	}
	return nil
}

// cpuScanState tracks which sections of /proc/stat the scan has seen.
type cpuScanState struct {
	aggregate, capped bool
}

// parseBootTime returns the boot time in Unix nanoseconds, or zero when the
// btime value is malformed or out of range.
func parseBootTime(raw string) int64 {
	seconds, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err == nil && seconds > 0 && seconds <= math.MaxInt64/int64(time.Second) {
		return seconds * int64(time.Second)
	}
	return 0
}

// addCPULine records one "cpu" line from /proc/stat.
func (st *cpuScanState) addCPULine(h *v1.Host, m *v1.Metadata, line string, hz uint64) {
	if len(h.GetCpus()) == maxRecords {
		st.capped = true
		return
	}
	counter, err := parseCPUTicks(line, hz)
	if err != nil || (counter.GetIndex() == AggregateCPUIndex && st.aggregate) {
		limitation(m, "malformed or duplicate aggregate native CPU tick record omitted")
		return
	}
	if counter.GetIndex() == AggregateCPUIndex {
		st.aggregate = true
	} else {
		h.LogicalCpus++
	}
	h.Cpus = append(h.GetCpus(), counter)
}

// report adds the limitations that follow from what the scan found.
func (st *cpuScanState) report(h *v1.Host, m *v1.Metadata) {
	if st.capped {
		limitation(m, "CPU scan reached 65536-entry cap")
	}
	if !st.aggregate {
		limitation(m, "aggregate CPU counters unavailable")
	}
	if h.GetLogicalCpus() == 0 {
		limitation(m, "per-logical-CPU counters unavailable")
	}
	if h.GetBootUnixNano() == 0 {
		limitation(m, "native boot time unavailable")
	}
}

func scanCPUStats(ctx context.Context, s *bufio.Scanner, h *v1.Host, m *v1.Metadata, hz uint64) error {
	var st cpuScanState
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		line := s.Text()
		if raw, ok := strings.CutPrefix(line, "btime "); ok {
			if boot := parseBootTime(raw); boot != 0 {
				h.BootUnixNano = boot
			}
			break
		}
		if hz == 0 || !strings.HasPrefix(line, "cpu") {
			continue
		}
		st.addCPULine(h, m, line, hz)
	}
	if err := s.Err(); err != nil {
		limitation(m, "CPU scan incomplete: "+err.Error())
	}
	st.report(h, m)
	return ctx.Err()
}
