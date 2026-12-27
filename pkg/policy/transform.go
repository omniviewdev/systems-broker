package policy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// value is a selected input: a response node, or text from a binding or label.
type value struct {
	doc  *document
	node int32
	text string
}

func nodeValue(doc *document, node int32) value { return value{doc: doc, node: node} }

func textValue(text string) value { return value{node: -1, text: text} }

func (v value) kind() jsonKind {
	if v.doc == nil {
		return kindString
	}
	return v.doc.nodes[v.node].kind
}

func (v value) fraction() bool {
	return v.doc != nil && v.doc.nodes[v.node].flags&flagFraction != 0
}

// span is the raw byte length of a scalar, or the member count of a
// container: the work a transform does with the value.
func (v value) span() uint64 {
	switch {
	case v.doc == nil:
		return uint64(len(v.text))
	case v.kind() == kindObject || v.kind() == kindArray:
		return uint64(v.doc.nodes[v.node].count)
	default:
		return v.doc.span(v.node)
	}
}

func (v value) literal() string {
	if v.doc == nil {
		return v.text
	}
	return v.doc.text(v.node)
}

// typed is a converted field value.
type typed struct {
	u     uint64
	i     int64
	f     float64
	b     bool
	s     string
	bytes []byte // encoded nested message
}

// convert applies the field's transform. It returns false when the input
// does not convert; it never returns input text in an error. Every
// transform that decodes refuses a raw value too long for its result before
// decoding it.
func convert(member *field, input value, hashKey []byte) (typed, bool) {
	transform := member.transform
	if transform == pb.Transform_TRANSFORM_UNSPECIFIED {
		transform = naturalTransform(member.kind)
	}
	if !spanFits(member, transform, input) {
		return typed{}, false
	}
	switch transform {
	case pb.Transform_TRANSFORM_UINT64:
		parsed, ok := toUint(input)
		return typed{u: parsed}, ok
	case pb.Transform_TRANSFORM_INT64:
		parsed, ok := toInt(input)
		return typed{i: parsed}, ok
	case pb.Transform_TRANSFORM_DOUBLE:
		parsed, ok := toDouble(input)
		return typed{f: parsed}, ok
	case pb.Transform_TRANSFORM_BOOL:
		parsed, ok := toBool(input)
		return typed{b: parsed}, ok
	case pb.Transform_TRANSFORM_STRING:
		return toString(member, input)
	case pb.Transform_TRANSFORM_DECIMAL_SECONDS_TO_NS:
		if kind := input.kind(); kind != kindNumber && kind != kindString {
			return typed{}, false
		}
		parsed, ok := decimalSecondsToNS(input.literal())
		return typed{i: parsed}, ok
	case pb.Transform_TRANSFORM_CEPH_UTIME:
		parsed, ok := cephUtime(input)
		return typed{i: parsed}, ok
	case pb.Transform_TRANSFORM_LEN:
		return toLen(input)
	case pb.Transform_TRANSFORM_HASH:
		return hashValue(input, hashKey)
	case pb.Transform_TRANSFORM_EXISTS:
		return typed{b: true}, true
	case pb.Transform_TRANSFORM_UNSPECIFIED:
		return toEnum(member, input)
	default:
		return typed{}, false
	}
}

// spanFits bounds the raw input of decoding transforms. A decoded byte takes
// at most escapedCharBytes raw bytes, so a longer span cannot fit the result.
func spanFits(member *field, transform pb.Transform, input value) bool {
	switch transform {
	case pb.Transform_TRANSFORM_UINT64, pb.Transform_TRANSFORM_INT64, pb.Transform_TRANSFORM_DOUBLE,
		pb.Transform_TRANSFORM_BOOL, pb.Transform_TRANSFORM_DECIMAL_SECONDS_TO_NS,
		pb.Transform_TRANSFORM_CEPH_UTIME:
		return input.span() <= maxNumberSpan
	case pb.Transform_TRANSFORM_STRING, pb.Transform_TRANSFORM_UNSPECIFIED:
		return input.span() <= escapedCharBytes*uint64(member.maxLength) //nolint:gosec // max_length is at most 4096
	case pb.Transform_TRANSFORM_LEN, pb.Transform_TRANSFORM_HASH, pb.Transform_TRANSFORM_EXISTS:
		return true
	default:
		return false
	}
}

func naturalTransform(kind pb.FieldType) pb.Transform {
	switch kind {
	case pb.FieldType_FIELD_TYPE_UINT64:
		return pb.Transform_TRANSFORM_UINT64
	case pb.FieldType_FIELD_TYPE_INT64, pb.FieldType_FIELD_TYPE_TIMESTAMP, pb.FieldType_FIELD_TYPE_DURATION:
		return pb.Transform_TRANSFORM_INT64
	case pb.FieldType_FIELD_TYPE_DOUBLE:
		return pb.Transform_TRANSFORM_DOUBLE
	case pb.FieldType_FIELD_TYPE_BOOL:
		return pb.Transform_TRANSFORM_BOOL
	case pb.FieldType_FIELD_TYPE_STRING:
		return pb.Transform_TRANSFORM_STRING
	case pb.FieldType_FIELD_TYPE_ENUM, pb.FieldType_FIELD_TYPE_PROCESS_REF, pb.FieldType_FIELD_TYPE_UNSPECIFIED:
		return pb.Transform_TRANSFORM_UNSPECIFIED
	default:
		return pb.Transform_TRANSFORM_UNSPECIFIED
	}
}

func allDigits(text string, signed bool) bool {
	if signed && strings.HasPrefix(text, "-") {
		text = text[1:]
	}
	if text == "" || len(text) > maxUintDigits {
		return false
	}
	for i := range len(text) {
		if !isDigit(text[i]) {
			return false
		}
	}
	return true
}

// toUint accepts a JSON integer or a string of decimal digits. Ceph prints
// some counters through dump_stream, which quotes them.
func toUint(input value) (uint64, bool) {
	kind := input.kind()
	if (kind != kindNumber || input.fraction()) && kind != kindString {
		return 0, false
	}
	text := input.literal()
	if !allDigits(text, false) {
		return 0, false
	}
	parsed, err := strconv.ParseUint(text, 10, 64)
	return parsed, err == nil
}

func toInt(input value) (int64, bool) {
	kind := input.kind()
	if (kind != kindNumber || input.fraction()) && kind != kindString {
		return 0, false
	}
	text := input.literal()
	if !allDigits(text, true) {
		return 0, false
	}
	parsed, err := strconv.ParseInt(text, 10, 64)
	return parsed, err == nil
}

func toDouble(input value) (float64, bool) {
	kind := input.kind()
	if kind != kindNumber && kind != kindString {
		return 0, false
	}
	text := input.literal()
	if kind == kindString && !numericText(text) {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsInf(parsed, 0) || math.IsNaN(parsed) {
		return 0, false
	}
	return parsed, true
}

// numericText accepts JSON number grammar only, so "NaN", "Inf" and hex fail.
func numericText(text string) bool {
	parser := jsonParser{data: []byte(text)}
	_, ok := parser.number()
	return ok && parser.pos == len(text)
}

func toBool(input value) (bool, bool) {
	switch input.kind() {
	case kindBool:
		return input.literal() == "true", true
	case kindNumber:
		switch input.literal() {
		case "0":
			return false, true
		case "1":
			return true, true
		}
	case kindNull, kindString, kindArray, kindObject:
	}
	return false, false
}

func toString(member *field, input value) (typed, bool) {
	switch input.kind() {
	case kindString, kindNumber, kindBool:
	case kindNull, kindArray, kindObject:
		return typed{}, false
	}
	text := input.literal()
	if !utf8.ValidString(text) {
		text = strings.ToValidUTF8(text, "\uFFFD")
	}
	if len(text) > member.maxLength {
		return typed{}, false
	}
	return typed{s: text}, true
}

func toEnum(member *field, input value) (typed, bool) {
	if member.values == nil {
		return typed{}, false
	}
	switch input.kind() {
	case kindString, kindNumber, kindBool:
	case kindNull, kindArray, kindObject:
		return typed{}, false
	}
	text := input.literal()
	number, ok := member.values[text]
	return typed{i: int64(number), s: text}, ok
}

func toLen(input value) (typed, bool) {
	kind := input.kind()
	if kind != kindArray && kind != kindObject {
		return typed{}, false
	}
	var count uint64
	input.doc.children(input.node, func(int32) bool {
		count++
		return true
	})
	return typed{u: count}, true
}

// hashValue hashes one scalar. Objects and arrays are refused: their raw
// bytes include members the engine masks, so a hash would reveal them. With
// a key, the hash is HMAC-SHA-256, so nobody without the key can test a
// guessed value against it.
func hashValue(input value, key []byte) (typed, bool) {
	var data []byte
	switch kind := input.kind(); {
	case kind == kindObject || kind == kindArray || kind == kindNull:
		return typed{}, false
	case input.doc == nil || kind == kindString:
		data = []byte(input.literal())
	default:
		data = input.doc.raw(input.node)
	}
	if key == nil {
		sum := sha256.Sum256(data)
		return typed{s: hex.EncodeToString(sum[:hashHexDigits/2])}, true
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return typed{s: hex.EncodeToString(mac.Sum(nil)[:hashHexDigits/2])}, true
}

// cephUtime parses utime_t's absolute form, "%Y-%m-%dT%H:%M:%S.%06d%z" (Ceph
// src/include/utime.cc localtime). The relative and legacy forms carry no
// time zone and are rejected.
func cephUtime(input value) (int64, bool) {
	if input.kind() != kindString {
		return 0, false
	}
	parsed, err := time.Parse("2006-01-02T15:04:05.000000-0700", input.literal())
	if err != nil {
		return 0, false
	}
	return parsed.UnixNano(), true
}

// decimalSecondsToNS converts decimal seconds to nanoseconds exactly,
// truncating digits beyond nanoseconds toward zero. It accepts JSON number
// grammar, including exponents, so Ceph's "%d.%09d" and dump_float agree.
func decimalSecondsToNS(text string) (int64, bool) {
	if !numericText(text) {
		return 0, false
	}
	negative := strings.HasPrefix(text, "-")
	text = strings.TrimPrefix(text, "-")
	mantissa, exponentText, _ := strings.Cut(strings.ToLower(text), "e")
	whole, fractionDigits, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fractionDigits, "0")
	if digits == "" {
		return 0, true
	}
	exponent := 0
	if exponentText != "" {
		const maxExponentDigits = 4
		trimmed := strings.TrimLeft(strings.TrimLeft(exponentText, "+-"), "0")
		if len(trimmed) > maxExponentDigits {
			if strings.HasPrefix(exponentText, "-") {
				return 0, true
			}
			return 0, false
		}
		parsed, err := strconv.Atoi(exponentText)
		if err != nil {
			return 0, false
		}
		exponent = parsed
	}
	const nanosecondDigits = 9
	shift := exponent - len(fractionDigits) + nanosecondDigits
	if shift < 0 {
		if -shift >= len(digits) {
			return 0, true
		}
		digits = digits[:len(digits)+shift]
		shift = 0
	}
	const maxInt64Digits = 19
	if len(digits)+shift > maxInt64Digits {
		return 0, false
	}
	parsed, err := strconv.ParseInt(digits+strings.Repeat("0", shift), 10, 64)
	if err != nil {
		return 0, false
	}
	if negative {
		parsed = -parsed
	}
	return parsed, true
}
