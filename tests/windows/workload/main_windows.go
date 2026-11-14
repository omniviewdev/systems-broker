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

const (
	ipv4LoopbackPrefix   = 127
	stdinReadBufferBytes = 64
	fixtureMaxLifetime   = 2 * time.Minute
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
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(ipv4LoopbackPrefix, 0, 0, 1)})
	if err != nil {
		return fmt.Errorf("TCP listener: %w", err)
	}
	defer tcp.Close()
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(ipv4LoopbackPrefix, 0, 0, 1)})
	if err != nil {
		return fmt.Errorf("UDP socket: %w", err)
	}
	defer udp.Close()
	info, err := nativeReadiness()
	if err != nil {
		return err
	}
	info.TCPPort, err = fixturePort(tcp.Addr())
	if err != nil {
		return err
	}
	info.UDPPort, err = fixturePort(udp.LocalAddr())
	if err != nil {
		return err
	}
	info.Marker = *marker
	if encodeErr := json.NewEncoder(os.Stdout).Encode(info); encodeErr != nil {
		return fmt.Errorf("readiness: %w", encodeErr)
	}
	stopped := make(chan struct{})
	go func() {
		reader := bufio.NewReaderSize(os.Stdin, stdinReadBufferBytes)
		_, _ = reader.ReadSlice('\n')
		close(stopped)
	}()
	timer := time.NewTimer(fixtureMaxLifetime)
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
	token := windows.GetCurrentProcessToken()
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

func fixturePort(address net.Addr) (int, error) {
	switch address := address.(type) {
	case *net.TCPAddr:
		return address.Port, nil
	case *net.UDPAddr:
		return address.Port, nil
	default:
		return 0, errors.New("native socket returned an unexpected address type")
	}
}
