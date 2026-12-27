//go:build linux

package host

import (
	"math"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Linux timex status bits and clock states from include/uapi/linux/timex.h.
const (
	timexStatusUnsync = 0x0040 // STA_UNSYNC
	timexStatusNano   = 0x2000 // STA_NANO: offset is in nanoseconds, not microseconds.
	timeOK            = 0
	timeInsert        = 1
	timeDelete        = 2
	timeLeapRunning   = 3
	timeLeapOccurred  = 4
	timeError         = 5
	// The frequency is in parts per million with a 16-bit binary fraction.
	timexFrequencyScale = 1 << 16
	nanosecondsPerMicro = 1000
)

// readClock asks the kernel for its clock discipline. Modes zero makes the call a
// pure read that needs no privilege (kernel/time/timekeeping.c,
// timekeeping_validate_timex); it never adjusts the clock.
func readClock() *v1.HostClock {
	var tx unix.Timex
	state, err := unix.ClockAdjtime(unix.CLOCK_REALTIME, &tx)
	if err != nil {
		return nil
	}
	return clockFromTimex(state, int64(tx.Status), tx.Offset, tx.Maxerror, tx.Esterror, tx.Freq, int64(tx.Tai))
}

func clockFromTimex(state int, status, offset, maxError, estError, frequency, tai int64) *v1.HostClock {
	if status < 0 || status > math.MaxUint32 || maxError < 0 || estError < 0 ||
		tai < math.MinInt32 || tai > math.MaxInt32 {
		return nil
	}
	maximum, okMaximum := multiply(uint64(maxError), nanosecondsPerMicro)
	estimated, okEstimated := multiply(uint64(estError), nanosecondsPerMicro)
	if status&timexStatusNano == 0 {
		if offset > math.MaxInt64/nanosecondsPerMicro || offset < math.MinInt64/nanosecondsPerMicro {
			return nil
		}
		offset *= nanosecondsPerMicro
	}
	if !okMaximum || !okEstimated {
		return nil
	}
	clock := &v1.HostClock{
		State:            clockState(state),
		StatusFlags:      uint32(status),
		OffsetNs:         offset,
		MaximumErrorNs:   maximum,
		EstimatedErrorNs: estimated,
		FrequencyPpm:     float64(frequency) / timexFrequencyScale,
		TaiOffsetSeconds: int32(tai),
	}
	clock.Synchronized = state != timeError && status&timexStatusUnsync == 0
	return clock
}

func clockState(state int) v1.ClockState {
	switch state {
	case timeOK:
		return v1.ClockState_CLOCK_STATE_OK
	case timeInsert:
		return v1.ClockState_CLOCK_STATE_INSERT_LEAP
	case timeDelete:
		return v1.ClockState_CLOCK_STATE_DELETE_LEAP
	case timeLeapRunning:
		return v1.ClockState_CLOCK_STATE_LEAP_IN_PROGRESS
	case timeLeapOccurred:
		return v1.ClockState_CLOCK_STATE_LEAP_OCCURRED
	case timeError:
		return v1.ClockState_CLOCK_STATE_ERROR
	default:
		return v1.ClockState_CLOCK_STATE_UNSPECIFIED
	}
}
