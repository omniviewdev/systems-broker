package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Instance is one endpoint a source found. Peer is the process behind a
// socket, read by the engine after connecting; it is nil for files.
type Instance struct {
	Path string
	Peer *v1.ProcessRef
}

// Sources performs the I/O of one collection. Implementations send only
// [Request.Bytes] and enforce [Request.MaxResponseBytes] before allocating.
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
	// Classes lists the granted data classes. Requests of other classes are
	// not sent; sensitive fields need DATA_CLASS_READ_SENSITIVE.
	Classes []pb.DataClass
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
// inspected; Nodes counts the nodes of every parsed response.
type Result struct {
	Records     []Record
	Limitations []*pb.Limitation
	Partial     bool
	Work        uint64
	Nodes       uint64
}

// ErrInstanceMismatch reports an instance path that matches no glob of its source.
var ErrInstanceMismatch = errors.New("instance path matches no glob of its source")

// Collect runs one poll. Instances are processed one at a time: responses are
// parsed once per instance and request, each record type walks its foreach
// response once, and the instance's responses are released before the next
// instance, except for single-path sources that other instances reference.
// Records are returned grouped by record type in declaration order. Errors
// are returned only for Sources contract violations; source failures become
// limitations.
func (p *Policy) Collect(ctx context.Context, sources Sources, options *Options) (*Result, error) {
	run := &collection{
		ctx: ctx, policy: p, sources: sources, result: &Result{},
		classes: make(map[pb.DataClass]bool), limitations: map[string]*pb.Limitation{},
		instances: map[*Source][]*instanceState{},
	}
	for _, class := range options.Classes {
		run.classes[class] = true
	}
	for _, source := range p.sources {
		if err := run.discover(source); err != nil {
			return nil, err
		}
	}
	run.ids = make([]map[string]bool, len(p.records))
	for index := range run.ids {
		run.ids[index] = map[string]bool{}
	}
	for _, source := range p.sources {
		for _, instance := range run.instances[source] {
			run.collectInstance(instance)
		}
	}
	slices.SortStableFunc(run.result.Records, func(a, b Record) int { return a.order - b.order })
	run.result.Work = run.walker.work
	run.result.Partial = run.dropped
	for _, key := range run.order {
		limitation := run.limitations[key]
		run.result.Limitations = append(run.result.Limitations, limitation)
		if limitation.GetCode() != pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED {
			run.result.Partial = true
		}
	}
	return run.result, nil
}

type collection struct {
	ctx         context.Context //nolint:containedctx // one collection is one call
	policy      *Policy
	sources     Sources
	result      *Result
	classes     map[pb.DataClass]bool
	instances   map[*Source][]*instanceState
	limitations map[string]*pb.Limitation
	order       []string
	walker      walker
	bytes       int
	full        bool
	dropped     bool              // a limitation was not recorded because of MaxLimitations
	ids         []map[string]bool // record IDs seen per record type
}

type instanceState struct {
	source    *Source
	path      string
	labels    map[string]string
	peer      *v1.ProcessRef
	token     string
	responses map[*Request]*document
	tried     map[*Request]bool
	paths     map[int]int32            // request path slot -> node, -1 when absent; kept on the read instance
	indexes   map[int]map[string]int32 // join slot -> key -> entry; kept on the read instance
	joined    map[int]map[int32]int32  // join slot -> entry -> selected node; kept on the read instance
}

// collectInstance maps every record type whose foreach reads the instance's
// source, then releases the instance unless other instances may reference it.
func (c *collection) collectInstance(instance *instanceState) {
	for _, record := range c.policy.records {
		if record.request.source == instance.source && !c.full {
			c.collect(record, instance)
		}
	}
	if !instance.source.singleton {
		instance.release()
	}
}

// release drops the parsed responses and caches of a finished instance.
func (s *instanceState) release() {
	s.responses, s.paths, s.indexes, s.joined = nil, nil, nil, nil
}

func (c *collection) discover(source *Source) error {
	found, err := c.sources.Instances(c.ctx, source)
	if err != nil {
		if fetchErr, ok := errors.AsType[*FetchError](err); ok {
			c.limit(fetchErr.Code, source.pointer, nil, "")
			return nil
		}
		return fmt.Errorf("list instances of source %q: %w", source.name, err)
	}
	sort.Slice(found, func(i, j int) bool { return found[i].Path < found[j].Path })
	for index := range found {
		instance := &found[index]
		labels, ok := source.Labels(instance.Path)
		if !ok {
			return fmt.Errorf("%w: source %q, path %q", ErrInstanceMismatch, source.name, instance.Path)
		}
		if deniedPath(instance.Path) != "" {
			c.limit(pb.LimitationCode_LIMITATION_CODE_DENIED, source.pointer, labels, "")
			continue
		}
		if len(c.instances[source]) == source.maxInstances {
			c.limit(pb.LimitationCode_LIMITATION_CODE_INSTANCE_LIMIT, source.pointer.Key("max_instances"), nil, "")
			break
		}
		state := &instanceState{
			source: source, path: instance.Path, labels: labels, peer: instance.Peer,
			responses: map[*Request]*document{}, tried: map[*Request]bool{}, paths: map[int]int32{},
			indexes: map[int]map[string]int32{}, joined: map[int]map[int32]int32{},
		}
		if instance.Peer != nil {
			state.token = strconv.FormatUint(instance.Peer.GetStartToken(), 10)
		}
		c.instances[source] = append(c.instances[source], state)
	}
	return nil
}

// response fetches, caps, parses and masks one response once per instance.
func (c *collection) response(request *Request, instance *instanceState) *document {
	if c.ctx.Err() != nil {
		c.limit(pb.LimitationCode_LIMITATION_CODE_TIMEOUT, request.pointer, instance.labels, request.name)
		return nil
	}
	if instance.tried[request] {
		return instance.responses[request]
	}
	instance.tried[request] = true
	if !c.classes[request.class] {
		c.limit(pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED, request.pointer, instance.labels, request.name)
		return nil
	}
	raw, err := c.sources.Fetch(c.ctx, request, &Instance{Path: instance.path, Peer: instance.peer})
	if err != nil {
		code := pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
		if fetchErr, ok := errors.AsType[*FetchError](err); ok {
			code = fetchErr.Code
		}
		c.limit(code, request.pointer, instance.labels, request.name)
		return nil
	}
	if uint64(len(raw)) > request.maxResponseBytes {
		c.limit(pb.LimitationCode_LIMITATION_CODE_TOO_LARGE, request.pointer, instance.labels, request.name)
		return nil
	}
	doc, err := parseDocument(raw)
	if err != nil {
		c.limit(pb.LimitationCode_LIMITATION_CODE_UNPARSABLE, request.pointer, instance.labels, request.name)
		return nil
	}
	c.result.Nodes += uint64(len(doc.nodes))
	if request.entry != nil && request.entry.Mask != nil {
		c.mask(doc, request.entry.Mask)
	}
	instance.responses[request] = doc
	return doc
}

func (c *collection) mask(doc *document, mask *ResponseMask) {
	path, err := parsePath(mask.Object)
	if err != nil {
		return
	}
	object := c.walker.selectOne(doc, 0, path)
	if object < 0 || doc.nodes[object].kind != kindObject {
		return
	}
	doc.children(object, func(child int32) bool {
		if mask.Secret(doc.key(child)) {
			doc.nodes[child].flags |= flagMasked
		}
		return true
	})
}

// related returns the instance a referenced request reads: the same instance,
// or the only instance of a single-path source.
func (c *collection) related(request *Request, instance *instanceState) *instanceState {
	if request.source == instance.source {
		return instance
	}
	others := c.instances[request.source]
	if len(others) != 1 {
		return nil
	}
	return others[0]
}

func (c *collection) collect(record *recordType, instance *instanceState) {
	doc := c.response(record.request, instance)
	if doc == nil {
		return
	}
	c.walker.selectAll(doc, 0, record.path, func(selected match) bool {
		if c.accepts(record, doc, selected) {
			c.emit(record, instance, doc, selected)
		}
		return !c.full && c.ctx.Err() == nil
	})
}

func (c *collection) accepts(record *recordType, doc *document, selected match) bool {
	kind := doc.nodes[selected.node].kind
	fraction := doc.nodes[selected.node].flags&flagFraction != 0
	switch record.is {
	case pb.JsonKind_JSON_KIND_OBJECT:
		return kind == kindObject && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_ARRAY:
		return kind == kindArray && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_STRING:
		return kind == kindString && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_NUMBER:
		return kind == kindNumber && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_INTEGER:
		return kind == kindNumber && !fraction && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_FRACTION:
		return kind == kindNumber && fraction && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_BOOL:
		return kind == kindBool && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_NULL:
		return kind == kindNull && c.existsOK(record, doc, selected)
	case pb.JsonKind_JSON_KIND_UNSPECIFIED:
		return c.existsOK(record, doc, selected)
	default:
		return false
	}
}

func (c *collection) existsOK(record *recordType, doc *document, selected match) bool {
	return record.exists == nil || c.walker.selectOne(doc, selected.node, record.exists) >= 0
}

func (c *collection) emit(record *recordType, instance *instanceState, doc *document, selected match) {
	values := make([]typed, len(record.fields))
	present := make([]bool, len(record.fields))
	for index, member := range record.fields {
		if member.sensitive && !c.classes[pb.DataClass_DATA_CLASS_READ_SENSITIVE] {
			c.limit(pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED, member.pointer, nil, "")
			continue
		}
		c.walker.work++
		converted, found, valid := c.evaluate(member, instance, doc, selected)
		if !found || !valid {
			code := pb.LimitationCode_LIMITATION_CODE_FIELD_INVALID
			if !found {
				code = pb.LimitationCode_LIMITATION_CODE_MISSING_REQUIRED
			}
			if !valid || member.required {
				c.limitAt(code, member.pointer, instance.labels, record.request.name, doc, selected.node)
			}
			if member.required {
				return
			}
			continue
		}
		values[index], present[index] = converted, true
	}
	c.store(record, instance, values, present)
}

func (c *collection) store(record *recordType, instance *instanceState, values []typed, present []bool) {
	parts := make([]string, 0, len(record.identity)+1)
	if instance.token != "" {
		parts = append(parts, instance.token)
	}
	for _, member := range record.identity {
		for index, candidate := range record.fields {
			if candidate == member {
				parts = append(parts, identityText(member, values[index]))
			}
		}
	}
	id := strings.Join(parts, "/")
	if c.ids[record.index][id] {
		c.limit(pb.LimitationCode_LIMITATION_CODE_IDENTITY_CONFLICT, record.pointer.Key("identity"), instance.labels,
			record.request.name)
		return
	}
	var payload []byte
	for index, member := range record.fields {
		if present[index] {
			payload = appendField(payload, member, values[index])
		}
	}
	size := len(payload) + len(id)
	if len(c.result.Records) >= c.policy.maxRecords || c.bytes+size > c.policy.maxBytes {
		c.limit(pb.LimitationCode_LIMITATION_CODE_TRUNCATED, "/spec/limits", nil, "")
		c.full = true
		return
	}
	c.ids[record.index][id] = true
	c.bytes += size
	c.result.Records = append(
		c.result.Records,
		Record{Type: record.name, ID: id, Payload: payload, order: record.index},
	)
}

// evaluate selects and converts one field. found is false when the selection
// is absent; valid is false when a present value does not convert.
func (c *collection) evaluate(
	member *field, instance *instanceState, doc *document, selected match,
) (typed, bool, bool) {
	var input value
	switch member.selector {
	case fromPath:
		node := c.walker.selectOne(doc, selected.node, member.path)
		if node < 0 {
			return c.absent(member)
		}
		input = nodeValue(doc, node)
	case fromRequestPath:
		other, node := c.requestPath(member, instance)
		if node < 0 {
			return c.absent(member)
		}
		input = nodeValue(other, node)
	case fromBind:
		input = textValue(selected.binds[member.bind])
	case fromLabel:
		input = textValue(instance.labels[member.label])
	case fromJoin:
		other, node := c.joinLookup(member, instance, doc, selected)
		if node < 0 {
			return c.absent(member)
		}
		input = nodeValue(other, node)
	case fromBuiltin:
		if instance.peer == nil {
			return typed{}, false, true
		}
		encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(instance.peer)
		return typed{bytes: encoded}, true, err == nil
	}
	converted, ok := convert(member, input)
	return converted, true, ok
}

func (c *collection) absent(member *field) (typed, bool, bool) {
	if member.transform == pb.Transform_TRANSFORM_EXISTS {
		return typed{b: false}, true, true
	}
	return typed{}, false, true
}

func (c *collection) requestPath(member *field, instance *instanceState) (*document, int32) {
	target := c.related(member.request, instance)
	if target == nil {
		return nil, -1
	}
	doc := c.response(member.request, target)
	if doc == nil {
		return nil, -1
	}
	if node, cached := target.paths[member.slot]; cached {
		return doc, node
	}
	node := c.walker.selectOne(doc, 0, member.path)
	target.paths[member.slot] = node
	return doc, node
}

func (c *collection) joinLookup(member *field, instance *instanceState, doc *document, selected match) (*document,
	int32,
) {
	spec := member.join
	target := c.related(spec.request, instance)
	if target == nil {
		return nil, -1
	}
	other := c.response(spec.request, target)
	if other == nil {
		return nil, -1
	}
	index, built := target.indexes[member.slot]
	if !built {
		index = map[string]int32{}
		c.walker.selectAll(other, 0, spec.index, func(entry match) bool {
			key := strings.Join(entry.binds, "\x00")
			if _, taken := index[key]; !taken {
				index[key] = entry.node
			}
			return true
		})
		target.indexes[member.slot] = index
		target.joined[member.slot] = map[int32]int32{}
	}
	parts := make([]string, 0, len(spec.keys))
	for _, key := range spec.keys {
		if key.bind >= 0 {
			parts = append(parts, selected.binds[key.bind])
			continue
		}
		node := c.walker.selectOne(doc, selected.node, key.path)
		if node < 0 || doc.nodes[node].kind == kindObject || doc.nodes[node].kind == kindArray {
			return nil, -1
		}
		parts = append(parts, doc.text(node))
	}
	entry, found := index[strings.Join(parts, "\x00")]
	if !found {
		return nil, -1
	}
	if node, cached := target.joined[member.slot][entry]; cached {
		return other, node
	}
	node := c.walker.selectOne(other, entry, spec.path)
	target.joined[member.slot][entry] = node
	return other, node
}

// limit records a limitation once per code, element, instance and request,
// counting repeats. It returns the limitation only when it is new.
func (c *collection) limit(
	code pb.LimitationCode, pointer Pointer, labels map[string]string, request string,
) *pb.Limitation {
	key := fmt.Sprint(int32(code), "\x00", pointer, "\x00", labelKey(labels), "\x00", request)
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
		Count: 1,
	}
	c.limitations[key] = limitation
	c.order = append(c.order, key)
	return limitation
}

func labelKey(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for key, value := range labels {
		keys = append(keys, key+"="+value)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// limitAt records a limitation about one response node. The response pointer
// is computed only for the first occurrence, so repeated failures stay linear.
func (c *collection) limitAt(
	code pb.LimitationCode, pointer Pointer, labels map[string]string, request string, doc *document, node int32,
) {
	if limitation := c.limit(code, pointer, labels, request); limitation != nil {
		limitation.ResponsePointer = doc.pointer(node, &c.walker.work)
	}
}
