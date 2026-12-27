//go:build linux

package services

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxprocess"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ServiceProcesses reads the specified canonical unit's native cgroup only.
func ServiceProcesses(ctx context.Context, req *v1.ServiceProcessesRequest) (*v1.ServiceProcessesSnapshot, error) {
	if req.GetManager() != managerSystemd {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "Linux service processes require the systemd system manager")
	}
	var peer serviceBusPeer
	conn, err := openServiceBus(ctx, ctx, nil, &peer)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if peer.err != nil {
		return nil, busError(ctx, peer.err, "identify system bus peer")
	}
	manager, err := bindUnitManager(ctx, conn)
	if err != nil {
		return nil, err
	}
	if gen := req.GetManagerGeneration(); gen != "" && gen != manager.generation {
		return nil, extension.Status(v1.Code_STALE_IDENTITY, "selected systemd manager generation changed")
	}
	// The D-Bus peer's PID namespace is independently checked against procfs
	// by the cgroup reader. Require the canonical system manager in that bus.
	var pid uint32
	if err = conn.BusObject().
		CallWithContext(ctx, busInterface+".GetConnectionUnixProcessID", dbus.FlagNoAutoStart, manager.owner).
		Store(&pid); err != nil {
		return nil, busError(ctx, err, "identify selected systemd manager")
	}
	if pid != 1 {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"systemd service membership requires PID 1 in the system bus PID namespace",
		)
	}
	out := &v1.ServiceProcessesSnapshot{
		Manager: req.GetManager(), Scope: req.GetScope(), Name: req.GetName(),
		ManagerGeneration: manager.generation, Source: serviceprocesses.SystemdCgroup,
	}
	err = verifySystemdMembership(
		func() (systemdMembershipUnit, error) { return manager.readMembershipUnit(ctx, req.GetName()) },
		func(unit systemdMembershipUnit) error {
			return linuxprocess.ReadServiceCgroup(
				ctx,
				out,
				unit.group,
				unit.id,
				hex.EncodeToString(unit.invocation[:]),
				peer.pid,
			)
		},
		func() error { return manager.verify(ctx) },
	)
	if err != nil {
		return nil, err
	}
	return out, nil
}

type systemdMembershipUnit struct {
	object     dbus.ObjectPath
	group      string
	id         uint64
	invocation [16]byte
}

func verifySystemdMembership(
	readUnit func() (systemdMembershipUnit, error),
	readGroup func(systemdMembershipUnit) error,
	verifyManager func() error,
) error {
	before, err := readUnit()
	if err != nil {
		return err
	}
	if err = readGroup(before); err != nil {
		return err
	}
	after, err := readUnit()
	if err != nil {
		return err
	}
	if before != after {
		return extension.Status(
			v1.Code_STALE_IDENTITY,
			"selected systemd invocation or cgroup changed during membership observation",
		)
	}
	return verifyManager()
}

func (m *unitManager) readMembershipUnit(ctx context.Context, name string) (systemdMembershipUnit, error) {
	var out systemdMembershipUnit
	if err := m.conn.Object(m.owner, systemdManagerPath).
		CallWithContext(ctx, unitManagerInterface+".GetUnit", dbus.FlagNoAutoStart, name).
		Store(&out.object); err != nil {
		return out, busError(ctx, err, "resolve selected systemd service")
	}
	if !out.object.IsValid() || !strings.HasPrefix(string(out.object), unitObjectPrefix) {
		return out, extension.Status(v1.Code_STALE_IDENTITY, "invalid selected systemd service object")
	}
	object := m.conn.Object(m.owner, out.object)
	actual, err := membershipProperty[string](ctx, object, unitInterface, "Id")
	if err != nil {
		return out, err
	}
	if actual != name {
		return out, extension.Status(v1.Code_STALE_IDENTITY, "selected systemd service name is not canonical")
	}
	if out.group, err = membershipProperty[string](ctx, object, serviceInterface, "ControlGroup"); err != nil {
		return out, err
	}
	if out.id, err = membershipProperty[uint64](ctx, object, serviceInterface, "ControlGroupId"); err != nil {
		return out, err
	}
	invocation, err := membershipProperty[[]byte](ctx, object, unitInterface, "InvocationID")
	if err != nil {
		return out, err
	}
	if len(invocation) != len(out.invocation) {
		return out, extension.Status(v1.Code_DATA_GAP, "selected systemd service has invalid invocation identity")
	}
	copy(out.invocation[:], invocation)
	if out.group == "" && out.id != 0 || out.group != "" && (out.id == 0 || out.invocation == [16]byte{}) {
		return out, extension.Status(v1.Code_DATA_GAP, "selected systemd service cgroup identity is incomplete")
	}
	return out, nil
}

func membershipProperty[T any](ctx context.Context, object dbus.BusObject, iface, name string) (T, error) {
	var zero T
	bounded, cancel := context.WithTimeout(ctx, propertyTimeout)
	defer cancel()
	var property dbus.Variant
	if err := object.CallWithContext(bounded, busInterface+".Properties.Get", dbus.FlagNoAutoStart, iface, name).
		Store(&property); err != nil {
		if remote, ok := errors.AsType[dbus.Error](
			err,
		); ok &&
			remote.Name == "org.freedesktop.DBus.Error.UnknownProperty" {
			return zero, extension.Status(
				v1.Code_UNSUPPORTED,
				"systemd does not expose required service membership property %s",
				name,
			)
		}
		return zero, busError(bounded, err, "read selected systemd membership property")
	}
	value, ok := property.Value().(T)
	if !ok {
		return zero, extension.Status(
			v1.Code_DATA_GAP,
			"systemd returned an invalid service membership property %s",
			name,
		)
	}
	return value, nil
}
