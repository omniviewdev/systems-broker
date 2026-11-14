// Command workload holds real Windows TCP and UDP sockets until stdin closes.
// Its JSON readiness record comes from the process token and kernel APIs.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

type readiness struct {
	PID        uint32 `json:"pid"`
	StartToken uint64 `json:"start_token"`
	SID        string `json:"sid"`
	GroupSID   string `json:"group_sid"`
	TCPPort    int    `json:"tcp_port"`
	UDPPort    int    `json:"udp_port"`
	Marker     string `json:"marker"`
}

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	marker := flag.String("marker", "", "Caller-owned fixture identity")
	flag.Parse()
	if *marker == "" || flag.NArg() != 0 {
		return errors.New("exactly one nonempty -marker is required")
	}
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return fmt.Errorf("TCP listener: %w", err)
	}
	defer tcp.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		return fmt.Errorf("UDP socket: %w", err)
	}
	defer udp.Close()
	info, err := nativeReadiness()
	if err != nil {
		return err
	}
	info.TCPPort = tcp.Addr().(*net.TCPAddr).Port
	info.UDPPort = udp.LocalAddr().(*net.UDPAddr).Port
	info.Marker = *marker
	if err := json.NewEncoder(os.Stdout).Encode(info); err != nil {
		return fmt.Errorf("readiness: %w", err)
	}
	stopped := make(chan struct{})
	go func() {
		reader := bufio.NewReaderSize(os.Stdin, 64)
		_, _ = reader.ReadSlice('\n')
		close(stopped)
	}()
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	select {
	case <-stopped:
		return nil
	case <-timer.C:
		return errors.New("fixture lifetime expired before explicit cleanup")
	}
}

func nativeReadiness() (readiness, error) {
	var created, exited, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(windows.CurrentProcess(), &created, &exited, &kernel, &user); err != nil {
		return readiness{}, fmt.Errorf("GetProcessTimes: %w", err)
	}
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return readiness{}, fmt.Errorf("OpenCurrentProcessToken: %w", err)
	}
	defer token.Close()
	account, err := token.GetTokenUser()
	if err != nil {
		return readiness{}, fmt.Errorf("GetTokenUser: %w", err)
	}
	group, err := token.GetTokenPrimaryGroup()
	if err != nil {
		return readiness{}, fmt.Errorf("GetTokenPrimaryGroup: %w", err)
	}
	return readiness{
		PID:        windows.GetCurrentProcessId(),
		StartToken: uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime),
		SID:        account.User.Sid.String(),
		GroupSID:   group.PrimaryGroup.String(),
	}, nil
}
