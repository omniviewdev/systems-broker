package bootstrap

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	// exitGrace is how long the session may take to end by itself after the
	// supervisor said that the broker ended: a server that waits for the
	// client's end of input before it closes the channel would never end it.
	exitGrace = time.Second
	// stderrTailLines and stderrTailBytes bound the last words of a broker.
	stderrTailLines = 3
	stderrTailBytes = 240
	// firstSignalStatus is the first exit status that a shell reports for a
	// process that a signal killed.
	firstSignalStatus = 129
	signalStatusBase  = 128
	maxExitDigits     = 3
)

// exitScanner is the sink of the node's stderr. After the broker ends, the
// supervisor writes "SB1 EXIT <token> <status>" to stderr, which reaches the
// client even when the channel stays open; the scanner takes that line out of
// the retained stderr and says so.
type exitScanner struct {
	out *boundedBuffer
	// exitMarker and startMarker are the node's two words: "SB1 EXIT <token> "
	// when the broker ended, and "SB1 BROKER <token>\n" just before it started.
	exitMarker  []byte
	startMarker []byte
	seen        chan struct{}

	mu      sync.Mutex
	pending []byte
	status  int
	got     bool
	// started is set by the start marker; what stderr says after it is the
	// broker's own, and is kept apart in broker.
	started bool
	broker  *boundedBuffer
}

// brokerWordsLimit bounds the broker's own stderr that is kept.
const brokerWordsLimit = 4096

func newExitScanner(out *boundedBuffer, token string) *exitScanner {
	return &exitScanner{
		out: out, exitMarker: []byte("SB1 EXIT " + token + " "), startMarker: []byte("SB1 BROKER " + token + "\n"),
		seen: make(chan struct{}), broker: newBoundedBuffer(brokerWordsLimit),
	}
}

// emit keeps text of stderr: all of it in out, and what follows the start
// marker also in broker.
func (s *exitScanner) emit(text []byte) {
	_, _ = s.out.Write(text)
	if s.started {
		_, _ = s.broker.Write(text)
	}
}

func (s *exitScanner) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = append(s.pending, p...)
	for {
		at, marker := bytes.Index(s.pending, s.exitMarker), s.exitMarker
		if start := bytes.Index(s.pending, s.startMarker); start >= 0 && (at < 0 || start < at) {
			at, marker = start, s.startMarker
		}
		if at < 0 {
			break
		}
		s.emit(s.pending[:at])
		s.pending = s.pending[at:]
		if &marker[0] == &s.startMarker[0] {
			if len(s.pending) < len(marker) {
				return len(p), nil
			}
			s.started = true
			s.pending = s.pending[len(marker):]
			continue
		}
		end := bytes.IndexByte(s.pending, '\n')
		if end < 0 {
			return len(p), nil // the rest of the line is on its way
		}
		s.note(string(s.pending[len(marker):end]))
		s.pending = s.pending[end+1:]
	}
	// Hold back only a tail that could be the start of a marker.
	hold := 0
	for _, marker := range [][]byte{s.exitMarker, s.startMarker} {
		for k := min(len(marker)-1, len(s.pending)); k > hold; k-- {
			if bytes.HasPrefix(marker, s.pending[len(s.pending)-k:]) {
				hold = k
				break
			}
		}
	}
	s.emit(s.pending[:len(s.pending)-hold])
	s.pending = append(s.pending[:0], s.pending[len(s.pending)-hold:]...)
	return len(p), nil
}

// note reads the status of the sentinel line.
func (s *exitScanner) note(text string) {
	if s.got || len(text) == 0 || len(text) > maxExitDigits {
		return
	}
	status, err := strconv.Atoi(text)
	if err != nil || status < 0 {
		return
	}
	s.status, s.got = status, true
	close(s.seen)
}

// flush gives out what was held back.
func (s *exitScanner) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emit(s.pending)
	s.pending = nil
}

// brokerWords is what the broker itself wrote to stderr, after the node said
// that it started it: no profile or banner text of the node's.
func (s *exitScanner) brokerWords() string {
	text, _ := s.broker.snapshot()
	return text
}

func (s *exitScanner) result() (int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.got
}

// ExitFailure waits up to wait for the broker process to end and says how it
// ended, with its last words from stderr. It returns nil when the broker is
// still running after wait. It sees the end from the node's own word on
// stderr as well as from the end of the session, so a server that keeps the
// channel open after the process ended does not hide it.
func (c *Connection) ExitFailure(wait time.Duration) *Failure {
	if c.exit == nil {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-c.done:
		c.exit.flush()
	case <-c.exit.seen:
	case <-timer.C:
		return nil
	}
	status, ok := c.exit.result()
	if !ok {
		status = 0
		if c.exitErr != nil {
			status = -1
			if exit, typed := errors.AsType[exitStatuser](c.exitErr); typed {
				status = exit.ExitStatus()
			}
		}
	}
	return &Failure{Kind: FailBrokerExited, ExitStatus: status, StderrTail: stderrTail(c.exit.brokerWords())}
}

// exitStatuser is an error that carries the exit status of a remote process,
// as the SSH library's exit error does.
type exitStatuser interface {
	error
	ExitStatus() int
}

func brokerExitWords(f *Failure) string {
	text := "the broker ended before it answered"
	switch {
	case f.ExitStatus < 0:
		text += ", and the node gave no exit status"
	case f.ExitStatus >= firstSignalStatus:
		text += fmt.Sprintf(
			" with exit status %d (a kill by signal %d gives it)",
			f.ExitStatus,
			f.ExitStatus-signalStatusBase,
		)
	default:
		text += fmt.Sprintf(" with exit status %d", f.ExitStatus)
	}
	// The broker's last words are in StderrTail for a log, not in this text: it
	// reaches the user and tool results.
	return text + "; its last words are in the log"
}

var escapeSequences = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b[@-_]")

// stderrTail is the last words of text: no escape sequences or control
// characters, at most a few lines and a few bytes, from the end.
func stderrTail(text string) string {
	text = escapeSequences.ReplaceAllString(text, "")
	var lines []string
	for line := range strings.Lines(text) {
		line = strings.Map(func(r rune) rune {
			if r == '\t' {
				return ' '
			}
			if r < ' ' || r == 0x7f || r == utf8.RuneError {
				return -1
			}
			return r
		}, line)
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	lines = lines[max(len(lines)-stderrTailLines, 0):]
	joined := strings.Join(lines, " | ")
	if len(joined) > stderrTailBytes {
		joined = joined[len(joined)-stderrTailBytes:]
		for len(joined) > 0 && !utf8.RuneStart(joined[0]) {
			joined = joined[1:]
		}
		joined = "…" + joined
	}
	return joined
}
