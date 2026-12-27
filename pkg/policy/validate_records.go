package policy

import (
	"regexp"
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

var (
	recordTypePattern = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
	fieldNamePattern  = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	enumValuePattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
)

func (c *compiler) records(records []*pb.RecordType) {
	if len(records) == 0 {
		c.addf("/spec/records", codeMissing, "records is empty; declare at least one record type")
	}
	if len(records) > MaxRecordTypes {
		c.addf("/spec/records", codeLimit, "%d record types declared; the engine accepts at most %d",
			len(records), MaxRecordTypes)
		return
	}
	names := map[string]bool{}
	for index, declared := range records {
		pointer := Pointer("/spec/records").Index(index)
		if names[declared.GetType()] {
			c.addf(pointer.Key("type"), codeDuplicate, "record type %q is declared twice; rename one",
				declared.GetType())
		}
		names[declared.GetType()] = true
		if compiled := c.record(pointer, index, declared); compiled != nil {
			c.policy.records = append(c.policy.records, compiled)
		}
	}
}

func (c *compiler) record(pointer Pointer, index int, declared *pb.RecordType) *recordType {
	start := c.count()
	if !recordTypePattern.MatchString(declared.GetType()) {
		c.addf(pointer.Key("type"), codeInvalid, "type %q must be UpperCamelCase matching ^[A-Z][A-Za-z0-9]{0,62}$",
			declared.GetType())
	}
	const maxProbeIDBytes = 128
	if id := ProbeID(c.policy.document.GetMetadata().GetName(), declared.GetType()); len(id) > maxProbeIDBytes {
		c.addf(pointer.Key("type"), codeLimit, "probe ID %q is longer than %d bytes; shorten the policy name or the "+
			"record type", id, maxProbeIDBytes)
	}
	if len(declared.GetDescription()) > MaxDescriptionBytes {
		c.addf(pointer.Key("description"), codeLimit, "description has %d bytes; shorten it to %d",
			len(declared.GetDescription()), MaxDescriptionBytes)
	}
	compiled := &recordType{index: index, name: declared.GetType(), pointer: pointer}
	reserved := c.reserved(pointer.Key("reserved"), declared.GetReserved())
	c.fieldDeclarations(pointer, declared, compiled, reserved)
	c.enumScope(compiled)
	c.identity(pointer, declared, compiled)
	c.recordDisplay(pointer.Key("display"), declared.GetDisplay(), compiled)
	if !c.wasm {
		c.foreach(pointer.Key("foreach"), declared.GetForeach(), compiled)
		if c.count() == start {
			for fieldIndex, fieldDeclared := range declared.GetFields() {
				c.fieldSource(pointer.Key("fields").Index(fieldIndex).Key("from"), fieldDeclared.GetFrom(),
					compiled.lookup(fieldDeclared.GetName()), compiled)
			}
		}
	}
	if c.count() != start {
		return nil
	}
	slices.SortFunc(compiled.fields, func(a, b *field) int { return int(a.number - b.number) })
	return compiled
}

// enumScope reports enum values of two fields that get the same protobuf
// name. Values are named FIELD_VALUE and share the record message's scope,
// so a_b: [c] and a: [b_c] both become A_B_C.
func (c *compiler) enumScope(compiled *recordType) {
	owners := map[string]string{}
	for _, member := range compiled.fields {
		if member.values == nil {
			continue
		}
		prefix := strings.ToUpper(member.name) + "_"
		for _, value := range append([]string{"UNSPECIFIED"}, member.names...) {
			name := prefix + enumValueName(value)
			if owner, taken := owners[name]; taken && owner != member.name {
				c.addf(member.pointer.Key("values"), codeDuplicate,
					"value %q of field %q and a value of field %q both become %s in the record's schema; rename "+
						"one", value, member.name, owner, name)
				return
			}
			owners[name] = member.name
		}
	}
}

func (r *recordType) lookup(name string) *field {
	for _, candidate := range r.fields {
		if candidate.name == name {
			return candidate
		}
	}
	return nil
}

func (c *compiler) reserved(pointer Pointer, reserved []uint32) map[uint32]bool {
	set := map[uint32]bool{}
	for index, number := range reserved {
		if number == 0 || number > maxProtoFieldNumber {
			c.addf(pointer.Index(index), codeInvalid, "reserved ID %d is outside 1 to %d", number, maxProtoFieldNumber)
		}
		if set[number] {
			c.addf(pointer.Index(index), codeDuplicate, "reserved ID %d is listed twice", number)
		}
		set[number] = true
	}
	return set
}

func (c *compiler) fieldDeclarations(
	pointer Pointer, declared *pb.RecordType, compiled *recordType, reserved map[uint32]bool,
) {
	fields := declared.GetFields()
	if len(fields) == 0 {
		c.addf(pointer.Key("fields"), codeMissing, "fields is empty; declare at least one field")
	}
	if len(fields) > MaxFields {
		c.addf(pointer.Key("fields"), codeLimit, "%d fields declared; the engine accepts at most %d",
			len(fields), MaxFields)
		return
	}
	names, numbers := map[string]bool{}, map[uint32]string{}
	for index, fieldDeclared := range fields {
		at := pointer.Key("fields").Index(index)
		if names[fieldDeclared.GetName()] {
			c.addf(at.Key("name"), codeDuplicate, "field name %q is used twice; rename one", fieldDeclared.GetName())
		}
		names[fieldDeclared.GetName()] = true
		if other, taken := numbers[fieldDeclared.GetId()]; taken && fieldDeclared.GetId() != 0 {
			c.addf(at.Key("id"), codeDuplicate, "id %d is already used by field %q; pick an unused number",
				fieldDeclared.GetId(), other)
		}
		numbers[fieldDeclared.GetId()] = fieldDeclared.GetName()
		if reserved[fieldDeclared.GetId()] {
			c.addf(at.Key("id"), codeInvalid, "id %d is reserved for a retired field; pick an unused number",
				fieldDeclared.GetId())
		}
		if compiledField := c.fieldDeclaration(at, fieldDeclared); compiledField != nil {
			compiled.fields = append(compiled.fields, compiledField)
		}
	}
}

func (c *compiler) fieldDeclaration(pointer Pointer, declared *pb.Field) *field {
	start := c.count()
	if len(declared.GetName()) > maxNameBytes || !fieldNamePattern.MatchString(declared.GetName()) {
		c.addf(pointer.Key("name"), codeInvalid, "field name %q must be snake_case matching "+
			"^[a-z][a-z0-9]*(_[a-z0-9]+)*$, at most 63 bytes", declared.GetName())
	}
	id := declared.GetId()
	switch {
	case id == 0:
		c.addf(pointer.Key("id"), codeMissing, "id is missing; give every field a stable number from 1")
	case id > maxProtoFieldNumber:
		c.addf(pointer.Key("id"), codeInvalid, "id %d exceeds the protobuf maximum %d", id, maxProtoFieldNumber)
	case id >= firstReservedFieldID && id <= lastReservedFieldID:
		c.addf(pointer.Key("id"), codeInvalid, "id %d is in protobuf's reserved range 19000 to 19999", id)
	}
	compiled := &field{
		name:      declared.GetName(),
		pointer:   pointer,
		number:    fieldNumber(id),
		kind:      declared.GetType(),
		required:  declared.GetRequired(),
		sensitive: declared.GetSensitive(),
		transform: declared.GetFrom().GetTransform(),
	}
	c.fieldType(pointer, declared, compiled)
	if len(declared.GetDisplay().GetLabel()) > MaxDisplayTextBytes {
		c.addf(pointer.Key("display").Key("label"), codeLimit, "label has more than %d bytes; shorten it",
			MaxDisplayTextBytes)
	}
	if c.count() != start {
		return nil
	}
	return compiled
}

func (c *compiler) fieldType(pointer Pointer, declared *pb.Field, compiled *field) {
	kind := declared.GetType()
	if kind == pb.FieldType_FIELD_TYPE_UNSPECIFIED {
		c.addf(pointer.Key("type"), codeMissing, "type is missing; use uint64, int64, double, bool, string, enum, "+
			"timestamp, duration or process_ref")
		return
	}
	if kind == pb.FieldType_FIELD_TYPE_STRING {
		if declared.GetMaxLength() == 0 || declared.GetMaxLength() > MaxStringLength {
			c.addf(pointer.Key("max_length"), codeInvalid, "string fields need max_length from 1 to %d",
				MaxStringLength)
		}
		compiled.maxLength = int(declared.GetMaxLength())
	} else if declared.GetMaxLength() != 0 {
		c.addf(pointer.Key("max_length"), codeInvalid, "max_length applies only to string fields; remove it")
	}
	if kind != pb.FieldType_FIELD_TYPE_ENUM {
		if len(declared.GetValues()) != 0 {
			c.addf(pointer.Key("values"), codeInvalid, "values applies only to enum fields; remove it")
		}
		return
	}
	values := declared.GetValues()
	if len(values) == 0 || len(values) > MaxEnumValues {
		c.addf(pointer.Key("values"), codeInvalid, "enum fields need 1 to %d values", MaxEnumValues)
		return
	}
	compiled.values = map[string]int32{}
	normalized := map[string]bool{}
	for index, value := range values {
		upper := enumValueName(value)
		switch {
		case !enumValuePattern.MatchString(value):
			c.addf(pointer.Key("values").Index(index), codeInvalid,
				"value %q must match ^[a-z0-9][a-z0-9_.-]{0,62}$", value)
		case normalized[upper] || upper == "UNSPECIFIED":
			c.addf(pointer.Key("values").Index(index), codeDuplicate,
				"value %q collides with another value or UNSPECIFIED once \"-\" and \".\" become \"_\"", value)
		}
		normalized[upper] = true
		compiled.values[value] = int32(index + 1)
		compiled.maxLength = max(compiled.maxLength, len(value))
	}
	compiled.names = values
}

// fieldNumber converts a field ID that fieldDeclaration checked against
// maxProtoFieldNumber, so it fits.
func fieldNumber(id uint32) protowire.Number {
	return protowire.Number(id) //nolint:gosec // checked against maxProtoFieldNumber
}

func enumValueName(value string) string {
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(value))
}

func (c *compiler) identity(pointer Pointer, declared *pb.RecordType, compiled *recordType) {
	at := pointer.Key("identity")
	if len(declared.GetIdentity()) == 0 {
		c.addf(at, codeMissing, "identity is empty; list the fields that identify one record")
		return
	}
	bound := lifetimeTokenBytes + 1
	seen := map[string]bool{}
	for index, name := range declared.GetIdentity() {
		member := compiled.lookup(name)
		if member == nil {
			c.addf(at.Index(index), codeReference, "identity names field %q, which is not declared", name)
			continue
		}
		if seen[name] {
			c.addf(at.Index(index), codeDuplicate, "identity lists %q twice", name)
		}
		seen[name] = true
		switch member.kind {
		case pb.FieldType_FIELD_TYPE_STRING, pb.FieldType_FIELD_TYPE_ENUM:
			bound += escapedByteWidth*member.maxLength + 1
		case pb.FieldType_FIELD_TYPE_UINT64, pb.FieldType_FIELD_TYPE_INT64, pb.FieldType_FIELD_TYPE_TIMESTAMP:
			bound += maxUintDigits + 1
		case pb.FieldType_FIELD_TYPE_DOUBLE, pb.FieldType_FIELD_TYPE_BOOL, pb.FieldType_FIELD_TYPE_DURATION,
			pb.FieldType_FIELD_TYPE_PROCESS_REF, pb.FieldType_FIELD_TYPE_UNSPECIFIED:
			c.addf(at.Index(index), codeInvalid, "identity field %q has type %s; use string, enum, uint64, int64 "+
				"or timestamp", name, typeLabel(member.kind))
		}
		if member.sensitive {
			c.addf(at.Index(index), codeInvalid, "identity field %q is sensitive and would leak through the record "+
				"ID; identify by a hash field instead", name)
		}
		member.required = true
		compiled.identity = append(compiled.identity, member)
	}
	if bound > MaxIdentityBytes {
		c.addf(at, codeLimit, "the record ID can reach %d bytes (strings count 3 bytes per byte after escaping, "+
			"numbers 20); lower max_length of identity strings so it stays within %d", bound, MaxIdentityBytes)
	}
}

func typeLabel(kind pb.FieldType) string {
	return strings.ToLower(strings.TrimPrefix(kind.String(), "FIELD_TYPE_"))
}

func (c *compiler) recordDisplay(pointer Pointer, display *pb.RecordDisplay, compiled *recordType) {
	if len(display.GetTitle()) > MaxDisplayTextBytes || len(display.GetPlural()) > MaxDisplayTextBytes {
		c.addf(pointer, codeLimit, "title and plural must be at most %d bytes", MaxDisplayTextBytes)
	}
	for index, name := range display.GetGroupBy() {
		if compiled.lookup(name) == nil {
			c.addf(pointer.Key("group_by").Index(index), codeReference, "group_by names field %q, which is not "+
				"declared", name)
		}
	}
}

func (c *compiler) foreach(pointer Pointer, declared *pb.Foreach, compiled *recordType) {
	if declared == nil {
		c.addf(pointer, codeMissing, "foreach is missing; add foreach: {request: NAME, path: '.'}")
		return
	}
	compiled.request = c.useRequest(pointer.Key("request"), declared.GetRequest())
	path, err := parsePath(declared.GetPath())
	if err != nil {
		c.addf(pointer.Key("path"), codeInvalid, "%v", err)
		return
	}
	if len(path.binds) > MaxBindings {
		c.addf(pointer.Key("path"), codeLimit, "%q binds %d names; the engine allows at most %d",
			path.text, len(path.binds), MaxBindings)
	}
	compiled.path = path
	compiled.is = declared.GetWhen().GetIs()
	if text := declared.GetWhen().GetExists(); text != "" {
		compiled.exists = c.singlePath(pointer.Key("when").Key("exists"), text)
	}
}

func (c *compiler) useRequest(pointer Pointer, name string) *Request {
	request := c.lookupRequest(name)
	if request == nil {
		if !c.declared["request:"+name] {
			c.addf(pointer, codeReference, "request %q is not declared; use one of: %s", name, c.requestNames())
		}
		return nil
	}
	request.used = true
	return request
}

// singlePath parses a path that must select at most one node.
func (c *compiler) singlePath(pointer Pointer, text string) *responsePath {
	path, err := parsePath(text)
	if err != nil {
		c.addf(pointer, codeInvalid, "%v", err)
		return nil
	}
	if path.fansOut() {
		c.addf(pointer, codeInvalid, "%q selects many nodes; field paths may use only .key, .[\"key\"] and "+
			"[member=value]", text)
		return nil
	}
	return path
}

func (c *compiler) fieldSource(pointer Pointer, declared *pb.FieldSource, target *field, record *recordType) {
	if target == nil {
		return
	}
	if declared == nil {
		c.addf(pointer, codeMissing, "from is missing; select a value with path, bind, label, join or builtin")
		return
	}
	if declared.GetRequest() != "" && declared.GetSelector() != nil {
		if _, ok := declared.GetSelector().(*pb.FieldSource_Path); !ok {
			c.addf(pointer.Key("request"), codeInvalid, "request combines only with path; remove request")
			return
		}
	}
	switch selected := declared.GetSelector().(type) {
	case *pb.FieldSource_Path:
		c.pathSource(pointer, declared, selected.Path, target, record)
	case *pb.FieldSource_Bind:
		target.selector = fromBind
		target.bind = slices.Index(record.path.binds, selected.Bind)
		if target.bind < 0 {
			c.addf(pointer.Key("bind"), codeReference, "binding %q is not in foreach path %q; bindings there: %s",
				selected.Bind, record.path.text, quoteList(record.path.binds))
		}
	case *pb.FieldSource_Label:
		c.labelSource(pointer.Key("label"), selected.Label, target, record)
	case *pb.FieldSource_Join:
		c.joinSource(pointer.Key("join"), selected.Join, target, record)
	case *pb.FieldSource_Builtin:
		c.builtinSource(pointer.Key("builtin"), selected.Builtin, target, record)
	case nil:
		c.addf(pointer, codeMissing, "from selects nothing; set path, bind, label, join or builtin")
		return
	}
	if target.kind == pb.FieldType_FIELD_TYPE_PROCESS_REF && target.selector != fromBuiltin {
		c.addf(pointer, codeInvalid, "process_ref fields are filled only by builtin: instance_peer_process")
	}
	if !transformAllowed(target.transform, target.kind) {
		c.addf(pointer.Key("transform"), codeInvalid, "transform %s cannot produce a %s field; %s",
			transformLabel(target.transform), typeLabel(target.kind), transformHint(target.kind))
	}
	if target.transform == pb.Transform_TRANSFORM_HASH && target.maxLength < hashHexDigits {
		c.addf(pointer.Key("transform"), codeInvalid, "hash yields %d characters; set max_length to at least %d",
			hashHexDigits, hashHexDigits)
	}
}

func (c *compiler) pathSource(pointer Pointer, declared *pb.FieldSource, text string, target *field,
	record *recordType,
) {
	target.path = c.singlePath(pointer.Key("path"), text)
	target.selector = fromPath
	if declared.GetRequest() == "" {
		return
	}
	target.selector = fromRequestPath
	target.request = c.useRequest(pointer.Key("request"), declared.GetRequest())
	c.sameInstance(pointer.Key("request"), target.request, record)
	target.slot = c.slots
	c.slots++
}

// sameInstance checks that a referenced request reads the foreach instance, or
// a source with exactly one literal path.
func (c *compiler) sameInstance(pointer Pointer, request *Request, record *recordType) {
	if request == nil || record.request == nil {
		return
	}
	if request.source != record.request.source && !request.source.singleton {
		c.addf(pointer, codeInvalid, "request %q reads source %q, which can have many instances; reference only "+
			"requests of source %q or of a source with one literal path", request.name, request.source.name,
			record.request.source.name)
	}
}

func (c *compiler) labelSource(pointer Pointer, label string, target *field, record *recordType) {
	target.selector = fromLabel
	target.label = label
	if record.request == nil {
		return
	}
	for _, glob := range record.request.source.globs {
		if !slices.Contains(glob.labels, label) {
			c.addf(pointer, codeReference, "label %q is missing from glob %q of source %q; every glob of the source "+
				"must define it", label, glob.text, record.request.source.name)
		}
	}
}

func (c *compiler) joinSource(pointer Pointer, declared *pb.Join, target *field, record *recordType) {
	target.selector = fromJoin
	compiled := &join{request: c.useRequest(pointer.Key("request"), declared.GetRequest())}
	c.sameInstance(pointer.Key("request"), compiled.request, record)
	index, err := parsePath(declared.GetIndex())
	switch {
	case err != nil:
		c.addf(pointer.Key("index"), codeInvalid, "%v", err)
		return
	case len(index.binds) == 0 || len(index.binds) > MaxBindings:
		c.addf(pointer.Key("index"), codeInvalid, "index %q must bind 1 to %d names, such as .{name}",
			index.text, MaxBindings)
		return
	case slices.ContainsFunc(index.segments, func(s segment) bool { return s.kind == segmentEach }):
		c.addf(pointer.Key("index"), codeInvalid, "index %q uses [*]; bind the elements with [{name}] instead",
			index.text)
		return
	}
	compiled.index = index
	if len(declared.GetKey()) != len(index.binds) {
		c.addf(pointer.Key("key"), codeInvalid, "key lists %d values but index %q binds %d; give one key per binding",
			len(declared.GetKey()), index.text, len(index.binds))
		return
	}
	for keyIndex, text := range declared.GetKey() {
		at := pointer.Key("key").Index(keyIndex)
		if strings.HasPrefix(text, ".") || strings.HasPrefix(text, "[") {
			compiled.keys = append(compiled.keys, joinKey{bind: -1, path: c.singlePath(at, text)})
			continue
		}
		bind := slices.Index(record.path.binds, text)
		if bind < 0 {
			c.addf(at, codeReference, "key %q is neither a foreach binding (%s) nor a path starting with \".\"",
				text, quoteList(record.path.binds))
		}
		compiled.keys = append(compiled.keys, joinKey{bind: bind})
	}
	compiled.path = c.singlePath(pointer.Key("path"), declared.GetPath())
	target.join = compiled
	target.slot = c.slots
	c.slots++
}

func (c *compiler) builtinSource(pointer Pointer, builtin pb.Builtin, target *field, record *recordType) {
	target.selector = fromBuiltin
	target.builtin = builtin
	switch builtin {
	case pb.Builtin_BUILTIN_INSTANCE_PEER_PROCESS:
		if target.kind != pb.FieldType_FIELD_TYPE_PROCESS_REF {
			c.addf(pointer, codeInvalid, "instance_peer_process yields a process_ref; set type: process_ref")
		}
		if record.request != nil {
			if rules, _ := rulesFor(record.request.source.kind); !rules.socket {
				c.addf(pointer, codeInvalid, "instance_peer_process needs a socket source; %q is a file source",
					record.request.source.name)
			}
		}
	case pb.Builtin_BUILTIN_UNSPECIFIED:
		c.addf(pointer, codeInvalid, "builtin is unspecified; use instance_peer_process")
	}
}

func transformAllowed(transform pb.Transform, kind pb.FieldType) bool {
	switch transform {
	case pb.Transform_TRANSFORM_UNSPECIFIED:
		return true
	case pb.Transform_TRANSFORM_UINT64, pb.Transform_TRANSFORM_LEN:
		return kind == pb.FieldType_FIELD_TYPE_UINT64
	case pb.Transform_TRANSFORM_INT64:
		return kind == pb.FieldType_FIELD_TYPE_INT64 || kind == pb.FieldType_FIELD_TYPE_TIMESTAMP ||
			kind == pb.FieldType_FIELD_TYPE_DURATION
	case pb.Transform_TRANSFORM_DOUBLE:
		return kind == pb.FieldType_FIELD_TYPE_DOUBLE
	case pb.Transform_TRANSFORM_BOOL, pb.Transform_TRANSFORM_EXISTS:
		return kind == pb.FieldType_FIELD_TYPE_BOOL
	case pb.Transform_TRANSFORM_STRING, pb.Transform_TRANSFORM_HASH:
		return kind == pb.FieldType_FIELD_TYPE_STRING
	case pb.Transform_TRANSFORM_DECIMAL_SECONDS_TO_NS:
		return kind == pb.FieldType_FIELD_TYPE_DURATION || kind == pb.FieldType_FIELD_TYPE_INT64 ||
			kind == pb.FieldType_FIELD_TYPE_TIMESTAMP
	case pb.Transform_TRANSFORM_CEPH_UTIME:
		return kind == pb.FieldType_FIELD_TYPE_TIMESTAMP
	default:
		return false
	}
}

func transformLabel(transform pb.Transform) string {
	return strings.ToLower(strings.TrimPrefix(transform.String(), "TRANSFORM_"))
}

func transformHint(kind pb.FieldType) string {
	switch kind {
	case pb.FieldType_FIELD_TYPE_UINT64:
		return "use uint64 or len"
	case pb.FieldType_FIELD_TYPE_INT64:
		return "use int64 or decimal_seconds_to_ns"
	case pb.FieldType_FIELD_TYPE_DOUBLE:
		return "use double"
	case pb.FieldType_FIELD_TYPE_BOOL:
		return "use bool or exists"
	case pb.FieldType_FIELD_TYPE_STRING:
		return "use string or hash"
	case pb.FieldType_FIELD_TYPE_TIMESTAMP:
		return "use int64 for Unix nanoseconds or ceph_utime"
	case pb.FieldType_FIELD_TYPE_DURATION:
		return "use int64 for nanoseconds or decimal_seconds_to_ns"
	case pb.FieldType_FIELD_TYPE_ENUM, pb.FieldType_FIELD_TYPE_PROCESS_REF, pb.FieldType_FIELD_TYPE_UNSPECIFIED:
		return "remove transform"
	default:
		return "remove transform"
	}
}
