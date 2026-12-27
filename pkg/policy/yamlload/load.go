// Package yamlload converts strict YAML to the canonical policy protobuf
// messages. Only clients link it; the broker receives protobuf and never
// parses YAML. Anchors, aliases, merge keys, explicit tags, duplicate keys,
// null values, multiple documents and unknown keys are rejected, and every
// problem carries the file, line, column and JSON Pointer.
package yamlload

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// Input limits. A policy's canonical form is capped separately by the engine.
const (
	MaxInputBytes = 1 << 20
	MaxDepth      = 32
	MaxNodes      = 100_000
)

// Position is a 1-based line and column in the source file.
type Position struct {
	Line   int
	Column int
}

// Positions maps JSON Pointers of a loaded document to source positions.
type Positions struct {
	File      string
	byPointer map[string]Position
}

// Lookup returns the position of a pointer, or of its nearest recorded ancestor.
func (p *Positions) Lookup(pointer string) Position {
	if p == nil {
		return Position{}
	}
	for {
		if position, ok := p.byPointer[pointer]; ok {
			return position
		}
		if pointer == "" {
			return Position{Line: 1, Column: 1}
		}
		pointer = pointer[:strings.LastIndexByte(pointer, '/')]
	}
}

// Locate attaches a source position to a diagnostic.
func (p *Positions) Locate(diagnostic policy.Diagnostic) Problem {
	return Problem{File: p.file(), Position: p.Lookup(diagnostic.Pointer), Diagnostic: diagnostic}
}

func (p *Positions) file() string {
	if p == nil {
		return ""
	}
	return p.File
}

// Problem is a diagnostic with its source position.
type Problem struct {
	policy.Diagnostic

	File     string
	Position Position
}

// String formats file:line:column: pointer: message, with every text part
// passed through [Printable].
func (p *Problem) String() string {
	return FormatProblem(p.File, p.Position.Line, p.Position.Column, p.Pointer, p.Message)
}

// FormatProblem formats one problem line for a terminal. Empty pointers are
// left out, and file, pointer and message are passed through [Printable].
func FormatProblem(file string, line, column int, pointer, message string) string {
	var builder strings.Builder
	builder.WriteString(Printable(file))
	builder.WriteString(":" + strconv.Itoa(line) + ":" + strconv.Itoa(column) + ": ")
	if pointer != "" {
		builder.WriteString(Printable(pointer) + ": ")
	}
	builder.WriteString(Printable(message))
	return builder.String()
}

// Error lists every problem found while loading one file.
type Error struct {
	Problems []Problem
}

func (e *Error) Error() string {
	lines := make([]string, 0, len(e.Problems))
	for index := range e.Problems {
		lines = append(lines, e.Problems[index].String())
	}
	return strings.Join(lines, "\n")
}

// Policy loads one collection policy. It checks the document's structure
// only; call [policy.Compile] for semantic validation.
func Policy(file string, data []byte) (*pb.CollectionPolicy, *Positions, error) {
	document := &pb.CollectionPolicy{}
	positions, err := Unmarshal(file, data, document)
	if err != nil {
		return nil, positions, err
	}
	return document, positions, nil
}

var errSyntax = errors.New("syntax")

// Unmarshal converts one strict YAML or JSON document into message.
func Unmarshal(file string, data []byte, message proto.Message) (*Positions, error) {
	positions := &Positions{File: file, byPointer: map[string]Position{}}
	c := &converter{positions: positions}
	if len(data) > MaxInputBytes {
		c.failf(Position{Line: 1, Column: 1}, "", pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT,
			"the file has %d bytes; the loader accepts at most %d", len(data), MaxInputBytes)
		return positions, c.err()
	}
	root, err := decodeSingle(data)
	if err != nil {
		c.failf(syntaxPosition(err), "", pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX, "%s", syntaxMessage(err))
		return positions, c.err()
	}
	if c.check(root, "", 0); len(c.problems) != 0 {
		return positions, c.err()
	}
	proto.Reset(message)
	c.message(root, message.ProtoReflect(), "")
	return positions, c.err()
}

func decodeSingle(data []byte) (*yaml.Node, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: the file is empty", errSyntax)
		}
		return nil, fmt.Errorf("%w: %w", errSyntax, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		line := extra.Line
		if len(extra.Content) != 0 {
			line = extra.Content[0].Line
		}
		return nil, fmt.Errorf("%w: line %d: the file holds more than one document; keep one and remove "+
			"the \"---\" separators", errSyntax, max(line, 1))
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("%w: the file is empty", errSyntax)
	}
	return document.Content[0], nil
}

var linePattern = regexp.MustCompile(`line (\d+)`)

func syntaxPosition(err error) Position {
	if groups := linePattern.FindStringSubmatch(err.Error()); groups != nil {
		line, _ := strconv.Atoi(groups[1])
		return Position{Line: line, Column: 1}
	}
	return Position{Line: 1, Column: 1}
}

func syntaxMessage(err error) string {
	text := strings.TrimPrefix(err.Error(), "syntax: ")
	text = strings.TrimPrefix(text, "yaml: ")
	text = linePattern.ReplaceAllString(text, "")
	text = strings.TrimLeft(text, ": ")
	return "invalid YAML: " + text + "; fix the syntax at this line"
}

type converter struct {
	positions *Positions
	problems  []Problem
	nodes     int
}

func (c *converter) err() error {
	if len(c.problems) == 0 {
		return nil
	}
	return &Error{Problems: c.problems}
}

func (c *converter) failf(position Position, pointer policy.Pointer, code pb.DiagnosticCode, format string,
	args ...any,
) {
	c.problems = append(c.problems, Problem{
		File:     c.positions.File,
		Position: position,
		Pointer:  string(pointer), Code: code, Message: fmt.Sprintf(format, args...),
	})
}

func at(node *yaml.Node) Position {
	return Position{Line: node.Line, Column: node.Column}
}

// check rejects YAML features the policy format forbids before conversion.
func (c *converter) check(node *yaml.Node, pointer policy.Pointer, depth int) {
	c.nodes++
	switch {
	case c.nodes > MaxNodes:
		if c.nodes == MaxNodes+1 {
			c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT,
				"the document has more than %d YAML nodes; split it", MaxNodes)
		}
		return
	case depth > MaxDepth:
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_LIMIT,
			"nesting is deeper than %d levels; flatten the document", MaxDepth)
		return
	case node.Kind == yaml.AliasNode:
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"aliases (*%s) are not allowed; write the value out", node.Value)
		return
	case node.Anchor != "":
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"anchors (&%s) are not allowed; remove the anchor", node.Anchor)
	case node.Style&yaml.TaggedStyle != 0:
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
			"explicit tags (%s) are not allowed; remove the tag and quote strings instead", node.Tag)
	}
	switch node.Kind {
	case yaml.MappingNode:
		c.checkMapping(node, pointer, depth)
	case yaml.SequenceNode:
		for index, child := range node.Content {
			c.check(child, pointer.Index(index), depth+1)
		}
	case yaml.DocumentNode, yaml.ScalarNode, yaml.AliasNode:
	}
}

func (c *converter) checkMapping(node *yaml.Node, pointer policy.Pointer, depth int) {
	seen := map[string]Position{}
	for index := 0; index+1 < len(node.Content); index += 2 {
		key, child := node.Content[index], node.Content[index+1]
		if key.Kind != yaml.ScalarNode || key.Tag != tagString {
			if key.Tag == "!!merge" {
				c.failf(at(key), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_SYNTAX,
					"merge keys (<<) are not allowed; write the keys out")
			} else {
				c.failf(at(key), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
					"keys must be plain text; quote the key")
			}
			continue
		}
		if first, duplicate := seen[key.Value]; duplicate {
			c.failf(at(key), pointer.Key(key.Value), pb.DiagnosticCode_DIAGNOSTIC_CODE_DUPLICATE,
				"key %q already appears at line %d; keep one", key.Value, first.Line)
			continue
		}
		seen[key.Value] = at(key)
		c.check(key, pointer.Key(key.Value), depth+1)
		c.check(child, pointer.Key(key.Value), depth+1)
	}
}

// fieldsByKey maps the accepted YAML keys of a message to its fields. A key
// is the protobuf field name; apiVersion is the one exception, spelled as in
// Kubernetes and Tetragon documents.
func fieldsByKey(descriptor protoreflect.MessageDescriptor) map[string]protoreflect.FieldDescriptor {
	fields := descriptor.Fields()
	keys := make(map[string]protoreflect.FieldDescriptor, fields.Len())
	for index := range fields.Len() {
		member := fields.Get(index)
		keys[keyOf(member)] = member
	}
	return keys
}

func keyOf(member protoreflect.FieldDescriptor) string {
	if member.FullName() == apiVersionField() {
		return "apiVersion"
	}
	return string(member.Name())
}

func apiVersionField() protoreflect.FullName {
	return (&pb.CollectionPolicy{}).ProtoReflect().Descriptor().Fields().ByNumber(1).FullName()
}

func (c *converter) message(node *yaml.Node, target protoreflect.Message, pointer policy.Pointer) {
	c.positions.byPointer[string(pointer)] = at(node)
	if node.Kind != yaml.MappingNode {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"expected a mapping of keys for %s; write key: value lines", target.Descriptor().Name())
		return
	}
	keys := fieldsByKey(target.Descriptor())
	for index := 0; index+1 < len(node.Content); index += 2 {
		key, child := node.Content[index], node.Content[index+1]
		member, known := keys[key.Value]
		if !known {
			c.failf(at(key), pointer.Key(key.Value), pb.DiagnosticCode_DIAGNOSTIC_CODE_UNKNOWN_FIELD, "%s",
				unknownKeyMessage(key.Value, keys))
			continue
		}
		c.member(child, target, member, pointer.Key(key.Value))
	}
}

func unknownKeyMessage(key string, keys map[string]protoreflect.FieldDescriptor) string {
	names := make([]string, 0, len(keys))
	for name := range keys {
		names = append(names, name)
	}
	sort.Strings(names)
	if suggestion := closest(key, names); suggestion != "" {
		return fmt.Sprintf("unknown key %q; did you mean %q?", key, suggestion)
	}
	return fmt.Sprintf("unknown key %q; this mapping accepts: %s", key, strings.Join(names, ", "))
}

// closest returns the accepted key nearest to key, or "" when none is close.
func closest(key string, names []string) string {
	normalized := strings.ToLower(strings.NewReplacer("-", "_", " ", "_").Replace(key))
	best, bestDistance := "", 3
	for _, name := range names {
		if name == normalized || strings.ReplaceAll(name, "_", "") == strings.ToLower(key) {
			return name
		}
		if distance := levenshtein(normalized, name); distance < bestDistance {
			best, bestDistance = name, distance
		}
	}
	return best
}

func levenshtein(a, b string) int {
	previous := make([]int, len(b)+1)
	current := make([]int, len(b)+1)
	for j := range previous {
		previous[j] = j
	}
	for i := 1; i <= len(a); i++ {
		current[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			current[j] = min(previous[j]+1, current[j-1]+1, previous[j-1]+cost)
		}
		previous, current = current, previous
	}
	return previous[len(b)]
}

func (c *converter) member(
	node *yaml.Node, target protoreflect.Message, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) {
	c.positions.byPointer[string(pointer)] = at(node)
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"the value is empty or null; give a value or remove the key")
		return
	}
	if oneof := member.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
		if set := target.WhichOneof(oneof); set != nil {
			c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_INVALID,
				"%q and %q are alternatives; keep only one", keyOf(set), keyOf(member))
			return
		}
	}
	switch {
	case member.IsMap():
		c.mapField(node, target, member, pointer)
	case member.IsList():
		c.listField(node, target, member, pointer)
	case member.Kind() == protoreflect.MessageKind:
		child := target.NewField(member).Message()
		if c.messageValue(node, child, pointer) {
			target.Set(member, protoreflect.ValueOfMessage(child))
		}
	default:
		if value, ok := c.scalar(node, member, pointer); ok {
			target.Set(member, value)
		}
	}
}

func (c *converter) listField(
	node *yaml.Node, target protoreflect.Message, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) {
	if node.Kind != yaml.SequenceNode {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE,
			"expected a list; write [a, b] or one \"- item\" per line")
		return
	}
	list := target.Mutable(member).List()
	for index, element := range node.Content {
		at := pointer.Index(index)
		c.positions.byPointer[string(at)] = Position{Line: element.Line, Column: element.Column}
		if member.Kind() == protoreflect.MessageKind {
			child := list.NewElement().Message()
			if c.messageValue(element, child, at) {
				list.Append(protoreflect.ValueOfMessage(child))
			}
			continue
		}
		if value, ok := c.scalar(element, member, at); ok {
			list.Append(value)
		}
	}
}

func (c *converter) mapField(
	node *yaml.Node, target protoreflect.Message, member protoreflect.FieldDescriptor, pointer policy.Pointer,
) {
	if node.Kind != yaml.MappingNode {
		c.failf(at(node), pointer, pb.DiagnosticCode_DIAGNOSTIC_CODE_TYPE, "expected a mapping of names to values")
		return
	}
	entries := target.Mutable(member).Map()
	valueField := member.MapValue()
	for index := 0; index+1 < len(node.Content); index += 2 {
		key, child := node.Content[index], node.Content[index+1]
		at := pointer.Key(key.Value)
		c.positions.byPointer[string(at)] = Position{Line: child.Line, Column: child.Column}
		if valueField.Kind() == protoreflect.MessageKind {
			element := entries.NewValue().Message()
			if c.messageValue(child, element, at) {
				entries.Set(protoreflect.ValueOfString(key.Value).MapKey(), protoreflect.ValueOfMessage(element))
			}
			continue
		}
		if value, ok := c.scalar(child, valueField, at); ok {
			entries.Set(protoreflect.ValueOfString(key.Value).MapKey(), value)
		}
	}
}
