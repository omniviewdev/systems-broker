// Package packagecontrol intersects explicit broker policy with an authenticated
// durable package owner. The broker owns catalogue caches and observation only;
// it never starts an owner or owns the lifetime of native package writes.
package packagecontrol

import (
	"context"
	"errors"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packagecatalog"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	publicpolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
)

const (
	contractVersion          = 1
	maxOperations            = 4
	maxResultBytes           = 512 << 10
	maxPageEntries           = 128
	maxProposalBytes         = 64 << 10
	minimumResultBudget      = 4 << 10
	catalogueEnvelopeReserve = 512
	defaultWait              = 90 * time.Second
	maximumWait              = 2 * time.Minute
	ownerHandshakeTimeout    = 3 * time.Second
)

// Service owns bounded, explicitly refreshed public catalogue caches and owner
// connections. Closing a connection detaches observation, not an admitted write.
type Service struct {
	mu         sync.Mutex
	workers    sync.WaitGroup
	ctx        context.Context
	cancel     context.CancelFunc
	closedDone chan struct{}
	policy     publicpolicy.Policy
	session    string
	catalogue  *packagecatalog.Service
	owner      *v1.PackageOwnerIdentity
	active     int
	closed     bool
}

// New snapshots launch policy without contacting an owner or a public source.
// The zero policy denies catalogue, native query, and upgrade authority.
func New(ctx context.Context, policy publicpolicy.Policy, session string) (*Service, error) {
	if ctx == nil || session == "" || len(session) > 1024 || !utf8.ValidString(session) {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package management requires a context and broker identity",
		)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := publicpolicy.ValidatePolicy(policy); err != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid package management launch policy")
	}
	serviceCtx, cancel := context.WithCancel(ctx)
	return &Service{
		ctx: serviceCtx, cancel: cancel, closedDone: make(chan struct{}),
		policy: policy, session: session,
		catalogue: packagecatalog.New(packagecatalog.Options{Allowed: policy.AllowCatalogue}),
	}, nil
}

// ValidateRequest shares the SDK's side-effect-free, strict version/union/limit
// validation. Runtime also rejects all foreign outer request selectors.
func ValidateRequest(request *v1.PackageManagementRequest) error {
	return proxyError(client.ValidatePackageManagementRequest(request))
}

// Handle returns exactly one matching typed result. Queries and public refreshes
// have finite observation deadlines separate from ordinary inventory collection.
func (s *Service) Handle(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	budget int,
) (*v1.PackageManagementResult, error) {
	if ctx == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "package management context is required")
	}
	if err := ValidateRequest(request); err != nil {
		return nil, err
	}
	if err := s.authorize(request); err != nil {
		return nil, err
	}
	budget = min(budget, maxResultBytes)
	if budget < minimumResultBudget || request.GetSubmitUpgrade() != nil && budget < maxProposalBytes {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "package management result capacity is insufficient")
	}
	if err := s.admit(); err != nil {
		return nil, err
	}
	defer s.release()
	workCtx, cancel := s.workContext(ctx)
	defer cancel()
	if err := workCtx.Err(); err != nil {
		return nil, err
	}

	var result *v1.PackageManagementResult
	var err error
	switch {
	case request.GetDiscover() != nil:
		result, err = s.discover(workCtx, budget)
	case request.GetSearchCatalogue() != nil, request.GetPageCatalogue() != nil, request.GetRefreshCatalogue() != nil:
		result, err = s.handleCatalogue(workCtx, request, budget)
	default:
		result, err = s.handleOwner(workCtx, request, budget)
	}
	if err != nil {
		return nil, err
	}
	if result == nil || proto.Size(result) > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package management result exceeds encoded response capacity",
		)
	}
	return result, nil
}

func (s *Service) authorize(request *v1.PackageManagementRequest) error {
	switch {
	case request.GetDiscover() != nil:
		return nil
	case request.GetSearchCatalogue() != nil, request.GetPageCatalogue() != nil, request.GetRefreshCatalogue() != nil:
		if !s.policy.AllowCatalogue {
			return extension.Status(v1.Code_POLICY_DENIED, "public package catalogues require an explicit broker grant")
		}
		return nil
	}
	if s.policy.OwnerSocket == "" {
		return extension.Status(v1.Code_POLICY_DENIED, "package owner operations require an explicit owner endpoint")
	}
	if request.GetGetJob() != nil || request.GetListJobs() != nil {
		return nil
	}
	if !s.policy.AllowQueries {
		return extension.Status(v1.Code_POLICY_DENIED, "native package queries require an explicit broker grant")
	}
	if (request.GetProposeUpgrade() != nil || request.GetSubmitUpgrade() != nil) && !s.policy.AllowUpgrades {
		return extension.Status(v1.Code_POLICY_DENIED, "formula upgrades require an explicit broker grant")
	}
	return nil
}

// Close revokes admission and closes owned catalogue work and proxy observations.
// Admitted durable owner workers remain outside the broker's lifetime.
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
	err := s.catalogue.Close()
	s.workers.Wait()
	close(s.closedDone)
	return err
}

func (s *Service) admit() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return extension.Status(v1.Code_CANCELLED, "package management is closed")
	}
	if s.active >= maxOperations {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "package management observation capacity is exhausted")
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
		wait = min(time.Until(deadline), maximumWait)
	}
	bounded, cancel := context.WithTimeout(ctx, wait)
	stop := context.AfterFunc(s.ctx, cancel)
	return bounded, func() {
		stop()
		cancel()
	}
}

func proxyError(err error) error {
	if err == nil {
		return nil
	}
	if submission, ok := errors.AsType[*client.PackageSubmissionError](err); ok && submission.PossibleSubmission {
		return extension.Status(
			v1.Code_TRANSPORT,
			"package submission may have been admitted; reconnect and use read-only attempt lookup",
		)
	}
	if status, ok := errors.AsType[*client.Error](err); ok {
		return extension.Status(status.Code, "%s", status.Message)
	}
	if status, ok := errors.AsType[*extension.Error](err); ok {
		return status
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return extension.Status(v1.Code_TRANSPORT, "authenticated package owner is unavailable")
}
