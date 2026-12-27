package policyengine

import (
	"context"
	"fmt"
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

// loaded is one policy in a session. Its record-type probes share one
// collection: the first probe due starts it, the others wait for it, and a
// result younger than the policy's minimum interval is reused.
type loaded struct {
	engine       *Engine
	policy       *policy.Policy
	handle       string
	coverage     map[*policy.Source]policy.Coverage
	options      *policy.Options
	interval     time.Duration
	listBytes    int // size of this policy's share of a list reply
	ref          *v1.PolicyRef
	recordProbes []*recordProbe

	ctx    context.Context //nolint:containedctx // one loaded policy owns its collections
	cancel context.CancelFunc

	mu       sync.Mutex
	last     *collected
	inflight chan struct{}
}

// collected is one shared collection result.
type collected struct {
	result   *policy.Result
	err      error
	observed time.Time
	start    time.Time
}

func newLoaded(engine *Engine, compiled *policy.Policy, coverage []policy.Coverage, handle string) *loaded {
	ctx, cancel := context.WithCancel(engine.ctx)
	digest := compiled.Digest()
	entry := &loaded{
		engine:   engine,
		policy:   compiled,
		handle:   handle,
		coverage: map[*policy.Source]policy.Coverage{},
		options: &policy.Options{
			SourceClasses: map[string][]pb.DataClass{},
			Memory:        engine.memory,
			HashKey:       engine.hashKey,
		},
		ctx:    ctx,
		cancel: cancel,
		ref:    &v1.PolicyRef{Name: compiled.Name(), Version: compiled.Version(), Digest: digest[:], Handle: handle},
	}
	_, entry.interval = compiled.Interval()
	for _, covered := range coverage {
		entry.coverage[covered.Source] = covered
		entry.options.SourceClasses[covered.Source.Name()] = covered.Classes
		entry.interval = max(entry.interval, covered.MinInterval)
	}
	for _, info := range compiled.Records() {
		entry.recordProbes = append(entry.recordProbes, &recordProbe{policy: entry, info: info})
	}
	return entry
}

func (l *loaded) probes() []extension.Probe {
	probes := make([]extension.Probe, 0, len(l.recordProbes))
	for _, probe := range l.recordProbes {
		probes = append(probes, probe)
	}
	return probes
}

func (l *loaded) probeIDs() []string {
	ids := make([]string, 0, len(l.recordProbes))
	for _, probe := range l.recordProbes {
		ids = append(ids, probe.info.ProbeID)
	}
	return ids
}

func (l *loaded) capabilities(ctx context.Context) []*v1.Record {
	records := make([]*v1.Record, 0, len(l.recordProbes))
	for _, probe := range l.recordProbes {
		records = append(records, &v1.Record{
			Id: probe.info.ProbeID, Value: &v1.Record_Capability{Capability: probe.Capability(ctx)},
		})
	}
	return records
}

func (l *loaded) stop() { l.cancel() }

// listResult is this policy's entry in a list reply.
func (l *loaded) listResult() *pb.CollectionPolicyResult {
	digest := l.policy.Digest()
	return &pb.CollectionPolicyResult{Handle: l.handle, Digest: digest[:], Schema: l.policy.Schema()}
}

// collect returns the shared result, running a collection when the last one
// is older than the minimum interval. Waiting callers stop on their own
// context; the collection itself runs on the policy's context with the
// engine's collection timeout, so one cancelled caller does not fail others.
func (l *loaded) collect(ctx context.Context) (*collected, error) {
	l.mu.Lock()
	if l.last != nil && l.last.err == nil && l.engine.exchanges.now().Sub(l.last.start) < l.interval {
		last := l.last
		l.mu.Unlock()
		return last, nil
	}
	if l.inflight == nil {
		l.inflight = make(chan struct{})
		go l.run(l.inflight)
	}
	done := l.inflight
	l.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-l.ctx.Done():
		return nil, extension.Status(v1.Code_CANCELLED, "policy unloaded")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last, nil
}

func (l *loaded) run(done chan struct{}) {
	start := l.engine.exchanges.now()
	ctx, cancel := context.WithTimeout(l.ctx, l.engine.options.CollectionTimeout)
	result, err := l.policy.Collect(ctx, &liveSources{loaded: l}, l.options)
	cancel()
	l.mu.Lock()
	l.last = &collected{result: result, err: err, observed: l.engine.exchanges.now(), start: start}
	l.inflight = nil
	l.mu.Unlock()
	close(done)
}

// recordProbe serves one record type of a loaded policy.
type recordProbe struct {
	policy *loaded
	info   policy.RecordInfo
}

func (p *recordProbe) Descriptor() *v1.Descriptor {
	compiled := p.policy.policy
	platforms := make([]string, 0, len(compiled.Platforms()))
	for _, platform := range compiled.Platforms() {
		platforms = append(platforms, strings.ToLower(strings.TrimPrefix(platform.String(), "PLATFORM_")))
	}
	sensitivity := "operational state from the policy's granted sources"
	if p.info.Sensitive {
		sensitivity = "may include read_sensitive data, such as object names or configuration values, " +
			"only when the grant allows it"
	}
	description := p.info.Description
	if description == "" {
		description = p.info.Type + " records of collection policy " + compiled.Name()
	}
	return &v1.Descriptor{
		Id: p.info.ProbeID, Version: compiled.Version(), Description: description, Domain: "policy",
		Platforms: platforms, Mode: "poll", Facilities: p.facilities(),
		Operations: []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH, v1.Operation_HISTORY},
		Privileges: []string{"sources covered by the launch collection grant, read as the broker's OS identity"},
		Cost: fmt.Sprintf("one shared policy collection per %s; read-only catalog requests and whole-file reads",
			p.policy.interval),
		Sensitivity: sensitivity,
		RecordType:  string(p.info.Message.FullName()),
		Policy:      proto.CloneOf(p.policy.ref),
	}
}

func (p *recordProbe) facilities() []string {
	var facilities []string
	for _, source := range p.policy.policy.Sources() {
		name := "file"
		if source.Kind() == pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET {
			name = "ceph admin socket"
		}
		if !slices.Contains(facilities, name) {
			facilities = append(facilities, name)
		}
	}
	return facilities
}

func (p *recordProbe) Capability(context.Context) *v1.Capability {
	return &v1.Capability{
		Descriptor_: p.Descriptor(), Status: v1.CapabilityStatus_AVAILABLE,
		Reason: "loaded collection policy covered by the launch grant",
	}
}

// Collect returns this record type's part of the shared policy collection.
func (p *recordProbe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	if len(request.GetFields()) != 0 || request.GetFilter() != nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "policy probes take no fields or filter")
	}
	shared, err := p.policy.collect(ctx)
	if err != nil {
		return nil, err
	}
	if shared.err != nil {
		return nil, extension.Status(v1.Code_INTERNAL, "policy collection failed")
	}
	result := shared.result
	complete := !slices.Contains(result.Incomplete, p.info.Type)
	batch := &v1.Batch{Metadata: &v1.Metadata{
		Source: p.info.ProbeID, ObservedUnixNano: shared.observed.UnixNano(), Partial: result.Partial,
		Limitations: limitationTexts(p.own(result.Limitations)), EnumerationComplete: &complete,
	}}
	for _, record := range result.Records {
		if record.Type == p.info.Type {
			batch.Records = append(
				batch.Records,
				&v1.Record{Id: record.ID, Value: &v1.Record_Payload{Payload: record.Payload}},
			)
		}
	}
	return batch, nil
}

// own keeps the limitations of this record type, its requests and sources.
func (p *recordProbe) own(limitations []*pb.Limitation) []*pb.Limitation {
	kept := make([]*pb.Limitation, 0, len(limitations))
	for _, limitation := range limitations {
		if p.info.Concerns(limitation.GetPolicyPointer()) {
			kept = append(kept, limitation)
		}
	}
	return kept
}

// Limits on limitation texts in record metadata.
const (
	maxLimitationTexts = 32
	maxLimitationBytes = 256
)

// limitationTexts renders limitations as bounded, value-free text. Response
// pointers are left out: their keys come from the response.
func limitationTexts(limitations []*pb.Limitation) []string {
	texts := make([]string, 0, min(len(limitations), maxLimitationTexts))
	for _, limitation := range limitations {
		if len(texts) == maxLimitationTexts {
			texts = append(texts, fmt.Sprintf("policy: %d more limitations", len(limitations)-maxLimitationTexts))
			break
		}
		var builder strings.Builder
		builder.WriteString("policy: " + strings.ToLower(strings.TrimPrefix(limitation.GetCode().String(),
			"LIMITATION_CODE_")))
		if limitation.GetCode() == pb.LimitationCode_LIMITATION_CODE_COMMAND_BUDGET {
			builder.WriteString(
				" (the command budget of this socket is used up by the rules of this session, including rules unloaded within the last minute)",
			)
		}
		if request := limitation.GetRequest(); request != "" {
			builder.WriteString(" request=" + request)
		}
		if labels := labelText(limitation.GetInstance()); labels != "" {
			builder.WriteString(" instance=" + labels)
		}
		if pointer := limitation.GetPolicyPointer(); pointer != "" {
			builder.WriteString(" policy=" + pointer)
		}
		fmt.Fprintf(&builder, " count=%d", limitation.GetCount())
		text := strings.ToValidUTF8(builder.String(), "\uFFFD")
		if len(text) > maxLimitationBytes {
			text = strings.ToValidUTF8(text[:maxLimitationBytes], "")
		}
		texts = append(texts, text)
	}
	return texts
}

func labelText(labels map[string]string) string {
	keys := make([]string, 0, len(labels))
	for key := range labels {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+labels[key])
	}
	return strings.Join(parts, ",")
}
