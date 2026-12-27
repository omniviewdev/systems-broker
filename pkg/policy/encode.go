package policy

import (
	"math"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// appendField encodes one present field. Callers append fields in ascending
// field number, so the payload is deterministic and equal for equal values.
func appendField(payload []byte, member *field, value typed) []byte {
	switch member.kind {
	case pb.FieldType_FIELD_TYPE_UINT64:
		payload = protowire.AppendTag(payload, member.number, protowire.VarintType)
		return protowire.AppendVarint(payload, value.u)
	case pb.FieldType_FIELD_TYPE_INT64, pb.FieldType_FIELD_TYPE_TIMESTAMP, pb.FieldType_FIELD_TYPE_DURATION,
		pb.FieldType_FIELD_TYPE_ENUM:
		payload = protowire.AppendTag(payload, member.number, protowire.VarintType)
		return protowire.AppendVarint(payload, uint64(value.i)) //nolint:gosec // protobuf int64 is two's complement
	case pb.FieldType_FIELD_TYPE_DOUBLE:
		payload = protowire.AppendTag(payload, member.number, protowire.Fixed64Type)
		return protowire.AppendFixed64(payload, math.Float64bits(value.f))
	case pb.FieldType_FIELD_TYPE_BOOL:
		payload = protowire.AppendTag(payload, member.number, protowire.VarintType)
		return protowire.AppendVarint(payload, protowire.EncodeBool(value.b))
	case pb.FieldType_FIELD_TYPE_STRING:
		payload = protowire.AppendTag(payload, member.number, protowire.BytesType)
		return protowire.AppendString(payload, value.s)
	case pb.FieldType_FIELD_TYPE_PROCESS_REF:
		payload = protowire.AppendTag(payload, member.number, protowire.BytesType)
		return protowire.AppendBytes(payload, value.bytes)
	case pb.FieldType_FIELD_TYPE_UNSPECIFIED:
	}
	return payload
}

// identityText renders one identity value for the record ID.
func identityText(member *field, value typed) string {
	switch member.kind {
	case pb.FieldType_FIELD_TYPE_UINT64:
		return strconv.FormatUint(value.u, 10)
	case pb.FieldType_FIELD_TYPE_INT64, pb.FieldType_FIELD_TYPE_TIMESTAMP:
		return strconv.FormatInt(value.i, 10)
	case pb.FieldType_FIELD_TYPE_STRING, pb.FieldType_FIELD_TYPE_ENUM:
		return escapeIdentity(value.s)
	case pb.FieldType_FIELD_TYPE_DOUBLE, pb.FieldType_FIELD_TYPE_BOOL, pb.FieldType_FIELD_TYPE_DURATION,
		pb.FieldType_FIELD_TYPE_PROCESS_REF, pb.FieldType_FIELD_TYPE_UNSPECIFIED:
	}
	return ""
}

// escapeIdentity percent-escapes every byte outside A-Z a-z 0-9 - . _ ~, so
// "/" separates identity values unambiguously and each byte costs at most 3.
func escapeIdentity(text string) string {
	const hexDigits = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(text))
	for i := range len(text) {
		c := text[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || isDigit(c) || c == '-' || c == '.' || c == '_' ||
			c == '~' {
			builder.WriteByte(c)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexDigits[c>>4])
		builder.WriteByte(hexDigits[c&0x0f])
	}
	return builder.String()
}
