// Package linuxcgroup reads Linux cgroup v2 resource groups through held directory
// descriptors and holds the parsers shared by every cgroup v2 reader in the broker.
package linuxcgroup

import (
	"bytes"
	"errors"
	"strconv"
	"strings"
)

// ErrMalformed reports cgroup data that does not match the kernel's documented format.
var ErrMalformed = errors.New("malformed cgroup data")

const unlimitedToken = "max"

// Counter is one keyed value; Present is false when the kernel omitted the key.
type Counter struct {
	Value   uint64
	Present bool
}

// CPUStat holds the cpu.stat keys. The core usage keys exist in every group; the
// throttling keys exist only when the cpu controller is enabled for the group.
type CPUStat struct {
	UsageUsec, UserUsec, SystemUsec   Counter
	Periods, Throttled, ThrottledUsec Counter
	Bursts, BurstUsec                 Counter
}

// MemoryEvents holds memory.events or memory.events.local counters.
type MemoryEvents struct {
	Low, High, Max, OOM, OOMKill, OOMGroupKill Counter
}

func (s *CPUStat) counter(key []byte) *Counter {
	switch string(key) {
	case "usage_usec":
		return &s.UsageUsec
	case "user_usec":
		return &s.UserUsec
	case "system_usec":
		return &s.SystemUsec
	case "nr_periods":
		return &s.Periods
	case "nr_throttled":
		return &s.Throttled
	case "throttled_usec":
		return &s.ThrottledUsec
	case "nr_bursts":
		return &s.Bursts
	case "burst_usec":
		return &s.BurstUsec
	default:
		return nil
	}
}

func (e *MemoryEvents) counter(key []byte) *Counter {
	switch string(key) {
	case "low":
		return &e.Low
	case "high":
		return &e.High
	case "max":
		return &e.Max
	case "oom":
		return &e.OOM
	case "oom_kill":
		return &e.OOMKill
	case "oom_group_kill":
		return &e.OOMGroupKill
	default:
		return nil
	}
}

// ParseCPUStat parses cpu.stat. A key absent on this kernel or group stays absent.
func ParseCPUStat(raw []byte) (CPUStat, error) {
	var stat CPUStat
	if err := parseKeyed(raw, &stat); err != nil {
		return CPUStat{}, err
	}
	return stat, nil
}

// ParseMemoryEvents parses memory.events or memory.events.local.
func ParseMemoryEvents(raw []byte) (MemoryEvents, error) {
	var events MemoryEvents
	if err := parseKeyed(raw, &events); err != nil {
		return MemoryEvents{}, err
	}
	return events, nil
}

// ParseCounter parses one decimal cgroup value.
func ParseCounter(value string) (uint64, error) {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, ErrMalformed
	}
	return n, nil
}

// ParseLimit parses a cgroup v2 limit: "max" is unlimited, never zero.
func ParseLimit(value string) (uint64, bool, error) {
	if value == unlimitedToken {
		return 0, true, nil
	}
	n, err := ParseCounter(value)
	return n, false, err
}

// ParseCPUMax parses cpu.max ("$MAX $PERIOD").
func ParseCPUMax(raw string) (uint64, bool, uint64, error) {
	quota, period, ok := strings.Cut(strings.TrimSpace(raw), " ")
	if !ok || strings.ContainsAny(period, " \n") {
		return 0, false, 0, ErrMalformed
	}
	return ParseCPUQuota(quota, period, unlimitedToken)
}

// ParseCPUQuota validates a CPU bandwidth quota and period in microseconds. The
// unlimited token is "max" for cgroup v2 and "-1" for v1. A zero period or quota is malformed.
func ParseCPUQuota(quota, period, unlimited string) (uint64, bool, uint64, error) {
	p, err := ParseCounter(period)
	if err != nil || p == 0 {
		return 0, false, 0, ErrMalformed
	}
	if quota == unlimited {
		return 0, true, p, nil
	}
	q, err := ParseCounter(quota)
	if err != nil || q == 0 {
		return 0, false, 0, ErrMalformed
	}
	return q, false, p, nil
}

// UnescapeMountPath decodes the octal escapes the kernel uses for space, tab,
// newline and backslash in mountinfo paths. Other text is returned unchanged.
func UnescapeMountPath(value string) string {
	if !strings.Contains(value, `\`) {
		return value
	}
	const escape = len(`\040`)
	var out strings.Builder
	out.Grow(len(value))
	for len(value) != 0 {
		decoded := byte(0)
		if len(value) >= escape {
			switch value[:escape] {
			case `\040`:
				decoded = ' '
			case `\011`:
				decoded = '\t'
			case `\012`:
				decoded = '\n'
			case `\134`:
				decoded = '\\'
			}
		}
		if decoded != 0 {
			out.WriteByte(decoded)
			value = value[escape:]
			continue
		}
		out.WriteByte(value[0])
		value = value[1:]
	}
	return out.String()
}

// keyed maps a kernel key to its counter, or nil for a key the broker ignores.
type keyed interface {
	counter(key []byte) *Counter
}

// parseKeyed reads "key value" lines into target. Unknown keys are ignored; a
// repeated known key or a non-decimal known value is malformed.
func parseKeyed[T keyed](raw []byte, target T) error {
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		name, value, ok := bytes.Cut(line, []byte{' '})
		if !ok {
			return ErrMalformed
		}
		if err := setCounter(target.counter(name), value); err != nil {
			return err
		}
	}
	return nil
}

func setCounter(counter *Counter, value []byte) error {
	if counter == nil {
		return nil
	}
	n, err := decimal(value)
	if err != nil || counter.Present {
		return ErrMalformed
	}
	counter.Value, counter.Present = n, true
	return nil
}

func decimal(value []byte) (uint64, error) {
	const maxDigits, base = 20, 10
	if len(value) == 0 || len(value) > maxDigits {
		return 0, ErrMalformed
	}
	var n uint64
	for _, c := range value {
		if c < '0' || c > '9' {
			return 0, ErrMalformed
		}
		digit := uint64(c - '0')
		if n > (^uint64(0)-digit)/base {
			return 0, ErrMalformed
		}
		n = n*base + digit
	}
	return n, nil
}
