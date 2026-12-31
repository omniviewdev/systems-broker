package bootstrap

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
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

// hangingTransport starts sessions of a node that never answers: reads block
// until the session is closed.
type hangingTransport struct{ closed chan struct{} }

type hangingSession struct {
	transport *hangingTransport
	reader    *io.PipeReader
	writer    *io.PipeWriter
	once      sync.Once
}

func (h *hangingTransport) Start(context.Context, []string, io.Writer) (ExecSession, error) {
	reader, writer := io.Pipe()
	return &hangingSession{transport: h, reader: reader, writer: writer}, nil
}
func (h *hangingTransport) Close() error { return nil }

func (s *hangingSession) Stdin() io.WriteCloser { return nopWriteCloser{} }
func (s *hangingSession) Stdout() io.Reader     { return s.reader }
func (s *hangingSession) Wait() error           { <-s.transport.closed; return nil }
func (s *hangingSession) Close() error {
	s.once.Do(func() { _ = s.writer.Close(); close(s.transport.closed) })
	return nil
}

type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

// CheckKept and RemoveKept return when their context ends, even when the node
// hangs: the session is closed.
func TestKeptCallsReturnWhenTheirContextEndsAndTheNodeHangs(t *testing.T) {
	t.Parallel()
	calls := map[string]func(context.Context, ExecTransport) error{
		"check": func(ctx context.Context, tr ExecTransport) error {
			_, err := CheckKept(ctx, tr, KeptQuery{})
			return err
		},
		"remove": func(ctx context.Context, tr ExecTransport) error {
			_, err := RemoveKept(ctx, tr, KeptScopeAll, KeptQuery{})
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			transport := &hangingTransport{closed: make(chan struct{})}
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- call(ctx, transport) }()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Errorf("error %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the call did not return after its context ended")
			}
			select {
			case <-transport.closed:
			default:
				t.Error("the session was not closed")
			}
		})
	}
}
