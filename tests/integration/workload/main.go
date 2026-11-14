//go:build linux

// Command workload creates real, bounded Linux process and socket workloads.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const (
	maxSocketPairs          = 512
	maxChildren             = 128
	connectionsPerPair      = 2
	maxDuration             = 5 * time.Minute
	defaultDuration         = 30 * time.Second
	processExitPollInterval = 25 * time.Millisecond

	// Linux resolves this kernel-owned link to the calling process's actual
	// executable inode, even after rename or unlink. Never trust argv[0] or PATH.
	selfExecutable = "/proc/self/exe"
)

type ready struct {
	PID      int   `json:"pid"`
	UID      int   `json:"uid"`
	Port     int   `json:"port"`
	Children []int `json:"children"`
	Sockets  int   `json:"sockets"`
}

type options struct {
	sockets  int
	children int
	churn    bool
	child    bool
	duration time.Duration
	gone     int
}

type workload struct {
	listener    net.Listener
	connections []net.Conn
	processes   []*exec.Cmd
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseOptions() (options, error) {
	var settings options
	flag.IntVar(&settings.sockets, "sockets", 0, "number of retained connected TCP socket pairs (0..512)")
	flag.IntVar(&settings.children, "children", 0, "number of retained child processes (0..128)")
	flag.BoolVar(&settings.churn, "churn", false, "continuously create and reap processes and TCP connections")
	flag.BoolVar(&settings.child, "child", false, "run one bounded child process")
	flag.DurationVar(&settings.duration, "duration", defaultDuration, "maximum workload lifetime (up to 5m)")
	flag.IntVar(&settings.gone, "assert-gone", 0, "wait for this PID to leave the native process table")
	flag.Parse()
	if settings.sockets < 0 || settings.sockets > maxSocketPairs ||
		settings.children < 0 || settings.children > maxChildren ||
		settings.duration <= 0 || settings.duration > maxDuration {
		return options{}, errors.New("workload limits exceeded")
	}
	return settings, nil
}

func run() error {
	settings, parseErr := parseOptions()
	if parseErr != nil {
		return parseErr
	}
	signalContext, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(signalContext, settings.duration)
	defer cancel()
	if settings.gone != 0 {
		return waitGone(ctx, settings.gone)
	}
	if settings.child {
		<-ctx.Done()
		return nil
	}
	return runWorkload(ctx, cancel, settings)
}

func runWorkload(ctx context.Context, cancel context.CancelFunc, settings options) error {
	// Closing the SSH command's stdin also stops the workload.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	var listenConfig net.ListenConfig
	listener, listenErr := listenConfig.Listen(ctx, "tcp4", "127.0.0.1:0")
	if listenErr != nil {
		return listenErr
	}
	native := workload{
		listener:    listener,
		connections: make([]net.Conn, 0, settings.sockets*connectionsPerPair),
		processes:   make([]*exec.Cmd, 0, settings.children),
	}
	defer native.close()
	address, isTCP := listener.Addr().(*net.TCPAddr)
	if !isTCP {
		return errors.New("TCP workload listener returned a non-TCP address")
	}
	if socketsErr := native.retainSockets(ctx, settings.sockets); socketsErr != nil {
		return socketsErr
	}
	pids, childrenErr := native.retainChildren(ctx, settings.children, settings.duration.String())
	if childrenErr != nil {
		return childrenErr
	}
	info := ready{
		PID:      os.Getpid(),
		UID:      os.Geteuid(),
		Port:     address.Port,
		Children: pids,
		Sockets:  len(native.connections) + 1,
	}
	return serveWorkload(ctx, cancel, listener, info, settings.churn)
}

func (native *workload) close() {
	for _, command := range native.processes {
		_ = command.Process.Kill()
		_ = command.Wait()
	}
	for _, connection := range native.connections {
		_ = connection.Close()
	}
	_ = native.listener.Close()
}

func (native *workload) retainSockets(ctx context.Context, count int) error {
	// Pair each dial with an accept, so the retained descriptor count is exact.
	for range count {
		connection, dialErr := (&net.Dialer{}).DialContext(ctx, "tcp4", native.listener.Addr().String())
		if dialErr != nil {
			return dialErr
		}
		native.connections = append(native.connections, connection)
		accepted, acceptErr := native.listener.Accept()
		if acceptErr != nil {
			return acceptErr
		}
		native.connections = append(native.connections, accepted)
	}
	return nil
}

func (native *workload) retainChildren(ctx context.Context, count int, duration string) ([]int, error) {
	pids := make([]int, 0, count)
	for range count {
		command := exec.CommandContext(ctx, selfExecutable, "-child", "-duration", duration)
		if startErr := command.Start(); startErr != nil {
			return nil, startErr
		}
		native.processes = append(native.processes, command)
		pids = append(pids, command.Process.Pid)
	}
	return pids, nil
}

func serveWorkload(
	ctx context.Context,
	cancel context.CancelFunc,
	listener net.Listener,
	info ready,
	churn bool,
) error {
	var workers sync.WaitGroup
	failures := make(chan error, 1)
	defer func() {
		cancel()
		_ = listener.Close()
		workers.Wait()
	}()
	if churn {
		// Only one transient process and one TCP pair exist at a time.
		workers.Go(func() {
			if churnErr := churnNative(ctx, listener); churnErr != nil {
				failures <- churnErr
				cancel()
			}
		})
	}
	if encodeErr := json.NewEncoder(os.Stdout).Encode(info); encodeErr != nil {
		return encodeErr
	}
	<-ctx.Done()
	// Unblock a native accept before waiting for the churn worker.
	_ = listener.Close()
	workers.Wait()
	select {
	case failure := <-failures:
		return failure
	default:
		return nil
	}
}

func waitGone(ctx context.Context, pid int) error {
	if pid < 1 {
		return errors.New("invalid process identity")
	}
	ticker := time.NewTicker(processExitPollInterval)
	defer ticker.Stop()
	for {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("checking process %d: %w", pid, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("process %d survived broker stream closure: %w", pid, ctx.Err())
		case <-ticker.C:
		}
	}
}

func churnNative(ctx context.Context, listener net.Listener) error {
	for ctx.Err() == nil {
		iterationErr := churnOnce(ctx, listener)
		if ctx.Err() != nil {
			return nil
		}
		if iterationErr != nil {
			return iterationErr
		}
	}
	return nil
}

func churnOnce(ctx context.Context, listener net.Listener) error {
	command := exec.CommandContext(ctx, selfExecutable, "-child", "-duration", "5ms")
	if runErr := command.Run(); runErr != nil {
		return fmt.Errorf("process churn: %w", runErr)
	}
	connection, dialErr := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp4", listener.Addr().String())
	if dialErr != nil {
		return fmt.Errorf("socket churn: %w", dialErr)
	}
	accepted, acceptErr := listener.Accept()
	_ = connection.Close()
	if acceptErr != nil {
		return fmt.Errorf("socket accept: %w", acceptErr)
	}
	if closeErr := accepted.Close(); closeErr != nil {
		return fmt.Errorf("socket close: %w", closeErr)
	}
	return nil
}
