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

type fixture struct {
	children []*exec.Cmd
	sockets  []net.Conn
	listener *net.TCPListener
	port     int
}

func (f *fixture) start(ctx context.Context, c config) error {
	f.children = make([]*exec.Cmd, 0, c.Processes)
	f.sockets = make([]net.Conn, 0, 2*c.SocketPairs)
	// Sleep also expires after a hard kill of the controller. Docker removal is
	// the outer containment boundary; ordinary shutdown kills and reaps below.
	seconds := strconv.Itoa(int(c.Timeout/time.Second) + 5)
	for range c.Processes {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := exec.Command("/bin/sleep", seconds)
		// No pipes or CommandContext watcher: 1000 children must not create
		// 1000 Go runtimes, waiter goroutines, or pipe-copy goroutines.
		if err := child.Start(); err != nil {
			return err
		}
		f.children = append(f.children, child)
	}
	if c.SocketPairs == 0 {
		return nil
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return err
	}
	f.listener = listener
	f.port = listener.Addr().(*net.TCPAddr).Port
	dialer := &net.Dialer{Timeout: time.Second}
	for range c.SocketPairs {
		connection, err := dialer.DialContext(ctx, "tcp4", listener.Addr().String())
		if err != nil {
			return err
		}
		f.sockets = append(f.sockets, connection)
		if err = listener.SetDeadline(time.Now().Add(time.Second)); err != nil {
			return err
		}
		peer, err := listener.AcceptTCP()
		if err != nil {
			return err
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
	return map[string]any{"children_reaped": reaped, "socket_descriptors_closed": closed, "error": errorText(cleanupErr)}, cleanupErr
}
