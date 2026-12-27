package policy

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// jsonKind is the kind of a parsed JSON value.
type jsonKind uint8

const (
	kindNull jsonKind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

const (
	flagValueEscaped uint8 = 1 << iota
	flagKeyEscaped
	flagFraction
	flagMasked
)

const noParent = ^uint32(0)

// jsonNode is one value of a parsed document. Nodes are stored in pre-order,
// so the first child of node i is i+1 and the next sibling of child c is
// c+size(c). Spans index the original bytes; strings are decoded on demand.
type jsonNode struct {
	start    uint32 // string content, number or literal text, or container start
	end      uint32 // exclusive end of the span above; containers end after their closer
	keyStart uint32 // object member key content
	keyEnd   uint32
	size     uint32 // nodes in the subtree, including this one
	count    uint32 // direct members
	parent   uint32
	kind     jsonKind
	flags    uint8
}

// document is one parsed response. Parsing is linear in the input, bounded in
// depth and node count, and never recursive beyond [MaxResponseDepth].
// Escaped object keys are decoded once while parsing, so lookups compare
// decoded text without decoding again.
type document struct {
	data  []byte
	nodes []jsonNode
	keys  map[int32]string // decoded keys of members with escaped keys
}

var (
	errJSONSyntax = errors.New("response is not valid JSON")
	errJSONDepth  = errors.New("response nesting exceeds the engine limit")
	errJSONNodes  = errors.New("response has more values than the engine limit")
)

type jsonParser struct {
	data   []byte
	pos    int
	nodes  []jsonNode
	keys   map[int32]string
	charge func(int64) error
}

// initialNodes is the node capacity a parse starts with; it grows by
// nodeGrowth, charging each new array.
const (
	initialNodes = 64
	nodeGrowth   = 2
)

// parseDocument parses one JSON value that fills data apart from white space.
// charge is called with the bytes of every node array and decoded key before
// they are allocated; its error stops the parse and is returned as is.
func parseDocument(data []byte, charge func(int64) error) (*document, error) {
	parser := jsonParser{data: data, charge: charge}
	if err := parser.reserve(initialNodes); err != nil {
		return nil, err
	}
	parser.skipSpace()
	if err := parser.value(noParent, 0); err != nil {
		return nil, err
	}
	parser.skipSpace()
	if parser.pos != len(data) {
		return nil, errJSONSyntax
	}
	return &document{data: data, nodes: parser.nodes, keys: parser.keys}, nil
}

// reserve grows the node array to capacity nodes, charging the new array.
func (p *jsonParser) reserve(capacity int) error {
	if p.charge != nil {
		if err := p.charge(int64(capacity) * nodeBytes); err != nil {
			return err
		}
	}
	grown := make([]jsonNode, len(p.nodes), capacity)
	copy(grown, p.nodes)
	p.nodes = grown
	return nil
}

func (p *jsonParser) skipSpace() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *jsonParser) push(kind jsonKind, parent uint32) (int, error) {
	if len(p.nodes) >= MaxResponseNodes {
		return 0, errJSONNodes
	}
	if len(p.nodes) == cap(p.nodes) {
		if err := p.reserve(min(nodeGrowth*cap(p.nodes), MaxResponseNodes)); err != nil {
			return 0, err
		}
	}
	p.nodes = append(p.nodes, jsonNode{kind: kind, parent: parent, size: 1})
	index := len(p.nodes) - 1
	if parent != noParent {
		p.nodes[parent].count++
	}
	return index, nil
}

func (p *jsonParser) value(parent uint32, depth int) error {
	if p.pos >= len(p.data) {
		return errJSONSyntax
	}
	switch c := p.data[p.pos]; c {
	case '{', '[':
		if depth >= MaxResponseDepth {
			return errJSONDepth
		}
		kind := kindArray
		if c == '{' {
			kind = kindObject
		}
		index, err := p.push(kind, parent)
		if err != nil {
			return err
		}
		p.nodes[index].start = offset(p.pos)
		p.pos++
		if kind == kindObject {
			err = p.members(index, depth)
		} else {
			err = p.elements(index, depth)
		}
		if err != nil {
			return err
		}
		p.nodes[index].end = offset(p.pos)
		p.nodes[index].size = offset(len(p.nodes) - index)
		return nil
	case '"':
		index, err := p.push(kindString, parent)
		if err != nil {
			return err
		}
		start, end, escaped, err := p.str()
		if err != nil {
			return err
		}
		p.nodes[index].start, p.nodes[index].end = start, end
		if escaped {
			p.nodes[index].flags |= flagValueEscaped
		}
		return nil
	default:
		return p.scalar(parent)
	}
}

func (p *jsonParser) scalar(parent uint32) error {
	start := p.pos
	var kind jsonKind
	var fraction bool
	switch {
	case p.literal("true") || p.literal("false"):
		kind = kindBool
	case p.literal("null"):
		kind = kindNull
	default:
		var ok bool
		fraction, ok = p.number()
		if !ok {
			return errJSONSyntax
		}
		kind = kindNumber
	}
	index, err := p.push(kind, parent)
	if err != nil {
		return err
	}
	p.nodes[index].start, p.nodes[index].end = offset(start), offset(p.pos)
	if fraction {
		p.nodes[index].flags |= flagFraction
	}
	return nil
}

func (p *jsonParser) members(object int, depth int) error {
	p.skipSpace()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		return nil
	}
	for {
		if err := p.member(object, depth); err != nil {
			return err
		}
		if done, separatorErr := p.separator('}'); done || separatorErr != nil {
			return separatorErr
		}
	}
}

// member parses one "key": value pair of an object.
func (p *jsonParser) member(object int, depth int) error {
	p.skipSpace()
	if p.pos >= len(p.data) || p.data[p.pos] != '"' {
		return errJSONSyntax
	}
	keyStart, keyEnd, keyEscaped, err := p.str()
	if err != nil {
		return err
	}
	p.skipSpace()
	if p.pos >= len(p.data) || p.data[p.pos] != ':' {
		return errJSONSyntax
	}
	p.pos++
	p.skipSpace()
	member := len(p.nodes)
	if err = p.value(offset(object), depth+1); err != nil {
		return err
	}
	p.nodes[member].keyStart, p.nodes[member].keyEnd = keyStart, keyEnd
	if keyEscaped {
		return p.decodeKey(member, keyStart, keyEnd)
	}
	return nil
}

// decodeKey decodes an escaped key once and keeps it for every lookup.
func (p *jsonParser) decodeKey(member int, start, end uint32) error {
	key := decodeSpan(p.data, start, end, true)
	if p.charge != nil {
		if err := p.charge(int64(len(key)) + entryBytes); err != nil {
			return err
		}
	}
	if p.keys == nil {
		p.keys = map[int32]string{}
	}
	p.keys[int32(member)] = key //nolint:gosec // bounded by MaxResponseNodes
	p.nodes[member].flags |= flagKeyEscaped
	return nil
}

func (p *jsonParser) elements(array int, depth int) error {
	p.skipSpace()
	if p.pos < len(p.data) && p.data[p.pos] == ']' {
		p.pos++
		return nil
	}
	for {
		p.skipSpace()
		if err := p.value(offset(array), depth+1); err != nil {
			return err
		}
		if done, err := p.separator(']'); done || err != nil {
			return err
		}
	}
}

func (p *jsonParser) separator(closer byte) (bool, error) {
	p.skipSpace()
	if p.pos >= len(p.data) {
		return false, errJSONSyntax
	}
	switch p.data[p.pos] {
	case ',':
		p.pos++
		return false, nil
	case closer:
		p.pos++
		return true, nil
	default:
		return false, errJSONSyntax
	}
}

func (p *jsonParser) literal(text string) bool {
	if strings.HasPrefix(string(p.data[p.pos:min(len(p.data), p.pos+len(text))]), text) {
		p.pos += len(text)
		return true
	}
	return false
}

// str scans a string starting at its opening quote and returns the content span.
func (p *jsonParser) str() (uint32, uint32, bool, error) {
	p.pos++
	start := p.pos
	escaped := false
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		switch {
		case c == '"':
			end := p.pos
			p.pos++
			return offset(start), offset(end), escaped, nil
		case c == '\\':
			escaped = true
			if !p.escape() {
				return 0, 0, false, errJSONSyntax
			}
		case c < ' ':
			return 0, 0, false, errJSONSyntax
		default:
			p.pos++
		}
	}
	return 0, 0, false, errJSONSyntax
}

func (p *jsonParser) escape() bool {
	if p.pos+1 >= len(p.data) {
		return false
	}
	switch p.data[p.pos+1] {
	case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
		p.pos += len(`\n`)
		return true
	case 'u':
		const prefix, hexDigits = len(`\u`), 4
		if p.pos+prefix+hexDigits > len(p.data) {
			return false
		}
		for _, h := range p.data[p.pos+prefix : p.pos+prefix+hexDigits] {
			if !isHex(h) {
				return false
			}
		}
		p.pos += prefix + hexDigits
		return true
	default:
		return false
	}
}

// offset narrows a byte offset or node count. Responses are capped far below
// 4 GiB and nodes by MaxResponseNodes, so the value always fits.
func offset(position int) uint32 {
	return uint32(position) //nolint:gosec // bounded by the response and node caps
}

// nodeIndex converts a stored node count or index for slice access.
func nodeIndex(value uint32) int32 {
	return int32(value) //nolint:gosec // bounded by MaxResponseNodes
}

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// number scans RFC 8259 number grammar and reports whether it has a fraction or exponent.
func (p *jsonParser) number() (bool, bool) {
	start := p.pos
	p.accept("-")
	if !p.accept("0") && p.digits() == 0 {
		p.pos = start
		return false, false
	}
	fraction := false
	if p.accept(".") {
		fraction = true
		if p.digits() == 0 {
			p.pos = start
			return false, false
		}
	}
	if p.accept("e") || p.accept("E") {
		fraction = true
		if !p.accept("+") {
			p.accept("-")
		}
		if p.digits() == 0 {
			p.pos = start
			return false, false
		}
	}
	return fraction, true
}

// accept consumes one expected byte.
func (p *jsonParser) accept(expected string) bool {
	if p.pos < len(p.data) && p.data[p.pos] == expected[0] {
		p.pos++
		return true
	}
	return false
}

// digits consumes decimal digits and returns how many.
func (p *jsonParser) digits() int {
	start := p.pos
	for p.pos < len(p.data) && isDigit(p.data[p.pos]) {
		p.pos++
	}
	return p.pos - start
}

// text returns the decoded string of a string node, or the literal text of a
// number or boolean. Invalid UTF-8 becomes U+FFFD, as in encoding/json.
func (d *document) text(index int32) string {
	node := &d.nodes[index]
	return decodeSpan(d.data, node.start, node.end, node.kind == kindString && node.flags&flagValueEscaped != 0)
}

// key returns the decoded object key of a member node.
func (d *document) key(index int32) string {
	node := &d.nodes[index]
	if node.flags&flagKeyEscaped != 0 {
		return d.keys[index]
	}
	return decodeSpan(d.data, node.keyStart, node.keyEnd, false)
}

// keyEquals compares a member key without allocating.
func (d *document) keyEquals(index int32, want string) bool {
	node := &d.nodes[index]
	if node.flags&flagKeyEscaped != 0 {
		return d.keys[index] == want
	}
	return string(d.data[node.keyStart:node.keyEnd]) == want
}

// span returns the raw byte length of a value: string content between the
// quotes, number or literal text, or the whole container.
func (d *document) span(index int32) uint64 {
	node := &d.nodes[index]
	return uint64(node.end - node.start)
}

// raw returns the exact source bytes of a value, including container brackets.
func (d *document) raw(index int32) []byte {
	node := &d.nodes[index]
	if node.kind == kindString {
		return d.data[node.start-1 : node.end+1]
	}
	return d.data[node.start:node.end]
}

func decodeSpan(data []byte, start, end uint32, escaped bool) string {
	span := data[start:end]
	if !escaped {
		if utf8.Valid(span) {
			return string(span)
		}
		return strings.ToValidUTF8(string(span), "\uFFFD")
	}
	var decoded string
	if err := json.Unmarshal(data[start-1:end+1], &decoded); err != nil {
		// The scanner accepted the escapes, so decoding cannot fail; keep a safe value.
		return ""
	}
	return decoded
}

// children calls visit for each unmasked direct member, in document order.
// visit returns false to stop.
func (d *document) children(index int32, visit func(child int32) bool) {
	node := &d.nodes[index]
	child := index + 1
	for range node.count {
		if d.nodes[child].flags&flagMasked == 0 && !visit(child) {
			return
		}
		child += nodeIndex(d.nodes[child].size)
	}
}

// pointer returns the RFC 6901 pointer of a node inside the response. Each
// inspected node is added to work, because the walk is linear in the
// preceding siblings of every ancestor.
func (d *document) pointer(index int32, work *uint64) string {
	var parts []string
	for current := index; d.nodes[current].parent != noParent; {
		*work++
		parent := nodeIndex(d.nodes[current].parent)
		if d.nodes[parent].kind == kindObject {
			parts = append(parts, string(Pointer("").Key(d.key(current)))[1:])
		} else {
			position := 0
			child := parent + 1
			for child != current {
				*work++
				child += nodeIndex(d.nodes[child].size)
				position++
			}
			parts = append(parts, strconv.Itoa(position))
		}
		current = parent
	}
	var builder strings.Builder
	for _, part := range slices.Backward(parts) {
		builder.WriteByte('/')
		builder.WriteString(part)
	}
	return builder.String()
}
