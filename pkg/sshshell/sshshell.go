// Package sshshell runs one interactive terminal session on an SSH client
// that the caller owns: the account's login shell or a fixed argument vector.
//
// This is a client-side SSH feature, separate from the broker. The broker
// protocol has no shell, terminal, or arbitrary command API, and this package
// adds none: it talks only to the remote SSH server, with the authority of the
// SSH account, over a session channel of the caller's client. It never closes
// that client, so a broker bootstrap and other sessions can share it.
package sshshell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshsession"
)

const (
	defaultTerm     = "xterm-256color"
	maxTermBytes    = 64
	maxCommandBytes = 32 << 10
	terminalSpeed   = 14400
	maxBMPRune      = 0xFFFF
)

var (
	// ErrConnectionLost reports that the SSH connection ended before the
	// session reported its exit. It is the same value as
	// [sshroute.ErrConnectionLost], which also wraps a keepalive failure.
	ErrConnectionLost = sshsession.ErrConnectionLost
	// ErrOutcomeUnknown reports a start that ended after its command request
	// may have reached the server. The command may have run; do not assume
	// it did not, and do not retry a command that must not run twice.
	ErrOutcomeUnknown = sshsession.ErrOutcomeUnknown
	// ErrNoExitStatus reports a server that closed the session on a live
	// connection without an exit status or signal.
	ErrNoExitStatus = errors.New("sshshell: server closed the session without an exit status")
	// ErrClosed reports a session ended by Close before the remote exit arrived.
	ErrClosed = errors.New("sshshell: session closed")
)

// Options describes one terminal session. Stdin and Output are required.
type Options struct {
	// Stdin is read until EOF, an error, or the end of the session. A Read
	// that blocks keeps its goroutine until it returns; close Stdin to release it.
	Stdin io.Reader
	// Output receives the terminal output. Writes are serialized. A failed
	// write ends the session, and Wait reports that error.
	Output io.Writer
	// Term is the TERM value; empty selects xterm-256color.
	Term string
	// Command is nil for the account's login shell. Otherwise it is a fixed
	// argument vector that the server's login shell runs. Each argument is
	// quoted so that sh, bash, dash, ksh, zsh, and fish pass it unchanged, and
	// csh and tcsh do not expand history ("!"). Shells outside these families
	// are unsupported, and Start refuses a command for a server that identifies
	// as Windows, whose cmd.exe and PowerShell parse command lines differently.
	// Arguments must not contain NUL, CR, LF, or characters outside the Basic
	// Multilingual Plane, which tcsh truncates.
	Command []string
	// Rows and Columns are the initial terminal size; both must be nonzero.
	Rows    uint16
	Columns uint16
}

// Exit is how the remote command ended. Signal names the signal, without
// "SIG", when one ended it; otherwise Status is its exit status.
type Exit struct {
	Signal string
	Status int
}

// Signaled reports whether a signal ended the command, so Status is not valid.
func (e Exit) Signaled() bool { return e.Signal != "" }

// Session is one running terminal session.
type Session struct {
	client    *ssh.Client
	session   *ssh.Session
	done      chan struct{}
	stop      func() bool
	err       error
	exit      Exit
	once      sync.Once
	closeOnce sync.Once
}

// Start opens a session channel on client, requests a terminal, and starts
// the login shell or Command. ctx bounds the start and the session: canceling
// it closes the session, never client. Start returns at once on cancellation,
// even when the server has not answered. Once it observed the cancellation,
// it does not send the command request. When it had already decided to send
// it, the request may reach the server even after Start returned, for example
// when the write waits for a key exchange; the error then wraps both
// [ErrOutcomeUnknown] and the context error. A connection lost after the
// request also reports [ErrOutcomeUnknown]; an explicit refusal by the server
// does not.
// Detecting a dead connection is the connection owner's job, for example
// through [sshroute.Conn]'s keepalive.
func Start(ctx context.Context, client *ssh.Client, options *Options) (*Session, error) {
	command, err := validate(client, options)
	if err != nil {
		return nil, err
	}
	s := &Session{client: client, done: make(chan struct{})}
	var stdin io.WriteCloser
	_, err = sshsession.Start(ctx, nil, client, sshsession.Steps{
		Prepare: func(session *ssh.Session) error {
			// Set once, before Run starts the output copies: a failed Output
			// write can close the session before Start returns.
			s.session = session
			pipe, pipeErr := session.StdinPipe()
			if pipeErr != nil {
				return pipeErr
			}
			stdin = pipe
			output := &sessionOutput{writer: options.Output, session: s}
			session.Stdout, session.Stderr = output, output
			return requestTerminal(session, options)
		},
		Run: func(session *ssh.Session) error {
			if command == "" {
				return session.Shell()
			}
			return session.Start(command)
		},
	})
	if err != nil {
		return nil, err
	}
	go copyInput(stdin, options.Stdin)
	s.stop = context.AfterFunc(ctx, func() { s.closeWith(ctx.Err()) })
	go s.wait()
	return s, nil
}

func validate(client *ssh.Client, options *Options) (string, error) {
	if client == nil || options == nil || options.Stdin == nil || options.Output == nil {
		return "", fmt.Errorf("sshshell: client, options, Stdin, and Output are required: %w", os.ErrInvalid)
	}
	if options.Rows == 0 || options.Columns == 0 {
		return "", fmt.Errorf("sshshell: terminal rows and columns must be nonzero: %w", os.ErrInvalid)
	}
	if len(options.Term) > maxTermBytes || strings.ContainsFunc(options.Term, func(c rune) bool {
		return c <= ' ' || c > '~'
	}) {
		return "", fmt.Errorf("sshshell: unsupported TERM value: %w", os.ErrInvalid)
	}
	command, err := quoteCommand(options.Command)
	if err != nil {
		return "", err
	}
	if command != "" && strings.Contains(strings.ToLower(string(client.ServerVersion())), "windows") {
		return "", fmt.Errorf("sshshell: command lines for a Windows SSH server are not quoted safely: %w",
			errors.ErrUnsupported)
	}
	return command, nil
}

// quoteCommand returns the command line that Start sends for argv. Ordinary
// bytes go inside single quotes. Single quote, backslash, and exclamation mark
// are each written outside quotes with a backslash: fish treats a backslash
// inside single quotes as an escape, and csh expands "!" even there.
// A nil argv returns "", which selects the login shell.
func quoteCommand(argv []string) (string, error) {
	if argv == nil {
		return "", nil
	}
	if len(argv) == 0 || argv[0] == "" {
		return "", fmt.Errorf("sshshell: command needs a program name: %w", os.ErrInvalid)
	}
	var line strings.Builder
	for index, argument := range argv {
		if index != 0 {
			line.WriteByte(' ')
		}
		if err := quoteArgument(&line, argument); err != nil {
			return "", err
		}
		if line.Len() > maxCommandBytes {
			return "", fmt.Errorf("sshshell: command exceeds %d bytes: %w", maxCommandBytes, os.ErrInvalid)
		}
	}
	return line.String(), nil
}

func quoteArgument(line *strings.Builder, argument string) error {
	if argument == "" {
		line.WriteString("''")
		return nil
	}
	quoted := false
	for index := 0; index < len(argument); {
		// Invalid UTF-8 decodes as one byte and is copied unchanged.
		char, size := utf8.DecodeRuneInString(argument[index:])
		switch {
		case char == 0 || char == '\r' || char == '\n':
			return fmt.Errorf("sshshell: command arguments must not contain NUL, CR, or LF: %w", os.ErrInvalid)
		case char > maxBMPRune:
			return fmt.Errorf("sshshell: command arguments must not contain characters above U+FFFF: %w",
				os.ErrInvalid)
		case char == '\'' || char == '\\' || char == '!':
			if quoted {
				line.WriteByte('\'')
				quoted = false
			}
			line.WriteByte('\\')
			line.WriteRune(char)
		default:
			if !quoted {
				line.WriteByte('\'')
				quoted = true
			}
			line.WriteString(argument[index : index+size])
		}
		index += size
	}
	if quoted {
		line.WriteByte('\'')
	}
	return nil
}

func requestTerminal(session *ssh.Session, options *Options) error {
	term := options.Term
	if term == "" {
		term = defaultTerm
	}
	modes := ssh.TerminalModes{ssh.ECHO: 1, ssh.TTY_OP_ISPEED: terminalSpeed, ssh.TTY_OP_OSPEED: terminalSpeed}
	return session.RequestPty(term, int(options.Rows), int(options.Columns), modes)
}

// copyInput forwards input until EOF, then sends EOF. A write error means the
// session ended, which Wait reports; it is not an input error.
func copyInput(stdin io.WriteCloser, input io.Reader) {
	if _, err := io.Copy(stdin, input); err == nil {
		_ = stdin.Close()
	}
}

// Resize reports a new terminal size to the server.
func (s *Session) Resize(rows, columns uint16) error {
	if rows == 0 || columns == 0 {
		return fmt.Errorf("sshshell: terminal rows and columns must be nonzero: %w", os.ErrInvalid)
	}
	return s.session.WindowChange(int(rows), int(columns))
}

// Wait returns how the command ended. Its error is [ErrConnectionLost],
// [ErrNoExitStatus], [ErrClosed], the context error after cancellation, or
// an Output write error. The first outcome is final: Wait returns the same
// result every time, also concurrently.
func (s *Session) Wait() (Exit, error) {
	<-s.done
	return s.exit, s.err
}

// Close ends the session without waiting for the server. It never closes the client.
func (s *Session) Close() error {
	s.closeWith(ErrClosed)
	return nil
}

func (s *Session) finish(exit Exit, err error) {
	s.once.Do(func() {
		s.exit, s.err = exit, err
		close(s.done)
	})
}

func (s *Session) closeWith(cause error) {
	s.finish(Exit{}, cause)
	s.closeOnce.Do(func() { go func() { _ = s.session.Close() }() })
}

func (s *Session) wait() {
	defer s.stop()
	err := s.session.Wait()
	if err == nil {
		s.finish(Exit{}, nil)
		return
	}
	if exit, ok := errors.AsType[*ssh.ExitError](err); ok {
		if exit.Signal() != "" {
			s.finish(Exit{Signal: exit.Signal()}, nil)
		} else {
			s.finish(Exit{Status: exit.ExitStatus()}, nil)
		}
		return
	}
	err = sshsession.Classify(s.client, err)
	if _, missing := errors.AsType[*ssh.ExitMissingError](err); missing && !errors.Is(err, ErrConnectionLost) {
		err = ErrNoExitStatus
	}
	s.finish(Exit{}, err)
	s.closeWith(err)
}

// sessionOutput serializes output and ends the session on the first failed write.
type sessionOutput struct {
	writer  io.Writer
	session *Session
	mu      sync.Mutex
}

func (w *sessionOutput) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.writer.Write(data)
	if err != nil {
		w.session.closeWith(err)
	}
	return n, err
}
