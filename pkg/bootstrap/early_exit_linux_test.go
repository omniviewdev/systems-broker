package bootstrap_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// execServer is a small SSH server that runs each exec request with the local
// sh. A naive one gives the command the channel as its stdin, as many test
// servers do: its Wait then waits for the client's end of input, so the channel
// stays open after the process ended.
func execServer(t *testing.T, naive bool) string {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			raw, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go serveExec(raw, config, naive)
		}
	}()
	return listener.Addr().String()
}

func serveExec(raw net.Conn, config *ssh.ServerConfig, naive bool) {
	_, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(requests)
	for opened := range channels {
		channel, channelRequests, acceptErr := opened.Accept()
		if acceptErr != nil {
			continue
		}
		go func() {
			for request := range channelRequests {
				if request.Type != "exec" {
					_ = request.Reply(false, nil)
					continue
				}
				_ = request.Reply(true, nil)
				var payload struct{ Command string }
				if ssh.Unmarshal(request.Payload, &payload) != nil {
					return
				}
				runExec(channel, payload.Command, naive)
			}
		}()
	}
}

func runExec(channel ssh.Channel, command string, naive bool) {
	cmd := exec.Command("sh", "-c", command)
	cmd.Stdout, cmd.Stderr = channel, channel.Stderr()
	if naive {
		cmd.Stdin = channel
	} else {
		stdin, _ := cmd.StdinPipe()
		go func() { _, _ = io.Copy(stdin, channel); _ = stdin.Close() }()
	}
	code := 0
	if err := cmd.Run(); err != nil {
		code = 255
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			code = exit.ExitCode()
		}
	}
	_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{uint32(code)}))
	_ = channel.Close()
}

// standInOptions deploys script as the broker over connection into a private
// directory of this machine when local, else in the node's own directories.
func standInOptions(
	t *testing.T,
	connection *ssh.Client,
	script []byte,
	arch string,
	local bool,
) *bootstrap.ExecOptions {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broker"), script, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(script)
	var remote []string
	if local {
		base := t.TempDir()
		if err := os.Chmod(base, 0o700); err != nil {
			t.Fatal(err)
		}
		remote = []string{base}
	}
	return &bootstrap.ExecOptions{
		Open: func(context.Context) (bootstrap.ExecTransport, error) {
			return bootstrap.NewSSHTransport(connection), nil
		},
		OwnerID: "early-exit-test", ArtifactDir: dir, ExpectedOS: "linux", ExpectedArch: arch,
		RemoteDirs: remote, DisableReconcile: true,
		Manifest: bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{{
			Name: "broker", Platform: "linux", Arch: arch, Version: "0.0.0-early",
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(script)),
			Protocol: bootstrap.ProtocolRange{Min: 1, Max: 1},
		}}},
	}
}

// A broker that ends at once ends the start, with the true cause, whether the
// server closes the channel when the process ends or waits for the client's end
// of input first: the node's own word on stderr says it.
func TestEarlyExitEndsTheStartAgainstAServerThatKeepsTheChannelOpen(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("the server runs the node's script with the local sh")
	}
	for _, naive := range []bool{false, true} {
		t.Run(map[bool]string{false: "closing-server", true: "naive-server"}[naive], func(t *testing.T) {
			t.Parallel()
			connection, err := ssh.Dial("tcp", execServer(t, naive), &ssh.ClientConfig{
				User:            "test",
				HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = connection.Close() })
			script := []byte("#!/bin/sh\necho '\x1b[31mbroker: cannot open the socket\x1b[0m' >&2\nexit 3\n")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			began := time.Now()
			conn, err := bootstrap.ConnectExec(ctx, standInOptions(t, connection, script, runtime.GOARCH, true))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if _, err = client.Dial(ctx, conn, client.Options{}); err == nil {
				t.Fatal("a broker that ended at once was started")
			}
			if took := time.Since(began); took > 4*time.Second {
				t.Errorf("the start took %s", took)
			}
			failure := conn.ExitFailure(2 * time.Second)
			if failure == nil || failure.Kind != bootstrap.FailBrokerExited || failure.ExitStatus != 3 ||
				failure.StderrTail != "broker: cannot open the socket" ||
				!strings.Contains(failure.Error(), "exit status 3") {
				t.Errorf("failure %+v", failure)
			}
		})
	}
}
