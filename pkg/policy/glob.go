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
	parts   []globPart
}

// globPart is one path segment. pattern is nil for a literal segment; shape
// replaces each placeholder by its type, so equal shapes match equal names.
type globPart struct {
	text    string
	pattern *regexp.Regexp
	shape   string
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
		var segment, shape strings.Builder
		if err := glob.segment(part, &segment, &shape); err != nil {
			return nil, err
		}
		expression.WriteString("/" + segment.String())
		compiled := globPart{text: part, shape: shape.String()}
		if shape.String() != part {
			compiled.pattern = regexp.MustCompile("^" + segment.String() + "$")
		}
		glob.parts = append(glob.parts, compiled)
	}
	expression.WriteString("$")
	pattern, err := regexp.Compile(expression.String())
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", errGlob, text, err)
	}
	glob.pattern = pattern
	return glob, nil
}

func (g *instanceGlob) segment(part string, expression, shape *strings.Builder) error {
	previousPlaceholder := false
	for part != "" {
		open := strings.IndexByte(part, '{')
		if open < 0 {
			if err := checkLiteral(part); err != nil {
				return err
			}
			expression.WriteString(regexp.QuoteMeta(part))
			shape.WriteString(part)
			return nil
		}
		if open == 0 && previousPlaceholder {
			return fmt.Errorf("%w: two placeholders touch in %q; put literal text between them", errGlob, g.text)
		}
		if err := checkLiteral(part[:open]); err != nil {
			return err
		}
		expression.WriteString(regexp.QuoteMeta(part[:open]))
		shape.WriteString(part[:open])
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
		shape.WriteString("{" + kind + "}")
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
// native core probes; home directories and the rest hold credentials.
func deniedRoots() []string {
	return []string{
		"/proc", "/sys", "/dev",
		"/etc/pve/priv", "/etc/ssh", "/etc/shadow", "/etc/gshadow", "/etc/sudoers",
		"/root", "/home", "/users", "/var/root", "/run/credentials", "/run/user", "/run/containers",
		"/etc/containers/auth.json", "/var/lib/kubelet/config.json",
	}
}

// aliasedRoots adds the other spellings of every refused root: /var/run is
// /run, and macOS keeps /etc and /var below /private.
func aliasedRoots() []string {
	roots := deniedRoots()
	aliases := slices.Clone(roots)
	for _, root := range roots {
		aliases = append(aliases, "/private"+root)
		if strings.HasPrefix(root, "/run/") {
			aliases = append(aliases, "/var"+root, "/private/var"+root)
		}
	}
	return aliases
}

// canonicalText folds a path to the spelling deniedRoots uses: lower case,
// because macOS file systems ignore case, without /private, and with /var/run
// as /run.
func canonicalText(path string) string {
	text := strings.ToLower(path)
	if text == "/private" || strings.HasPrefix(text, "/private/") {
		text = strings.TrimPrefix(text, "/private")
	}
	if text == "/var/run" || strings.HasPrefix(text, "/var/run/") {
		text = strings.TrimPrefix(text, "/var")
	}
	return text
}

// DeniedPath reports why the engine refuses a concrete path, or "".
func DeniedPath(path string) string { return deniedPath(path) }

// deniedPath reports why a concrete or literal path is refused, or "". Hidden
// directories are refused because they commonly hold credentials (.ssh,
// .docker, .config), and "." and ".." because a path must name its target
// directly. Hidden files in a plain directory, such as /etc/pve/.vmlist, are
// allowed.
func deniedPath(path string) string {
	canonical := canonicalText(path)
	for _, root := range deniedRoots() {
		if canonical == root || strings.HasPrefix(canonical, root+"/") {
			return "it is below " + root
		}
	}
	parts := strings.Split(path, "/")
	for index, part := range parts {
		lower := strings.ToLower(part)
		if part == "." || part == ".." || (strings.HasPrefix(part, ".") && index < len(parts)-1) {
			return "segment " + strconv.Quote(part) + " is a hidden or relative directory"
		}
		if strings.Contains(lower, ".key") || lower == "keyring" || strings.HasSuffix(lower, "keyring") ||
			lower == "auth.json" {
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
	for _, root := range aliasedRoots() {
		if strings.HasPrefix(root, strings.ToLower(prefix)) {
			return "its placeholders can reach " + root + "; start the glob with a more specific directory"
		}
	}
	parts := strings.Split(glob.text, "/")
	for index, part := range parts {
		if part == "." || part == ".." || (strings.HasPrefix(part, ".") && index < len(parts)-1) {
			return "segment " + strconv.Quote(part) + " is a hidden or relative directory"
		}
		literal := placeholderText.ReplaceAllString(part, "")
		// Only key names matter here: the part itself was checked above.
		if reason := deniedPath("/" + literal); strings.HasSuffix(reason, "names a key or keyring") {
			return reason
		}
	}
	return ""
}
