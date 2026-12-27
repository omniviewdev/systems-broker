package policy

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

const (
	codeMissing      = pb.DiagnosticCode_DIAGNOSTIC_CODE_MISSING
	codeInvalid      = pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID
	codeDuplicate    = pb.DiagnosticCode_DIAGNOSTIC_CODE_DUPLICATE
	codeReference    = pb.DiagnosticCode_DIAGNOSTIC_CODE_REFERENCE
	codeLimit        = pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT
	codeNotInCatalog = pb.DiagnosticCode_DIAGNOSTIC_CODE_NOT_IN_CATALOG
	codeDeniedPath   = pb.DiagnosticCode_DIAGNOSTIC_CODE_DENIED_PATH
	codeUnsupported  = pb.DiagnosticCode_DIAGNOSTIC_CODE_UNSUPPORTED
	codeType         = pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE
	codeUnknownField = pb.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_FIELD
)

var (
	policyNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	sourceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	semverPattern     = regexp.MustCompile(
		`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z.-]{1,32})?$`)
	ownerPattern = regexp.MustCompile(`^(uid:(0|[1-9][0-9]{0,9})|[a-z_][a-z0-9_-]{0,31})$`)
)

// Compile validates a policy and returns its compiled form. Every problem is
// reported; the policy is returned only when there are none. Compile never
// performs I/O and never modifies the document.
func Compile(document *pb.CollectionPolicy) (*Policy, Diagnostics) {
	r := &reporter{}
	if document == nil {
		r.addf("", codeMissing, "the policy is empty; start with apiVersion: %s", APIVersion)
		return nil, r.diagnostics
	}
	if hasUnknownFields(document.ProtoReflect()) {
		r.addf("", codeUnknownField, "the policy carries fields or enum values this engine does not know; "+
			"upgrade the broker or remove what a newer schema added")
	}
	canonical, err := proto.MarshalOptions{Deterministic: true}.Marshal(document)
	if err != nil {
		r.addf("", codeInvalid, "the policy cannot be encoded: %v", err)
		return nil, r.diagnostics
	}
	if len(canonical) > MaxDocumentBytes {
		r.addf("", codeLimit, "the policy encodes to %d bytes; the engine accepts at most %d. Split it into "+
			"smaller policies", len(canonical), MaxDocumentBytes)
		return nil, r.diagnostics
	}
	compiled := &Policy{document: proto.CloneOf(document), digest: sha256.Sum256(canonical)}
	c := &compiler{reporter: r, policy: compiled, declared: map[string]bool{}}
	c.header(document)
	spec := document.GetSpec()
	if spec == nil {
		r.addf("", codeMissing, "spec is missing; add spec with sources, requests and records")
		return nil, r.diagnostics
	}
	c.spec(spec)
	if r.count() != 0 {
		return nil, r.diagnostics
	}
	if synthesizeErr := c.synthesize(); synthesizeErr != nil {
		r.addf("/spec/records", codeInvalid, "the record types do not form a valid protobuf schema: %v",
			synthesizeErr)
		return nil, r.diagnostics
	}
	return compiled, nil
}

// hasUnknownFields reports content anywhere in a message tree that this
// engine does not define: unknown fields, and enum numbers without a name.
// Protobuf keeps both silently, so a newer document would otherwise load and
// quietly do less.
func hasUnknownFields(message protoreflect.Message) bool {
	if len(message.GetUnknown()) != 0 {
		return true
	}
	found := false
	message.Range(func(member protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case member.IsMap():
			value.Map().Range(func(_ protoreflect.MapKey, entry protoreflect.Value) bool {
				found = foreignValue(member.MapValue(), entry)
				return !found
			})
		case member.IsList():
			for index := range value.List().Len() {
				if found = foreignValue(member, value.List().Get(index)); found {
					break
				}
			}
		default:
			found = foreignValue(member, value)
		}
		return !found
	})
	return found
}

func foreignValue(member protoreflect.FieldDescriptor, value protoreflect.Value) bool {
	if kind := member.Kind(); kind == protoreflect.MessageKind || kind == protoreflect.GroupKind {
		return hasUnknownFields(value.Message())
	}
	return member.Kind() == protoreflect.EnumKind && member.Enum().Values().ByNumber(value.Enum()) == nil
}

type compiler struct {
	*reporter

	policy   *Policy
	wasm     bool
	slots    int
	declared map[string]bool // source and request names and read sources, valid or not
}

func (c *compiler) header(document *pb.CollectionPolicy) {
	if document.GetApiVersion() != APIVersion {
		c.addf("/apiVersion", codeInvalid, "apiVersion is %q; this engine accepts only %q",
			document.GetApiVersion(), APIVersion)
	}
	if document.GetKind() != Kind {
		c.addf("/kind", codeInvalid, "kind is %q; write kind: %s", document.GetKind(), Kind)
	}
	metadata := document.GetMetadata()
	if metadata == nil {
		c.addf("", codeMissing, "metadata is missing; add metadata with name and version")
		return
	}
	if !policyNamePattern.MatchString(metadata.GetName()) {
		c.addf("/metadata/name", codeInvalid, "name %q must match ^[a-z][a-z0-9-]{0,62}$, for example ceph-osd",
			metadata.GetName())
	}
	if len(metadata.GetVersion()) > maxMetadataVersionBytes || !semverPattern.MatchString(metadata.GetVersion()) {
		c.addf("/metadata/version", codeInvalid, "version %q must be a semantic version such as 1.0.0",
			metadata.GetVersion())
	}
	if len(metadata.GetDescription()) > MaxDescriptionBytes {
		c.addf("/metadata/description", codeLimit, "description has %d bytes; shorten it to %d",
			len(metadata.GetDescription()), MaxDescriptionBytes)
	}
}

func (c *compiler) spec(spec *pb.Spec) {
	c.platforms(spec)
	switch spec.GetCollector().GetKind().(type) {
	case nil, *pb.Collector_Rules:
	case *pb.Collector_Wasm:
		c.wasm = true
		c.addf("/spec/collector/wasm", codeUnsupported,
			"this engine has no WebAssembly tier yet; use collector: rules or a newer broker")
	}
	c.sources(spec.GetSources())
	c.timing(spec)
	c.limits(spec.GetLimits())
	c.requests(spec.GetRequests())
	if c.count() == 0 {
		shareExchanges(c.policy.requests)
	}
	c.records(spec.GetRecords())
	for _, source := range c.policy.sources {
		if !c.declared["read:"+source.name] {
			c.addf(source.pointer, codeReference, "source %q is never read by a request; add a request or remove "+
				"the source", source.name)
		}
	}
	for _, request := range c.policy.requests {
		if !request.used && !c.wasm {
			c.addf(request.pointer, codeReference,
				"request %q is never used by a record; use it in foreach, from.request or join, or remove it",
				request.name)
		}
	}
}

func (c *compiler) platforms(spec *pb.Spec) {
	if len(spec.GetPlatforms()) == 0 {
		c.addf("/spec/platforms", codeMissing, "platforms is empty; list where the policy works, for example [linux]")
	}
	seen := make(map[pb.Platform]bool)
	for index, platform := range spec.GetPlatforms() {
		pointer := Pointer("/spec/platforms").Index(index)
		switch {
		case platform == pb.Platform_PLATFORM_UNSPECIFIED:
			c.addf(pointer, codeInvalid, "a platform is unspecified; use linux, darwin or windows")
		case seen[platform]:
			c.addf(pointer, codeDuplicate, "a platform is listed twice; remove the second entry")
		}
		seen[platform] = true
	}
}

// kindRules holds the engine's limits for one source kind.
type kindRules struct {
	label            string
	platforms        []pb.Platform
	maxResponseBytes uint64
	minInterval      time.Duration
	socket           bool
}

func rulesFor(kind pb.SourceKind) (kindRules, bool) {
	switch kind {
	case pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET:
		return kindRules{
			label: "ceph_admin_socket", platforms: []pb.Platform{pb.Platform_PLATFORM_LINUX},
			maxResponseBytes: maxSocketResponseBytes, minInterval: socketMinInterval, socket: true,
		}, true
	case pb.SourceKind_SOURCE_KIND_FILE:
		return kindRules{
			label:            "file",
			platforms:        []pb.Platform{pb.Platform_PLATFORM_LINUX},
			maxResponseBytes: maxFileResponseBytes, minInterval: time.Second,
		}, true
	case pb.SourceKind_SOURCE_KIND_UNSPECIFIED:
		return kindRules{}, false
	default:
		return kindRules{}, false
	}
}

func (c *compiler) sources(sources []*pb.Source) {
	if len(sources) == 0 {
		c.addf("/spec/sources", codeMissing, "sources is empty; declare at least one source")
	}
	if len(sources) > MaxSources {
		c.addf("/spec/sources", codeLimit, "%d sources declared; the engine accepts at most %d",
			len(sources), MaxSources)
		return
	}
	names := map[string]bool{}
	for index, declared := range sources {
		pointer := Pointer("/spec/sources").Index(index)
		if names[declared.GetName()] {
			c.addf(pointer.Key("name"), codeDuplicate, "source name %q is used twice; rename one", declared.GetName())
		}
		names[declared.GetName()] = true
		c.declared["source:"+declared.GetName()] = true
		if compiled := c.source(pointer, index, declared); compiled != nil {
			c.policy.sources = append(c.policy.sources, compiled)
		}
	}
}

func (c *compiler) source(pointer Pointer, index int, declared *pb.Source) *Source {
	start := c.count()
	if !sourceNamePattern.MatchString(declared.GetName()) {
		c.addf(pointer.Key("name"), codeInvalid, "source name %q must match ^[a-z][a-z0-9_]{0,31}$",
			declared.GetName())
	}
	rules, known := rulesFor(declared.GetKind())
	if !known {
		c.addf(pointer.Key("kind"), codeInvalid, "kind is missing or unknown; use ceph_admin_socket or file")
		return nil
	}
	for _, platform := range c.policy.document.GetSpec().GetPlatforms() {
		if platform != pb.Platform_PLATFORM_UNSPECIFIED && !slices.Contains(rules.platforms, platform) {
			c.addf(pointer.Key("kind"), codeUnsupported, "source kind %s does not work on %s; remove %s from "+
				"/spec/platforms", rules.label, platformLabel(platform), platformLabel(platform))
		}
	}
	compiled := &Source{
		index: index, name: declared.GetName(), pointer: pointer, kind: declared.GetKind(),
		owners: declared.GetOwners(), classes: make(map[pb.DataClass]bool), document: c.policy.document,
	}
	c.globs(pointer, declared, compiled)
	c.owners(pointer, declared)
	c.sourceBounds(pointer, declared, compiled, rules)
	c.classes(pointer, declared, compiled)
	if c.count() != start {
		return nil
	}
	return compiled
}

func platformLabel(platform pb.Platform) string {
	return strings.ToLower(strings.TrimPrefix(platform.String(), "PLATFORM_"))
}

func (c *compiler) globs(pointer Pointer, declared *pb.Source, compiled *Source) {
	instances := declared.GetInstances()
	if len(instances) == 0 {
		c.addf(pointer.Key("instances"), codeMissing, "instances is empty; add at least one {glob: /absolute/path}")
	}
	if len(instances) > MaxGlobsPerSource {
		c.addf(pointer.Key("instances"), codeLimit, "%d globs declared; the engine accepts at most %d",
			len(instances), MaxGlobsPerSource)
		return
	}
	for index, instance := range instances {
		at := pointer.Key("instances").Index(index).Key("glob")
		glob, err := parseGlob(instance.GetGlob())
		if err != nil {
			c.addf(at, codeInvalid, "%v", err)
			continue
		}
		if reason := deniedGlob(glob); reason != "" {
			c.addf(at, codeDeniedPath, "the engine never reads %q because %s; policies cannot read kernel "+
				"interfaces or credentials", glob.text, reason)
			continue
		}
		compiled.globs = append(compiled.globs, glob)
	}
	compiled.singleton = len(compiled.globs) == 1 && compiled.globs[0].literal
}

func (c *compiler) owners(pointer Pointer, declared *pb.Source) {
	owners := declared.GetOwners()
	if len(owners) == 0 {
		c.addf(pointer.Key("owners"), codeMissing, "owners is empty; list the accepted owners, for example [root]")
	}
	if len(owners) > MaxOwners {
		c.addf(pointer.Key("owners"), codeLimit, "%d owners declared; the engine accepts at most %d",
			len(owners), MaxOwners)
	}
	for index, owner := range owners {
		if !ownerPattern.MatchString(owner) {
			c.addf(pointer.Key("owners").Index(index), codeInvalid,
				"owner %q must be a user name such as ceph or a numeric uid:167", owner)
		}
	}
}

func (c *compiler) sourceBounds(pointer Pointer, declared *pb.Source, compiled *Source, rules kindRules) {
	compiled.maxInstances = DefaultMaxInstances
	if value := declared.GetMaxInstances(); value != 0 {
		if value > MaxInstances {
			c.addf(pointer.Key("max_instances"), codeLimit, "max_instances is %d; the engine allows at most %d",
				value, MaxInstances)
		}
		compiled.maxInstances = int(value)
	}
	compiled.concurrency = defaultConcurrency
	if value := declared.GetConcurrency(); value != 0 {
		if value > MaxConcurrency {
			c.addf(pointer.Key("concurrency"), codeLimit, "concurrency is %d; the engine allows at most %d",
				value, MaxConcurrency)
		}
		compiled.concurrency = int(value)
	}
	compiled.maxResponseBytes = min(defaultResponseBytes, rules.maxResponseBytes)
	if value := declared.GetMaxResponseBytes(); value != 0 {
		if value > rules.maxResponseBytes {
			c.addf(pointer.Key("max_response_bytes"), codeLimit,
				"max_response_bytes is %d; %s sources allow at most %d (%s)",
				value, rules.label, rules.maxResponseBytes, formatBytes(rules.maxResponseBytes))
		}
		compiled.maxResponseBytes = value
	}
	timeouts := declared.GetTimeouts()
	at := pointer.Key("timeouts")
	if !rules.socket && (timeouts.GetConnect() != nil || timeouts.GetHold() != nil) {
		c.addf(at, codeInvalid, "file sources have no connection; set only timeouts.request")
	}
	compiled.connect = c.boundedDuration(at.Key("connect"), timeouts.GetConnect(), defaultConnectTimeout,
		MaxConnectTimeout)
	compiled.request = c.boundedDuration(at.Key("request"), timeouts.GetRequest(), defaultRequestTimeout,
		MaxRequestTimeout)
	compiled.hold = c.boundedDuration(at.Key("hold"), timeouts.GetHold(), compiled.request, MaxHold)
	if rules.socket && compiled.hold < compiled.request {
		c.addf(at.Key("hold"), codeInvalid, "hold %s is shorter than request %s; raise hold or lower request",
			compiled.hold, compiled.request)
	}
	if !rules.socket {
		compiled.connect, compiled.hold = 0, 0
	}
}

func formatBytes(value uint64) string {
	switch {
	case value >= mebibyte && value%mebibyte == 0:
		return strconv.FormatUint(value/mebibyte, 10) + "MiB"
	case value >= kibibyte && value%kibibyte == 0:
		return strconv.FormatUint(value/kibibyte, 10) + "KiB"
	default:
		return strconv.FormatUint(value, 10)
	}
}

func (c *compiler) boundedDuration(
	pointer Pointer, value *durationpb.Duration, fallback, ceiling time.Duration,
) time.Duration {
	if value == nil {
		return fallback
	}
	parsed, ok := c.duration(pointer, value)
	if !ok {
		return fallback
	}
	if parsed > ceiling {
		c.addf(pointer, codeLimit, "%s is longer than the engine's %s; lower it", parsed, ceiling)
	}
	return parsed
}

func (c *compiler) duration(pointer Pointer, value *durationpb.Duration) (time.Duration, bool) {
	if err := value.CheckValid(); err != nil || value.AsDuration() <= 0 {
		c.addf(pointer, codeInvalid, "the duration must be positive, for example 250ms or 15s")
		return 0, false
	}
	return value.AsDuration(), true
}

func (c *compiler) classes(pointer Pointer, declared *pb.Source, compiled *Source) {
	at := pointer.Key("data_class")
	if len(declared.GetDataClass()) == 0 {
		c.addf(at, codeMissing, "data_class is empty; list the classes the requests need, for example [read]")
	}
	for index, class := range declared.GetDataClass() {
		if class == pb.DataClass_DATA_CLASS_UNSPECIFIED {
			c.addf(at.Index(index), codeInvalid, "a data class is unspecified; use read, read_sensitive or "+
				"read_expensive")
			continue
		}
		if compiled.classes[class] {
			c.addf(at.Index(index), codeDuplicate, "a data class is listed twice; remove the second entry")
		}
		compiled.classes[class] = true
	}
	if declared.GetKind() == pb.SourceKind_SOURCE_KIND_FILE && len(declared.GetDataClass()) > 1 {
		c.addf(at, codeInvalid, "a file source has exactly one data class: read, read_sensitive or read_expensive")
	}
}

func (c *compiler) timing(spec *pb.Spec) {
	floor := time.Second
	for _, source := range c.policy.sources {
		if rules, ok := rulesFor(source.kind); ok {
			floor = max(floor, rules.minInterval)
		}
	}
	interval := spec.GetInterval()
	if interval.GetDefault() == nil {
		c.addf("/spec/interval", codeMissing, "interval.default is missing; add interval: {default: 15s}")
		return
	}
	c.policy.minimum = floor
	if interval.GetMin() != nil {
		if minimum, ok := c.duration("/spec/interval/min", interval.GetMin()); ok {
			if minimum < floor {
				c.addf("/spec/interval/min", codeLimit, "min %s is below the engine floor %s for these sources; "+
					"raise it to %s", minimum, floor, floor)
			}
			c.policy.minimum = max(minimum, floor)
		}
	}
	if period, ok := c.duration("/spec/interval/default", interval.GetDefault()); ok {
		switch {
		case period < c.policy.minimum:
			c.addf("/spec/interval/default", codeInvalid, "default %s is below the minimum %s; raise it",
				period, c.policy.minimum)
		case period > MaxInterval:
			c.addf("/spec/interval/default", codeLimit, "default %s exceeds %s; lower it", period, MaxInterval)
		}
		c.policy.interval = period
	}
}

func (c *compiler) limits(limits *pb.Limits) {
	c.policy.maxRecords, c.policy.maxBytes = MaxRecords, MaxCollectionBytes
	if value := limits.GetMaxRecords(); value != 0 {
		if value > MaxRecords {
			c.addf("/spec/limits/max_records", codeLimit, "max_records is %d; the engine allows at most %d",
				value, MaxRecords)
		}
		c.policy.maxRecords = int(min(value, MaxRecords))
	}
	if value := limits.GetMaxBytes(); value != 0 {
		if value > MaxCollectionBytes {
			c.addf("/spec/limits/max_bytes", codeLimit, "max_bytes is %d; the engine allows at most %d (8MiB)",
				value, MaxCollectionBytes)
		}
		c.policy.maxBytes = int(min(value, MaxCollectionBytes))
	}
}

func (c *compiler) requests(requests []*pb.Request) {
	if len(requests) == 0 {
		c.addf("/spec/requests", codeMissing, "requests is empty; add at least one request")
	}
	if len(requests) > MaxRequests {
		c.addf("/spec/requests", codeLimit, "%d requests declared; the engine accepts at most %d",
			len(requests), MaxRequests)
		return
	}
	names := map[string]bool{}
	for index, declared := range requests {
		pointer := Pointer("/spec/requests").Index(index)
		if names[declared.GetName()] {
			c.addf(pointer.Key("name"), codeDuplicate, "request name %q is used twice; rename one", declared.GetName())
		}
		names[declared.GetName()] = true
		c.declared["request:"+declared.GetName()] = true
		c.declared["read:"+declared.GetSource()] = true
		if compiled := c.request(pointer, index, declared); compiled != nil {
			c.policy.requests = append(c.policy.requests, compiled)
		}
	}
}

func (c *compiler) request(pointer Pointer, index int, declared *pb.Request) *Request {
	start := c.count()
	if !sourceNamePattern.MatchString(declared.GetName()) {
		c.addf(pointer.Key("name"), codeInvalid, "request name %q must match ^[a-z][a-z0-9_]{0,31}$",
			declared.GetName())
	}
	source := c.lookupSource(declared.GetSource())
	if source == nil {
		if !c.declared["source:"+declared.GetSource()] {
			c.addf(pointer.Key("source"), codeReference, "source %q is not declared; use one of: %s",
				declared.GetSource(), strings.Join(c.sourceNames(), ", "))
		}
		return nil
	}
	compiled := &Request{index: index, name: declared.GetName(), pointer: pointer, source: source}
	c.refresh(pointer.Key("refresh"), declared.GetRefresh())
	switch source.kind {
	case pb.SourceKind_SOURCE_KIND_FILE:
		if declared.GetCommand() != "" || len(declared.GetArgs()) != 0 {
			c.addf(pointer.Key("command"), codeInvalid, "file sources read the whole file; remove command and args")
		}
		for class := range source.classes {
			compiled.class = class
		}
		compiled.maxResponseBytes = source.maxResponseBytes
	case pb.SourceKind_SOURCE_KIND_CEPH_ADMIN_SOCKET:
		c.catalogRequest(pointer, declared, compiled)
	case pb.SourceKind_SOURCE_KIND_UNSPECIFIED:
	}
	if c.count() != start {
		return nil
	}
	return compiled
}

func (c *compiler) catalogRequest(pointer Pointer, declared *pb.Request, compiled *Request) {
	entry, known := lookupCommand(compiled.source.kind, declared.GetCommand())
	if entry == nil {
		c.addf(pointer.Key("command"), codeNotInCatalog, "command %q is not in the read-only catalog for "+
			"ceph_admin_socket; use one of: %s", declared.GetCommand(), strings.Join(known, ", "))
		return
	}
	compiled.entry = entry
	compiled.class = entry.Class
	compiled.maxResponseBytes = min(entry.MaxResponseBytes, compiled.source.maxResponseBytes)
	if !compiled.source.classes[entry.Class] {
		c.addf(pointer.Key("command"), codeInvalid, "command %q reveals %s data; add %s to %s",
			entry.Command, classLabel(entry.Class), classLabel(entry.Class), compiled.source.pointer.Key("data_class"))
	}
	args := map[string]string{}
	for name, value := range declared.GetArgs() {
		text, ok := value.GetKind().(*structpb.Value_StringValue)
		if !ok {
			c.addf(pointer.Key("args").Key(name), codeType, "argument %q must be a string", name)
			continue
		}
		args[name] = text.StringValue
	}
	encoded, err := encodeCephRequest(entry, args)
	if err != nil {
		c.addf(pointer.Key("args"), codeInvalid, "%v; accepted arguments: %s", err, argNames(entry))
		return
	}
	compiled.bytes = encoded
}

func argNames(entry *CatalogEntry) string {
	if len(entry.Args) == 0 {
		return "none"
	}
	names := make([]string, 0, len(entry.Args))
	for _, arg := range entry.Args {
		names = append(names, arg.Name)
	}
	return strings.Join(names, ", ")
}

func classLabel(class pb.DataClass) string {
	return strings.ToLower(strings.TrimPrefix(class.String(), "DATA_CLASS_"))
}

func (c *compiler) refresh(pointer Pointer, refresh *pb.Refresh) {
	every := refresh.GetEvery()
	if every == nil {
		return
	}
	period, ok := c.duration(pointer.Key("every"), every)
	if !ok {
		return
	}
	if period > MaxInterval {
		c.addf(pointer.Key("every"), codeLimit, "every %s exceeds %s; lower it", period, MaxInterval)
	}
	if c.policy.minimum != 0 && period < c.policy.minimum {
		c.addf(pointer.Key("every"), codeInvalid, "every %s is below the policy's minimum interval %s; "+
			"use every_poll or raise it", period, c.policy.minimum)
	}
}

func (c *compiler) lookupSource(name string) *Source {
	for _, source := range c.policy.sources {
		if source.name == name {
			return source
		}
	}
	return nil
}

func (c *compiler) sourceNames() []string {
	names := make([]string, 0, len(c.policy.sources))
	for _, source := range c.policy.sources {
		names = append(names, source.name)
	}
	return names
}

func (c *compiler) lookupRequest(name string) *Request {
	for _, request := range c.policy.requests {
		if request.name == name {
			return request
		}
	}
	return nil
}

func (c *compiler) requestNames() string {
	names := make([]string, 0, len(c.policy.requests))
	for _, request := range c.policy.requests {
		names = append(names, request.name)
	}
	if len(names) == 0 {
		return "none declared"
	}
	return strings.Join(names, ", ")
}

func quoteList(values []string) string {
	quoted := make([]string, 0, len(values))
	for _, value := range values {
		quoted = append(quoted, fmt.Sprintf("%q", value))
	}
	return strings.Join(quoted, ", ")
}
