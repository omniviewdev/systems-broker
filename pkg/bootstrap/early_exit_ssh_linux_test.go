package bootstrap_test

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// earlyExitClient dials the real sshd that the environment names.
func earlyExitClient(t *testing.T) *ssh.Client {
	t.Helper()
	address := os.Getenv("BROKER_EARLYEXIT_SSH")
	if address == "" {
		t.Skip(
			"set BROKER_EARLYEXIT_SSH (host:port), BROKER_EARLYEXIT_USER and BROKER_EARLYEXIT_KEY for the early-exit tests",
		)
	}
	pem, err := os.ReadFile(os.Getenv("BROKER_EARLYEXIT_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.ParsePrivateKey(pem)
	if err != nil {
		t.Fatal(err)
	}
	connection, err := ssh.Dial("tcp", address, &ssh.ClientConfig{
		User: os.Getenv("BROKER_EARLYEXIT_USER"), Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		Timeout:         10 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	return connection
}

type standInResult struct {
	status int
	words  string
}

// TestEarlyExitOfTheBrokerEndsTheStart runs a start against a real sshd with a
// broker that ends at once: the start must end by itself and say why.
func TestEarlyExitOfTheBrokerEndsTheStart(t *testing.T) {
	t.Parallel()
	standIns := map[string]struct {
		script string
		want   standInResult
	}{
		"exit-0": {"#!/bin/sh\nexit 0\n", standInResult{0, ""}},
		"exit-1": {
			"#!/bin/sh\necho 'broker: cannot open the socket' >&2\nexit 1\n",
			standInResult{1, "cannot open the socket"},
		},
		"signalled": {"#!/bin/sh\nkill -9 $$\n", standInResult{137, ""}},
	}
	for name, stand := range standIns {
		for _, kept := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/not-kept", true: "/kept"}[kept], func(t *testing.T) {
				t.Parallel()
				arch := os.Getenv("BROKER_EARLYEXIT_ARCH")
				if arch == "" {
					arch = "amd64"
				}
				options := standInOptions(t, earlyExitClient(t), []byte(stand.script), arch, false)
				if kept {
					options.Keep = bootstrap.KeepOptions{Enabled: true, Reference: "00112233445566778899aabbccddeeff"}
				}
				checkEarlyExit(t, options, stand.want)
			})
		}
	}
}

// checkEarlyExit starts the broker of options and checks how the start ended.
func checkEarlyExit(t *testing.T, options *bootstrap.ExecOptions, want standInResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	began := time.Now()
	conn, err := bootstrap.ConnectExec(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err = client.Dial(ctx, conn, client.Options{}); err == nil {
		t.Fatal("a broker that ended at once was started")
	}
	failure := conn.ExitFailure(2 * time.Second)
	t.Logf("after %s: %v; %v", time.Since(began).Round(time.Millisecond), err, failure)
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the start took %s", took)
	}
	if failure == nil || failure.Kind != bootstrap.FailBrokerExited || failure.ExitStatus != want.status ||
		!strings.Contains(failure.StderrTail, want.words) {
		t.Errorf("failure %+v, want status %d with %q", failure, want.status, want.words)
	}
}
