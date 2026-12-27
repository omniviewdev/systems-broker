package filesystem

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicfilesystem "github.com/omniviewdev/systems-broker/pkg/filesystem"
)

// Options bounds session resources and supplies the only filesystem authority.
// Zero resource settings select bounded defaults; empty Roots grants no access.
type Options struct {
	Roots             []publicfilesystem.RootGrant
	MaxCursors        int
	CursorIdleTimeout time.Duration
}

type heldRoot struct {
	id              string
	generation      string
	readContent     bool
	observeMetadata bool
	capabilities    nativeCapabilities
	native          nativeRoot
}

// Service owns native roots, directory cursors, and observations for one broker session.
// Native work keeps its admission and descriptor charge until actual completion.
type Service struct {
	mu                    sync.Mutex
	workers               sync.WaitGroup
	observers             sync.WaitGroup
	ctx                   context.Context
	cancel                context.CancelFunc
	closedDone            chan struct{}
	roots                 map[string]*heldRoot
	rootOrder             []*heldRoot
	cursors               map[*directoryCursor]struct{}
	tokens                map[string]*directoryCursor
	observations          map[*directoryObservation]struct{}
	maxCursors            int
	cursorIdle            time.Duration
	activeWorkers         int
	reconciliationWorkers int
	reconciliationWaiters int
	reconciliationBytes   int
	workerWake            chan struct{}
	descriptors           int
	descriptorLimit       int
	closed                bool
	closeErr              error
}

// New validates and opens explicitly granted roots without retaining native paths.
func New(ctx context.Context, options Options) (*Service, error) {
	if ctx == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	options, err := normalizedOptions(options)
	if err != nil {
		return nil, err
	}
	grants := append([]publicfilesystem.RootGrant(nil), options.Roots...)
	if err = publicfilesystem.ValidateGrants(grants); err != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid filesystem root grants")
	}
	generation, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	service := &Service{
		ctx: serviceCtx, cancel: cancel, closedDone: make(chan struct{}),
		roots: make(map[string]*heldRoot, len(grants)), rootOrder: make([]*heldRoot, 0, len(grants)),
		workerWake: make(chan struct{}, 1),
		cursors:    make(map[*directoryCursor]struct{}), tokens: make(map[string]*directoryCursor),
		observations: make(map[*directoryObservation]struct{}, observationStreamLimit),
		maxCursors:   options.MaxCursors, cursorIdle: options.CursorIdleTimeout,
		descriptorLimit: len(grants)*nativeRootDescriptors + options.MaxCursors*nativeCursorDescriptors +
			nativeWorkerLimit*nativeWorkerDescriptors + observationStreamLimit*observationDescriptorReservation,
	}
	if err = service.openRoots(grants, generation); err != nil {
		cancel()
		if closeErr := service.Close(); closeErr != nil {
			return nil, closeErr
		}
		return nil, err
	}
	go service.maintain()
	return service, nil
}

// Handle emits exactly one typed result on success, never telemetry or retained content.
func (s *Service) Handle(
	ctx context.Context,
	request *v1.FilesystemRequest,
	maxResultBytes int,
	emit func(*v1.FilesystemResult) error,
) error {
	if ctx == nil || emit == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem context and result emitter are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	budget, err := resultBudget(maxResultBytes)
	if err != nil {
		return err
	}
	operation, err := s.prepare(request, budget)
	if err != nil {
		return err
	}
	s.mu.Lock()
	err = s.admitLocked()
	s.mu.Unlock()
	if err != nil {
		return err
	}
	workCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	completed := make(chan operationResult)
	accepted := make(chan bool, 1)
	defer close(accepted)
	decided := make(chan bool, 1)
	finished := make(chan struct{})
	go s.run(workCtx, operation, budget, completed, accepted, decided, finished)
	select {
	case outcome := <-completed:
		return commitOutcome(workCtx, outcome, emit, accepted, decided, finished)
	case <-workCtx.Done():
		return workCtx.Err()
	}
}

// commitOutcome emits a finished worker result and tells the worker whether the
// caller accepted it. The caller closes accepted after this returns.
func commitOutcome(
	workCtx context.Context,
	outcome operationResult,
	emit func(*v1.FilesystemResult) error,
	accepted chan<- bool,
	decided <-chan bool,
	finished <-chan struct{},
) error {
	err := outcome.err
	if err == nil {
		err = workCtx.Err()
	}
	if err == nil {
		err = emit(outcome.result)
	}
	if err == nil {
		err = workCtx.Err()
	}
	accepted <- err == nil
	if err != nil {
		if outcome.cursor == nil {
			// Without a cursor the worker only releases its admission charge,
			// which never blocks. Wait so that a caller retrying after this
			// error is not refused by the slot this call still holds.
			<-finished
		}
		return err
	}
	// A committed continuation linearizes before any later cancellation.
	// Cleanup decisions arrive before native Close, which may still block.
	if <-decided {
		<-finished
		return nil
	}
	select {
	case <-finished:
	case <-workCtx.Done():
		return workCtx.Err()
	}
	return err
}

// Capability describes explicit authority without exposing configured native paths.
func (s *Service) Capability() *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: &v1.Descriptor{
			Id: filesystemDomain, Version: "1", Domain: filesystemDomain, Mode: "unary",
			Description: "Bounded read-only operations beneath explicitly granted native roots",
			Platforms:   []string{"darwin", "linux", "windows"},
			Operations:  []v1.Operation{v1.Operation_OPERATION_FILESYSTEM},
			Sensitivity: "Native names, metadata, and separately authorized file content",
		},
		Status: v1.CapabilityStatus_AVAILABLE, Source: "native.filesystem",
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		capability.Status = v1.CapabilityStatus_DISABLED
		capability.Reason = "Filesystem service is closed"
	} else if len(s.rootOrder) == 0 {
		capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		capability.Reason = "No filesystem roots were explicitly granted"
		capability.Remediation = "Grant selected filesystem roots at broker startup"
	}
	return capability
}

// Close revokes admission before waiting, then closes only handles owned by this service.
// Blocked native work remains charged and can delay shutdown until it really returns.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.closedDone
		return s.closeErr
	}
	s.closed = true
	s.cancel()
	clear(s.tokens)
	s.mu.Unlock()
	s.observers.Wait()
	s.workers.Wait()
	for cursor := range s.cursors {
		s.rememberCloseError(s.closeCursor(cursor))
	}
	for _, root := range s.rootOrder {
		s.rememberCloseError(safeNativeError(root.native.Close(), "close root"))
	}
	s.mu.Lock()
	s.descriptors = 0
	close(s.closedDone)
	s.mu.Unlock()
	return s.closeErr
}

func (s *Service) openRoots(grants []publicfilesystem.RootGrant, generation string) error {
	for _, grant := range grants {
		if err := s.ctx.Err(); err != nil {
			return err
		}
		native, err := openNativeRoot(grant.Path)
		if native != nil {
			root := &heldRoot{
				id: grant.ID, generation: generation, readContent: grant.ReadContent,
				observeMetadata: grant.ObserveMetadata,
				native:          native, capabilities: native.Capabilities(),
			}
			s.roots[grant.ID] = root
			s.rootOrder = append(s.rootOrder, root)
			s.descriptors += nativeRootDescriptors
		}
		if err != nil {
			return safeNativeError(err, "open root")
		}
		if native == nil {
			return extension.Status(v1.Code_INTERNAL, "native filesystem omitted granted root")
		}
	}
	return s.ctx.Err()
}

func (s *Service) run(
	ctx context.Context,
	operation *preparedOperation,
	budget int,
	completed chan<- operationResult,
	accepted <-chan bool,
	decided chan<- bool,
	finished chan<- struct{},
) {
	defer close(finished)
	defer s.releaseWorker()
	outcome := s.perform(ctx, operation, budget)
	if outcome.err == nil {
		outcome.err = checkResultBudget(outcome.result, budget)
	}
	select {
	case completed <- outcome:
		s.finishCursor(outcome, <-accepted, decided)
	case <-ctx.Done():
		s.finishCursor(outcome, false, decided)
	}
}

func (s *Service) admitLocked() error {
	if s.closed || s.ctx.Err() != nil {
		return extension.Status(v1.Code_CANCELLED, "filesystem service is closed")
	}
	if s.activeWorkers >= nativeWorkerLimit || s.descriptors+nativeWorkerDescriptors > s.descriptorLimit {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem native worker or descriptor budget is exhausted",
		)
	}
	s.activeWorkers++
	s.descriptors += nativeWorkerDescriptors
	s.workers.Add(1)
	return nil
}

func (s *Service) releaseWorker() {
	s.mu.Lock()
	s.activeWorkers--
	s.descriptors -= nativeWorkerDescriptors
	s.signalWorkerLocked()
	s.mu.Unlock()
	s.workers.Done()
}

func (s *Service) rememberCloseError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.closeErr == nil {
		s.closeErr = err
	}
	s.mu.Unlock()
}

func newOpaqueToken() (string, error) {
	var value [opaqueTokenBytes]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", extension.Status(v1.Code_INTERNAL, "filesystem opaque token generation failed")
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}
