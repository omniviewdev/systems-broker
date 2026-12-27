package policy

import (
	"errors"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// pass maps one instance. Its caches, counters and output are private, so
// passes of different instances run in parallel; the only shared state it
// reads is the prefetched responses of single-path sources.
type pass struct {
	run        *collection
	instance   *instanceState
	walker     walker
	nodes      uint64
	paths      map[slotKey]int32
	joined     map[joinedKey]int32
	records    []pendingRecord
	limits     []*pendingLimit
	seen       map[string]*pendingLimit
	incomplete []bool
}

type slotKey struct {
	target *instanceState
	slot   int
}

// joinedKey caches the node a join field reads from one index entry, so
// matches that join to the same entry do not walk its path again.
type joinedKey struct {
	slot  slotKey
	entry int32
}

type pendingRecord struct {
	Record

	pointer Pointer
	request string
}

type pendingLimit struct {
	code            pb.LimitationCode
	pointer         Pointer
	labels          map[string]string
	request         string
	responsePointer string
	count           uint32
}

func (c *collection) newPass(instance *instanceState) *pass {
	return &pass{
		run: c, instance: instance, walker: walker{meter: &c.meter}, paths: map[slotKey]int32{},
		joined: map[joinedKey]int32{},
		seen:   map[string]*pendingLimit{}, incomplete: make([]bool, len(c.policy.records)),
	}
}

// mapAll reads every request of the instance's source and maps every record
// type whose foreach reads it.
func (p *pass) mapAll() *pass {
	for _, request := range p.run.policy.requests {
		if request.source == p.instance.source {
			p.response(request, p.instance)
		}
	}
	for _, record := range p.run.policy.records {
		if record.request.source == p.instance.source {
			p.collect(record)
		}
	}
	p.walker.flush()
	return p
}

// limit records a limitation in this pass, counting repeats. The response
// pointer is computed only for the first occurrence, so repeats stay linear.
func (p *pass) limit(code pb.LimitationCode, pointer Pointer, request string, doc *document, node int32) {
	key := limitKey(code, pointer, p.instance.labels, request)
	if existing, ok := p.seen[key]; ok {
		existing.count++
		return
	}
	pending := &pendingLimit{code: code, pointer: pointer, labels: p.instance.labels, request: request, count: 1}
	if doc != nil && len(p.limits) < MaxLimitations {
		pending.responsePointer = doc.pointer(node, &p.walker.work)
	}
	p.seen[key] = pending
	p.limits = append(p.limits, pending)
}

// response returns the parsed response of a request for its own instance,
// fetching it once per shared exchange, or the prefetched response of a
// single-path source. Each request's own response cap applies.
func (p *pass) response(request *Request, target *instanceState) *document {
	exchange := request.exchange
	var doc *document
	if target != p.instance || p.instance.tried[exchange] {
		doc = target.responses[exchange]
	} else {
		p.instance.tried[exchange] = true
		doc = p.fetch(exchange)
	}
	if doc != nil && uint64(len(doc.data)) > request.maxResponseBytes {
		p.limit(pb.LimitationCode_LIMITATION_CODE_TOO_LARGE, request.pointer, request.name, nil, 0)
		return nil
	}
	return doc
}

// fetch reads and parses one exchange, charging the parse to the budget.
func (p *pass) fetch(request *Request) *document {
	ctx := p.run.ctx
	if ctx.Err() != nil {
		p.limit(pb.LimitationCode_LIMITATION_CODE_TIMEOUT, request.pointer, request.name, nil, 0)
		return nil
	}
	if !p.run.options.granted(request.source, request.class) {
		p.limit(pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED, request.pointer, request.name, nil, 0)
		return nil
	}
	raw, err := p.run.sources.Fetch(ctx, request, &Instance{Path: p.instance.path, Peer: p.instance.peer})
	if err != nil {
		code := pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE
		if fetchErr, ok := errors.AsType[*FetchError](err); ok {
			code = fetchErr.Code
		}
		p.limit(code, request.pointer, request.name, nil, 0)
		return nil
	}
	if uint64(len(raw)) > request.fetchBytes {
		p.limit(pb.LimitationCode_LIMITATION_CODE_TOO_LARGE, request.pointer, request.name, nil, 0)
		return nil
	}
	doc, err := parseDocument(raw, func(n int64) error { return p.run.charge(p.instance, n) })
	if err != nil {
		code := pb.LimitationCode_LIMITATION_CODE_UNPARSABLE
		if fetchErr, ok := errors.AsType[*FetchError](err); ok {
			code = fetchErr.Code
		}
		p.limit(code, request.pointer, request.name, nil, 0)
		return nil
	}
	p.nodes += uint64(len(doc.nodes))
	if request.entry != nil && request.entry.Mask != nil {
		p.mask(doc, request.entry.Mask)
	}
	p.instance.responses[request] = doc
	return doc
}

func (p *pass) mask(doc *document, mask *ResponseMask) {
	path, err := parsePath(mask.Object)
	if err != nil {
		return
	}
	object := p.walker.selectOne(doc, 0, path)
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
func (p *pass) related(request *Request) *instanceState {
	if request.source == p.instance.source {
		return p.instance
	}
	others := p.run.instances[request.source]
	if len(others) != 1 {
		return nil
	}
	return others[0]
}

func (p *pass) collect(record *recordType) {
	doc := p.response(record.request, p.instance)
	if doc == nil {
		p.incomplete[record.index] = true
		return
	}
	p.walker.selectAll(doc, 0, record.path, func(selected match) bool {
		if p.accepts(record, doc, selected) {
			p.emit(record, doc, selected)
		}
		return !p.walker.stopped && p.run.emitted.Load() <= int64(p.run.policy.maxRecords) &&
			p.run.emitBytes.Load() <= int64(p.run.policy.maxBytes)
	})
	if p.walker.stopped {
		p.incomplete[record.index] = true
	}
}

func (p *pass) accepts(record *recordType, doc *document, selected match) bool {
	node := &doc.nodes[selected.node]
	fraction := node.flags&flagFraction != 0
	var kindOK bool
	switch record.is {
	case pb.JsonKind_JSON_KIND_OBJECT:
		kindOK = node.kind == kindObject
	case pb.JsonKind_JSON_KIND_ARRAY:
		kindOK = node.kind == kindArray
	case pb.JsonKind_JSON_KIND_STRING:
		kindOK = node.kind == kindString
	case pb.JsonKind_JSON_KIND_NUMBER:
		kindOK = node.kind == kindNumber
	case pb.JsonKind_JSON_KIND_INTEGER:
		kindOK = node.kind == kindNumber && !fraction
	case pb.JsonKind_JSON_KIND_FRACTION:
		kindOK = node.kind == kindNumber && fraction
	case pb.JsonKind_JSON_KIND_BOOL:
		kindOK = node.kind == kindBool
	case pb.JsonKind_JSON_KIND_NULL:
		kindOK = node.kind == kindNull
	case pb.JsonKind_JSON_KIND_UNSPECIFIED:
		kindOK = true
	}
	return kindOK && (record.exists == nil || p.walker.selectOne(doc, selected.node, record.exists) >= 0)
}

func (p *pass) emit(record *recordType, doc *document, selected match) {
	values, present, ok := p.fieldValues(record, doc, selected)
	if !ok {
		p.incomplete[record.index] = true
		return
	}
	parts := make([]string, 0, len(record.identity)+1)
	if p.instance.token != "" {
		parts = append(parts, p.instance.token)
	}
	for _, member := range record.identity {
		for index, candidate := range record.fields {
			if candidate == member {
				parts = append(parts, identityText(member, values[index]))
			}
		}
	}
	var payload []byte
	for index, member := range record.fields {
		if present[index] {
			payload = appendField(payload, member, values[index])
		}
	}
	id := strings.Join(parts, "/")
	p.run.emitted.Add(1)
	p.run.emitBytes.Add(int64(len(payload) + len(id)))
	p.records = append(p.records, pendingRecord{
		Type: record.name, ID: id, Payload: payload, order: record.index,
		pointer: record.pointer.Key("identity"), request: record.request.name,
	})
}

// fieldValues evaluates every field of one record. It reports false when the
// work limit stops it or a required field is missing or invalid.
func (p *pass) fieldValues(record *recordType, doc *document, selected match) ([]typed, []bool, bool) {
	values := make([]typed, len(record.fields))
	present := make([]bool, len(record.fields))
	sensitive := p.run.options.granted(record.request.source, pb.DataClass_DATA_CLASS_READ_SENSITIVE)
	for index, member := range record.fields {
		if member.sensitive && !sensitive {
			p.limit(pb.LimitationCode_LIMITATION_CODE_SENSITIVE_OMITTED, member.pointer, "", nil, 0)
			continue
		}
		if !p.walker.charge(1) {
			return nil, nil, false
		}
		converted, found, valid := p.evaluate(member, doc, selected)
		if found && valid {
			values[index], present[index] = converted, true
			continue
		}
		code := pb.LimitationCode_LIMITATION_CODE_FIELD_INVALID
		if !found {
			code = pb.LimitationCode_LIMITATION_CODE_MISSING_REQUIRED
		}
		if !valid || member.required {
			p.limit(code, member.pointer, record.request.name, doc, selected.node)
		}
		if member.required {
			return nil, nil, false
		}
	}
	return values, present, true
}

// evaluate selects and converts one field. found is false when the selection
// is absent; valid is false when a present value does not convert.
func (p *pass) evaluate(member *field, doc *document, selected match) (typed, bool, bool) {
	var input value
	switch member.selector {
	case fromPath:
		node := p.walker.selectOne(doc, selected.node, member.path)
		if node < 0 {
			return absent(member)
		}
		input = nodeValue(doc, node)
		if input.kind() == kindNull {
			return absent(member)
		}
	case fromRequestPath:
		other, node := p.requestPath(member)
		if node < 0 {
			return absent(member)
		}
		input = nodeValue(other, node)
	case fromBind:
		input = textValue(selected.binds[member.bind])
	case fromLabel:
		input = textValue(p.instance.labels[member.label])
	case fromJoin:
		other, node := p.joinLookup(member, doc, selected)
		if node < 0 {
			return absent(member)
		}
		input = nodeValue(other, node)
	case fromBuiltin:
		if p.instance.peer == nil {
			return typed{}, false, true
		}
		encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(p.instance.peer)
		return typed{bytes: encoded}, true, err == nil
	}
	if (input.doc != nil && input.kind() == kindNull) || !p.walker.charge(input.span()) {
		return typed{}, false, true
	}
	converted, ok := convert(member, input, p.run.options.HashKey)
	return converted, true, ok
}

func absent(member *field) (typed, bool, bool) {
	if member.transform == pb.Transform_TRANSFORM_EXISTS {
		return typed{b: false}, true, true
	}
	return typed{}, false, true
}

func (p *pass) requestPath(member *field) (*document, int32) {
	target := p.related(member.request)
	if target == nil {
		return nil, -1
	}
	doc := p.response(member.request, target)
	if doc == nil {
		return nil, -1
	}
	key := slotKey{target: target, slot: member.slot}
	if node, cached := p.paths[key]; cached {
		return doc, node
	}
	node := p.walker.selectOne(doc, 0, member.path)
	p.paths[key] = node
	return doc, node
}

func (p *pass) joinLookup(member *field, doc *document, selected match) (*document, int32) {
	spec := member.join
	target := p.related(spec.request)
	if target == nil {
		return nil, -1
	}
	other := p.response(spec.request, target)
	if other == nil {
		return nil, -1
	}
	index := p.index(target, spec, other)
	if index == nil {
		return nil, -1
	}
	var composite strings.Builder
	for _, joinKey := range spec.keys {
		if joinKey.bind >= 0 {
			writeJoinPart(&composite, selected.binds[joinKey.bind])
			continue
		}
		node := p.walker.selectOne(doc, selected.node, joinKey.path)
		if node < 0 || doc.nodes[node].kind == kindObject || doc.nodes[node].kind == kindArray ||
			!p.walker.charge(doc.span(node)) {
			return nil, -1
		}
		writeJoinPart(&composite, doc.text(node))
	}
	entry, found := index[composite.String()]
	if !found {
		return nil, -1
	}
	key := joinedKey{slot: slotKey{target: target, slot: member.slot}, entry: entry}
	if node, cached := p.joined[key]; cached {
		return other, node
	}
	node := p.walker.selectOne(other, entry, spec.path)
	if !p.walker.stopped && p.run.charge(p.instance, entryBytes) == nil {
		p.joined[key] = node
	}
	return other, node
}

// writeJoinPart appends one key part with its length, so no two key lists
// share an encoding.
func writeJoinPart(builder *strings.Builder, part string) {
	builder.WriteString(strconv.Itoa(len(part)))
	builder.WriteByte(':')
	builder.WriteString(part)
}

// index returns the join index of a request and index path over one
// instance, building it once per collection. Entries are charged to the
// memory budget; an index the work or memory limit cut short is not kept.
func (p *pass) index(target *instanceState, spec *join, other *document) map[string]int32 {
	key := indexKey{request: spec.request.exchange, path: spec.index.text}
	target.mu.Lock()
	defer target.mu.Unlock()
	if index, built := target.indexes[key]; built {
		return index
	}
	index := map[string]int32{}
	var charged int64
	failed := false
	p.walker.selectAll(other, 0, spec.index, func(entry match) bool {
		var composite strings.Builder
		for _, bind := range entry.binds {
			writeJoinPart(&composite, bind)
		}
		text := composite.String()
		if _, taken := index[text]; taken {
			return true
		}
		cost := int64(len(text)) + entryBytes
		if err := p.run.memory.Acquire(cost); err != nil {
			failed = true
			p.limit(pb.LimitationCode_LIMITATION_CODE_MEMORY_LIMIT, spec.request.pointer, spec.request.name, nil, 0)
			return false
		}
		charged += cost
		index[text] = entry.node
		return true
	})
	target.held += charged
	if failed || p.walker.stopped {
		return nil
	}
	target.indexes[key] = index
	return index
}
