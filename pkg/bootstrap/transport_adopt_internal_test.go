package bootstrap

import (
	"context"
	"errors"
	"net"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
)

// TestCloseRacingAStartedSessionReportsUnknownOutcome covers Close winning
// after the exec request succeeded but before the session was tracked.
func TestCloseRacingAStartedSessionReportsUnknownOutcome(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	server := sshtest.Start(t, &sshtest.Options{
		HostKey: host, ClientKey: user.PublicKey(), User: "test",
		Exec: func(ctx context.Context, _ string, _ ssh.Channel, _ <-chan string) uint32 {
			<-ctx.Done()
			return 0
		},
	})
	raw, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.Address())
	if err != nil {
		t.Fatal(err)
	}
	connection, channels, requests, err := ssh.NewClientConn(raw, server.Address(), &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	})
	if err != nil {
		t.Fatal(err)
	}
	client := ssh.NewClient(connection, channels, requests)
	t.Cleanup(func() { _ = client.Close() })
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := session.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = session.Start("sh -c 'true'"); err != nil {
		t.Fatal(err)
	}
	transport, ok := NewSSHTransport(client).(*clientTransport)
	if !ok {
		t.Fatal("unexpected transport type")
	}
	if err = transport.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = transport.adopt(session, stdin, stdout); !errors.Is(err, ErrOutcomeUnknown) {
		t.Fatalf("started session lost to Close: %v", err)
	}
	server.WaitSessions(t, 0)
}
