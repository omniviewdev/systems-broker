package policy

import (
	"fmt"
	"strconv"
	"strings"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
)

// Diagnostic is one problem in a policy document. Pointer is an RFC 6901 JSON
// Pointer into the document; Message states the problem and its correction.
type Diagnostic struct {
	Pointer string
	Code    pb.DiagnosticCode
	Message string
}

// Proto converts the diagnostic to its wire form.
func (d *Diagnostic) Proto() *pb.PolicyDiagnostic {
	return &pb.PolicyDiagnostic{Pointer: d.Pointer, Code: d.Code, Message: d.Message}
}

// String formats the diagnostic without a source position.
func (d *Diagnostic) String() string {
	if d.Pointer == "" {
		return d.Message
	}
	return d.Pointer + ": " + d.Message
}

// Diagnostics is an ordered list of problems.
type Diagnostics []Diagnostic

// Error returns nil when the list is empty, else an error listing every problem.
func (d Diagnostics) Error() error {
	if len(d) == 0 {
		return nil
	}
	return &DiagnosticsError{Diagnostics: d}
}

// DiagnosticsError carries every problem of one document.
type DiagnosticsError struct {
	Diagnostics Diagnostics
}

func (e *DiagnosticsError) Error() string {
	lines := make([]string, 0, len(e.Diagnostics))
	for index := range e.Diagnostics {
		lines = append(lines, e.Diagnostics[index].String())
	}
	return strings.Join(lines, "\n")
}

// Pointer builds RFC 6901 JSON Pointers.
type Pointer string

// Key appends an object key.
func (p Pointer) Key(key string) Pointer {
	key = strings.ReplaceAll(key, "~", "~0")
	key = strings.ReplaceAll(key, "/", "~1")
	return p + "/" + Pointer(key)
}

// Index appends an array index.
func (p Pointer) Index(index int) Pointer {
	return p + "/" + Pointer(strconv.Itoa(index))
}

type reporter struct {
	diagnostics Diagnostics
}

func (r *reporter) addf(pointer Pointer, code pb.DiagnosticCode, format string, args ...any) {
	r.diagnostics = append(r.diagnostics, Diagnostic{
		Pointer: string(pointer),
		Code:    code,
		Message: fmt.Sprintf(format, args...),
	})
}

func (r *reporter) count() int {
	return len(r.diagnostics)
}
