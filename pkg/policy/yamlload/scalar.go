package yamlload

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/structpb"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

const (
	kibibyte  = 1 << 10
	mebibyte  = 1 << 20
	tagString = "!!str"
	tagBool   = "!!bool"
	tagInt    = "!!int"
	tagFloat  = "!!float"
)

var (
	integerPattern  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)
	decimalPattern  = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
	durationPattern = regexp.MustCompile(`^([0-9]+(\.[0-9]+)?(ns|us|ms|s|m|h))+$`)
	sizePattern     = regexp.MustCompile(`^([1-9][0-9]{0,9})(KiB|MiB)$`)
	enumTextPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

func durationName() protoreflect.FullName {
	return (&durationpb.Duration{}).ProtoReflect().Descriptor().FullName()
}

func emptyName() protoreflect.FullName {
	return (&emptypb.Empty{}).ProtoReflect().Descriptor().FullName()
}

func valueName() protoreflect.FullName {
	return (&structpb.Value{}).ProtoReflect().Descriptor().FullName()
}

// messageValue fills a message from a mapping or from one of the scalar forms
// the format allows: a duration string, a scalar argument value, or the name
// of a oneof member that takes no value (collector: rules).
func (c *converter) messageValue(node *yaml.Node, target protoreflect.Message, pointer policy.Pointer) bool {
	before := len(c.problems)
	switch target.Descriptor().FullName() {
	case durationName():
		c.duration(node, target, pointer)
	case valueName():
		c.argument(node, target, pointer)
	default:
		if node.Kind == yaml.ScalarNode && node.Tag == tagString {
			c.shorthand(node, target, pointer)
		} else {
			c.message(node, target, pointer)
		}
	}
	return len(c.problems) == before
}

func (c *converter) duration(node *yaml.Node, target protoreflect.Message, pointer policy.Pointer) {
	if node.Kind != yaml.ScalarNode || node.Tag != tagString || !durationPattern.MatchString(node.Value) {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"expected a duration such as 250ms, 15s or 2m")
		return
	}
	parsed, err := time.ParseDuration(node.Value)
	if err != nil {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
			"duration %q is out of range", node.Value)
		return
	}
	proto.Merge(target.Interface(), durationpb.New(parsed))
}

func (c *converter) argument(node *yaml.Node, target protoreflect.Message, pointer policy.Pointer) {
	if node.Kind != yaml.ScalarNode {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "arguments take one text, number or "+
			"boolean value")
		return
	}
	var value *structpb.Value
	switch node.Tag {
	case tagString:
		value = structpb.NewStringValue(node.Value)
	case tagBool:
		value = structpb.NewBoolValue(node.Value == "true")
	case tagInt, tagFloat:
		parsed, err := strconv.ParseFloat(node.Value, 64)
		if err != nil || !decimalPattern.MatchString(node.Value) {
			c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "write numbers in decimal")
			return
		}
		value = structpb.NewNumberValue(parsed)
	default:
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "arguments take one text, number or "+
			"boolean value")
		return
	}
	proto.Merge(target.Interface(), value)
}

func (c *converter) shorthand(node *yaml.Node, target protoreflect.Message, pointer policy.Pointer) {
	c.positions.byPointer[string(pointer)] = at(node)
	var choices []string
	oneofs := target.Descriptor().Oneofs()
	for index := range oneofs.Len() {
		members := oneofs.Get(index).Fields()
		for memberIndex := range members.Len() {
			member := members.Get(memberIndex)
			if member.Kind() != protoreflect.MessageKind || member.Message().FullName() != emptyName() {
				continue
			}
			if keyOf(member) == node.Value {
				target.Set(member, protoreflect.ValueOfMessage(target.NewField(member).Message()))
				return
			}
			choices = append(choices, keyOf(member))
		}
	}
	if len(choices) == 0 {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"expected a mapping of keys for %s, not text", target.Descriptor().Name())
		return
	}
	c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
		"%q is not a choice here; write one of %s, or a mapping", node.Value, strings.Join(choices, ", "))
}

func (c *converter) scalar(
	node *yaml.Node, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) (protoreflect.Value, bool) {
	if node.Kind != yaml.ScalarNode {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "expected a single value, not a %s",
			kindName(node.Kind))
		return protoreflect.Value{}, false
	}
	switch member.Kind() {
	case protoreflect.StringKind:
		if node.Tag != tagString {
			c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
				"expected text but YAML reads %s as %s; quote it: %q", node.Value, tagName(node.Tag), node.Value)
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfString(node.Value), true
	case protoreflect.BoolKind:
		if node.Tag != tagBool {
			c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "expected true or false")
			return protoreflect.Value{}, false
		}
		return protoreflect.ValueOfBool(node.Value == "true"), true
	case protoreflect.EnumKind:
		return c.enum(node, member, pointer)
	case protoreflect.Uint32Kind, protoreflect.Uint64Kind, protoreflect.Int32Kind, protoreflect.Int64Kind:
		return c.integer(node, member, pointer)
	case protoreflect.DoubleKind, protoreflect.FloatKind, protoreflect.BytesKind, protoreflect.Sint32Kind,
		protoreflect.Sint64Kind, protoreflect.Fixed32Kind, protoreflect.Fixed64Kind, protoreflect.Sfixed32Kind,
		protoreflect.Sfixed64Kind, protoreflect.MessageKind, protoreflect.GroupKind:
	}
	c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "this loader cannot read %s values",
		member.Kind())
	return protoreflect.Value{}, false
}

func kindName(kind yaml.Kind) string {
	switch kind {
	case yaml.MappingNode:
		return "mapping"
	case yaml.SequenceNode:
		return "list"
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
	return "value"
}

func tagName(tag string) string {
	switch tag {
	case tagInt:
		return "an integer"
	case tagFloat:
		return "a number"
	case tagBool:
		return "a boolean"
	default:
		return "a non-text value"
	}
}

func (c *converter) enum(
	node *yaml.Node, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) (protoreflect.Value, bool) {
	values := member.Enum().Values()
	prefix := enumPrefix(member.Enum())
	choices := make([]string, 0, values.Len())
	for index := range values.Len() {
		candidate := values.Get(index)
		text := strings.ToLower(strings.TrimPrefix(string(candidate.Name()), prefix))
		if candidate.Number() == 0 {
			continue
		}
		if node.Tag == tagString && enumTextPattern.MatchString(node.Value) && text == node.Value {
			return protoreflect.ValueOfEnum(candidate.Number()), true
		}
		choices = append(choices, text)
	}
	c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "%q is not accepted; use one of: %s",
		node.Value, strings.Join(choices, ", "))
	return protoreflect.Value{}, false
}

// enumPrefix returns the UPPER_SNAKE prefix of an enum's value names.
func enumPrefix(enum protoreflect.EnumDescriptor) string {
	name := string(enum.Name())
	var builder strings.Builder
	for index, r := range name {
		if index > 0 && r >= 'A' && r <= 'Z' {
			builder.WriteByte('_')
		}
		builder.WriteRune(r)
	}
	return strings.ToUpper(builder.String()) + "_"
}

func (c *converter) integer(
	node *yaml.Node, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) (protoreflect.Value, bool) {
	text := node.Value
	size := member.Kind() == protoreflect.Uint64Kind && strings.HasSuffix(string(member.Name()), "bytes")
	multiplier := uint64(1)
	switch {
	case node.Tag == tagInt && integerPattern.MatchString(text):
	case size && node.Tag == tagString && sizePattern.MatchString(text):
		groups := sizePattern.FindStringSubmatch(text)
		text = groups[1]
		multiplier = kibibyte
		if groups[2] == "MiB" {
			multiplier = mebibyte
		}
	default:
		hint := "write a decimal integer such as 128"
		if size {
			hint = "write a byte count such as 4096, 512KiB or 4MiB"
		}
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "%q is not accepted; %s", node.Value, hint)
		return protoreflect.Value{}, false
	}
	value, ok := integerValue(member.Kind(), text, multiplier)
	if !ok {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID, "%s is out of range for this key",
			node.Value)
	}
	return value, ok
}

// integerValue parses decimal text into the field's integer kind and scales
// unsigned values by multiplier, rejecting overflow.
func integerValue(kind protoreflect.Kind, text string, multiplier uint64) (protoreflect.Value, bool) {
	const bits32, bits64 = 32, 64
	switch kind {
	case protoreflect.Int32Kind:
		parsed, err := strconv.ParseInt(text, 10, bits32)
		return protoreflect.ValueOfInt32(int32(parsed)), err == nil
	case protoreflect.Int64Kind:
		parsed, err := strconv.ParseInt(text, 10, bits64)
		return protoreflect.ValueOfInt64(parsed), err == nil
	case protoreflect.Uint32Kind:
		parsed, err := strconv.ParseUint(text, 10, bits32)
		return protoreflect.ValueOfUint32(uint32(parsed)), err == nil && multiplier == 1
	case protoreflect.Uint64Kind:
		parsed, err := strconv.ParseUint(text, 10, bits64)
		return protoreflect.ValueOfUint64(parsed * multiplier), err == nil && parsed <= ^uint64(0)/multiplier
	case protoreflect.BoolKind, protoreflect.EnumKind, protoreflect.Sint32Kind, protoreflect.Sint64Kind,
		protoreflect.Sfixed32Kind, protoreflect.Fixed32Kind, protoreflect.FloatKind, protoreflect.Sfixed64Kind,
		protoreflect.Fixed64Kind, protoreflect.DoubleKind, protoreflect.StringKind, protoreflect.BytesKind,
		protoreflect.MessageKind, protoreflect.GroupKind:
	}
	return protoreflect.Value{}, false
}
