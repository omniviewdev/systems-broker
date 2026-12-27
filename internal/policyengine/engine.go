// Package policyengine loads collection policies into a broker session. It
// checks each policy against the launch grant, registers one probe per record
// type, and performs all source I/O for the policies' collections: discovery,
// rooted file reads and admin socket exchanges with owner and peer checks.
// Policies never supply request bytes and never widen the grant.
package policyengine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// Engine limits.
const (
	// MaxPolicies caps the policies loaded in one session.
	MaxPolicies = 16
	// DefaultMemoryBudget caps response and parse memory over all policies,
	// instances and cached responses at once.
	DefaultMemoryBudget = 128 << 20
	// DefaultCollectionTimeout bounds one policy collection. It stays below the
	// runtime's 5 s collection deadline, so a slow source yields a partial
	// result instead of a failed collection.
	DefaultCollectionTimeout = 4500 * time.Millisecond
	handleBytes              = 16
	hashKeyBytes             = 32
)

// Registry adds and removes the probes of loaded policies. The runtime
// implements it; removing a probe ends its collections and watches.
type Registry interface {
	AddProbes(probes []extension.Probe) error
	RemoveProbes(ids []string)
}

// Options configure an engine. Grants is the immutable launch grant; nil and
// empty allow nothing to be read.
type Options struct {
	Grants            *pb.CollectionGrants
	Registry          Registry
	MemoryBudget      int64
	CollectionTimeout time.Duration
	// Transport performs native I/O; nil selects the native transport.
	Transport Transport
	// Resolve maps owner names to user IDs; nil uses the operating system's user database.
	Resolve policy.OwnerResolver
}

// Engine owns the loaded policies of one session.
type Engine struct {
	ctx       context.Context //nolint:containedctx // the engine lives exactly as long as its session
	cancel    context.CancelFunc
	options   Options
	exchanges *exchangeCache
	memory    *policy.Memory
	hashKey   []byte // keys the hash transform for this session

	mu     sync.Mutex
	loaded map[string]*loaded // by handle
	order  []string
	closed bool
}

// New creates an engine. It validates the grant again, so a decoded flag and
// an embedded caller get the same checks.
func New(parent context.Context, options *Options) (*Engine, error) {
	owned := *options
	if err := policy.ValidateGrants(owned.Grants); err != nil {
		return nil, err
	}
	if owned.Registry == nil {
		return nil, errors.New("policyengine: registry is required")
	}
	if owned.MemoryBudget <= 0 {
		owned.MemoryBudget = DefaultMemoryBudget
	}
	if owned.CollectionTimeout <= 0 {
		owned.CollectionTimeout = DefaultCollectionTimeout
	}
	if owned.Transport == nil {
		owned.Transport = NativeTransport()
	}
	if owned.Resolve == nil {
		owned.Resolve = lookupOwner
	}
	ctx, cancel := context.WithCancel(parent)
	memory := policy.NewMemory(owned.MemoryBudget)
	hashKey := make([]byte, hashKeyBytes)
	if _, err := rand.Read(hashKey); err != nil {
		cancel()
		return nil, fmt.Errorf("policyengine: hash key: %w", err)
	}
	return &Engine{
		ctx: ctx, cancel: cancel, options: owned, memory: memory, hashKey: hashKey,
		exchanges: newExchangeCache(ctx, memory), loaded: map[string]*loaded{},
	}, nil
}

// Close unloads every policy and cancels running collections.
func (e *Engine) Close() {
	e.mu.Lock()
	e.closed = true
	handles := slices.Clone(e.order)
	e.mu.Unlock()
	for _, handle := range handles {
		_ = e.unload(handle)
	}
	e.cancel()
	e.exchanges.clear()
}

// Granted reports whether the launch grant allows any source.
func (e *Engine) Granted() bool { return len(e.options.Grants.GetSources()) != 0 }

// Reply is the outcome of one policy action: the result, the capability
// records of the probes a load or list concerns, and, for a load that
// registered a new policy, Undo, which unloads it again when the reply
// cannot be delivered.
type Reply struct {
	Result  *pb.CollectionPolicyResult
	Records []*v1.Record
	Undo    func()
}

// MaxResultBytes bounds a load or list reply, below the runtime's 512 KiB
// response limit. A load is refused before it registers anything when its
// reply, or the list of every loaded policy, would exceed it.
const MaxResultBytes = 480 << 10

// Handle runs one policy action or returns a status error.
func (e *Engine) Handle(ctx context.Context, request *pb.CollectionPolicyRequest) (*Reply, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	switch action := request.GetAction().(type) {
	case *pb.CollectionPolicyRequest_Validate:
		result, _, _ := e.check(action.Validate)
		return &Reply{Result: result}, nil
	case *pb.CollectionPolicyRequest_Load:
		return e.load(ctx, action.Load)
	case *pb.CollectionPolicyRequest_Unload:
		if err := e.unload(action.Unload); err != nil {
			return nil, err
		}
		return &Reply{Result: &pb.CollectionPolicyResult{Handle: action.Unload}}, nil
	case *pb.CollectionPolicyRequest_List:
		result, records := e.list(ctx)
		return &Reply{Result: result, Records: records}, nil
	default:
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "collection policy request requires one action")
	}
}

// check validates a policy and its grant coverage without side effects.
func (e *Engine) check(document *pb.CollectionPolicy) (*pb.CollectionPolicyResult, *policy.Policy,
	[]policy.Coverage,
) {
	compiled, diagnostics := policy.Compile(document)
	result := &pb.CollectionPolicyResult{}
	if compiled == nil {
		result.Diagnostics = protoDiagnostics(diagnostics)
		return result, nil, nil
	}
	digest := compiled.Digest()
	result.Digest = digest[:]
	result.Schema = compiled.Schema()
	result.Warnings = protoDiagnostics(compiled.Warnings())
	if !supportsHost(compiled) {
		diagnostics = append(diagnostics, policy.Diagnostic{
			Pointer: "/spec/platforms", Code: pb.DiagnosticCode_DIAGNOSTIC_CODE_UNSUPPORTED,
			Message: fmt.Sprintf("this broker runs on %s, which the policy does not list", goruntime.GOOS),
		})
	}
	coverage, denied := compiled.Cover(e.options.Grants, e.options.Resolve)
	diagnostics = append(diagnostics, denied...)
	result.Diagnostics = protoDiagnostics(diagnostics)
	if len(diagnostics) != 0 {
		return result, nil, nil
	}
	return result, compiled, coverage
}

func usesSockets(compiled *policy.Policy) bool {
	return slices.ContainsFunc(compiled.Sources(), func(source *policy.Source) bool {
		return source.Kind() == pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET
	})
}

// budgetTooSmall reports a policy whose commands per minute exceed its share
// of a socket's budget once it is loaded. It still loads and is served part
// of its requests; the warning says so.
func (e *Engine) budgetTooSmall(compiled *policy.Policy) (policy.Diagnostic, bool) {
	need := compiled.SocketCommandsPerMinute()
	loaded := e.exchanges.memberCount() + 1
	if need == 0 || loaded == 1 { // a lone policy over the budget is warned by Warnings
		return policy.Diagnostic{}, false
	}
	share := float64(policy.MaxSocketCommandsPerMinute) / float64(loaded)
	if need <= share {
		return policy.Diagnostic{}, false
	}
	return policy.Diagnostic{
		Pointer: "/spec/sources", Code: pb.DiagnosticCode_DIAGNOSTIC_CODE_COMMAND_BUDGET,
		Message: fmt.Sprintf("this policy needs about %.1f commands per minute per socket, but with %d policies "+
			"using sockets each gets %.1f of the %d the socket allows; some requests will report command_budget. "+
			"Unload a policy or lower the rate; policies loaded later lower the share further", need, loaded, share, policy.MaxSocketCommandsPerMinute),
	}, true
}

func supportsHost(compiled *policy.Policy) bool {
	for _, platform := range compiled.Platforms() {
		if strings.EqualFold(strings.TrimPrefix(platform.String(), "PLATFORM_"), goruntime.GOOS) {
			return true
		}
	}
	return false
}

func protoDiagnostics(diagnostics policy.Diagnostics) []*pb.PolicyDiagnostic {
	out := make([]*pb.PolicyDiagnostic, 0, len(diagnostics))
	for index := range diagnostics {
		out = append(out, diagnostics[index].Proto())
	}
	return out
}

func (e *Engine) load(ctx context.Context, document *pb.CollectionPolicy) (*Reply, error) {
	result, compiled, coverage := e.check(document)
	if compiled == nil {
		return &Reply{Result: result}, nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return nil, extension.Status(v1.Code_CANCELLED, "session closed")
	}
	if reply, found := e.loadedReply(ctx, result, compiled); found {
		return reply, nil
	}
	if len(e.order) >= MaxPolicies {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "at most %d policies per session", MaxPolicies)
	}
	var nonce [handleBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, extension.Status(v1.Code_INTERNAL, "policy handle unavailable")
	}
	entry := newLoaded(e, compiled, coverage, hex.EncodeToString(nonce[:]))
	result.Handle = entry.handle
	if warning, small := e.budgetTooSmall(compiled); small {
		result.Warnings = append(result.Warnings, warning.Proto())
	}
	records := entry.capabilities(ctx)
	if err := e.fits(entry, result, records); err != nil {
		entry.stop()
		return nil, err
	}
	if err := e.options.Registry.AddProbes(entry.probes()); err != nil {
		entry.stop()
		return nil, err
	}
	e.loaded[entry.handle] = entry
	if usesSockets(compiled) {
		e.exchanges.join(compiled.Name())
	}
	e.order = append(e.order, entry.handle)
	handle := entry.handle
	return &Reply{Result: result, Records: records, Undo: func() { _ = e.unload(handle) }}, nil
}

// loadedReply answers a load of a policy name that is already loaded: the
// same handle for the same digest, a conflict otherwise.
func (e *Engine) loadedReply(ctx context.Context, result *pb.CollectionPolicyResult, compiled *policy.Policy) (
	*Reply, bool,
) {
	for _, handle := range e.order {
		existing := e.loaded[handle]
		if existing.policy.Name() != compiled.Name() {
			continue
		}
		if existing.policy.Digest() == compiled.Digest() {
			result.Handle = handle
			return &Reply{Result: result, Records: existing.capabilities(ctx)}, true
		}
		result.Diagnostics = append(result.Diagnostics, &pb.PolicyDiagnostic{
			Pointer: "/metadata/name", Code: pb.DiagnosticCode_DIAGNOSTIC_CODE_CONFLICT,
			Message: fmt.Sprintf("a different policy named %q (version %s) is loaded; unload it first",
				compiled.Name(), existing.policy.Version()),
		})
		return &Reply{Result: result}, true
	}
	return nil, false
}

// fits refuses a load whose reply, or whose share of the list reply, would
// not fit MaxResultBytes, so every loaded policy can always be listed and
// unloaded.
func (e *Engine) fits(entry *loaded, result *pb.CollectionPolicyResult, records []*v1.Record) error {
	if size := proto.Size(&v1.Batch{CollectionPolicy: result, Records: records}); size > MaxResultBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED,
			"the policy's load reply has %d bytes; the limit is %d. Use fewer record types or fields", size,
			MaxResultBytes)
	}
	entry.listBytes = proto.Size(&v1.Batch{
		CollectionPolicy: &pb.CollectionPolicyResult{Loaded: []*pb.CollectionPolicyResult{entry.listResult()}},
		Records:          records,
	})
	total := entry.listBytes
	for _, handle := range e.order {
		total += e.loaded[handle].listBytes
	}
	if total > MaxResultBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED,
			"the loaded policies would list as %d bytes; the limit is %d. Unload a policy first", total,
			MaxResultBytes)
	}
	return nil
}

func (e *Engine) unload(handle string) error {
	e.mu.Lock()
	entry := e.loaded[handle]
	if entry == nil {
		e.mu.Unlock()
		return extension.Status(v1.Code_NOT_FOUND, "no loaded policy has this handle")
	}
	delete(e.loaded, handle)
	if usesSockets(entry.policy) {
		e.exchanges.leave(entry.policy.Name())
	}
	e.order = slices.DeleteFunc(e.order, func(candidate string) bool { return candidate == handle })
	e.mu.Unlock()
	entry.stop()
	e.options.Registry.RemoveProbes(entry.probeIDs())
	return nil
}

func (e *Engine) list(ctx context.Context) (*pb.CollectionPolicyResult, []*v1.Record) {
	e.mu.Lock()
	entries := make([]*loaded, 0, len(e.order))
	for _, handle := range e.order {
		entries = append(entries, e.loaded[handle])
	}
	e.mu.Unlock()
	result := &pb.CollectionPolicyResult{}
	records := make([]*v1.Record, 0, len(entries))
	for _, entry := range entries {
		result.Loaded = append(result.Loaded, entry.listResult())
		records = append(records, entry.capabilities(ctx)...)
	}
	return result, records
}
