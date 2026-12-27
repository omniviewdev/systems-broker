package policy

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// placeholderPatterns are the regular expressions of glob placeholder types.
// None of them can match "." or "..", or a path separator.
func placeholderPattern(kind string) (string, bool) {
	switch kind {
	case "uint":
		return `(0|[1-9][0-9]{0,19})`, true
	case "uuid":
		return `([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`, true
	case "name":
		return `([A-Za-z0-9_][A-Za-z0-9_.-]{0,127})`, true
	default:
		return "", false
	}
}

var placeholderText = regexp.MustCompile(`\{[^}]*\}`)

// instanceGlob is a parsed instance glob.
type instanceGlob struct {
	text    string
	labels  []string
	pattern *regexp.Regexp
	literal bool // no placeholders: the glob names exactly one path
}

var errGlob = errors.New("glob")

// parseGlob parses an absolute path whose segments may contain {label:type}
// placeholders. Two placeholders in one segment need literal text between them.
func parseGlob(text string) (*instanceGlob, error) {
	const maxGlobBytes = 512
	if len(text) > maxGlobBytes {
		return nil, fmt.Errorf("%w: longer than %d bytes", errGlob, maxGlobBytes)
	}
	if !strings.HasPrefix(text, "/") {
		return nil, fmt.Errorf("%w: %q is not absolute; start it with /", errGlob, text)
	}
	glob := &instanceGlob{text: text, literal: true}
	var expression strings.Builder
	expression.WriteString("^")
	for part := range strings.SplitSeq(text[1:], "/") {
		if part == "" || part == "." || part == ".." {
			return nil, fmt.Errorf(
				"%w: %q has an empty, \".\" or \"..\" segment; write a clean absolute path",
				errGlob,
				text,
			)
		}
		expression.WriteString("/")
		if err := glob.segment(part, &expression); err != nil {
			return nil, err
		}
	}
	expression.WriteString("$")
	pattern, err := regexp.Compile(expression.String())
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", errGlob, text, err)
	}
	glob.pattern = pattern
	return glob, nil
}

func (g *instanceGlob) segment(part string, expression *strings.Builder) error {
	previousPlaceholder := false
	for part != "" {
		open := strings.IndexByte(part, '{')
		if open < 0 {
			if err := checkLiteral(part); err != nil {
				return err
			}
			expression.WriteString(regexp.QuoteMeta(part))
			return nil
		}
		if open == 0 && previousPlaceholder {
			return fmt.Errorf("%w: two placeholders touch in %q; put literal text between them", errGlob, g.text)
		}
		if err := checkLiteral(part[:open]); err != nil {
			return err
		}
		expression.WriteString(regexp.QuoteMeta(part[:open]))
		end := strings.IndexByte(part[open:], '}')
		if end < 0 {
			return fmt.Errorf("%w: %q has an unclosed {", errGlob, g.text)
		}
		label, kind, found := strings.Cut(part[open+1:open+end], ":")
		pattern, known := placeholderPattern(kind)
		if !found || !isBindName(label) || !known {
			return fmt.Errorf(
				"%w: placeholder {%s} in %q must be {label:type} with a lower-case label and type uint, uuid or name",
				errGlob, part[open+1:open+end], g.text)
		}
		if slices.Contains(g.labels, label) {
			return fmt.Errorf("%w: label %q appears twice in %q; rename one", errGlob, label, g.text)
		}
		g.labels = append(g.labels, label)
		g.literal = false
		expression.WriteString(pattern)
		part = part[open+end+1:]
		previousPlaceholder = true
	}
	return nil
}

func checkLiteral(text string) error {
	for i := range len(text) {
		c := text[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`*?[]\}`, c) >= 0 {
			return fmt.Errorf("%w: literal %q contains %q; globs accept only printable ASCII and {label:type}",
				errGlob, text, string(c))
		}
	}
	return nil
}

// match returns the labels of a path, or false when the glob does not match.
func (g *instanceGlob) match(path string) (map[string]string, bool) {
	groups := g.pattern.FindStringSubmatch(path)
	if groups == nil {
		return nil, false
	}
	labels := make(map[string]string, len(g.labels))
	for index, label := range g.labels {
		labels[label] = groups[index+1]
	}
	return labels, true
}

// literalPrefix returns the directory path before the first placeholder,
// ending in "/".
func (g *instanceGlob) literalPrefix() string {
	open := strings.IndexByte(g.text, '{')
	if open < 0 {
		return g.text
	}
	return g.text[:strings.LastIndexByte(g.text[:open], '/')+1]
}

// deniedRoots are never read by any source kind. Kernel interfaces belong to
// native core probes; the rest hold credentials.
func deniedRoots() []string {
	return []string{
		"/proc", "/sys", "/dev",
		"/etc/pve/priv", "/etc/ssh", "/etc/shadow", "/etc/gshadow", "/etc/sudoers",
		"/root", "/run/credentials",
	}
}

// deniedPath reports why a concrete or literal path is refused, or "".
func deniedPath(path string) string {
	for _, root := range deniedRoots() {
		if path == root || strings.HasPrefix(path, root+"/") {
			return "it is below " + root
		}
	}
	for part := range strings.SplitSeq(path, "/") {
		lower := strings.ToLower(part)
		if strings.Contains(lower, ".key") || lower == "keyring" || strings.HasSuffix(lower, "keyring") {
			return "segment " + strconv.Quote(part) + " names a key or keyring"
		}
	}
	return ""
}

// deniedGlob reports why a glob can reach a refused path, or "". A glob is
// refused when its literal directory is a refused root or below one, when a
// placeholder sits in a directory that contains a refused root, or when a
// literal segment names a key. The engine checks each concrete path again.
func deniedGlob(glob *instanceGlob) string {
	if glob.literal {
		return deniedPath(glob.text)
	}
	prefix := glob.literalPrefix()
	if reason := deniedPath(strings.TrimSuffix(prefix, "/")); reason != "" {
		return reason
	}
	for _, root := range deniedRoots() {
		if strings.HasPrefix(root, prefix) {
			return "its placeholders can reach " + root + "; start the glob with a more specific directory"
		}
	}
	for part := range strings.SplitSeq(glob.text, "/") {
		literal := placeholderText.ReplaceAllString(part, "")
		if reason := deniedPath("/" + literal); reason != "" && !strings.HasPrefix(reason, "it is below") {
			return reason
		}
	}
	return ""
}
