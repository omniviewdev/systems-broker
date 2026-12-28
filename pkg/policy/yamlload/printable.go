package yamlload

import (
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Printable escapes every character of text a terminal could interpret:
// control and format characters, invalid UTF-8, and the backslash that
// starts an escape. Problems quote file and policy text, so they print
// through it.
func Printable(text string) string {
	var builder strings.Builder
	for index, r := range text {
		switch {
		case r == utf8.RuneError && !strings.HasPrefix(text[index:], string(utf8.RuneError)):
			builder.WriteString(`\x` + strconv.FormatUint(uint64(text[index]), 16))
		case r == '\\':
			builder.WriteString(`\\`)
		case unicode.IsPrint(r):
			builder.WriteRune(r)
		default:
			quoted := strconv.QuoteRune(r)
			builder.WriteString(quoted[1 : len(quoted)-1])
		}
	}
	return builder.String()
}

// PrintablePath is [Printable] for a file name. Where the backslash is the
// path separator, as on Windows, a valid path of printable characters prints
// as written, so the user can copy it; any other path prints through
// [Printable], in which every backslash is doubled.
func PrintablePath(path string) string {
	if filepath.Separator == '\\' && utf8.ValidString(path) &&
		!strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return path
	}
	return Printable(path)
}
