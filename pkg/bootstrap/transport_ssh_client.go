package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshsession"
)

var (
	errSSHSessionClosed = fmt.Errorf("bootstrap: SSH exec session closed: %w", net.ErrClosed)
	// ErrOutcomeUnknown is wrapped by a start, or a ConnectExec stage, that
	// ended after its command request may have reached the server.
	ErrOutcomeUnknown = sshsession.ErrOutcomeUnknown
	// ErrConnectionLost is wrapped by an exec session of [NewSSHTransport]
	// whose SSH connection ended before the remote command reported its exit.
	ErrConnectionLost = sshsession.ErrConnectionLost
)

// NewSSHTransport returns an exec transport over an authenticated SSH client
// that the caller keeps owning, for [ExecOptions.Open]. The transport opens one
// SSH session per exec and never closes client or its network connection:
// Close, a canceled context, a failed or timed-out bootstrap, and
// [Connection.Close] end only those sessions, so shells and other channels on
// client keep working. Start, stream I/O, and Wait return promptly after Close
// even when the server never answers; such a server can keep its channel until
// it answers or the caller closes client. Bootstrap never forwards an agent.
// Open must return a new transport for every ConnectExec call, for example:
//
//	Open: func(context.Context) (bootstrap.ExecTransport, error) {
//		return bootstrap.NewSSHTransport(client), nil
//	}
func NewSSHTransport(client *ssh.Client) ExecTransport {
	return &clientTransport{client: client, sessions: make(map[*clientSession]struct{}), closed: make(chan struct{})}
}

type clientTransport struct {
	client    *ssh.Client
	sessions  map[*clientSession]struct{}
	closed    chan struct{}
	mu        sync.Mutex
	closeOnce sync.Once
}

// Start does not send the exec request once it observed that ctx ended or
// Close ran. When it had already decided to send it, or a later failure
// leaves the result open, the error wraps [ErrOutcomeUnknown]: the command
// may have started.
// Ping returns when the server answered a keepalive request.
func (t *clientTransport) Ping(ctx context.Context) error { return pingClient(ctx, t.client, t.closed) }

func (t *clientTransport) Start(ctx context.Context, argv []string, stderr io.Writer) (ExecSession, error) {
	if t.client == nil {
		return nil, fmt.Errorf("bootstrap: SSH client is required: %w", os.ErrInvalid)
	}
	command, err := sshExecCommand(argv)
	if err != nil {
		return nil, err
	}
	var channelIn io.WriteCloser
	var channelOut io.Reader
	session, err := sshsession.Start(ctx, t.closed, t.client, sshsession.Steps{
		Prepare: func(session *ssh.Session) error {
			session.Stderr = stderr
			var pipeErr error
			if channelIn, pipeErr = session.StdinPipe(); pipeErr != nil {
				return pipeErr
			}
			channelOut, pipeErr = session.StdoutPipe()
			return pipeErr
		},
		Run: func(session *ssh.Session) error { return session.Start(command) },
	})
	if errors.Is(err, sshsession.ErrStopped) {
		return nil, errors.Join(errSSHSessionClosed, err)
	}
	if err != nil {
		return nil, err
	}
	return t.adopt(session, channelIn, channelOut)
}

// adopt tracks a started session. When Close won the race, the command has
// already started, so the error says its outcome is unknown.
func (t *clientTransport) adopt(
	session *ssh.Session,
	channelIn io.WriteCloser,
	channelOut io.Reader,
) (ExecSession, error) {
	opened := newClientSession(t, session, channelIn, channelOut)
	if !t.track(opened) {
		_ = opened.Close()
		return nil, errors.Join(ErrOutcomeUnknown, errSSHSessionClosed)
	}
	return opened, nil
}

func (t *clientTransport) track(session *clientSession) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	select {
	case <-t.closed:
		return false
	default:
	}
	t.sessions[session] = struct{}{}
	return true
}

func (t *clientTransport) untrack(session *clientSession) {
	t.mu.Lock()
	delete(t.sessions, session)
	t.mu.Unlock()
}

// Close ends every session this transport opened. It never closes the client.
func (t *clientTransport) Close() error {
	t.closeOnce.Do(func() {
		t.mu.Lock()
		close(t.closed)
		sessions := make([]*clientSession, 0, len(t.sessions))
		for session := range t.sessions {
			sessions = append(sessions, session)
		}
		t.mu.Unlock()
		for _, session := range sessions {
			_ = session.Close()
		}
	})
	return nil
}

// clientSession relays stdio through pipes so Close can interrupt local reads
// and writes without closing the shared SSH connection. A relay blocked on the
// channel itself ends when the server closes the channel or the client closes.
type clientSession struct {
	transport *clientTransport
	session   *ssh.Session
	stdin     *io.PipeWriter
	stdinRead *io.PipeReader
	stdout    *io.PipeReader
	done      chan struct{}
	waitErr   error
	once      sync.Once
	closeOnce sync.Once
}

func newClientSession(
	transport *clientTransport,
	session *ssh.Session,
	channelIn io.WriteCloser,
	channelOut io.Reader,
) *clientSession {
	stdinRead, stdin := io.Pipe()
	stdout, stdoutWrite := io.Pipe()
	s := &clientSession{
		transport: transport, session: session, stdin: stdin, stdinRead: stdinRead, stdout: stdout,
		done: make(chan struct{}),
	}
	go func() {
		if _, err := io.Copy(channelIn, stdinRead); err != nil {
			_ = stdinRead.CloseWithError(err)
			return
		}
		_ = channelIn.Close()
	}()
	go func() {
		_, err := io.Copy(stdoutWrite, channelOut)
		_ = stdoutWrite.CloseWithError(err)
	}()
	go func() { s.finish(sshsession.Classify(transport.client, session.Wait())) }()
	return s
}

// finish records the first outcome; later ones never change Wait's result.
func (s *clientSession) finish(err error) {
	s.once.Do(func() {
		s.waitErr = err
		close(s.done)
	})
}

func (s *clientSession) Stdin() io.WriteCloser { return s.stdin }
func (s *clientSession) Stdout() io.Reader     { return s.stdout }

// Wait reports the remote exit, a lost connection wrapping
// [ErrConnectionLost], or a closed-session error when Close ran first.
func (s *clientSession) Wait() error {
	<-s.done
	return s.waitErr
}

// Terminate asks the server to signal this exec only. A stalled connection
// cannot hold it past ctx.
func (s *clientSession) Terminate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sent := make(chan error, 1)
	go func() { sent <- s.session.Signal(ssh.SIGTERM) }()
	select {
	case err := <-sent:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close never waits for the server: it unblocks local I/O at once and sends
// the channel close in the background.
func (s *clientSession) Close() error {
	s.closeOnce.Do(func() {
		s.finish(errSSHSessionClosed)
		_ = s.stdinRead.CloseWithError(errSSHSessionClosed)
		_ = s.stdout.CloseWithError(errSSHSessionClosed)
		go func() { _ = s.session.Close() }()
		s.transport.untrack(s)
	})
	return nil
}
