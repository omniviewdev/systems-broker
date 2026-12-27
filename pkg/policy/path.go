package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
)

// segmentKind is one step of a response path.
type segmentKind uint8

const (
	segmentKey       segmentKind = iota + 1 // .name or .["name"]
	segmentBindKey                          // .{bind}: every object member, binding its key
	segmentEach                             // [*]: every array element
	segmentBindIndex                        // [{bind}]: every array element, binding its index
	segmentFilter                           // [field=literal]: first element whose member equals literal
)

type segment struct {
	kind    segmentKind
	name    string // key, bind name or filter member
	literal string // filter literal text
}

// responsePath is a parsed path. Field paths select at most one node; foreach
// and index paths may fan out and bind names.
type responsePath struct {
	text     string
	segments []segment
	binds    []string
}

func (p *responsePath) fansOut() bool {
	for _, s := range p.segments {
		if s.kind == segmentBindKey || s.kind == segmentEach || s.kind == segmentBindIndex {
			return true
		}
	}
	return false
}

var errPathSyntax = errors.New("path syntax")

// parsePath parses the path grammar:
//
//	path    = "." | step { step }
//	step    = "." name | ".[" quoted "]" | ".{" bind "}" | "[*]" | "[{" bind "}]" | "[" name "=" literal "]"
//	name    = letter or "_", then letters, digits, "_" or "-"
//	bind    = lower-case letter, then lower-case letters, digits or "_"
//	literal = name | quoted | integer
func parsePath(text string) (*responsePath, error) {
	if text == "" {
		return nil, fmt.Errorf("%w: a path is empty; write \".\" for the current node", errPathSyntax)
	}
	if len(text) > MaxPathBytes {
		return nil, fmt.Errorf("%w: a path is longer than %d bytes", errPathSyntax, MaxPathBytes)
	}
	path := &responsePath{text: text}
	if text == "." {
		return path, nil
	}
	rest := text
	for rest != "" {
		step, remaining, err := parseStep(rest)
		if err != nil {
			offset := len(text) - len(rest)
			return nil, fmt.Errorf("%w at byte %d of %q: %w", errPathSyntax, offset, text, err)
		}
		if step.kind == segmentBindKey || step.kind == segmentBindIndex {
			if slices.Contains(path.binds, step.name) {
				return nil, fmt.Errorf(
					"%w: binding {%s} appears twice in %q; rename one",
					errPathSyntax,
					step.name,
					text,
				)
			}
			path.binds = append(path.binds, step.name)
		}
		path.segments = append(path.segments, step)
		rest = remaining
	}
	if len(path.segments) > MaxPathSegments {
		return nil, fmt.Errorf("%w: %q has more than %d steps", errPathSyntax, text, MaxPathSegments)
	}
	return path, nil
}

func parseStep(rest string) (segment, string, error) {
	switch {
	case strings.HasPrefix(rest, ".["):
		value, remaining, err := parseQuoted(rest[2:])
		if err != nil {
			return segment{}, "", err
		}
		if !strings.HasPrefix(remaining, "]") {
			return segment{}, "", errors.New(`expected "]" after the quoted key`)
		}
		return segment{kind: segmentKey, name: value}, remaining[1:], nil
	case strings.HasPrefix(rest, ".{"):
		bind, remaining, err := parseBind(rest[2:])
		return segment{kind: segmentBindKey, name: bind}, remaining, err
	case strings.HasPrefix(rest, "."):
		name, remaining := scanName(rest[1:])
		if name == "" {
			return segment{}, "", errors.New(`expected a key after "."; quote unusual keys as .["key"]`)
		}
		return segment{kind: segmentKey, name: name}, remaining, nil
	case strings.HasPrefix(rest, "[*]"):
		return segment{kind: segmentEach}, rest[3:], nil
	case strings.HasPrefix(rest, "[{"):
		bind, remaining, err := parseBind(rest[2:])
		if err != nil {
			return segment{}, "", err
		}
		if !strings.HasPrefix(remaining, "]") {
			return segment{}, "", errors.New(`expected "]" after the binding`)
		}
		return segment{kind: segmentBindIndex, name: bind}, remaining[1:], nil
	case strings.HasPrefix(rest, "["):
		return parseFilter(rest[1:])
	default:
		return segment{}, "", errors.New(`expected a step starting with "." or "["`)
	}
}

func parseFilter(rest string) (segment, string, error) {
	field, remaining := scanName(rest)
	if field == "" || !strings.HasPrefix(remaining, "=") {
		return segment{}, "", errors.New(`expected [*], [{bind}] or [member=value]`)
	}
	remaining = remaining[1:]
	var literal string
	if strings.HasPrefix(remaining, `"`) {
		value, after, err := parseQuoted(remaining)
		if err != nil {
			return segment{}, "", err
		}
		literal, remaining = value, after
	} else {
		literal, remaining = scanLiteral(remaining)
		if literal == "" {
			return segment{}, "", errors.New(`expected a value after "="`)
		}
	}
	if !strings.HasPrefix(remaining, "]") {
		return segment{}, "", errors.New(`expected "]" after the filter value`)
	}
	return segment{kind: segmentFilter, name: field, literal: literal}, remaining[1:], nil
}

func parseBind(rest string) (string, string, error) {
	before, after, ok := strings.Cut(rest, "}")
	if !ok {
		return "", "", errors.New(`expected "}" to close the binding`)
	}
	name := before
	if !isBindName(name) {
		return "", "", fmt.Errorf("binding %q must match ^[a-z][a-z0-9_]{0,31}$", name)
	}
	return name, after, nil
}

func parseQuoted(rest string) (string, string, error) {
	if !strings.HasPrefix(rest, `"`) {
		return "", "", errors.New(`expected a quoted key such as ["my-key"]`)
	}
	for index := 1; index < len(rest); index++ {
		switch rest[index] {
		case '\\':
			index++
		case '"':
			var value string
			if err := json.Unmarshal([]byte(rest[:index+1]), &value); err != nil {
				return "", "", errors.New("the quoted key is not a valid JSON string")
			}
			return value, rest[index+1:], nil
		}
	}
	return "", "", errors.New("the quoted key has no closing quote")
}

func scanName(rest string) (string, string) {
	end := 0
	for end < len(rest) {
		c := rest[end]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if !letter && (end == 0 || (!isDigit(c) && c != '-')) {
			break
		}
		end++
	}
	return rest[:end], rest[end:]
}

func scanLiteral(rest string) (string, string) {
	end := 0
	for end < len(rest) {
		c := rest[end]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && !isDigit(c) && c != '_' && c != '-' && c != '.' {
			break
		}
		end++
	}
	return rest[:end], rest[end:]
}

func isBindName(name string) bool {
	const maxBindBytes = 32
	if name == "" || len(name) > maxBindBytes || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c < 'a' || c > 'z') && !isDigit(c) && c != '_' {
			return false
		}
	}
	return true
}

// match is one foreach selection: a node and the values of its bindings.
type match struct {
	node  int32
	binds []string
}

// meter counts the work of one collection over all its passes. Walkers
// report to it every workChunk units; at MaxWork or when the context ends,
// every walker stops.
type meter struct {
	ctx   context.Context //nolint:containedctx // one meter is one collection
	used  atomic.Uint64
	limit uint64
}

// walker evaluates paths and charges every node it inspects and every key
// byte it compares or decodes. A stopped walker selects nothing more.
type walker struct {
	work    uint64
	pending uint64
	meter   *meter
	stopped bool
}

// charge adds n work units and reports whether the walk may continue.
func (w *walker) charge(n uint64) bool {
	w.work += n
	w.pending += n
	if w.pending >= workChunk {
		w.flush()
	}
	return !w.stopped
}

// flush reports pending work to the meter and stops the walker at the limit
// or when the context has ended.
func (w *walker) flush() {
	if w.meter == nil {
		w.pending = 0
		return
	}
	total := w.meter.used.Add(w.pending)
	w.pending = 0
	if total > w.meter.limit || w.meter.ctx.Err() != nil {
		w.stopped = true
	}
}

// keyCost is the work of decoding or comparing one member key.
func keyCost(doc *document, member int32) uint64 {
	node := &doc.nodes[member]
	return 1 + uint64(node.keyEnd-node.keyStart)
}

// selectOne evaluates a single-valued path from a node. It returns -1 when
// the path selects nothing. Cost is bounded by the size of the start subtree:
// every step scans only the members of one node on a root-to-leaf chain.
func (w *walker) selectOne(doc *document, from int32, path *responsePath) int32 {
	current := from
	for _, step := range path.segments {
		if !w.charge(1) {
			return -1
		}
		current = w.step(doc, current, step)
		if current < 0 || w.stopped {
			return -1
		}
	}
	return current
}

// step follows one single-valued segment, or returns -1.
func (w *walker) step(doc *document, current int32, step segment) int32 {
	node := &doc.nodes[current]
	switch step.kind {
	case segmentKey:
		next := int32(-1)
		if node.kind == kindObject {
			doc.children(current, func(child int32) bool {
				if !w.charge(keyCost(doc, child)) {
					return false
				}
				if doc.keyEquals(child, step.name) {
					next = child
					return false
				}
				return true
			})
		}
		return next
	case segmentFilter:
		if node.kind == kindArray {
			return w.filter(doc, current, step)
		}
	case segmentBindKey, segmentEach, segmentBindIndex:
	}
	return -1
}

func (w *walker) filter(doc *document, array int32, step segment) int32 {
	found := int32(-1)
	doc.children(array, func(element int32) bool {
		if !w.charge(1) {
			return false
		}
		if doc.nodes[element].kind != kindObject {
			return true
		}
		doc.children(element, func(member int32) bool {
			if !w.charge(keyCost(doc, member)) || !doc.keyEquals(member, step.name) {
				return !w.stopped
			}
			kind := doc.nodes[member].kind
			if kind != kindObject && kind != kindArray && kind != kindNull &&
				w.charge(doc.span(member)) && doc.text(member) == step.literal {
				found = element
			}
			return false
		})
		return found < 0 && !w.stopped
	})
	return found
}

// selectAll enumerates a fan-out path in document order. Matches are at a fixed
// depth below the start, so their subtrees are disjoint and enumeration visits
// each node at most once per step.
func (w *walker) selectAll(doc *document, from int32, path *responsePath, visit func(match) bool) {
	w.expand(doc, from, path.segments, nil, visit)
}

func (w *walker) expand(doc *document, current int32, steps []segment, binds []string, visit func(match) bool) bool {
	if len(steps) == 0 {
		return visit(match{node: current, binds: append([]string(nil), binds...)})
	}
	if !w.charge(1) {
		return false
	}
	step := steps[0]
	node := &doc.nodes[current]
	switch step.kind {
	case segmentKey, segmentFilter:
		single := &responsePath{segments: steps[:1]}
		next := w.selectOne(doc, current, single)
		if next < 0 {
			return !w.stopped
		}
		return w.expand(doc, next, steps[1:], binds, visit)
	case segmentBindKey:
		if node.kind != kindObject {
			return true
		}
		keep := true
		doc.children(current, func(child int32) bool {
			keep = w.charge(keyCost(doc, child)) &&
				w.expand(doc, child, steps[1:], append(binds, doc.key(child)), visit)
			return keep
		})
		return keep
	case segmentEach, segmentBindIndex:
		if node.kind != kindArray {
			return true
		}
		keep := true
		position := 0
		doc.children(current, func(child int32) bool {
			if !w.charge(1) {
				keep = false
				return false
			}
			next := binds
			if step.kind == segmentBindIndex {
				next = append(next, itoa(position))
			}
			position++
			keep = w.expand(doc, child, steps[1:], next, visit)
			return keep
		})
		return keep
	}
	return true
}
