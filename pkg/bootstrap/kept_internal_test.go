package bootstrap

import (
	"context"
	"io"
	"regexp"
	"strings"
	"testing"
)

func TestParseKeptChecksItsFields(t *testing.T) {
	t.Parallel()
	token := strings.Repeat("a", 64)
	for line, ok := range map[string]bool{
		"stored - 1 0":           true,
		"reused - 1 2":           true,
		"reused MANYREFS 1 0":    true,
		"stored BADCOPY 1 0":     true,
		"notstored NOSPACE 0 0":  true,
		"notstored UNSAFE 0 3":   true,
		"stored - 2 0":           false, // the version field is 0 or 1
		"stored - x 0":           false,
		"stored - 1 -1":          false,
		"stored - 1 1234":        false,
		"stored NOSPACE 1 0":     false, // a reason belongs to notstored
		"notstored - 0 0":        false,
		"notstored BADCOPY 0 0":  false,
		"notstored MANYREFS 0 0": false,
		"unknown - 0 0":          false,
		"stored - 1":             false,
		"stored - 1 0 extra":     false,
	} {
		_, got := parseKept("SB1 KEPT "+token+" "+line, token)
		if got != ok {
			t.Errorf("%q accepted %v, want %v", line, got, ok)
		}
	}
	if _, got := parseKept("SB1 KEPT "+strings.Repeat("b", 64)+" stored - 1 0", token); got {
		t.Error("a line of another session was accepted")
	}
}

type recordTransport struct{ commands []string }

func (r *recordTransport) Start(_ context.Context, argv []string, _ io.Writer) (ExecSession, error) {
	r.commands = append(r.commands, strings.Join(argv, " "))
	return nil, io.EOF
}
func (r *recordTransport) Close() error { return nil }

// The token of a check or a removal has the form of the start's (64 hex
// digits), so that a marker file that a killed removal left is one that a start
// recognises as ours.
func TestKeptTokenHasTheFormOfAStartsToken(t *testing.T) {
	t.Parallel()
	r := &recordTransport{}
	_, _ = CheckKept(t.Context(), r, KeptQuery{})
	_, _ = RemoveKept(t.Context(), r, KeptScopeAll, KeptQuery{})
	if len(r.commands) != 2 {
		t.Fatalf("%d commands", len(r.commands))
	}
	for _, command := range r.commands {
		m := regexp.MustCompile(`token='([0-9a-f]+)'`).FindStringSubmatch(command)
		if m == nil || len(m[1]) != 64 {
			t.Errorf("token %v", m)
		}
	}
}
