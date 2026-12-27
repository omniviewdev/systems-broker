package policy

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// Policy is a validated policy. It is immutable and safe for concurrent use.
type Policy struct {
	document   *pb.CollectionPolicy
	digest     [sha256.Size]byte
	sources    []*Source
	requests   []*Request
	records    []*recordType
	maxRecords int
	maxBytes   int
	interval   time.Duration
	minimum    time.Duration
	file       protoreflect.FileDescriptor
	schema     *descriptorpb.FileDescriptorProto
}

// Name returns metadata.name.
func (p *Policy) Name() string { return p.document.GetMetadata().GetName() }

// Version returns metadata.version.
func (p *Policy) Version() string { return p.document.GetMetadata().GetVersion() }

// Digest returns the SHA-256 of the policy's deterministic protobuf bytes.
func (p *Policy) Digest() [sha256.Size]byte { return p.digest }

// Sources returns the declared sources in order.
func (p *Policy) Sources() []*Source { return p.sources }

// Requests returns the declared requests in order.
func (p *Policy) Requests() []*Request { return p.requests }

// Interval returns the default and minimum polling periods.
func (p *Policy) Interval() (time.Duration, time.Duration) { return p.interval, p.minimum }

// RecordTypes returns the declared record type names in order.
func (p *Policy) RecordTypes() []string {
	names := make([]string, 0, len(p.records))
	for _, record := range p.records {
		names = append(names, record.name)
	}
	return names
}

// MessageDescriptor returns the synthesized message of a record type.
func (p *Policy) MessageDescriptor(recordType string) protoreflect.MessageDescriptor {
	for _, record := range p.records {
		if record.name == recordType {
			return record.message
		}
	}
	return nil
}

// Source is one validated source.
type Source struct {
	index            int
	name             string
	pointer          Pointer
	kind             pb.SourceKind
	globs            []*instanceGlob
	maxInstances     int
	owners           []string
	maxResponseBytes uint64
	classes          map[pb.DataClass]bool
	connect          time.Duration
	request          time.Duration
	hold             time.Duration
	concurrency      int
	singleton        bool
	document         *pb.CollectionPolicy
}

func (s *Source) policyRequest(index int) *pb.Request {
	return s.document.GetSpec().GetRequests()[index]
}

// Name returns the source name.
func (s *Source) Name() string { return s.name }

// Kind returns the source kind.
func (s *Source) Kind() pb.SourceKind { return s.kind }

// Globs returns the instance glob texts.
func (s *Source) Globs() []string {
	texts := make([]string, 0, len(s.globs))
	for _, glob := range s.globs {
		texts = append(texts, glob.text)
	}
	return texts
}

// Owners returns the accepted owner names and uid:N entries.
func (s *Source) Owners() []string { return s.owners }

// MaxInstances returns the per-collection instance cap.
func (s *Source) MaxInstances() int { return s.maxInstances }

// Concurrency returns the parallel instance cap.
func (s *Source) Concurrency() int { return s.concurrency }

// Timeouts returns the connect, request and hold timeouts. File sources have
// only a request timeout.
func (s *Source) Timeouts() (time.Duration, time.Duration, time.Duration) {
	return s.connect, s.request, s.hold
}

// Labels matches a path against the source's globs and returns its labels.
func (s *Source) Labels(path string) (map[string]string, bool) {
	for _, glob := range s.globs {
		if labels, ok := glob.match(path); ok {
			return labels, true
		}
	}
	return nil, false
}

// Request is one validated request.
type Request struct {
	index            int
	name             string
	pointer          Pointer
	source           *Source
	entry            *CatalogEntry
	bytes            []byte
	class            pb.DataClass
	maxResponseBytes uint64
	used             bool
	exchange         *Request // the first request of the same source, bytes and refresh
	fetchBytes       uint64   // the largest response cap of the requests sharing the exchange
}

// shareExchanges makes requests that send the same bytes to the same source
// on the same schedule share one exchange per instance and poll, read with
// the largest of their response caps.
func shareExchanges(requests []*Request) {
	type exchangeKey struct {
		source   *Source
		bytes    string
		every    time.Duration
		lifetime bool
	}
	first := make(map[exchangeKey]*Request, len(requests))
	for _, request := range requests {
		every, lifetime := request.Refresh()
		key := exchangeKey{source: request.source, bytes: string(request.bytes), every: every, lifetime: lifetime}
		shared, ok := first[key]
		if !ok {
			first[key] = request
			shared = request
		}
		request.exchange = shared
		shared.fetchBytes = max(shared.fetchBytes, request.maxResponseBytes)
	}
}

// Name returns the request name.
func (r *Request) Name() string { return r.name }

// Source returns the source the request reads.
func (r *Request) Source() *Source { return r.source }

// Command returns the catalog command, or "" for a file read.
func (r *Request) Command() string {
	if r.entry == nil {
		return ""
	}
	return r.entry.Command
}

// Bytes returns the engine-serialized request. It is nil for file reads.
// Callers must not modify it.
func (r *Request) Bytes() []byte { return r.bytes }

// Class returns the data class the request reveals.
func (r *Request) Class() pb.DataClass { return r.class }

// MaxResponseBytes returns the response cap the transport enforces before allocation.
func (r *Request) MaxResponseBytes() uint64 { return r.fetchBytes }

// EngineMaxResponseBytes returns the largest response the engine accepts
// for this request whatever the policy: the catalog cap of its command, or
// the cap of its source kind. A transport shared by several policies reads
// with it and lets each policy apply its own cap.
func (r *Request) EngineMaxResponseBytes() uint64 {
	rules, _ := rulesFor(r.source.kind)
	if r.entry != nil {
		return min(r.entry.MaxResponseBytes, rules.maxResponseBytes)
	}
	return rules.maxResponseBytes
}

// recordType is one validated record type.
type recordType struct {
	index    int
	name     string
	pointer  Pointer
	request  *Request
	path     *responsePath
	is       pb.JsonKind
	exists   *responsePath
	fields   []*field // ascending field number
	identity []*field
	message  protoreflect.MessageDescriptor
}

type selector uint8

const (
	fromPath selector = iota + 1
	fromRequestPath
	fromBind
	fromLabel
	fromJoin
	fromBuiltin
)

// field is one validated field.
type field struct {
	name      string
	pointer   Pointer
	number    protowire.Number
	kind      pb.FieldType
	maxLength int
	values    map[string]int32
	names     []string
	required  bool
	sensitive bool
	transform pb.Transform
	selector  selector
	path      *responsePath
	request   *Request
	bind      int
	label     string
	join      *join
	builtin   pb.Builtin
	slot      int // index of the per-collection cache for request paths and joins
}

type join struct {
	request *Request
	index   *responsePath
	keys    []joinKey
	path    *responsePath
}

type joinKey struct {
	bind int // -1 when path is set
	path *responsePath
}

// Document returns a copy of the validated document.
func (p *Policy) Document() *pb.CollectionPolicy { return proto.CloneOf(p.document) }

// Platforms returns the operating systems the policy supports.
func (p *Policy) Platforms() []pb.Platform { return p.document.GetSpec().GetPlatforms() }

// RecordInfo describes one record type for probe registration.
type RecordInfo struct {
	Type        string
	ProbeID     string
	Description string
	Message     protoreflect.MessageDescriptor
	Sensitive   bool
	// Pointers are the policy elements whose limitations concern this record
	// type: the record, the requests it reads and their sources, and limits.
	Pointers []string
}

// Concerns reports whether a limitation at pointer concerns the record type.
// A limitation without a pointer concerns every record type.
func (r *RecordInfo) Concerns(pointer string) bool {
	if pointer == "" {
		return true
	}
	for _, prefix := range r.Pointers {
		if pointer == prefix || strings.HasPrefix(pointer, prefix+"/") {
			return true
		}
	}
	return false
}

// Records describes the record types in declaration order.
func (p *Policy) Records() []RecordInfo {
	declared := p.document.GetSpec().GetRecords()
	infos := make([]RecordInfo, 0, len(p.records))
	for index, record := range p.records {
		info := RecordInfo{
			Type: record.name, ProbeID: ProbeID(p.Name(), record.name), Message: record.message,
			Description: declared[index].GetDescription(),
			Sensitive:   record.request.class == pb.DataClass_DATA_CLASS_READ_SENSITIVE,
		}
		requests := []*Request{record.request}
		for _, member := range record.fields {
			info.Sensitive = info.Sensitive || member.sensitive
			if member.request != nil {
				requests = append(requests, member.request)
			}
			if member.join != nil {
				requests = append(requests, member.join.request)
			}
		}
		info.Pointers = []string{string(record.pointer), "/spec/limits"}
		for _, request := range requests {
			info.Pointers = appendNew(info.Pointers, string(request.pointer), string(request.source.pointer))
		}
		infos = append(infos, info)
	}
	return infos
}

// ProbeID returns policy.<name>.<record_type in snake case>.
func ProbeID(policyName, recordType string) string {
	var builder strings.Builder
	builder.WriteString(ProbePrefix + policyName + ".")
	for index, r := range recordType {
		if r >= 'A' && r <= 'Z' {
			if index > 0 {
				builder.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		builder.WriteRune(r)
	}
	return builder.String()
}

// ProbePrefix starts every policy probe ID. Core probes may not use it.
const ProbePrefix = "policy."

// floor returns the engine's minimum polling period for the source kind.
func (s *Source) floor() time.Duration {
	rules, _ := rulesFor(s.kind)
	return rules.minInterval
}

// Floor returns the engine's minimum polling period for the source kind.
func (s *Source) Floor() time.Duration { return s.floor() }

// Singleton reports whether the source names exactly one literal path.
func (s *Source) Singleton() bool { return s.singleton }

// Refresh returns how often a request runs: every poll (zero, false), at
// most once per period, or once per instance lifetime.
func (r *Request) Refresh() (time.Duration, bool) {
	refresh := r.source.policyRequest(r.index).GetRefresh()
	if refresh.GetPerInstanceLifetime() != nil {
		return 0, true
	}
	return refresh.GetEvery().AsDuration(), false
}

// expandPart extends every candidate directory by one glob segment: a
// literal is appended without listing, a pattern lists the directory.
// Directories that cannot be listed contribute nothing.
func expandPart(candidates []string, part globPart, readDir func(dir string) ([]string, error)) []string {
	var next []string
	for _, dir := range candidates {
		if part.pattern == nil {
			next = append(next, dir+"/"+part.text)
			continue
		}
		names, err := readDir(dir + "/")
		if err != nil {
			continue
		}
		for _, name := range names {
			if part.pattern.MatchString(name) {
				next = append(next, dir+"/"+name)
			}
		}
	}
	return next
}

// Expand lists the candidate paths of the source's globs. readDir returns the
// entry names of one directory; it must not follow symbolic links, and the
// caller must check every returned path before reading it. Literal segments
// are appended without listing. At most limit paths are returned; truncated
// reports more.
func (s *Source) Expand(readDir func(dir string) ([]string, error), limit int) ([]string, bool, error) {
	var paths []string
	for _, glob := range s.globs {
		candidates := []string{""}
		for _, part := range glob.parts {
			candidates = expandPart(candidates, part, readDir)
			if len(candidates) > limit {
				return nil, false, fmt.Errorf("%w: glob %q matches more than %d entries", errGlob, glob.text, limit)
			}
		}
		paths = appendNew(paths, candidates...)
	}
	slices.Sort(paths)
	if len(paths) > limit {
		return paths[:limit], true, nil
	}
	return paths, false, nil
}
