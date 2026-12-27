// Package servicecontrol provides independently authorized native unit operations.
package servicecontrol

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicservicecontrol "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	managerName         = "systemd"
	systemScope         = "system"
	maxOperations       = 4
	defaultWait         = 10 * time.Second
	maxWait             = 30 * time.Second
	maxResultBytes      = 8 << 10
	maxBusIdentityBytes = 32
	// Reserve the complete bounded submission/outcome evidence before mutation.
	// Post-operation state is optional and may be omitted to fit the caller budget.
	executeEvidenceBytes = 2 << 10
)

// Options supplies explicit unit grants and the owning broker instance identity.
// Empty Grants permits inspection only; it never permits native mutation.
type Options struct {
	Grants     []publicservicecontrol.Grant
	InstanceID string
}

// Service owns admitted operations and their private native bus connections.
// It never owns units or cancels jobs when a caller stops waiting.
type Service struct {
	mu                 sync.Mutex
	workers            sync.WaitGroup
	ctx                context.Context
	cancel             context.CancelFunc
	closedDone         chan struct{}
	grants             []publicservicecontrol.Grant
	instanceID         string
	busID              string
	busLifetimeChanged bool
	active             int
	closed             bool
}

// New takes a deep policy snapshot without connecting to or loading native units.
// Unavailable native facilities remain a capability, not a broker startup failure.
func New(ctx context.Context, options Options) (*Service, error) {
	if ctx == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "service control context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, safeError(err, "create service control")
	}
	if !validText(options.InstanceID, maxInstanceBytes) {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "valid broker instance identity is required")
	}
	if err := publicservicecontrol.ValidateGrants(options.Grants); err != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid service control grants")
	}
	grants := make([]publicservicecontrol.Grant, len(options.Grants))
	for index, grant := range options.Grants {
		grants[index] = publicservicecontrol.Grant{
			Manager: grant.Manager, Scope: grant.Scope, AllSystemServices: grant.AllSystemServices,
			Units: slices.Clone(grant.Units), Actions: slices.Clone(grant.Actions),
		}
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	return &Service{
		ctx: serviceCtx, cancel: cancel, closedDone: make(chan struct{}),
		grants: grants, instanceID: options.InstanceID,
	}, nil
}

// Handle emits one matching result. Execute preserves uncertainty after a native
// call starts, including caller cancellation; stopping the wait never undoes it.
func (s *Service) Handle(
	ctx context.Context,
	request *v1.ServiceControlRequest,
	budget int,
	emit func(*v1.ServiceControlResult) error,
) error {
	if ctx == nil || emit == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "service control context and result emitter are required")
	}
	operation, err := s.prepare(request)
	if err != nil {
		return err
	}
	if budget <= 0 || operation.execute && budget < executeEvidenceBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "service control result budget is insufficient")
	}
	budget = min(budget, maxResultBytes)
	if err = s.admit(); err != nil {
		return err
	}
	defer s.release()
	workCtx, cancel := s.workContext(ctx)
	defer cancel()
	if err = workCtx.Err(); err != nil {
		return safeError(err, "begin service control")
	}
	result, err := s.nativeHandle(workCtx, operation)
	if err != nil {
		return err
	}
	fitResult(result, budget)
	if proto.Size(result) > budget {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "service control result exceeds encoded byte budget")
	}
	return emit(result)
}

// Capability reports the real native facility separately from broker grants.
// An available facility does not promise the caller native mutation permission.
func (s *Service) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id:           "service.control",
			Version:      "1",
			Domain:       "services",
			Mode:         "unary",
			Description:  "Explicitly granted native systemd operations with separate submission, job, and recovery evidence",
			Platforms:    []string{"linux"},
			Operations:   []v1.Operation{v1.Operation_OPERATION_SERVICE_CONTROL},
			Facilities:   []string{"systemd system-bus D-Bus API"},
			Privileges:   []string{"explicit broker policy and independent native manage-units permission"},
			Dependencies: []string{"org.freedesktop.systemd1 on the local system bus"},
			Cost:         "four admitted operations, ten-second default and thirty-second maximum wait",
			Sensitivity:  "unit names, native state and explicitly requested unit side effects",
			Fallback:     "No shell, interactive authorization, elevation, job cancellation or automatic retry",
		},
		Source: "native.systemd.service-control", Status: v1.CapabilityStatus_AVAILABLE,
	}
	if ctx == nil {
		setCapabilityError(
			capability,
			extension.Status(v1.Code_INVALID_ARGUMENT, "service control context is required"),
		)
		return capability
	}
	if err := s.admit(); err != nil {
		setCapabilityError(capability, err)
		return capability
	}
	defer s.release()
	workCtx, cancel := s.workContext(ctx)
	defer cancel()
	busID, err := nativeCapability(workCtx)
	if err == nil {
		err = s.pinBusIdentity(busID)
	}
	if err != nil {
		setCapabilityError(capability, err)
	} else if len(s.grants) == 0 {
		capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		capability.Reason = "No service actions were explicitly granted; read-only inspection remains available"
		capability.Remediation = "Explicitly grant exact units or restart of eligible system services at broker startup"
	}
	return capability
}

// Close revokes admission, interrupts owned native waits, and releases their buses.
// Native jobs already submitted keep running under the native manager's ownership.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.closedDone
		return nil
	}
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	s.workers.Wait()
	close(s.closedDone)
	return nil
}

func (s *Service) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return extension.Status(v1.Code_CANCELLED, "service control is closed")
	}
	if s.active >= maxOperations {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "service control operation limit reached")
	}
	s.active++
	s.workers.Add(1)
	return nil
}

func (s *Service) release() {
	s.mu.Lock()
	s.active--
	s.mu.Unlock()
	s.workers.Done()
}

func (s *Service) workContext(ctx context.Context) (context.Context, context.CancelFunc) {
	wait := defaultWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(time.Until(deadline), maxWait)
	}
	bounded, cancel := context.WithTimeout(ctx, wait)
	stop := context.AfterFunc(s.ctx, cancel)
	return bounded, func() {
		stop()
		cancel()
	}
}

func (s *Service) grantedActions(unit string) []v1.ServiceControlAction {
	for _, grant := range s.grants {
		if slices.Contains(grant.Units, unit) ||
			grant.AllSystemServices && publicservicecontrol.IsExactServiceUnit(unit) {
			return grant.Actions
		}
	}
	return nil
}

func (s *Service) pinBusIdentity(id string) error {
	if len(id) != maxBusIdentityBytes {
		return extension.Status(v1.Code_TRANSPORT, "native system bus returned an invalid lifetime identity")
	}
	for _, character := range id {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return extension.Status(v1.Code_TRANSPORT, "native system bus returned an invalid lifetime identity")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.busID == "" {
		s.busID = id
	} else if s.busID != id {
		s.busLifetimeChanged = true
	}
	if s.busLifetimeChanged {
		// Unique owner names can be reused after a daemon restart. The frozen
		// reference carries the owner, not a second bus ID, so never re-admit
		// this broker lifetime after replacement, even if an old ID reappears.
		return extension.Status(
			v1.Code_STALE_IDENTITY,
			"native system bus lifetime changed; restart the broker before service control",
		)
	}
	return nil
}

func fitResult(result *v1.ServiceControlResult, budget int) {
	execution := result.GetExecute()
	if execution != nil && proto.Size(result) > budget && execution.GetAfter() != nil {
		execution.After = nil
		switch execution.GetRecovery() {
		case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_RUNNING,
			v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_FAILED_AGAIN:
			execution.Recovery = v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNAVAILABLE
		case v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNSPECIFIED,
			v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_TIMED_OUT,
			v1.ServiceControlRecovery_SERVICE_CONTROL_RECOVERY_UNAVAILABLE:
		}
		execution.Limitations = append(
			execution.GetLimitations(),
			"Fresh post-operation state omitted to fit the result budget",
		)
	}
}

func setCapabilityError(capability *v1.Capability, err error) {
	capability.Status = v1.CapabilityStatus_FAILED
	capability.Reason = err.Error()
	capability.Remediation = "Use the local Linux systemd system bus with native access; no elevation is attempted"
	if status, ok := errors.AsType[*extension.Error](err); ok {
		switch status.Code {
		case v1.Code_UNSUPPORTED:
			capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
		case v1.Code_POLICY_DENIED:
			capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		case v1.Code_PERMISSION_DENIED:
			capability.Status = v1.CapabilityStatus_CAP_PERMISSION_DENIED
		case v1.Code_RESOURCE_EXHAUSTED:
			capability.Status = v1.CapabilityStatus_RESOURCE_LIMIT
		case v1.Code_CANCELLED:
			capability.Status = v1.CapabilityStatus_DISABLED
		case v1.Code_OK, v1.Code_INVALID_ARGUMENT, v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE,
			v1.Code_STALE_IDENTITY, v1.Code_DEADLINE_EXCEEDED, v1.Code_INTERNAL, v1.Code_TRANSPORT,
			v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
			// Other safe failures do not establish native availability.
		}
	}
}
