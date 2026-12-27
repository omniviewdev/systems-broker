//go:build linux

package servicecontrol

import (
	"context"
	"math"
	"time"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
)

const (
	unitStateFailed   = "failed"
	unitStateInactive = "inactive"
)

// restartObservationShare divides the remaining wait so observation keeps a third of it.
const restartObservationShare = 3

const (
	restartObservationLimit = 2 * time.Second
	restartSampleInterval   = 250 * time.Millisecond
	restartResultReserve    = 200 * time.Millisecond
)

func waitNativeJob(
	ctx context.Context,
	conn *dbus.Conn,
	signals *jobSignals,
	job dbus.ObjectPath,
	observeRestart bool,
) (string, string) {
	if deadline, ok := ctx.Deadline(); ok && observeRestart {
		// Leave time for independently observed state even if the job's signal
		// goes missing. Ending this wait does not stop the native job.
		remaining := time.Until(deadline) - restartResultReserve
		if remaining <= 0 {
			return "", "Native job observation could not fit the response deadline"
		}
		reserve := restartResultReserve + min(restartObservationLimit, remaining/restartObservationShare)
		bounded, cancel := context.WithDeadline(ctx, deadline.Add(-reserve))
		defer cancel()
		return signals.wait(bounded, conn.Context().Done(), job)
	}
	return signals.wait(ctx, conn.Context().Done(), job)
}

func (s *Service) observeRestart(
	ctx context.Context,
	conn *dbus.Conn,
	busPeer uint32,
	owner string,
	path dbus.ObjectPath,
	unit string,
	before services.SystemdState,
	managerChanged <-chan struct{},
	result *v1.ServiceControlExecuteResult,
) {
	result.Recovery = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNAVAILABLE
	timeout := restartObservationLimit
	if deadline, ok := ctx.Deadline(); ok {
		timeout = min(timeout, time.Until(deadline)-restartResultReserve)
	}
	if timeout <= 0 {
		result.Limitations = append(
			result.Limitations,
			"Native restart observation could not fit the response deadline",
		)
		return
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	managerLost := func() bool {
		select {
		case <-managerChanged:
			result.After = nil
			result.Limitations = append(
				result.Limitations,
				"Native manager ownership changed during restart observation",
			)
			return true
		default:
			return false
		}
	}
	if managerLost() {
		return
	}

	// The initial inspection is useful even when a new activation cannot be
	// established. Later iterations read only the state markers before a full
	// inspection of a potential result.
	after, state, err := s.inspectResolved(bounded, conn, busPeer, owner, path, unit)
	if managerLost() {
		return
	}
	if err != nil {
		result.Limitations = append(result.Limitations, "Fresh post-restart state is unavailable")
		return
	}
	result.After = after
	if !before.Coherent || before.Active == nil {
		result.Limitations = append(result.Limitations, "Pre-restart activation could not be verified")
		return
	}
	const running = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING
	const failed = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN
	proof := classifyRecovery(before, state)
	if proof == failed {
		result.Recovery = proof
		return
	}
	var runningSample services.SystemdState
	if proof == running {
		runningSample = state
	}
	observed := state.Coherent && state.Active != nil
	ticker := time.NewTicker(restartSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-bounded.Done():
			if managerLost() {
				return
			}
			if observed && conn.Context().Err() == nil && bounded.Err() == context.DeadlineExceeded &&
				ctx.Err() != context.Canceled {
				result.Recovery = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_TIMED_OUT
				result.Limitations = append(
					result.Limitations,
					"No new running or failed state was verified within the observation bound",
				)
			} else {
				result.Limitations = append(result.Limitations, "Native restart observation was unavailable")
			}
			return
		case <-managerChanged:
			managerLost()
			return
		case <-conn.Context().Done():
			result.After = nil
			result.Limitations = append(
				result.Limitations,
				"Native manager connection ended during restart observation",
			)
			return
		case <-ticker.C:
		}
		state = services.ReadSystemdState(systemdReader(bounded, conn, owner, path))
		observed = observed || state.Coherent && state.Active != nil
		switch classifyRecovery(before, state) {
		case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNSPECIFIED:
			runningSample = services.SystemdState{}
			continue
		case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN,
			v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_TIMED_OUT,
			v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNAVAILABLE:
		case running:
			// Type=simple can report running at fork, before a rapid failure.
			// Require a second sample of the same activation.
			if !sameRunningActivation(runningSample, state) {
				runningSample = state
				continue
			}
		}
		after, state, err = s.inspectResolved(bounded, conn, busPeer, owner, path, unit)
		if managerLost() {
			return
		}
		if err != nil {
			result.After = nil
			result.Limitations = append(result.Limitations, "Post-restart state could not be revalidated")
			return
		}
		result.After = after
		proof = classifyRecovery(before, state)
		if proof == failed || proof == running && sameRunningActivation(runningSample, state) {
			result.Recovery = proof
			return
		}
		runningSample = services.SystemdState{}
		if proof == running {
			runningSample = state
		}
	}
}

func sameRunningActivation(first, second services.SystemdState) bool {
	return first.Change != nil && second.Change != nil && *first.Change == *second.Change &&
		first.InvocationKnown == second.InvocationKnown && first.Invocation == second.Invocation
}

func classifyRecovery(before, after services.SystemdState) v1.ServiceControlRecovery {
	const unknown = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNSPECIFIED
	if !before.Coherent || !after.Coherent || before.Active == nil || after.Active == nil {
		return unknown
	}
	bothInvocationIDs := before.InvocationKnown && after.InvocationKnown && after.Invocation != ([16]byte{})
	newInvocation := bothInvocationIDs && before.Invocation != after.Invocation
	stoppedBefore := *before.Active == unitStateFailed || *before.Active == unitStateInactive
	switch *after.Active {
	case "active":
		if after.Sub != nil && *after.Sub == "running" && (newInvocation ||
			!bothInvocationIDs && stoppedBefore && advancedNativeTime(before.ActiveEnter, after.ActiveEnter)) {
			return v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING
		}
	case unitStateFailed:
		if advancedNativeTime(before.Change, after.Change) && (*before.Active != unitStateFailed ||
			newInvocation || advancedNativeTime(before.Exit, after.Exit)) {
			return v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN
		}
	}
	return unknown
}

func advancedNativeTime(before, after *uint64) bool {
	return before != nil && after != nil && *after != math.MaxUint64 && *after > *before
}
