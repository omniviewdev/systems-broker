//go:build linux

package servicecontrol

import (
	"context"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *Service) executeNative(
	ctx context.Context,
	conn *dbus.Conn,
	signals *jobSignals,
	operation operation,
) (*v1.ServiceControlResult, error) {
	owner, err := managerOwner(ctx, conn)
	if err != nil {
		return nil, err
	}
	if err = matchManagerOwner(operation.target.GetManagerGeneration(), owner); err != nil {
		return nil, err
	}
	path, err := resolveUnit(ctx, conn, owner, operation.unit)
	if err != nil {
		return nil, err
	}
	if err = subscribeJobs(ctx, conn, signals, owner); err != nil {
		return nil, err
	}
	// Revalidate after subscription, immediately before the only mutating call.
	// Address the unique owner and loaded object, never a re-resolved name.
	if err = verifyUnitID(ctx, conn, owner, path, operation.unit); err != nil {
		return nil, err
	}
	if err = verifyOwner(ctx, conn, owner); err != nil {
		return nil, err
	}
	if signals.uncertainty() != "" {
		return nil, extension.Status(v1.Code_STALE_IDENTITY, "native subscription changed before action submission")
	}
	if err = ctx.Err(); err != nil {
		return nil, safeError(err, "submit native action")
	}
	result := &v1.ServiceControlExecuteResult{
		Target: operation.target, Action: operation.action,
		Submission: v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
		Outcome:    v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
	}
	var job dbus.ObjectPath
	// Unit methods operate on the already loaded object. The fixed fail mode
	// refuses destructive job replacement. No interactive authorization flag is
	// sent, and no policy or native permission is inferred from inspection.
	err = conn.Object(owner, path).
		CallWithContext(ctx, unitInterface+"."+actionMethod(operation.action), dbus.FlagNoAutoStart, "fail").Store(&job)
	if err != nil {
		recordSubmissionError(result, err)
	} else if _, valid := jobPathID(job); !valid {
		result.Limitations = []string{
			"Native reply did not establish a valid job reference; the action may have been submitted",
		}
	} else {
		result.Submission = v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_SUBMITTED
		result.Job = string(job)
		nativeResult, limitation := signals.wait(ctx, conn.Context().Done(), job)
		if limitation != "" {
			result.Limitations = []string{limitation}
		} else {
			result.NativeResult = nativeResult
			result.Outcome = nativeOutcome(nativeResult)
		}
	}
	s.appendAfter(ctx, conn, operation.unit, owner, result)
	return &v1.ServiceControlResult{Result: &v1.ServiceControlResult_Execute{Execute: result}}, nil
}

func subscribeJobs(ctx context.Context, conn *dbus.Conn, signals *jobSignals, owner string) error {
	signals.owner.Store(owner)
	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchSender(busDestination), dbus.WithMatchObjectPath(busPath),
		dbus.WithMatchInterface(busDestination), dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, systemdDestination),
	); err != nil {
		return busError(ctx, err, "subscribe native manager lifetime")
	}
	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchSender(owner), dbus.WithMatchObjectPath(managerPath),
		dbus.WithMatchInterface(managerInterface), dbus.WithMatchMember("JobRemoved"),
	); err != nil {
		return busError(ctx, err, "subscribe native job completion")
	}
	// Each operation owns this private connection. Closing it releases exactly
	// these matches and this subscription; no global unsubscribe is needed.
	if err := conn.Object(owner, managerPath).
		CallWithContext(ctx, managerInterface+".Subscribe", dbus.FlagNoAutoStart).Err; err != nil {
		return busError(ctx, err, "enable native job completion")
	}
	return nil
}

func (s *Service) appendAfter(
	ctx context.Context,
	conn *dbus.Conn,
	unit, owner string,
	result *v1.ServiceControlExecuteResult,
) {
	if ctx.Err() != nil || conn.Context().Err() != nil {
		result.Limitations = append(result.GetLimitations(), "Fresh post-operation state is unavailable")
		return
	}
	after, err := s.inspectNative(ctx, conn, unit, owner)
	if err != nil {
		result.Limitations = append(result.GetLimitations(), "Fresh post-operation state is unavailable")
		return
	}
	// State is separate evidence. Never infer job success from observed state.
	result.After = after
}

func recordSubmissionError(result *v1.ServiceControlExecuteResult, err error) {
	name := remoteErrorName(err)
	if rejectedSubmission(name) {
		result.Submission = v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_NOT_SUBMITTED
		result.Outcome = v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED
		// Only fixed known names enter the result. Never include native bodies.
		result.Limitations = []string{"Native request rejected without a job reference: " + name}
		return
	}
	result.Limitations = []string{
		"Native call did not establish submission; the action may have run and must not be retried automatically",
	}
}

func actionMethod(action v1.ServiceControlAction) string {
	switch action {
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START:
		return "Start"
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP:
		return "Stop"
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART:
		return "Restart"
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD:
		return "Reload"
	case v1.ServiceControlAction_SERVICE_CONTROL_ACTION_UNSPECIFIED:
		return ""
	default:
		// prepare rejects unspecified and unknown actions before native work.
		return ""
	}
}

func staleManager() error {
	return extension.Status(v1.Code_STALE_IDENTITY, "native manager lifetime changed")
}
