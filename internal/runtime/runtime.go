// Package runtime coordinates bounded, shared native collection and typed requests.
package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystem"
	"github.com/omniviewdev/systems-broker/internal/history"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/packagecontrol"
	"github.com/omniviewdev/systems-broker/internal/policyengine"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/servicecontrol"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	filesystempolicy "github.com/omniviewdev/systems-broker/pkg/filesystem"
	packagepolicy "github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/policy"
	servicepolicy "github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// Options are server policy, never client-granted authority.
// Zero-valued limits select bounded defaults.
type Options struct {
	AllowProcessControl   bool
	AllowProcessDetail    bool
	AllowProcessInventory bool
	AllowProcessIcons     bool
	AllowServiceProcesses bool
	// AllowLogs permits discovery and live message content under existing native permissions.
	AllowLogs         bool
	FilesystemRoots   []filesystempolicy.RootGrant
	ServiceGrants     []servicepolicy.Grant
	PackageManagement packagepolicy.Policy
	// CollectionGrants is the user's launch grant for collection policies.
	// Nil and empty allow policies to validate but not to read anything.
	CollectionGrants  *pb.CollectionGrants
	MaxGroups         int
	MaxSubscriptions  int
	MaxSnapshotBytes  int
	MinInterval       time.Duration
	CollectionTimeout time.Duration
	History           history.Limits
}

// A published snapshot and its records remain immutable until all readers finish.
type snapshot struct {
	batch              *v1.Batch
	state              map[string]*v1.Record
	sequence           uint64
	err                error
	bytes              int
	maxRecordWireBytes int
}

type subscriber struct {
	updates  chan *snapshot
	failed   chan struct{}
	next     time.Time
	interval time.Duration
	once     sync.Once
	sequence uint64
}

// Runtime.mu protects group state; the request and probe never change.
type group struct {
	key         string
	queryKey    string
	generation  string
	request     *v1.Request
	probe       extension.Probe
	eventSource bool
	stopping    bool
	eventDone   chan struct{}
	journal     *history.Journal
	latest      *snapshot
	lastGood    *snapshot
	publication *publication
	ready       chan struct{}
	readyOnce   sync.Once
	subscribers map[*subscriber]struct{}
	refs        int
	running     bool
	removed     bool // the probe was unregistered; the group left the runtime
	next        time.Time
	lastUsed    time.Time
	cancel      context.CancelFunc
}

// Runtime owns one scheduler and a bounded worker pool per broker session.
type Runtime struct {
	ctx               context.Context
	cancel            context.CancelFunc
	opts              Options
	instance          string
	captureOrigin     time.Time
	mu                sync.Mutex
	probes            map[string]extension.Probe
	health            map[string]*v1.Error
	groups            map[string]*group
	subscriptions     int
	snapshotBytes     int
	publicationBytes  int
	workers           chan struct{}
	wg                sync.WaitGroup
	closed            bool
	nextGeneration    uint64
	collections       atomic.Uint64
	failures          atomic.Uint64
	duration          atomic.Uint64
	pressure          atomic.Uint64
	active            atomic.Int64
	encoded           atomic.Uint64
	actions           chan struct{}
	detailWorkers     chan struct{}
	inventoryWorkers  chan struct{}
	processIcons      *processicon.Store
	filesystem        *filesystem.Service
	serviceControl    *servicecontrol.Service
	packageManagement *packagecontrol.Service
	policies          *policyengine.Engine

	serviceProcessesWorkers chan struct{}
	logDiscoveries          chan struct{}
	logSubscriptions        chan struct{}
	logHistoryReaders       chan struct{}
}

// New registers probes and starts the shared collection scheduler.
// A nil options pointer selects bounded defaults; caller options are never modified.
func New(parent context.Context, options *Options, probes ...extension.Probe) (*Runtime, error) {
	var owned Options
	if options != nil {
		owned = *options
	}
	applyOptionDefaults(&owned)
	if err := validateOptions(&owned); err != nil {
		return nil, err
	}

	var nonce [instanceNonceBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(parent)
	r := &Runtime{
		captureOrigin: time.Now(),

		ctx:      ctx,
		cancel:   cancel,
		opts:     owned,
		instance: hex.EncodeToString(nonce[:]),
		probes:   make(map[string]extension.Probe, len(probes)+builtinProbeCount),
		health:   make(map[string]*v1.Error),
		groups:   make(map[string]*group),
		workers:  make(chan struct{}, collectionWorkers),
		actions:  make(chan struct{}, actionWorkers),
	}
	if owned.AllowProcessDetail {
		r.detailWorkers = make(chan struct{}, processDetailWorkers)
	}
	if owned.AllowProcessInventory {
		r.inventoryWorkers = make(chan struct{}, processInventoryWorkers)
	}
	if owned.AllowServiceProcesses {
		r.serviceProcessesWorkers = make(chan struct{}, serviceProcessesWorkers)
	}
	if owned.AllowLogs {
		r.logDiscoveries = make(chan struct{}, maxLogDiscoveries)
		r.logSubscriptions = make(chan struct{}, nativelog.MaxSubscriptions)
		r.logHistoryReaders = make(chan struct{}, maxLogHistoryReaders)
	}
	if owned.AllowProcessIcons && goruntime.GOOS == osDarwin {
		r.processIcons = processicon.NewStore()
	}
	if err := r.register(probes); err != nil {
		cancel()
		return nil, err
	}

	files, err := filesystem.New(ctx, filesystem.Options{Roots: owned.FilesystemRoots})
	if err != nil {
		cancel()
		return nil, err
	}
	r.filesystem = files
	r.opts.FilesystemRoots = nil
	control, err := servicecontrol.New(ctx, servicecontrol.Options{
		Grants: owned.ServiceGrants, InstanceID: r.instance,
	})
	if err != nil {
		cancel()
		return nil, errors.Join(err, files.Close())
	}
	r.serviceControl = control
	r.opts.ServiceGrants = nil
	management, err := packagecontrol.New(ctx, owned.PackageManagement, r.instance)
	if err != nil {
		cancel()
		return nil, errors.Join(err, control.Close(), files.Close())
	}
	r.packageManagement = management
	if err = r.startPolicies(ctx, &owned); err != nil {
		cancel()
		return nil, errors.Join(err, management.Close(), control.Close(), files.Close())
	}
	r.addBuiltinProbes()
	r.wg.Add(1)
	go r.schedule()

	return r, nil
}

func (r *Runtime) addBuiltinProbes() {
	r.probes[capabilitiesProbeID] = &capabilityProbe{runtime: r}
	r.probes[diagnosticsProbeID] = &diagnosticProbe{runtime: r}
}

func (r *Runtime) register(probes []extension.Probe) error {
	for _, probe := range probes {
		if probe == nil || !validText(probe.Descriptor().GetId(), maxProbeIDBytes) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid probe registration")
		}
		id := probe.Descriptor().GetId()
		if id == "" {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid probe registration")
		}
		if id == capabilitiesProbeID || id == diagnosticsProbeID || id == processControlID ||
			id == processDetailID || id == processinventory.Probe || id == processicon.Probe ||
			id == serviceprocesses.Probe || id == nativelog.Probe ||
			id == filesystemProbeID || id == filesystemObserveID || id == serviceControlID || id == packageManagementID ||
			id == collectionPolicyID || strings.HasPrefix(id, policy.ProbePrefix) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "reserved probe ID")
		}
		if _, exists := r.probes[id]; exists {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "duplicate probe %s", id)
		}
		r.probes[id] = probe
	}

	return nil
}

// InstanceID identifies the lifetime of this runtime and all its journals.
func (r *Runtime) InstanceID() string {
	return r.instance
}

// Close cancels native work, waits for teardown, and releases retained history.
func (r *Runtime) Close() error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		r.cancel()
		for _, g := range r.groups {
			if g.cancel != nil {
				g.cancel()
			}
		}
	}
	r.mu.Unlock()
	r.policies.Close()
	filesystemErr := r.filesystem.Close()
	serviceControlErr := r.serviceControl.Close()
	packageManagementErr := r.packageManagement.Close()

	r.wg.Wait()
	if r.processIcons != nil {
		r.processIcons.Clear()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, g := range r.groups {
		r.dropPublicationLocked(g)
		g.journal.Close()
	}
	clear(r.groups)
	r.snapshotBytes = 0
	r.publicationBytes = 0

	return errors.Join(filesystemErr, serviceControlErr, packageManagementErr)
}

// Handle implements the protocol handler without depending on transport internals.
func (r *Runtime) Handle(ctx context.Context, q *v1.Request, emit func(*v1.Batch) error) error {
	if err := validate(q); err != nil {
		return err
	}
	if emit == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "response emitter required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}

	r.active.Add(1)
	defer r.active.Add(-1)
	if q.GetTimeoutMs() != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, requestTimeout(q))
		defer cancel()
	}

	output := r.countOutput(ctx, emit)
	if q.GetCapabilityDeclaration() {
		return r.capabilityDeclaration(ctx, q.GetId(), output)
	}
	if q.GetOperation() == v1.Operation_OPERATION_PROCESS_ICONS || processicon.Requested(q) {
		if err := r.checkProcessIcons(); err != nil {
			return err
		}
		if q.GetOperation() == v1.Operation_OPERATION_PROCESS_ICONS {
			return r.handleProcessIcons(ctx, q.GetProcessIcons(), output)
		}
	}
	if handled, err := r.handleDedicatedDomain(ctx, q, output); handled {
		return err
	}
	output = guardDomainOutput(output)
	if handled, err := r.handleManagementDomain(ctx, q, output); handled {
		return err
	}
	return r.handleProbe(ctx, q, output)
}

func (r *Runtime) checkProcessIcons() error {
	if !r.opts.AllowProcessIcons {
		return extension.Status(v1.Code_POLICY_DENIED, "process icons disabled by server policy")
	}
	if r.processIcons == nil {
		return extension.Status(v1.Code_UNSUPPORTED, "native process icons require Darwin")
	}
	return nil
}

// handleDedicatedDomain runs the operations whose results carry a typed domain payload.
func (r *Runtime) handleDedicatedDomain(
	ctx context.Context, q *v1.Request, output func(*v1.Batch) error,
) (bool, error) {
	operation := q.GetOperation()
	if operation == v1.Operation_OPERATION_PROCESS_DETAIL {
		return true, r.handleProcessDetail(ctx, q.GetProcessDetail().GetRef(), output)
	}
	if operation == v1.Operation_OPERATION_PROCESS_INVENTORY {
		return true, r.handleProcessInventory(ctx, q.GetProcessInventory(), output)
	}
	if operation == v1.Operation_OPERATION_SERVICE_PROCESSES {
		return true, r.handleServiceProcesses(ctx, q.GetServiceProcesses(), output)
	}
	if operation == v1.Operation_OPERATION_PACKAGE_MANAGEMENT {
		return true, r.handlePackageManagement(ctx, q.GetPackageManagement(), output)
	}
	if operation == v1.Operation_OPERATION_LOGS {
		return true, r.handleLogs(ctx, q.GetLogs(), output)
	}
	if operation == v1.Operation_OPERATION_COLLECTION_POLICY {
		return true, r.handleCollectionPolicy(ctx, q.GetCollectionPolicy(), output)
	}
	return false, nil
}

// guardDomainOutput stops a domain result from leaving through another domain's stream.
func guardDomainOutput(domainOutput func(*v1.Batch) error) func(*v1.Batch) error {
	return func(batch *v1.Batch) error {
		if hasPackageManagementBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "package management result cannot enter another runtime domain")
		}
		if hasProcessDetailBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "process detail cannot enter another runtime domain")
		}
		if hasProcessInventoryBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "process inventory cannot enter another runtime domain")
		}
		if hasProcessIconsBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "process icon data cannot enter another runtime domain")
		}
		if hasServiceProcessesBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "service process membership cannot enter another runtime domain")
		}
		if nativelog.HasBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "native logs cannot enter another runtime domain")
		}
		if hasCollectionPolicyBatch(batch) {
			return extension.Status(v1.Code_INTERNAL, "collection policy results cannot enter another runtime domain")
		}
		return domainOutput(batch)
	}
}

// handleManagementDomain runs the filesystem observation, filesystem, and service control operations.
func (r *Runtime) handleManagementDomain(
	ctx context.Context, q *v1.Request, output func(*v1.Batch) error,
) (bool, error) {
	operation := q.GetOperation()
	if operation == v1.Operation_OPERATION_FILESYSTEM_OBSERVE {
		return true, r.handleFilesystemObserve(ctx, q.GetFilesystemObserve(), output)
	}
	if operation == v1.Operation_OPERATION_FILESYSTEM {
		return true, r.handleFilesystem(ctx, q.GetFilesystem(), output)
	}
	if operation == v1.Operation_OPERATION_SERVICE_CONTROL {
		return true, r.handleServiceControl(ctx, q.GetServiceControl(), output)
	}
	return false, nil
}

// handleProbe dispatches a telemetry request to its registered probe.
func (r *Runtime) handleProbe(ctx context.Context, q *v1.Request, output func(*v1.Batch) error) error {
	probe, err := r.lookup(q.GetProbe())
	if err != nil {
		_, err = unavailableDeviceDetails(q.GetProbe(), err)
		return err
	}
	if inventory, ok := probe.(extension.NativeInventoryProbe); ok {
		return r.handleNativeInventory(ctx, q, inventory, output)
	}
	if deviceDetailsProbe(q.GetProbe()) {
		return r.collectDeviceDetails(ctx, q, probe, output)
	}
	if q.GetOperation() == v1.Operation_EXECUTE {
		return r.execute(ctx, q, probe, output)
	}
	nativeEvents := isEventSource(probe)
	if nativeEvents && q.GetRequireFresh() {
		return extension.Status(v1.Code_UNSUPPORTED, "fresh polling snapshots require a polling provider")
	}
	if err = r.validateStream(q, nativeEvents); err != nil {
		return err
	}
	if q.GetOperation() == v1.Operation_HISTORY {
		return r.history(q, output)
	}
	if nativeEvents {
		return r.event(ctx, q, probe, output)
	}

	return r.poll(ctx, q, probe, output)
}

func (r *Runtime) lookup(id string) (extension.Probe, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	probe := r.probes[id]
	if probe == nil {
		return nil, &extension.Error{
			Code: v1.Code_NOT_FOUND, Message: "unknown probe", Reason: extension.ReasonUnknownProbe,
		}
	}

	return probe, nil
}

func (r *Runtime) countOutput(ctx context.Context, emit func(*v1.Batch) error) func(*v1.Batch) error {
	budget := extension.ResponseBudget(ctx)
	if budget == 0 || budget > maxBatchBytes {
		budget = maxBatchBytes
	}
	return func(batch *v1.Batch) error {
		size := proto.Size(batch)
		if size < 0 || size > budget {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "response exceeds frame budget")
		}
		if err := emit(batch); err != nil {
			return err
		}
		r.encoded.Add(uint64(size))

		return nil
	}
}

func (r *Runtime) validateStream(q *v1.Request, nativeEvents bool) error {
	if !nativeEvents && q.GetOperation() == v1.Operation_WATCH && q.GetIntervalMs() != 0 &&
		requestInterval(q) < r.opts.MinInterval {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "sampling interval below server minimum")
	}
	if !resumeRequest(q) {
		return nil
	}
	if q.GetInstanceId() != r.instance {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "broker instance changed; request fresh snapshot")
	}
	if q.GetSourceGeneration() == "" {
		return extension.Status(v1.Code_RESYNC_REQUIRED, "source generation required; request fresh snapshot")
	}

	return nil
}

func (r *Runtime) poll(
	ctx context.Context,
	q *v1.Request,
	probe extension.Probe,
	emit func(*v1.Batch) error,
) error {
	g, err := r.acquire(q, probe)
	if err != nil {
		return err
	}
	defer r.release(g)

	r.mu.Lock()
	ready := g.ready
	r.mu.Unlock()
	if err = r.waitReady(ctx, ready); err != nil {
		return err
	}
	if q.GetOperation() == v1.Operation_WATCH {
		return r.watch(ctx, q, g, emit)
	}

	r.mu.Lock()
	current := g.latest
	r.mu.Unlock()
	if current == nil {
		return extension.Status(v1.Code_INTERNAL, "missing collection")
	}
	if current.err != nil {
		return current.err
	}
	batch, err := page(current.batch, q, g.key)
	if err != nil {
		return err
	}

	return emit(batch)
}

func (r *Runtime) waitReady(ctx context.Context, ready <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-ready:
		return nil
	}
}

func (r *Runtime) execute(
	ctx context.Context,
	q *v1.Request,
	probe extension.Probe,
	emit func(*v1.Batch) error,
) error {
	if !r.opts.AllowProcessControl || q.GetProbe() != processesProbeID {
		return extension.Status(v1.Code_POLICY_DENIED, "process control disabled by server policy")
	}
	action, ok := probe.(extension.ActionProbe)
	if !ok {
		return extension.Status(v1.Code_UNSUPPORTED, "probe has no actions")
	}
	if q.GetAction().GetProcess() == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "stable process identity required")
	}
	if err := r.acquireNativeWork(r.actions, "action concurrency limit"); err != nil {
		return err
	}
	defer func() {
		<-r.actions
		r.wg.Done()
	}()

	actionCtx, cancel := context.WithTimeout(ctx, r.opts.CollectionTimeout)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	batch, err := action.Execute(actionCtx, q)
	if err != nil {
		return err
	}
	if batch == nil {
		return extension.Status(v1.Code_INTERNAL, "probe returned no action result")
	}

	return emit(batch)
}

func (r *Runtime) acquireNativeWork(workers chan struct{}, limitMessage string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return extension.Status(v1.Code_CANCELLED, "runtime closed")
	}
	select {
	case workers <- struct{}{}:
		// Close cannot start waiting until all admitted native work is counted.
		r.wg.Add(1)

		return nil
	default:
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s", limitMessage)
	}
}

// SafeError converts cancellation and native errors without exposing paths or secrets.
func SafeError(err error) *v1.Error {
	if err == nil {
		return nil
	}
	if status, ok := errors.AsType[*extension.Error](err); ok {
		return &v1.Error{Code: status.Code, Message: status.Message, Reason: status.Reason}
	}
	if errors.Is(err, context.Canceled) {
		return &v1.Error{Code: v1.Code_CANCELLED, Message: "operation cancelled"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &v1.Error{Code: v1.Code_DEADLINE_EXCEEDED, Message: "operation deadline exceeded"}
	}

	return &v1.Error{Code: v1.Code_INTERNAL, Message: "collection failed"}
}

// ParsePID validates a numeric selector without interpreting it as a stable identity.
func ParsePID(value string) (uint32, error) {
	pid, err := strconv.ParseUint(value, decimalBase, pidBits)
	if err != nil || pid == 0 {
		return 0, errors.New("invalid PID selector")
	}

	return uint32(pid), nil
}
