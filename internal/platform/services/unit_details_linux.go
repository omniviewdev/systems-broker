//go:build linux

package services

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const propertyRequires = "Requires"

const (
	microsecondsPerSecond     = 1_000_000
	nanosecondsPerMicrosecond = 1_000
)

const maxDetailRelationships = 128

func (m *unitManager) attachDetails(ctx context.Context, batch *v1.Batch, unit *v1.ServiceUnit, busPeer uint32) error {
	var path dbus.ObjectPath
	if err := m.conn.Object(m.owner, systemdManagerPath).
		CallWithContext(ctx, unitManagerInterface+".GetUnit", dbus.FlagNoAutoStart, unit.GetName()).
		Store(&path); err != nil {
		return busError(ctx, err, "resolve selected systemd unit")
	}
	if !path.IsValid() || !strings.HasPrefix(string(path), unitObjectPrefix) {
		return extension.Status(v1.Code_STALE_IDENTITY, "invalid selected systemd unit object")
	}
	reader := unitDetailReader{ctx: ctx, object: m.conn.Object(m.owner, path), details: &v1.ServiceUnitDetails{}}
	details := reader.details
	details.Requires = reader.relations(propertyRequires)
	details.Wants = reader.relations("Wants")
	service := unit.GetKind() == unitKindService
	evidence := InspectSystemdEvidence(ctx, m.conn, m.owner, busPeer, service, reader.read)
	if evidence.LoadState != nil {
		unit.LoadState = *evidence.LoadState
	}
	if evidence.Active != nil {
		unit.ActiveState = *evidence.Active
	}
	if evidence.Sub != nil {
		unit.SubState = *evidence.Sub
	}
	details.StateChangeRealtimeUs = evidence.ChangeRealtime
	details.ActiveEnterRealtimeUs = evidence.ActiveEnterRealtime
	details.Limitations = append(details.Limitations, evidence.Limitations...)
	switch unit.GetKind() {
	case unitKindService:
		details.ServiceType = reader.text(serviceInterface, "Type")
		details.MainPid, details.Result = evidence.MainPID, evidence.Result
		details.ExecMainCode, details.ExecMainStatus = evidence.ExitCode, evidence.ExitStatus
		details.ExecMainExitRealtimeUs, details.InvocationId = evidence.ExitRealtime, evidence.InvocationID
		details.MainProcessRowId = evidence.MainProcessRowID
	case "timer":
		details.Triggers = reader.relations("Triggers")
		details.Result = reader.text(timerInterface, "Result")
		details.NextElapseRealtimeUs = reader.timerTime("NextElapseUSecRealtime")
		details.NextElapseMonotonicUs = reader.timerTime("NextElapseUSecMonotonic")
		details.LastTriggerRealtimeUs = reader.timerTime("LastTriggerUSec")
		if details.NextElapseMonotonicUs != nil {
			details.NextElapseEstimatedRealtimeUs = estimateRealtime(details.GetNextElapseMonotonicUs())
		}
	}
	// A removed unit must not return the unrelated properties of a reused
	// object path. No selector can load a unit or request extra properties.
	actual := unitProperty[string](&reader, unitInterface, "Id")
	if reader.err != nil {
		return reader.err
	}
	if actual == nil || *actual != unit.GetName() {
		return extension.Status(v1.Code_STALE_IDENTITY, "selected systemd unit identity could not be confirmed")
	}
	unit.Details = details
	if len(details.GetLimitations()) != 0 {
		partial(batch, "Some selected systemd properties are unavailable or bounded")
	}
	return nil
}

type unitDetailReader struct {
	ctx     context.Context
	object  dbus.BusObject
	details *v1.ServiceUnitDetails
	err     error
}

func (r *unitDetailReader) read(iface, name string) (any, error) {
	if r.err != nil {
		return nil, r.err
	}
	if err := r.ctx.Err(); err != nil {
		r.err = err
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.ctx, propertyTimeout)
	defer cancel()
	var property dbus.Variant
	// Never GetAll(Service): it also reads environment and exec configuration.
	err := r.object.CallWithContext(ctx, busInterface+".Properties.Get", dbus.FlagNoAutoStart, iface, name).
		Store(&property)
	if err != nil {
		native := busError(ctx, err, "read selected systemd unit property")
		if status, ok := errors.AsType[*extension.Error](native); ok && status.Code == v1.Code_RESOURCE_GONE {
			r.err = native
			return nil, native
		}
		return nil, native
	}
	return property.Value(), nil
}

func unitProperty[T any](r *unitDetailReader, iface, name string) *T {
	raw, err := r.read(iface, name)
	value, ok := raw.(T)
	if err != nil || !ok {
		if r.err == nil {
			r.unavailable(name)
		}
		return nil
	}
	return &value
}

func (r *unitDetailReader) unavailable(name string) {
	r.details.Limitations = append(r.details.GetLimitations(), name+" unavailable")
}

func (r *unitDetailReader) text(iface, name string) *string {
	value := unitProperty[string](r, iface, name)
	if value != nil && (len(*value) > 128 || !utf8.ValidString(*value) || strings.IndexByte(*value, 0) >= 0) {
		r.unavailable(name)
		return nil
	}
	return value
}

func (r *unitDetailReader) relations(name string) []string {
	value := unitProperty[[]string](r, unitInterface, name)
	if value == nil {
		return nil
	}
	names := *value
	if len(names) > maxDetailRelationships {
		r.details.Limitations = append(r.details.GetLimitations(), name+" exceeded relationship limit")
		names = names[:maxDetailRelationships]
	}
	for _, item := range names {
		if len(item) > servicecontrol.MaxUnitNameBytes || !strings.Contains(item, ".") ||
			!utf8.ValidString(item) || strings.IndexByte(item, 0) >= 0 {
			r.unavailable(name)
			return nil
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func (r *unitDetailReader) timerTime(name string) *uint64 {
	value := unitProperty[uint64](r, timerInterface, name)
	if value == nil || *value == 0 || *value == math.MaxUint64 {
		return nil
	}
	return value
}

func estimateRealtime(deadline uint64) *uint64 {
	// systemd exports NextElapseUSecMonotonic normalized to CLOCK_MONOTONIC.
	var clock unix.Timespec
	if unix.ClockGettime(unix.CLOCK_MONOTONIC, &clock) != nil {
		return nil
	}
	realtime := time.Now().UnixMicro()
	monotonic := clock.Sec*microsecondsPerSecond + clock.Nsec/nanosecondsPerMicrosecond
	delta := realtime - monotonic
	if delta <= 0 {
		return nil
	}
	offset := uint64(delta)
	if deadline > math.MaxInt64-offset {
		return nil
	}
	projected := deadline + offset
	return &projected
}
