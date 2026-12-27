package policy

import (
	"crypto/sha256"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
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
func (r *Request) MaxResponseBytes() uint64 { return r.maxResponseBytes }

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
