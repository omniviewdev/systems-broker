//go:build linux

package servicecontrol

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	publicservicecontrol "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	jobQueueSize       = 64
	jobPathPrefix      = "/org/freedesktop/systemd1/job/"
	jobRemovedSignal   = "org.freedesktop.systemd1.Manager.JobRemoved"
	ownerChangedSignal = "org.freedesktop.DBus.NameOwnerChanged"
	ownerChangedFields = 3
	jobRemovedFields   = 4
)

type jobEvent struct {
	id     uint32
	path   dbus.ObjectPath
	unit   string
	result string
}

// jobSignals never blocks godbus's reader or creates overflow goroutines.
// A lost relevant signal invalidates completion evidence rather than being hidden.
type jobSignals struct {
	owner       atomic.Value
	unit        string
	events      chan jobEvent
	lost        chan struct{}
	changed     chan struct{}
	lostOnce    sync.Once
	changedOnce sync.Once
}

func newJobSignals(unit string) *jobSignals {
	return &jobSignals{
		unit: unit, events: make(chan jobEvent, jobQueueSize),
		lost: make(chan struct{}), changed: make(chan struct{}),
	}
}

func (s *jobSignals) DeliverSignal(_ string, _ string, signal *dbus.Signal) {
	if signal == nil || s.events == nil {
		return
	}
	if signal.Name == ownerChangedSignal && signal.Sender == busDestination && signal.Path == busPath {
		s.ownerChanged(signal.Body)
		return
	}
	owner, bound := s.owner.Load().(string)
	if !bound || signal.Name != jobRemovedSignal || signal.Sender != owner || signal.Path != managerPath {
		return
	}
	event, valid := decodeJobEvent(signal.Body)
	if !valid {
		s.lostOnce.Do(func() { close(s.lost) })
		return
	}
	if event.unit != s.unit {
		return
	}
	select {
	case s.events <- event:
	default:
		s.lostOnce.Do(func() { close(s.lost) })
	}
}

func (s *jobSignals) ownerChanged(body []any) {
	if len(body) != ownerChangedFields {
		return
	}
	name, nameOK := body[0].(string)
	oldOwner, oldOK := body[1].(string)
	newOwner, newOK := body[2].(string)
	if nameOK && oldOK && newOK && name == systemdDestination && oldOwner != newOwner {
		s.changedOnce.Do(func() { close(s.changed) })
	}
}

func decodeJobEvent(body []any) (jobEvent, bool) {
	if len(body) != jobRemovedFields {
		return jobEvent{}, false
	}
	id, idOK := body[0].(uint32)
	path, pathOK := body[1].(dbus.ObjectPath)
	unit, unitOK := body[2].(string)
	result, resultOK := body[3].(string)
	pathID, pathValid := jobPathID(path)
	if !idOK || !pathOK || !unitOK || !resultOK || !pathValid || id != pathID ||
		!validText(unit, publicservicecontrol.MaxUnitNameBytes) || !validText(result, maxNativeResultBytes) {
		return jobEvent{}, false
	}
	return jobEvent{id: id, path: path, unit: unit, result: result}, true
}

func jobPathID(path dbus.ObjectPath) (uint32, bool) {
	if len(path) > maxJobPathBytes || !path.IsValid() {
		return 0, false
	}
	text, ok := strings.CutPrefix(string(path), jobPathPrefix)
	if !ok || text == "" {
		return 0, false
	}
	id, err := strconv.ParseUint(text, 10, 32)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != text {
		return 0, false
	}
	return uint32(id), true
}

func (s *jobSignals) uncertainty() string {
	select {
	case <-s.lost:
		return "Bounded native signal queue lost completion evidence; the job may still have run"
	default:
	}
	select {
	case <-s.changed:
		return "Native manager ownership changed; completion could not be established"
	default:
	}
	return ""
}

func (s *jobSignals) matchCompletion(event jobEvent, id uint32, path dbus.ObjectPath) (string, string, bool) {
	if event.id != id || event.path != path || event.unit != s.unit {
		return "", "", false
	}
	if limitation := s.uncertainty(); limitation != "" {
		return "", limitation, true
	}
	return event.result, "", true
}

func (s *jobSignals) wait(ctx context.Context, disconnected <-chan struct{}, path dbus.ObjectPath) (string, string) {
	id, _ := jobPathID(path)
	for {
		if limitation := s.uncertainty(); limitation != "" {
			return "", limitation
		}
		// Prefer already received evidence when cancellation races completion.
		select {
		case event := <-s.events:
			if result, limitation, matched := s.matchCompletion(event, id, path); matched {
				return result, limitation
			}
			continue
		default:
		}
		select {
		case event := <-s.events:
			if result, limitation, matched := s.matchCompletion(event, id, path); matched {
				return result, limitation
			}
		case <-s.lost:
			return "", s.uncertainty()
		case <-s.changed:
			return "", s.uncertainty()
		case <-ctx.Done():
			return "", "Wait ended without native completion evidence; the job was not canceled and may still run"
		case <-disconnected:
			return "", "Native bus disconnected without completion evidence; the job may still run"
		}
	}
}

func nativeOutcome(result string) v1.ServiceControlOutcome {
	switch result {
	case "done":
		return v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_SUCCEEDED
	case "canceled":
		return v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_CANCELED
	case "timeout":
		return v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_TIMED_OUT
	default:
		// Every other native terminal label, including dependency and skipped,
		// is unsuccessful. Preserve the exact label separately for the consumer.
		return v1.ServiceControlOutcome_SERVICE_CONTROL_OUTCOME_FAILED
	}
}

func rejectedSubmission(name string) bool {
	switch name {
	case "org.freedesktop.DBus.Error.AccessDenied", "org.freedesktop.DBus.Error.AuthFailed",
		"org.freedesktop.DBus.Error.InteractiveAuthorizationRequired", "org.freedesktop.DBus.Error.ServiceUnknown",
		"org.freedesktop.DBus.Error.NameHasNoOwner", "org.freedesktop.DBus.Error.UnknownObject",
		"org.freedesktop.DBus.Error.UnknownMethod", "org.freedesktop.DBus.Error.UnknownInterface",
		"org.freedesktop.DBus.Error.InvalidArgs", "org.freedesktop.systemd1.AccessDenied",
		"org.freedesktop.systemd1.NoSuchUnit", "org.freedesktop.systemd1.UnitMasked",
		"org.freedesktop.systemd1.JobTypeNotApplicable", "org.freedesktop.systemd1.TransactionIsDestructive",
		"org.freedesktop.systemd1.TransactionOrderIsCyclic", "org.freedesktop.systemd1.TransactionJobsConflicting",
		"org.freedesktop.systemd1.OnlyByDependency", "org.freedesktop.systemd1.NotSupported",
		"org.freedesktop.systemd1.LoadFailed", "org.freedesktop.systemd1.RefuseManualStart",
		"org.freedesktop.systemd1.RefuseManualStop", "org.freedesktop.systemd1.UnitBusy",
		"org.freedesktop.systemd1.ShuttingDown":
		return true
	default:
		return false
	}
}
