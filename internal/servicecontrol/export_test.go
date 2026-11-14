//go:build linux

package servicecontrol

import (
	"context"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// JobObserverForTest exposes only the in-memory correlation state machine.
// It does not connect to or emulate a native service manager.
type JobObserverForTest struct {
	signals *jobSignals
}

func NewJobObserverForTest(unit, owner string) *JobObserverForTest {
	signals := newJobSignals(unit)
	signals.owner.Store(owner)
	return &JobObserverForTest{signals: signals}
}

func (o *JobObserverForTest) Deliver(sender, job string, id uint32, unit, result string) {
	o.signals.DeliverSignal(managerInterface, "JobRemoved", &dbus.Signal{
		Sender: sender, Path: managerPath, Name: jobRemovedSignal,
		Body: []any{id, dbus.ObjectPath(job), unit, result},
	})
}

func (o *JobObserverForTest) ManagerChanged(oldOwner, newOwner string) {
	o.signals.DeliverSignal(busDestination, "NameOwnerChanged", &dbus.Signal{
		Sender: busDestination, Path: busPath, Name: ownerChangedSignal,
		Body: []any{systemdDestination, oldOwner, newOwner},
	})
}

func (o *JobObserverForTest) Wait(
	ctx context.Context,
	disconnected <-chan struct{},
	job string,
) (v1.ServiceControlOutcome, string, string) {
	result, limitation := o.signals.wait(ctx, disconnected, dbus.ObjectPath(job))
	if result == "" {
		return v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN, result, limitation
	}
	return nativeOutcome(result), result, limitation
}

func SubmissionErrorForTest(err error) *v1.ServiceControlExecuteResult {
	result := &v1.ServiceControlExecuteResult{
		Submission: v1.ServiceControlSubmission_SERVICE_CONTROL_SUBMISSION_UNKNOWN,
		Outcome:    v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_UNKNOWN,
	}
	recordSubmissionError(result, err)
	return result
}

func (s *Service) PinBusIdentityForTest(id string) error {
	return s.pinBusIdentity(id)
}

func MatchManagerOwnerForTest(expected, actual string) error {
	return matchManagerOwner(expected, actual)
}

func BusErrorForTest(ctx context.Context, err error) error {
	return busError(ctx, err, "connect native bus")
}
