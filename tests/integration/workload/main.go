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

type ready struct {
	PID int `json:"pid"`
	UID int `json:"uid"`
	Port int `json:"port"`
	Children []int `json:"children"`
	Sockets int `json:"sockets"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	count := flag.Int("sockets", 0, "number of retained connected TCP socket pairs (0..512)")
	children := flag.Int("children", 0, "number of retained child processes (0..128)")
	churn := flag.Bool("churn", false, "continuously create and reap processes and TCP connections")
	child := flag.Bool("child", false, "run one bounded child process")
	duration := flag.Duration("duration", 30*time.Second, "maximum workload lifetime (up to 5m)")
	gone := flag.Int("assert-gone", 0, "wait for this PID to leave the native process table")
	flag.Parse()
	if *count < 0 || *count > 512 || *children < 0 || *children > 128 || *duration <= 0 || *duration > 5*time.Minute {
		return errors.New("workload limits exceeded")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, *duration)
	defer cancel()
	if *gone != 0 {
		return waitGone(ctx, *gone)
	}
	if *child {
		<-ctx.Done()
		return nil
	}
	// Closing the SSH command's stdin also stops the workload.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		cancel()
	}()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	connections := make([]net.Conn, 0, *count*2)
	defer func() {
		for _, conn := range connections {
			_ = conn.Close()
		}
	}()
	// Pair each dial with an accept, so the retained descriptor count is exact.
	for range *count {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", listener.Addr().String())
		if err != nil {
			return err
		}
		connections = append(connections, conn)
		accepted, err := listener.Accept()
		if err != nil {
			return err
		}
		connections = append(connections, accepted)
	}
	processes := make([]*exec.Cmd, 0, *children)
	defer func() {
		for _, cmd := range processes {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	info := ready{PID: os.Getpid(), UID: os.Geteuid(), Port: listener.Addr().(*net.TCPAddr).Port, Sockets: len(connections) + 1}
	for range *children {
		cmd := exec.CommandContext(ctx, os.Args[0], "-child", "-duration", duration.String())
		if err := cmd.Start(); err != nil {
			return err
		}
		processes = append(processes, cmd)
		info.Children = append(info.Children, cmd.Process.Pid)
	}
	var workers sync.WaitGroup
	failures := make(chan error, 1)
	if *churn {
		// Only one transient process and one TCP pair exist at a time.
		workers.Add(1)
		go func() {
			defer workers.Done()
			if err := churnNative(ctx, listener); err != nil {
				failures <- err
				cancel()
			}
		}()
	}
	if err := json.NewEncoder(os.Stdout).Encode(info); err != nil {
		return err
	}
	<-ctx.Done()
	// Unblock a native accept before waiting for the churn worker.
	_ = listener.Close()
	workers.Wait()
	select {
	case err := <-failures:
		return err
	default:
		return nil
	}
}

func waitGone(ctx context.Context, pid int) error {
	if pid < 1 {
		return errors.New("invalid process identity")
	}
	ticker := time.NewTicker(25*time.Millisecond)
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
		cmd := exec.CommandContext(ctx, os.Args[0], "-child", "-duration", "5ms")
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("process churn: %w", err)
		}
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp4", listener.Addr().String())
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("socket churn: %w", err)
		}
		accepted, err := listener.Accept()
		_ = conn.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("socket accept: %w", err)
		}
		if err := accepted.Close(); err != nil {
			return fmt.Errorf("socket close: %w", err)
		}
	}
	return nil
}
