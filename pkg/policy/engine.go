package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Instance is one endpoint a source found. Peer is the process behind a
// socket, read by the engine after connecting; it is nil for files. A
// non-zero Problem reports an endpoint, or a directory on the way to one,
// that failed the engine's checks; it is reported and never read.
type Instance struct {
	Path    string
	Peer    *v1.ProcessRef
	Problem pb.LimitationCode
}

// Sources performs the I/O of one collection. Implementations send only
// [Request.Bytes], enforce [Request.MaxResponseBytes] before allocating,
// account the responses they hold, and must be safe for concurrent use:
// instances of one source are mapped in parallel up to the source's
// concurrency.
type Sources interface {
	// Instances lists the endpoints of a source that match its globs.
	Instances(ctx context.Context, source *Source) ([]Instance, error)
	// Fetch runs one request against one instance and returns the raw response.
	Fetch(ctx context.Context, request *Request, instance *Instance) ([]byte, error)
}

// FetchError is a transport failure with a fixed code. Errors of any other
// type are reported as LIMITATION_CODE_UNAVAILABLE.
type FetchError struct {
	Code pb.LimitationCode
}

func (e *FetchError) Error() string {
	return "source exchange failed: " + strings.ToLower(strings.TrimPrefix(e.Code.String(), "LIMITATION_CODE_"))
}

// Options holds the grant-dependent switches of one collection.
type Options struct {
	// Classes lists the data classes granted to every source. Requests of other
	// classes are not sent; sensitive fields need DATA_CLASS_READ_SENSITIVE.
	Classes []pb.DataClass
	// SourceClasses replaces Classes for the named sources.
	SourceClasses map[string][]pb.DataClass
	// HashKey keys the hash transform. The broker sets a random key per
	// session, so hashes of guessable values, such as object names, cannot
	// be tested offline. Nil gives plain SHA-256, for fixture tests.
	HashKey []byte
	// Memory is the budget parsed responses and join indexes are charged to.
	// Nil gives the collection a private budget of DefaultMemory.
	Memory *Memory
}

func (o *Options) granted(source *Source, class pb.DataClass) bool {
	if classes, ok := o.SourceClasses[source.name]; ok {
		return slices.Contains(classes, class)
	}
	return slices.Contains(o.Classes, class)
}

// Record is one encoded record. Payload is the deterministic protobuf
// encoding of the record type's synthesized message.
type Record struct {
	Type    string
	ID      string
	Payload []byte

	order int // record type index
}

// Result is one collection. Work counts the response nodes the engine
// inspected; Nodes counts the nodes of every parsed response. Incomplete
// lists the record types whose enumeration this collection cannot prove
// complete, because an instance, response or record was missing or dropped.
type Result struct {
	Records     []Record
	Limitations []*pb.Limitation
	Partial     bool
	Incomplete  []string
	Work        uint64
	Nodes       uint64
}

// ErrInstanceMismatch reports an instance path that matches no glob of its source.
var ErrInstanceMismatch = errors.New("instance path matches no glob of its source")

// Collect runs one poll. Single-path sources are read first and kept, because
// other instances may reference them. Every other instance is read, mapped and
// released by one worker; up to the source's concurrency run in parallel.
// Results merge in path order, so output does not depend on scheduling.
// Records are grouped by record type in declaration order. Errors are
// returned only for Sources contract violations; source failures become
// limitations. Work over all instances is capped by MaxWork, and memory by
// the options' budget.
func (p *Policy) Collect(ctx context.Context, sources Sources, options *Options) (*Result, error) {
	memory := options.Memory
	if memory == nil {
		memory = NewMemory(DefaultMemory)
	}
	run := &collection{
		ctx: ctx, policy: p, sources: sources, options: options, memory: memory, result: &Result{},
		limitations: map[string]*pb.Limitation{}, instances: map[*Source][]*instanceState{},
		ids: make([]map[string]bool, len(p.records)), incomplete: make([]bool, len(p.records)),
		meter: meter{ctx: ctx, limit: MaxWork},
	}
	for index := range run.ids {
		run.ids[index] = map[string]bool{}
	}
	for _, source := range p.sources {
		if err := run.discover(source); err != nil {
			return nil, err
		}
	}
	defer run.releaseSingletons()
	for _, source := range p.sources {
		if source.singleton {
			for _, instance := range run.instances[source] {
				run.merge(run.newPass(instance).mapAll())
			}
		}
	}
	for _, source := range p.sources {
		if !source.singleton {
			run.parallel(source)
		}
	}
	return run.finish(), nil
}

type collection struct {
	ctx         context.Context //nolint:containedctx // one collection is one call
	policy      *Policy
	sources     Sources
	options     *Options
	memory      *Memory
	meter       meter
	emitted     atomic.Int64 // records emitted by all passes, before merging
	emitBytes   atomic.Int64 // their encoded bytes
	result      *Result
	instances   map[*Source][]*instanceState
	limitations map[string]*pb.Limitation
	order       []string
	work        uint64
	bytes       int
	full        bool
	dropped     bool              // a limitation was not recorded because of MaxLimitations
	ids         []map[string]bool // record IDs seen per record type
	incomplete  []bool
}

// instanceState is one instance of a collection. Its responses are written
// only by the pass that owns the instance; join indexes over them may be
// built by any pass, under mu, once per request and index path.
type instanceState struct {
	source    *Source
	path      string
	labels    map[string]string
	peer      *v1.ProcessRef
	token     string
	responses map[*Request]*document // by shared exchange
	tried     map[*Request]bool

	mu      sync.Mutex
	held    int64 // bytes charged to the memory budget for this instance
	indexes map[indexKey]map[string]int32
}

type indexKey struct {
	request *Request
	path    string
}

// charge reserves memory for an instance's parsed data.
func (c *collection) charge(state *instanceState, n int64) error {
	if err := c.memory.Acquire(n); err != nil {
		return err
	}
	state.mu.Lock()
	state.held += n
	state.mu.Unlock()
	return nil
}

// release returns an instance's memory and drops its responses.
func (c *collection) release(state *instanceState) {
	state.mu.Lock()
	held := state.held
	state.held, state.responses, state.indexes = 0, nil, nil
	state.mu.Unlock()
	c.memory.Release(held)
}

func (c *collection) discover(source *Source) error {
	found, err := c.sources.Instances(c.ctx, source)
	if err != nil {
		if fetchErr, ok := errors.AsType[*FetchError](err); ok {
			c.limit(fetchErr.Code, source.pointer, nil, "", "")
			c.markSource(source)
			return nil
		}
		return fmt.Errorf("list instances of source %q: %w", source.name, err)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	for index := range found {
		instance := &found[index]
		labels, ok := source.Labels(instance.Path)
		if instance.Problem != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
			c.limit(instance.Problem, source.pointer, labels, "", "")
			c.markSource(source)
			continue
		}
		if !ok {
			return fmt.Errorf("%w: source %q, path %q", ErrInstanceMismatch, source.name, instance.Path)
		}
		if deniedPath(instance.Path) != "" {
			c.limit(pb.LimitationCode_LIMITATION_CODE_DENIED, source.pointer, labels, "", "")
			c.markSource(source)
			continue
		}
		if len(c.instances[source]) == source.maxInstances {
			c.limit(pb.LimitationCode_LIMITATION_CODE_INSTANCE_LIMIT, source.pointer.Key("max_instances"), nil, "", "")
			c.markSource(source)
			break
		}
		state := &instanceState{
			source: source, path: instance.Path, labels: labels, peer: instance.Peer,
			responses: map[*Request]*document{}, tried: map[*Request]bool{}, indexes: map[indexKey]map[string]int32{},
		}
		if instance.Peer != nil {
			state.token = strconv.FormatUint(instance.Peer.GetStartToken(), 10)
		}
		c.instances[source] = append(c.instances[source], state)
	}
	return nil
}

// markSource marks every record type of a source incomplete.
func (c *collection) markSource(source *Source) {
	for _, record := range c.policy.records {
		if record.request.source == source {
			c.incomplete[record.index] = true
		}
	}
}

func (c *collection) releaseSingletons() {
	for _, source := range c.policy.sources {
		if source.singleton {
			for _, instance := range c.instances[source] {
				c.release(instance)
			}
		}
	}
}

// parallel maps the instances of one source with at most its concurrency in
// flight, then merges their results in path order.
func (c *collection) parallel(source *Source) {
	instances := c.instances[source]
	results := make([]*pass, len(instances))
	slots := make(chan struct{}, source.concurrency)
	var workers sync.WaitGroup
	for index, instance := range instances {
		if c.ctx.Err() != nil {
			break
		}
		slots <- struct{}{}
		workers.Go(func() {
			defer func() { <-slots }()
			current := c.newPass(instance)
			current.mapAll()
			c.release(instance)
			results[index] = current
		})
	}
	workers.Wait()
	for index, current := range results {
		if current == nil {
			c.limit(pb.LimitationCode_LIMITATION_CODE_TIMEOUT, source.pointer, instances[index].labels, "", "")
			c.markSource(source)
			continue
		}
		c.merge(current)
	}
}

// merge adds one instance's output in a fixed order: limitations, then records
// subject to the identity, record and byte caps.
func (c *collection) merge(current *pass) {
	c.work += current.walker.work
	c.result.Nodes += current.nodes
	for index, incomplete := range current.incomplete {
		c.incomplete[index] = c.incomplete[index] || incomplete
	}
	for _, pending := range current.limits {
		key := limitKey(pending.code, pending.pointer, pending.labels, pending.request)
		if existing, ok := c.limitations[key]; ok {
			existing.Count += pending.count
			continue
		}
		if limitation := c.limit(pending.code, pending.pointer, pending.labels, pending.request,
			pending.responsePointer); limitation != nil {
			limitation.Count = pending.count
		}
	}
	for index := range current.records {
		c.store(&current.records[index], current.instance)
	}
}

func (c *collection) store(record *pendingRecord, instance *instanceState) {
	if c.full {
		return
	}
	if c.ids[record.order][record.ID] {
		c.limit(
			pb.LimitationCode_LIMITATION_CODE_IDENTITY_CONFLICT,
			record.pointer,
			instance.labels,
			record.request,
			"",
		)
		c.incomplete[record.order] = true
		return
	}
	size := len(record.Payload) + len(record.ID)
	if len(c.result.Records) >= c.policy.maxRecords || c.bytes+size > c.policy.maxBytes {
		c.limit(pb.LimitationCode_LIMITATION_CODE_TRUNCATED, "/spec/limits", nil, "", "")
		c.full = true
		for index := range c.incomplete {
			c.incomplete[index] = true
		}
		return
	}
	c.ids[record.order][record.ID] = true
	c.bytes += size
	c.result.Records = append(c.result.Records, record.Record)
}

func (c *collection) finish() *Result {
	stopped := pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED
	switch {
	case c.ctx.Err() != nil:
		stopped = pb.LimitationCode_LIMITATION_CODE_TIMEOUT
	case c.meter.used.Load() > c.meter.limit:
		stopped = pb.LimitationCode_LIMITATION_CODE_WORK_LIMIT
	}
	if stopped != pb.LimitationCode_LIMITATION_CODE_UNSPECIFIED {
		c.limit(stopped, "", nil, "", "")
		for index := range c.incomplete {
			c.incomplete[index] = true
		}
	}
	slices.SortStableFunc(c.result.Records, func(a, b Record) int { return a.order - b.order })
	c.result.Work = c.work
	c.result.Partial = c.dropped
	for _, key := range c.order {
		limitation := c.limitations[key]
		c.result.Limitations = append(c.result.Limitations, limitation)
		if limitation.GetCode() != pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED {
			c.result.Partial = true
		}
	}
	for index, record := range c.policy.records {
		if c.incomplete[index] {
			c.result.Incomplete = append(c.result.Incomplete, record.name)
		}
	}
	return c.result
}

// limit records a limitation once per code, element, instance and request,
// counting repeats. It returns the limitation only when it is new.
func (c *collection) limit(
	code pb.LimitationCode, pointer Pointer, labels map[string]string, request, responsePointer string,
) *pb.Limitation {
	key := limitKey(code, pointer, labels, request)
	if existing, ok := c.limitations[key]; ok {
		existing.Count++
		return nil
	}
	if len(c.order) >= MaxLimitations {
		c.dropped = true
		return nil
	}
	limitation := &pb.Limitation{
		Code: code, PolicyPointer: string(pointer), Instance: labels, Request: request,
		ResponsePointer: responsePointer, Count: 1,
	}
	c.limitations[key] = limitation
	c.order = append(c.order, key)
	return limitation
}

func limitKey(code pb.LimitationCode, pointer Pointer, labels map[string]string, request string) string {
	return fmt.Sprint(int32(code), "\x00", pointer, "\x00", labelKey(labels), "\x00", request)
}

func labelKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for key, value := range labels {
		keys = append(keys, key+"="+value)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}
