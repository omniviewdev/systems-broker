package servicecontrol

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicservicecontrol "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	maxInstanceBytes     = 128
	maxOwnerBytes        = 255
	maxStateBytes        = 64
	maxNativeResultBytes = 64
	maxJobPathBytes      = 64
)

type operation struct {
	unit    string
	target  *v1.ServiceControlRef
	action  v1.ServiceControlAction
	execute bool
}

func (s *Service) prepare(request *v1.ServiceControlRequest) (operation, error) {
	if request == nil {
		return operation{}, extension.Status(v1.Code_INVALID_ARGUMENT, "service control operation is required")
	}
	switch selected := request.GetOperation().(type) {
	case *v1.ServiceControlRequest_Inspect:
		if selected.Inspect == nil {
			return operation{}, extension.Status(v1.Code_INVALID_ARGUMENT, "service inspection is required")
		}
		if err := validateSelector(
			selected.Inspect.GetManager(),
			selected.Inspect.GetScope(),
			selected.Inspect.GetUnit(),
		); err != nil {
			return operation{}, err
		}
		return operation{unit: selected.Inspect.GetUnit()}, nil
	case *v1.ServiceControlRequest_Execute:
		return s.prepareExecute(selected.Execute)
	default:
		return operation{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"exactly one service control operation is required",
		)
	}
}

func (s *Service) prepareExecute(request *v1.ServiceControlExecuteRequest) (operation, error) {
	if request == nil || request.GetTarget() == nil {
		return operation{}, extension.Status(v1.Code_INVALID_ARGUMENT, "service control target is required")
	}
	target := request.GetTarget()
	if err := validateSelector(target.GetManager(), target.GetScope(), target.GetUnit()); err != nil {
		return operation{}, err
	}
	if !validText(target.GetInstanceId(), maxInstanceBytes) || !validOwner(target.GetManagerGeneration()) {
		return operation{}, extension.Status(v1.Code_INVALID_ARGUMENT, "service control lifetime identity is invalid")
	}
	if target.GetInstanceId() != s.instanceID {
		return operation{}, extension.Status(
			v1.Code_STALE_IDENTITY,
			"service control target belongs to another broker instance",
		)
	}
	if !validAction(request.GetAction()) {
		return operation{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"known nonzero service control action is required",
		)
	}
	if !slices.Contains(s.grantedActions(target.GetUnit()), request.GetAction()) {
		return operation{}, extension.Status(
			v1.Code_POLICY_DENIED,
			"service action was not explicitly granted for this exact unit",
		)
	}
	return operation{
		unit: target.GetUnit(), action: request.GetAction(), execute: true,
		target: &v1.ServiceControlRef{
			InstanceId: target.GetInstanceId(), Manager: target.GetManager(), Scope: target.GetScope(),
			Unit: target.GetUnit(), ManagerGeneration: target.GetManagerGeneration(),
		},
	}, nil
}

func validateSelector(manager, scope, unit string) error {
	if manager != managerName || scope != systemScope {
		return extension.Status(v1.Code_UNSUPPORTED, "only systemd system-scope service control is supported")
	}
	// Reuse the public policy's canonical exact-name rules. Inspection does not
	// inherit this synthetic action: only the service's deep-stored grants count.
	grant := publicservicecontrol.Grant{
		Manager: manager, Scope: scope, Units: []string{unit},
		Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START},
	}
	if err := publicservicecontrol.ValidateGrants([]publicservicecontrol.Grant{grant}); err != nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "canonical exact native unit name is required")
	}
	return nil
}

func validAction(action v1.ServiceControlAction) bool {
	return action >= v1.ServiceControlAction_SERVICE_CONTROL_ACTION_START &&
		action <= v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RELOAD
}

func validText(value string, limit int) bool {
	if value == "" || len(value) > limit || !utf8.ValidString(value) {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}

func validOwner(owner string) bool {
	if !validText(owner, maxOwnerBytes) || !strings.HasPrefix(owner, ":") {
		return false
	}
	remaining := owner[1:]
	hadSeparator := false
	for {
		part, tail, found := strings.Cut(remaining, ".")
		if part == "" {
			return false
		}
		for _, character := range part {
			if character != '_' && character != '-' &&
				(character < 'a' || character > 'z') &&
				(character < 'A' || character > 'Z') &&
				(character < '0' || character > '9') {
				return false
			}
		}
		if !found {
			return hadSeparator
		}
		hadSeparator = true
		remaining = tail
	}
}

func safeError(err error, operation string) error {
	if status, ok := errors.AsType[*extension.Error](err); ok {
		return status
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, context.Canceled):
		code = v1.Code_CANCELLED
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		code = v1.Code_DEADLINE_EXCEEDED
	case errors.Is(err, os.ErrPermission):
		code = v1.Code_PERMISSION_DENIED
	}
	// Do not expose arbitrary native error strings, paths or D-Bus error bodies.
	return extension.Status(code, "%s failed", operation)
}
