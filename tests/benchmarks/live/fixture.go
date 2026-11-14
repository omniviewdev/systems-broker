package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"time"
)

const fixtureDecimalBase = 10

type fixture struct {
	children []*exec.Cmd
	sockets  []net.Conn
	listener *net.TCPListener
	port     int
}

func (f *fixture) start(ctx context.Context, c *config) error {
	f.children = make([]*exec.Cmd, 0, c.Processes)
	f.sockets = make([]net.Conn, 0, socketEndpoints*c.SocketPairs)
	// Sleep also expires after a hard kill of the controller. Docker removal is
	// the outer containment boundary; ordinary shutdown kills and reaps below.
	seconds := strconv.FormatInt(int64((c.Timeout+fixtureExpiryGrace)/time.Second), fixtureDecimalBase)
	for range c.Processes {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := exec.CommandContext(ctx, "/bin/sleep", seconds)
		// The controller owns cancellation and reaping for the whole fixture.
		// A nil Cancel avoids one CommandContext watcher per native child.
		child.Cancel = nil
		if err := child.Start(); err != nil {
			return err
		}
		f.children = append(f.children, child)
	}
	if c.SocketPairs == 0 {
		return nil
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		return err
	}
	f.listener = listener
	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return errors.New("fixture listener did not return a TCP address")
	}
	f.port = address.Port
	dialer := &net.Dialer{Timeout: time.Second}
	for range c.SocketPairs {
		connection, dialErr := dialer.DialContext(ctx, "tcp4", listener.Addr().String())
		if dialErr != nil {
			return dialErr
		}
		f.sockets = append(f.sockets, connection)
		if err = listener.SetDeadline(time.Now().Add(time.Second)); err != nil {
			return err
		}
		peer, acceptErr := listener.AcceptTCP()
		if acceptErr != nil {
			return acceptErr
		}
		f.sockets = append(f.sockets, peer)
	}
	return nil
}

func (f *fixture) pids() []int {
	pids := make([]int, len(f.children))
	for i, child := range f.children {
		pids[i] = child.Process.Pid
	}
	return pids
}

func (f *fixture) socketCount() int {
	count := len(f.sockets)
	if f.listener != nil {
		count++
	}
	return count
}

func (f *fixture) close() (map[string]any, error) {
	var cleanupErr error
	closed := 0
	for _, connection := range f.sockets {
		if err := connection.Close(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		} else {
			closed++
		}
	}
	if f.listener != nil {
		if err := f.listener.Close(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		} else {
			closed++
		}
	}
	// Kill all first, then reap all. Never wait serially for live sleepers.
	for _, child := range f.children {
		if err := child.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	reaped := 0
	for _, child := range f.children {
		// A killed sleeper's ExitError is expected. ProcessState proves Wait
		// reaped the process; other wait failures must not become fake success.
		waitErr := child.Wait()
		if child.ProcessState != nil {
			reaped++
		} else {
			cleanupErr = errors.Join(cleanupErr, waitErr, errors.New("fixture child has no reaped process state"))
		}
	}
	return map[string]any{
		"children_reaped":           reaped,
		"socket_descriptors_closed": closed,
		statusError:                 errorText(cleanupErr),
	}, cleanupErr
}
