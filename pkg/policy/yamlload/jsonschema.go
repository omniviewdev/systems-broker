package yamlload

import (
	"encoding/json"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// JSONSchema returns a JSON Schema (draft 2020-12) of the YAML form this
// loader accepts for message, for editor completion and early checks. The
// loader and [policy.Compile] remain the authority.
func JSONSchema(message proto.Message) ([]byte, error) {
	root := message.ProtoReflect().Descriptor()
	builder := &schemaBuilder{definitions: map[string]any{}}
	builder.define(root)
	schema := map[string]any{
		"$schema": "https://json-schema.org/draft/2020-12/schema",
		"title":   string(root.FullName()),
		"$ref":    "#/$defs/" + string(root.FullName()),
		"$defs":   builder.definitions,
	}
	encoded, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode JSON Schema: %w", err)
	}
	return append(encoded, '\n'), nil
}

const (
	keyType       = "type"
	keyAdditional = "additionalProperties"
	typeString    = "string"
	typeObject    = "object"
)

type schemaBuilder struct {
	definitions map[string]any
}

func (b *schemaBuilder) define(message protoreflect.MessageDescriptor) {
	name := string(message.FullName())
	if _, done := b.definitions[name]; done {
		return
	}
	b.definitions[name] = nil
	properties := map[string]any{}
	fields := message.Fields()
	for index := range fields.Len() {
		member := fields.Get(index)
		properties[keyOf(member)] = b.field(member)
	}
	object := map[string]any{keyType: typeObject, keyAdditional: false, "properties": properties}
	if choices := emptyChoices(message); len(choices) != 0 {
		b.definitions[name] = map[string]any{"anyOf": []any{object, map[string]any{"enum": choices}}}
		return
	}
	b.definitions[name] = object
}

func emptyChoices(message protoreflect.MessageDescriptor) []string {
	var choices []string
	oneofs := message.Oneofs()
	for index := range oneofs.Len() {
		members := oneofs.Get(index).Fields()
		for memberIndex := range members.Len() {
			member := members.Get(memberIndex)
			if member.Kind() == protoreflect.MessageKind && member.Message().FullName() == emptyName() {
				choices = append(choices, keyOf(member))
			}
		}
	}
	return choices
}

func (b *schemaBuilder) field(member protoreflect.FieldDescriptor) any {
	switch {
	case member.IsMap():
		return map[string]any{keyType: typeObject, keyAdditional: b.single(member.MapValue())}
	case member.IsList():
		return map[string]any{keyType: "array", "items": b.single(member)}
	default:
		return b.single(member)
	}
}

func (b *schemaBuilder) single(member protoreflect.FieldDescriptor) any {
	switch member.Kind() {
	case protoreflect.MessageKind:
		return b.messageSchema(member.Message())
	case protoreflect.StringKind:
		return map[string]any{keyType: typeString}
	case protoreflect.BoolKind:
		return map[string]any{keyType: "boolean"}
	case protoreflect.EnumKind:
		return map[string]any{"enum": enumChoices(member.Enum())}
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind:
		integer := map[string]any{keyType: "integer", "minimum": 0}
		if member.Kind() == protoreflect.Uint64Kind && strings.HasSuffix(string(member.Name()), "bytes") {
			return map[string]any{
				"anyOf": []any{integer, map[string]any{keyType: typeString, "pattern": sizePattern.String()}},
			}
		}
		return integer
	case protoreflect.Int32Kind, protoreflect.Int64Kind:
		return map[string]any{keyType: "integer"}
	case protoreflect.DoubleKind, protoreflect.FloatKind, protoreflect.BytesKind, protoreflect.Sint32Kind,
		protoreflect.Sint64Kind, protoreflect.Fixed32Kind, protoreflect.Fixed64Kind, protoreflect.Sfixed32Kind,
		protoreflect.Sfixed64Kind, protoreflect.GroupKind:
	}
	return map[string]any{}
}

func (b *schemaBuilder) messageSchema(message protoreflect.MessageDescriptor) any {
	switch message.FullName() {
	case durationName():
		return map[string]any{keyType: typeString, "pattern": durationPattern.String()}
	case valueName():
		return map[string]any{keyType: []string{typeString, "number", "boolean"}}
	case emptyName():
		return map[string]any{keyType: typeObject, keyAdditional: false}
	}
	b.define(message)
	return map[string]any{"$ref": "#/$defs/" + string(message.FullName())}
}

func enumChoices(enum protoreflect.EnumDescriptor) []string {
	prefix := enumPrefix(enum)
	values := enum.Values()
	choices := make([]string, 0, values.Len())
	for index := range values.Len() {
		if value := values.Get(index); value.Number() != 0 {
			choices = append(choices, strings.ToLower(strings.TrimPrefix(string(value.Name()), prefix)))
		}
	}
	return choices
}
