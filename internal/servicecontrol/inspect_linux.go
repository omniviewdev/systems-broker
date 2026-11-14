//go:build linux

package servicecontrol

import (
	"context"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func (s *Service) inspectNative(
	ctx context.Context,
	conn *dbus.Conn,
	unit, expectedOwner string,
) (*v1.ServiceControlInspectResult, error) {
	owner, err := managerOwner(ctx, conn)
	if err != nil {
		return nil, err
	}
	if expectedOwner != "" && owner != expectedOwner {
		return nil, staleManager()
	}
	path, err := resolveUnit(ctx, conn, owner, unit)
	if err != nil {
		return nil, err
	}
	result := &v1.ServiceControlInspectResult{
		Reference: &v1.ServiceControlRef{
			InstanceId: s.instanceID, Manager: managerName, Scope: systemScope,
			Unit: unit, ManagerGeneration: owner,
		},
		AllowedActions: slices.Clone(s.grantedActions(unit)),
	}
	result.LoadState = inspectState(ctx, conn, owner, path, "LoadState", result)
	result.ActiveState = inspectState(ctx, conn, owner, path, "ActiveState", result)
	result.SubState = inspectState(ctx, conn, owner, path, "SubState", result)
	if strings.HasSuffix(unit, ".service") {
		value, readErr := readProperty(ctx, conn, owner, path, serviceInterface, "MainPID")
		if pid, valid := value.(uint32); readErr == nil && valid {
			result.MainPid = &pid
		} else {
			result.Limitations = append(result.GetLimitations(), "Native MainPID property is unavailable")
		}
	}
	// Recheck both canonical object identity and the well-known name owner after
	// reading optional properties; do not issue a reference from a torn lifetime.
	if err = verifyUnitID(ctx, conn, owner, path, unit); err != nil {
		return nil, err
	}
	if err = verifyOwner(ctx, conn, owner); err != nil {
		return nil, err
	}
	return result, nil
}

func inspectState(
	ctx context.Context,
	conn *dbus.Conn,
	owner string,
	path dbus.ObjectPath,
	property string,
	result *v1.ServiceControlInspectResult,
) *string {
	value, err := readProperty(ctx, conn, owner, path, unitInterface, property)
	state, valid := value.(string)
	if err != nil || !valid || !validText(state, maxStateBytes) {
		result.Limitations = append(
			result.GetLimitations(),
			"Native "+property+" property is unavailable or outside bounds",
		)
		return nil
	}
	return &state
}
