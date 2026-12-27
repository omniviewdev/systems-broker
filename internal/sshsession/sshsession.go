// Package sshsession starts SSH session channels on a client that the caller
// shares with other users, and classifies how they ended. A start decides
// under a lock whether to send its command request; after a cancellation is
// observed, it does not. Once decided, the request may still reach the server
// later, so every failure after that point except an explicit refusal reports
// [ErrOutcomeUnknown].
package sshsession

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// lostGrace bounds the wait between a dropped channel and the client
// recording the end of its connection; both happen in one library step.
const lostGrace = time.Second

var (
	// ErrConnectionLost reports that the SSH connection ended, or its owner
	// closed it after it stopped answering, before a session reported its exit.
	ErrConnectionLost = errors.New("ssh: connection lost before the session reported its exit")
	// ErrOutcomeUnknown reports a start that ended after its command request
	// may have reached the server. The command may have run, partly or fully.
	ErrOutcomeUnknown = errors.New("ssh: start ended after the command request was sent; the outcome is unknown")
	// ErrStopped reports a start abandoned because its owner closed.
	ErrStopped = errors.New("ssh: session start stopped by close")
)

// Steps prepare a session and then send its command. Prepare may send setup
// requests, such as a terminal request, but never the command. Run sends the
// command request, for example [ssh.Session.Start] or [ssh.Session.Shell].
type Steps struct {
	Prepare func(*ssh.Session) error
	Run     func(*ssh.Session) error
}

type gate struct {
	mu        sync.Mutex
	stopped   bool
	committed bool
}

// proceed reports whether a request may be sent; commit also records that
// the command request is being sent.
func (g *gate) proceed(commit bool) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return false
	}
	g.committed = g.committed || commit
	return true
}

func (g *gate) stop() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stopped = true
	return g.committed
}

type opened struct {
	session *ssh.Session
	err     error
}

// Start opens a session channel and runs steps. It returns as soon as ctx
// ends or stop is closed, without waiting for the server; a channel that
// opens later is closed without further requests. When the command request
// was possibly sent, the error wraps both [ErrOutcomeUnknown] and the cause.
func Start(ctx context.Context, stop <-chan struct{}, client *ssh.Client, steps Steps) (*ssh.Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g := &gate{}
	result := make(chan opened, 1)
	go func() {
		session, err := run(client, g, steps)
		result <- opened{session: session, err: err}
	}()
	var cause error
	select {
	case done := <-result:
		return done.session, done.err
	case <-ctx.Done():
		cause = ctx.Err()
	case <-stop:
		cause = ErrStopped
	}
	committed := g.stop()
	go func() {
		if late := <-result; late.err == nil {
			_ = late.session.Close()
		}
	}()
	if committed {
		return nil, errors.Join(ErrOutcomeUnknown, cause)
	}
	return nil, cause
}

func run(client *ssh.Client, g *gate, steps Steps) (*ssh.Session, error) {
	session, err := client.NewSession()
	if err != nil {
		return nil, err
	}
	fail := func(cause error) (*ssh.Session, error) { return nil, errors.Join(cause, session.Close()) }
	if !g.proceed(false) {
		return fail(ErrStopped)
	}
	if steps.Prepare != nil {
		if err = steps.Prepare(session); err != nil {
			return fail(err)
		}
	}
	if !g.proceed(true) {
		return fail(ErrStopped)
	}
	if err = steps.Run(session); err != nil {
		if refused(err) {
			return fail(err)
		}
		// The request was sent: a lost connection or a late failure cannot
		// tell whether the command ran.
		return fail(errors.Join(ErrOutcomeUnknown, err))
	}
	return session, nil
}

// refused reports the errors x/crypto returns when the server answered the
// exec or shell request with failure, so the command did not start. Any
// other error after the request, including a changed message, stays unknown.
func refused(err error) bool {
	message := err.Error()
	return message == "ssh: could not start shell" ||
		strings.HasPrefix(message, "ssh: command ") && strings.HasSuffix(message, " failed")
}

// Classify maps a session's Wait error. A missing exit status on a client
// whose connection has ended becomes [ErrConnectionLost]; on a live
// connection it is returned unchanged. It never sends a request, so a slow
// server is not mistaken for a lost one.
func Classify(client *ssh.Client, err error) error {
	if _, missing := errors.AsType[*ssh.ExitMissingError](err); !missing {
		return err
	}
	ended := make(chan struct{})
	go func() {
		_ = client.Wait()
		close(ended)
	}()
	timer := time.NewTimer(lostGrace)
	defer timer.Stop()
	select {
	case <-ended:
		return errors.Join(ErrConnectionLost, err)
	case <-timer.C:
		return err
	}
}
