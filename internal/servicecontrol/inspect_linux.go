//go:build linux

package servicecontrol

import (
	"context"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/services"
)

func (s *Service) inspectNative(
	ctx context.Context,
	conn *dbus.Conn,
	busPeer uint32,
	unit string,
) (*v1.ServiceControlInspectResult, error) {
	owner, err := managerOwner(ctx, conn)
	if err != nil {
		return nil, err
	}
	path, err := resolveUnit(ctx, conn, owner, unit)
	if err != nil {
		return nil, err
	}
	result, _, err := s.inspectResolved(ctx, conn, busPeer, owner, path, unit)
	return result, err
}

func (s *Service) inspectResolved(
	ctx context.Context,
	conn *dbus.Conn,
	busPeer uint32,
	owner string,
	path dbus.ObjectPath,
	unit string,
) (*v1.ServiceControlInspectResult, services.SystemdState, error) {
	read := systemdReader(ctx, conn, owner, path)
	evidence := services.InspectSystemdEvidence(ctx, conn, owner, busPeer, strings.HasSuffix(unit, ".service"), read)
	result := &v1.ServiceControlInspectResult{
		Reference: &v1.ServiceControlRef{
			InstanceId: s.instanceID, Manager: managerName, Scope: systemScope,
			Unit: unit, ManagerGeneration: owner,
		},
		LoadState: evidence.LoadState, ActiveState: evidence.Active, SubState: evidence.Sub, MainPid: evidence.MainPID,
		Result: evidence.Result, ExecMainCode: evidence.ExitCode, ExecMainStatus: evidence.ExitStatus,
		ExecMainExitRealtimeUs: evidence.ExitRealtime, StateChangeRealtimeUs: evidence.ChangeRealtime,
		ActiveEnterRealtimeUs: evidence.ActiveEnterRealtime, InvocationId: evidence.InvocationID,
		MainProcessRowId: evidence.MainProcessRowID, Limitations: evidence.Limitations,
	}
	if !s.hasWideRestartGrant() || result.GetLoadState() == "loaded" {
		result.AllowedActions = slices.Clone(s.grantedActions(unit))
	}
	// Recheck both canonical object identity and the well-known name owner after
	// reading optional properties; do not issue a reference from a torn lifetime.
	if err := verifyUnitID(ctx, conn, owner, path, unit); err != nil {
		return nil, services.SystemdState{}, err
	}
	if err := verifyOwner(ctx, conn, owner); err != nil {
		return nil, services.SystemdState{}, err
	}
	return result, evidence.SystemdState, nil
}

func systemdReader(
	ctx context.Context,
	conn *dbus.Conn,
	owner string,
	path dbus.ObjectPath,
) func(string, string) (any, error) {
	return func(iface, name string) (any, error) {
		return readProperty(ctx, conn, owner, path, iface, name)
	}
}

func (s *Service) hasWideRestartGrant() bool {
	return len(s.grants) == 1 && s.grants[0].AllSystemServices
}
