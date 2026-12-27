//go:build linux

package services

import (
	"context"
	"encoding/hex"
	"math"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"

	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
)

// SystemdState carries one sampled state and the manager-local markers used to
// distinguish activations. Monotonic values must not be compared across managers.
type SystemdState struct {
	Active, Sub               *string
	Change, ActiveEnter, Exit *uint64
	Invocation                [16]byte
	InvocationKnown, Coherent bool
}

// SystemdEvidence is the whitelisted state of one already-resolved unit.
type SystemdEvidence struct {
	SystemdState

	LoadState, Result, InvocationID                   *string
	MainPID                                           *uint32
	ExitCode, ExitStatus                              *int32
	ExitRealtime, ChangeRealtime, ActiveEnterRealtime *uint64
	MainProcessRowID                                  string
	Limitations                                       []string
}

type systemdProperties struct {
	read  func(iface, property string) (any, error)
	notes *[]string
}

// ReadSystemdState samples only the fields required for restart observation.
func ReadSystemdState(read func(iface, property string) (any, error)) SystemdState {
	r := systemdProperties{read: read}
	return r.state(true, nil)
}

// InspectSystemdEvidence reads a bounded property whitelist. The caller
// revalidates the unit name and manager after this observation.
func InspectSystemdEvidence(ctx context.Context, conn *dbus.Conn, owner string, busPeer uint32, service bool,
	read func(iface, property string) (any, error),
) SystemdEvidence {
	var out SystemdEvidence
	r := systemdProperties{read: read, notes: &out.Limitations}
	out.LoadState = r.text(unitInterface, "LoadState")
	out.SystemdState = r.state(service, func() {
		out.ChangeRealtime = r.realtime(unitInterface, "StateChangeTimestamp")
		out.ActiveEnterRealtime = r.realtime(unitInterface, "ActiveEnterTimestamp")
		if service {
			out.Result = r.text(serviceInterface, "Result")
			out.ExitCode, out.ExitStatus, out.ExitRealtime = r.exit()
			out.MainPID, out.MainProcessRowID = r.mainProcess(ctx, conn, owner, busPeer)
		}
	})
	if !out.Coherent {
		// No combination of these values can be attributed to a single sampled state.
		out.Active, out.Sub = nil, nil
		out.Result, out.MainPID = nil, nil
		out.ExitCode, out.ExitStatus, out.ExitRealtime = nil, nil, nil
		out.ChangeRealtime, out.ActiveEnterRealtime = nil, nil
		out.MainProcessRowID = ""
	} else if out.Invocation != ([16]byte{}) {
		out.InvocationID = new(hex.EncodeToString(out.Invocation[:]))
	}
	return out
}

func (r systemdProperties) state(service bool, capture func()) SystemdState {
	const stamp = "StateChangeTimestampMonotonic"
	out := SystemdState{Change: systemdProperty[uint64](r, unitInterface, stamp)}
	if service {
		out.Invocation, out.InvocationKnown = r.invocation()
	}
	out.Active = r.text(unitInterface, "ActiveState")
	out.Sub = r.text(unitInterface, "SubState")
	if service && out.Active != nil && *out.Active == "failed" {
		out.Exit = systemdProperty[uint64](r, serviceInterface, "ExecMainExitTimestampMonotonic")
	}
	out.ActiveEnter = systemdProperty[uint64](r, unitInterface, "ActiveEnterTimestampMonotonic")
	if capture != nil {
		capture()
	}
	changed := false
	if service {
		after, known := r.invocation()
		changed = known != out.InvocationKnown || after != out.Invocation
	}
	after := systemdProperty[uint64](r, unitInterface, stamp)
	out.Coherent = !changed && out.Change != nil && after != nil && *out.Change == *after
	if !out.Coherent {
		r.note("Native unit state changed or could not be revalidated during inspection")
	}
	return out
}

func (r systemdProperties) exit() (*int32, *int32, *uint64) {
	const stamp = "ExecMainExitTimestampMonotonic"
	before := systemdProperty[uint64](r, serviceInterface, stamp)
	if before == nil || *before == 0 || *before == math.MaxUint64 {
		return nil, nil, nil
	}
	code := systemdProperty[int32](r, serviceInterface, "ExecMainCode")
	status := systemdProperty[int32](r, serviceInterface, "ExecMainStatus")
	realtime := r.realtime(serviceInterface, "ExecMainExitTimestamp")
	after := systemdProperty[uint64](r, serviceInterface, stamp)
	if after == nil || *before != *after {
		r.note("Native service exit changed during inspection")
		return nil, nil, nil
	}
	if code == nil || *code <= 0 || status == nil {
		return nil, nil, realtime
	}
	return code, status, realtime
}

func (r systemdProperties) mainProcess(
	ctx context.Context,
	conn *dbus.Conn,
	owner string,
	busPeer uint32,
) (*uint32, string) {
	pid := systemdProperty[uint32](r, serviceInterface, "MainPID")
	if pid == nil || *pid == 0 {
		return pid, ""
	}
	if busPeer == 0 {
		r.note("Native main process lifetime could not be verified")
		return pid, ""
	}
	group := systemdProperty[string](r, serviceInterface, "ControlGroup")
	id := systemdProperty[uint64](r, serviceInterface, "ControlGroupId")
	var row string
	if group != nil && *group != "" && id != nil && *id != 0 {
		bounded, cancel := context.WithTimeout(ctx, propertyTimeout)
		defer cancel()
		var managerPID uint32
		if err := conn.BusObject().
			CallWithContext(bounded, busInterface+".GetConnectionUnixProcessID", dbus.FlagNoAutoStart, owner).
			Store(&managerPID); err == nil &&
			managerPID == 1 {
			row = linuxprocess.ReadServiceMainRow(bounded, *group, *id, *pid, busPeer)
		}
	}
	if row != "" {
		afterGroup := systemdProperty[string](r, serviceInterface, "ControlGroup")
		afterID := systemdProperty[uint64](r, serviceInterface, "ControlGroupId")
		if afterGroup == nil || afterID == nil || *group != *afterGroup || *id != *afterID {
			row = ""
		}
	}
	afterPID := systemdProperty[uint32](r, serviceInterface, "MainPID")
	if afterPID == nil || *afterPID != *pid {
		r.note("Native MainPID changed during inspection")
		return nil, ""
	}
	if row == "" {
		r.note("Native main process lifetime could not be verified")
	}
	return pid, row
}

func (r systemdProperties) invocation() ([16]byte, bool) {
	var out [16]byte
	value := systemdProperty[[]byte](r, unitInterface, "InvocationID")
	if value == nil {
		return out, false
	}
	if len(*value) != len(out) {
		r.note("Native InvocationID has invalid length")
		return out, false
	}
	copy(out[:], *value)
	return out, true
}

func (r systemdProperties) text(iface, name string) *string {
	value := systemdProperty[string](r, iface, name)
	if value != nil {
		if len(*value) == 0 || len(*value) > 128 || !utf8.ValidString(*value) {
			r.note(name + " is outside bounds")
			return nil
		}
		for _, ch := range *value {
			if unicode.IsControl(ch) {
				r.note(name + " is outside bounds")
				return nil
			}
		}
	}
	return value
}

func (r systemdProperties) realtime(iface, name string) *uint64 {
	value := systemdProperty[uint64](r, iface, name)
	if value == nil || *value == 0 {
		return nil
	}
	if *value > uint64(math.MaxInt64/int64(time.Microsecond)) {
		r.note(name + " is outside bounds")
		return nil
	}
	return value
}

func systemdProperty[T any](r systemdProperties, iface, name string) *T {
	value, err := r.read(iface, name)
	if typed, ok := value.(T); err == nil && ok {
		return &typed
	}
	if r.notes != nil {
		*r.notes = append(*r.notes, name+" unavailable")
	}
	return nil
}

func (r systemdProperties) note(text string) {
	if r.notes != nil {
		*r.notes = append(*r.notes, text)
	}
}
