//go:build linux

package host

import (
	"math"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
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
	timexFrequencyScale   = 1 << 16
	nanosecondsPerMicro   = 1000
	microsecondsPerSecond = 1_000_000
)

// readClock asks the kernel for its clock discipline. Modes zero makes the call a
// pure read that needs no privilege (kernel/time/timekeeping.c,
// timekeeping_validate_timex); it never adjusts the clock.
func readClock() *v1.HostClock {
	userHZ, err := procfs.ClockTicks()
	if err != nil {
		return nil
	}
	var tx unix.Timex
	state, err := unix.ClockAdjtime(unix.CLOCK_REALTIME, &tx)
	if err != nil {
		return nil
	}
	return clockFromTimex(state, &tx, userHZ)
}

func clockFromTimex(state int, tx *unix.Timex, userHZ uint64) *v1.HostClock {
	if tx.Status < 0 || tx.Maxerror < 0 || tx.Esterror < 0 || tx.Tick <= 0 || userHZ == 0 ||
		userHZ > microsecondsPerSecond {
		return nil
	}
	maximum, okMaximum := multiply(uint64(tx.Maxerror), nanosecondsPerMicro)
	estimated, okEstimated := multiply(uint64(tx.Esterror), nanosecondsPerMicro)
	offset := tx.Offset
	if tx.Status&timexStatusNano == 0 {
		if offset > math.MaxInt64/nanosecondsPerMicro || offset < math.MinInt64/nanosecondsPerMicro {
			return nil
		}
		offset *= nanosecondsPerMicro
	}
	if !okMaximum || !okEstimated {
		return nil
	}
	// tick is the length of one USER_HZ tick in microseconds. Time daemons move it in
	// whole microseconds for large corrections and keep the rest in freq, so the
	// correction is the sum: each microsecond away from nominal is 1e6/nominal ppm.
	nominal := float64(microsecondsPerSecond) / float64(userHZ)
	tickPPM := (float64(tx.Tick) - nominal) * microsecondsPerSecond / nominal
	clock := &v1.HostClock{
		State:            clockState(state),
		StatusFlags:      uint32(tx.Status),
		OffsetNs:         offset,
		MaximumErrorNs:   maximum,
		EstimatedErrorNs: estimated,
		FrequencyPpm:     float64(tx.Freq)/timexFrequencyScale + tickPPM,
		TaiOffsetSeconds: tx.Tai,
	}
	clock.Synchronized = state != timeError && tx.Status&timexStatusUnsync == 0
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
