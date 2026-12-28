// Package sshfile checks that local SSH files cannot be changed by other
// users and describes how to correct one that can.
package sshfile

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PermissionError reports a local SSH file or directory that another user
// could change or read, so it cannot be trusted. Problem says what is wrong
// with Path, and Fix is a command that corrects it. Mode is the observed
// POSIX mode; it is zero where the platform has no POSIX mode.
type PermissionError struct {
	Path    string
	Problem string
	Fix     string
	Mode    fs.FileMode
}

func (e *PermissionError) Error() string {
	mode := ""
	if e.Mode != 0 {
		mode = fmt.Sprintf(" (mode %04o)", e.Mode.Perm())
	}
	path, fix := e.Path, e.Fix
	if needsEscape(path) {
		// A path with control or format characters prints escaped, here and
		// in the advice that names it, so it cannot drive the terminal.
		path, fix = strconv.Quote(path), strconv.Quote(fix)
	}
	return fmt.Sprintf("ssh: %s%s %s; fix with: %s", path, mode, e.Problem, fix)
}

// QuotePath quotes path for a message. Where the backslash is the path
// separator, as on Windows, a valid path of printable characters is quoted as
// written, so the user can copy it; Windows names cannot contain a double
// quote. Any other path is quoted with Go escapes.
func QuotePath(path string) string {
	if filepath.Separator == '\\' && !needsEscape(path) && !strings.ContainsRune(path, '"') {
		return `"` + path + `"`
	}
	return strconv.Quote(path)
}

func needsEscape(path string) bool {
	return !utf8.ValidString(path) || strings.ContainsFunc(path, func(r rune) bool { return !unicode.IsPrint(r) })
}

// ShellPath quotes path for a POSIX shell command shown to the user.
func ShellPath(path string) string {
	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
