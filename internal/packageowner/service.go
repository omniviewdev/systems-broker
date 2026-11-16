package packageowner

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	ownerContractVersion    = 1
	ownerMaxPrefixes        = 16
	ownerMaxHandlers        = 16
	ownerMaxAdmitted        = 4
	ownerMaxNativeWorkers   = 2
	ownerMaxRetainedJobs    = 128
	ownerMaxProposals       = 16
	ownerMaxProposalBytes   = 64 << 10
	ownerMaxRequestBytes    = 64 << 10
	ownerMaxPageEntries     = 128
	ownerDefaultPageEntries = 50
	ownerMaxPageBytes       = 512 << 10
	ownerEnvelopeReserve    = 128
	ownerMaxSnapshots       = 16
	ownerMaxSnapshotBytes   = 8 << 20
	ownerQueryTimeout       = 2 * time.Minute
	ownerProposalLifetime   = 5 * time.Minute
	ownerSnapshotLifetime   = 10 * time.Minute
)

// service owns admission and immutable query observations, never native writes.
// A detached, typed worker owns each admitted native operation after handoff.
type service struct {
	mu                   sync.Mutex
	store                *store
	listener             io.Closer
	providers            map[string]*nativeProvider
	providerOrder        []string
	policyRevision       string
	actor                string
	socketDirectory      string
	proposals            map[string]*pendingProposal
	preparing            map[string]struct{}
	snapshots            map[string]*updateObservation
	snapshotBytes        int
	nextGeneration       uint64
	pageSecret           [ownerPageSecretBytes]byte
	querySlots           chan struct{}
	handleSlots          chan struct{}
	nativeDirectoryError error
	queryContext         context.Context
	cancelQueries        context.CancelFunc
	operations           sync.WaitGroup
	closed               bool
	closeOnce            sync.Once
	closeDone            chan struct{}
	closeErr             error
}

func newService(ctx context.Context, options Options) (*service, error) {
	if ctx == nil || !filepath.IsAbs(options.StateDirectory) || !filepath.IsAbs(options.SocketPath) ||
		filepath.Clean(
			options.StateDirectory,
		) != options.StateDirectory || filepath.Clean(options.SocketPath) != options.SocketPath ||
		len(options.Prefixes) > ownerMaxPrefixes {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package owner requires explicit canonical absolute state and socket paths and at most sixteen prefixes",
		)
	}
	if err := ctx.Err(); err != nil {
		return nil, ownerError(err, "initialize package owner")
	}
	if os.Getuid() <= 0 || os.Getuid() != os.Geteuid() || os.Getgid() != os.Getegid() {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED,
			"package owner requires matching nonroot native credentials",
		)
	}
	queryContext, cancel := context.WithCancel(context.Background())
	s := &service{
		providers: make(map[string]*nativeProvider), proposals: make(map[string]*pendingProposal),
		snapshots: make(map[string]*updateObservation), querySlots: make(chan struct{}, ownerMaxNativeWorkers),
		preparing:   make(map[string]struct{}),
		handleSlots: make(chan struct{}, ownerMaxHandlers),
		actor:       "native-uid:" + strconv.Itoa(os.Getuid()), socketDirectory: filepath.Dir(options.SocketPath),
		queryContext: queryContext, cancelQueries: cancel, closeDone: make(chan struct{}),
	}
	if _, err := rand.Read(s.pageSecret[:]); err != nil {
		cancel()
		return nil, ownerError(err, "initialize package owner cursor authentication")
	}
	state, err := openStore(options.StateDirectory, true)
	if err != nil {
		cancel()
		return nil, err
	}
	s.store = state
	s.listener, err = state.lockListener()
	if err != nil {
		cancel()
		return nil, errors.Join(err, state.Close())
	}
	if _, err = s.reconcileJobs(); err != nil {
		_ = s.Close()
		return nil, err
	}
	// Native code/configuration drift revokes new work, not durable observation.
	s.nativeDirectoryError = createOwnerNativeDirectories(options)
	if err = s.enrollProviders(ctx, options.Prefixes); err != nil {
		_ = s.Close()
		return nil, err
	}
	for _, id := range s.providerOrder {
		provider := s.providers[id]
		if provider.unavailable != nil {
			continue
		}
		if err = state.enrollPrefix(&provider.identity); err != nil {
			provider.unavailable = ownerError(err, "enroll native prefix coordination")
			provider.engine = nil
		}
	}
	if err = s.setPolicyRevision(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

// Close stops admission and read-only queries. It never signals a worker or native process.
func (s *service) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		if s.cancelQueries != nil {
			s.cancelQueries()
		}
		s.mu.Unlock()
		s.operations.Wait()
		var listenerErr, storeErr error
		if s.listener != nil {
			listenerErr = s.listener.Close()
		}
		if s.store != nil {
			storeErr = s.store.Close()
		}
		s.closeErr = errors.Join(listenerErr, storeErr)
		close(s.closeDone)
	})
	<-s.closeDone
	return s.closeErr
}

func (s *service) identity() *v1.PackageOwnerIdentity {
	identity := s.store.ownerIdentity()
	identity.PolicyRevision = s.policyRevision
	identity.Authentication = v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID
	return identity
}

// Handle accepts only owner-side native operations. Catalogues belong to the Broker facade.
func (s *service) Handle(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	budget int,
) (*v1.PackageManagementResult, error) {
	if ctx == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "package management context is required")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, extension.Status(
			v1.Code_RESOURCE_GONE,
			"package owner listener is closed; admitted workers are not cancelled",
		)
	}
	select {
	case s.handleSlots <- struct{}{}:
	default:
		s.mu.Unlock()
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package owner handler admission is full; no operation was queued",
		)
	}
	s.operations.Add(1)
	s.mu.Unlock()
	defer func() { <-s.handleSlots; s.operations.Done() }()
	if err := validateOwnerRequest(request); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, ownerError(err, "begin package management request")
	}
	budget = min(budget, ownerMaxPageBytes) - ownerEnvelopeReserve
	if budget <= 0 {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package management response envelope does not fit the reserved budget",
		)
	}
	result, err := s.handle(ctx, request, budget)
	if err != nil {
		return nil, ownerError(err, "package management operation")
	}
	if result == nil || proto.Size(result) > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package management result exceeds the reserved response budget",
		)
	}
	return result, nil
}

func (s *service) handle(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	budget int,
) (*v1.PackageManagementResult, error) {
	result := &v1.PackageManagementResult{ContractVersion: ownerContractVersion}
	switch action := request.GetAction().(type) {
	case *v1.PackageManagementRequest_Discover:
		result.Result = &v1.PackageManagementResult_Discover{Discover: s.discover()}
	case *v1.PackageManagementRequest_RefreshUpdates:
		value, err := s.refreshUpdates(ctx, action.RefreshUpdates.GetProviderInstanceId())
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_RefreshUpdates{RefreshUpdates: value}
	case *v1.PackageManagementRequest_PageUpdates:
		value, err := s.pageUpdates(action.PageUpdates, budget)
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_PageUpdates{PageUpdates: value}
	case *v1.PackageManagementRequest_ProposeUpgrade:
		value, err := s.proposeUpgrade(ctx, action.ProposeUpgrade, budget)
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_ProposeUpgrade{ProposeUpgrade: value}
	case *v1.PackageManagementRequest_SubmitUpgrade:
		value, err := s.submitUpgrade(action.SubmitUpgrade, budget)
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_SubmitUpgrade{SubmitUpgrade: value}
	case *v1.PackageManagementRequest_GetJob:
		value, err := s.getJob(action.GetJob)
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_GetJob{GetJob: value}
	case *v1.PackageManagementRequest_ListJobs:
		value, err := s.listJobs(action.ListJobs, budget)
		if err != nil {
			return nil, err
		}
		result.Result = &v1.PackageManagementResult_ListJobs{ListJobs: value}
	default:
		return nil, extension.Status(v1.Code_UNSUPPORTED, "package owner does not provide public catalogue authority")
	}
	return result, nil
}

func (s *service) queryAdmission(ctx context.Context) (context.Context, func(), error) {
	select {
	case s.querySlots <- struct{}{}:
	default:
		return nil, nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"package owner native query admission is full; no work was queued",
		)
	}
	work, cancel := context.WithTimeout(ctx, ownerQueryTimeout)
	stop := context.AfterFunc(s.queryContext, cancel)
	return work, func() { stop(); cancel(); <-s.querySlots }, nil
}

func ownerError(err error, operation string) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*extension.Error](err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return extension.Status(v1.Code_CANCELLED, "%s cancelled; admitted writes are not cancelled", operation)
	case errors.Is(err, context.DeadlineExceeded):
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "%s exceeded its finite deadline", operation)
	case errors.Is(err, os.ErrNotExist):
		return extension.Status(v1.Code_NOT_FOUND, "%s record was not found", operation)
	case errors.Is(err, os.ErrPermission):
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s was denied by native permissions", operation)
	default:
		return extension.Status(v1.Code_INTERNAL, "%s failed; no automatic retry is safe", operation)
	}
}

func ownerMissing(err error) bool {
	status, ok := errors.AsType[*extension.Error](err)
	return errors.Is(err, os.ErrNotExist) || ok && status.Code == v1.Code_NOT_FOUND
}

// Copy provider configuration so operator-owned slices cannot mutate live policy.
func cloneOwnerConfigs(configs []homebrewexec.Config) []homebrewexec.Config {
	return append([]homebrewexec.Config(nil), configs...)
}
