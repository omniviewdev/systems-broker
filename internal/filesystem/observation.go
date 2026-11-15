package filesystem

import (
	"context"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Observe emits native directory invalidations outside telemetry and history.
// Cancellation stops delivery promptly; native ownership remains charged until teardown completes.
func (s *Service) Observe(
	ctx context.Context,
	request *v1.FilesystemObserveRequest,
	maxResultBytes int,
	emit func(*v1.Batch) error,
) error {
	if ctx == nil || emit == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem observation context and emitter are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	budget, err := resultBudget(maxResultBytes)
	if err != nil {
		return err
	}
	root, err := s.prepareObservation(request)
	if err != nil {
		return err
	}
	backend, supported := root.native.(nativeObservationRoot)
	if !supported {
		return extension.Status(
			v1.Code_UNSUPPORTED,
			"native filesystem directory observation is unavailable for this root",
		)
	}
	source, err := s.reserveObservation(ctx, request.GetTarget(), budget, emit)
	if err != nil {
		return err
	}
	go s.controlObservation(source, backend)
	select {
	case err = <-source.result:
		return source.outcome(err)
	case <-source.ctx.Done():
		select {
		case err = <-source.result:
			return source.outcome(err)
		default:
		}
		return source.outcome(source.ctx.Err())
	}
}

// ObservationCapability separates native attachment support from startup authority.
func (s *Service) ObservationCapability() *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: "filesystem.observe", Version: "1", Domain: filesystemDomain, Mode: "stream",
			Description: "Native immediate-directory invalidation beneath separately granted filesystem roots",
			Platforms:   []string{"darwin", "linux"},
			Operations:  []v1.Operation{v1.Operation_OPERATION_FILESYSTEM_OBSERVE},
			Sensitivity: "Native directory identity and separately authorized metadata invalidation",
		},
		Status: v1.CapabilityStatus_AVAILABLE, Source: "native.filesystem.observe",
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		capability.Status = v1.CapabilityStatus_DISABLED
		capability.Reason = "Filesystem service is closed"
		return capability
	}
	allowed, supported := false, false
	for _, root := range s.rootOrder {
		if root.observeMetadata {
			allowed = true
			if available, _ := observationSupport(root); available {
				supported = true
			}
		}
	}
	if !allowed {
		capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		capability.Reason = "No filesystem roots have explicit metadata observation authority"
		capability.Remediation = "Grant metadata observation for selected filesystem roots at broker startup"
	} else if !supported {
		capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
		capability.Reason = "Native directory observation is unavailable for the granted roots"
	}
	return capability
}

func (s *Service) prepareObservation(request *v1.FilesystemObserveRequest) (*heldRoot, error) {
	if request == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem observation request is required")
	}
	if request.GetContractVersion() != observationContractVersion {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "filesystem observation requires contract version 1")
	}
	target := request.GetTarget()
	if target == nil || target.GetRoot() == nil || target.GetPath() == nil {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem observation target, root, and exact path are required",
		)
	}
	if len(request.ProtoReflect().GetUnknown()) != 0 || len(target.ProtoReflect().GetUnknown()) != 0 ||
		len(
			target.GetRoot().ProtoReflect().GetUnknown(),
		) != 0 || len(target.GetPath().ProtoReflect().GetUnknown()) != 0 {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem observation contains unsupported fields")
	}
	root, err := s.resolveRoot(target.GetRoot(), false)
	if err != nil {
		return nil, err
	}
	path := target.GetPath()
	if path.GetEncoding() != root.capabilities.encoding {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem path encoding does not match granted root")
	}
	if len(path.GetComponents()) > observationPathLimit {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem observation path exceeds 32 components")
	}
	if err = validateNativePath(path.GetEncoding(), path.GetComponents()); err != nil {
		return nil, safeNativeError(err, "validate observation path")
	}
	if !root.observeMetadata {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED,
			"filesystem metadata observation is not granted for this root",
		)
	}
	return root, nil
}

func (s *Service) reserveObservation(
	ctx context.Context,
	target *v1.FilesystemTarget,
	budget int,
	emit func(*v1.Batch) error,
) (*directoryObservation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return nil, extension.Status(v1.Code_CANCELLED, "filesystem service is closed")
	}
	if len(s.observations) >= observationStreamLimit ||
		s.descriptors+observationDescriptorReservation+nativeWorkerDescriptors > s.descriptorLimit {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem observation source or descriptor budget is exhausted",
		)
	}
	if err := s.admitLocked(); err != nil {
		return nil, err
	}
	s.descriptors += observationDescriptorReservation
	workCtx, cancel := context.WithCancel(ctx)
	source := &directoryObservation{
		ctx: workCtx, cancel: cancel, stopService: context.AfterFunc(s.ctx, cancel),
		target: proto.CloneOf(target), budget: min(budget, observationBufferBytes), emit: emit,
		targetBytes: proto.Size(target),
		wake:        make(chan struct{}, 1), result: make(chan error, 1), done: make(chan struct{}),
	}
	s.observations[source] = struct{}{}
	s.observers.Add(1)
	return source, nil
}

func (s *Service) releaseObservation(source *directoryObservation) {
	source.stopService()
	s.mu.Lock()
	delete(s.observations, source)
	s.descriptors -= observationDescriptorReservation
	s.mu.Unlock()
	close(source.done)
	s.observers.Done()
}

func observationSupport(root *heldRoot) (bool, string) {
	if _, supported := root.native.(nativeObservationRoot); supported {
		return true, ""
	}
	return false, "Native immediate-directory observation is unavailable on this backend"
}

func validObservationEvidence(evidence observationEvidence) bool {
	const (
		maxBackendBytes    = 64
		maxIdentityBytes   = 64
		maxLimitations     = 8
		maxLimitationBytes = 256
	)
	if !validObservationText(evidence.backend, maxBackendBytes) ||
		len(evidence.directoryIdentity) == 0 || len(evidence.directoryIdentity) > maxIdentityBytes ||
		len(evidence.limitations) == 0 || len(evidence.limitations) > maxLimitations {
		return false
	}
	for _, limitation := range evidence.limitations {
		if !validObservationText(limitation, maxLimitationBytes) {
			return false
		}
	}
	return true
}

func validObservationText(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) {
		return false
	}
	for _, character := range value {
		if unicode.IsControl(character) {
			return false
		}
	}
	return true
}
