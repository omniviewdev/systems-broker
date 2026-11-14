//go:build linux

package host

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/shirou/gopsutil/v4/cpu"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const cpuMinimumFields = 5

func parseCPUTicks(line string) (cpu.TimesStat, error) {
	fields := strings.Fields(line)
	if len(fields) < cpuMinimumFields {
		return cpu.TimesStat{}, errors.New("short native CPU record")
	}
	if fields[0] != "cpu" {
		if _, err := cpuIndex(fields[0]); err != nil {
			return cpu.TimesStat{}, err
		}
	}
	var seconds [10]float64
	for i := range min(len(fields)-1, len(seconds)) {
		ticks, err := strconv.ParseUint(fields[i+1], 10, 64)
		if err != nil {
			return cpu.TimesStat{}, err
		}
		seconds[i] = float64(ticks) / cpu.ClocksPerSec
	}
	return cpu.TimesStat{
		CPU:       fields[0],
		User:      seconds[0],
		Nice:      seconds[1],
		System:    seconds[2],
		Idle:      seconds[3],
		Iowait:    seconds[4],
		Irq:       seconds[5],
		Softirq:   seconds[6],
		Steal:     seconds[7],
		Guest:     seconds[8],
		GuestNice: seconds[9],
	}, nil
}

func nativeCPUTimes(ctx context.Context, perCPU bool, m *v1.Metadata) ([]cpu.TimesStat, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return nil, err
	}
	defer closeNativeFile(f, m)
	r := &io.LimitedReader{R: f, N: maxNativeBytes + 1}
	s := bufio.NewScanner(r)
	var result []cpu.TimesStat
	for s.Scan() {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		line := s.Text()
		if !strings.HasPrefix(line, "cpu") {
			if len(result) != 0 {
				break
			}
			continue
		}
		isAggregate := strings.HasPrefix(line, "cpu ")
		if perCPU == isAggregate {
			continue
		}
		if len(result) == maxRecords-1 {
			limitation(m, "CPU scan reached 65536-entry cap")
			break
		}
		counter, parseErr := parseCPUTicks(line)
		if parseErr != nil {
			limitation(m, "malformed native CPU tick record omitted")
			continue
		}
		result = append(result, counter)
		if !perCPU {
			break
		}
	}
	if scanErr := s.Err(); scanErr != nil {
		limitation(m, "CPU scan incomplete: "+scanErr.Error())
	}
	if r.N <= 0 {
		limitation(m, "CPU scan reached 16MiB byte cap")
	}
	if len(result) == 0 {
		return nil, errors.New("native CPU counters unavailable")
	}
	return result, nil
}
