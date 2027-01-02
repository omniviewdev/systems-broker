package sshroute

import (
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshtest"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// The answer time of each keepalive goes to OnKeepalive; a connect to a loopback address is no
// round trip of a path, so ConnectTime stays zero, and without the test setting its keepalives
// are not reported either.
func TestKeepaliveAnswersAreReportedAndALoopbackConnectIsNot(t *testing.T) {
	t.Parallel()
	host, user := sshtest.NewSigner(t), sshtest.NewSigner(t)
	server := sshtest.Start(t, &sshtest.Options{HostKey: host, ClientKey: user.PublicKey(), User: "test"})
	target := &sshtarget.Target{Name: "node", Host: "127.0.0.1", Port: server.Port(), User: "test"}
	config := &ssh.ClientConfig{
		User: "test", Auth: []ssh.AuthMethod{ssh.PublicKeys(user)}, HostKeyCallback: ssh.FixedHostKey(host.PublicKey()),
	}
	answers := make(chan time.Duration, 16)
	route := &Route{Target: Hop{Target: target, Config: config}, OnKeepalive: func(d time.Duration) {
		select {
		case answers <- d:
		default:
		}
	}}
	s := testSettings()
	s.sampleLoopback = true
	conn, err := dial(t.Context(), route, s)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	select {
	case d := <-answers:
		if d <= 0 {
			t.Fatalf("answer time %v", d)
		}
	case <-time.After(testWait):
		t.Fatal("no keepalive answer was reported")
	}
	if d := conn.ConnectTime(); d != 0 {
		t.Fatalf("a loopback connect gave a round trip of %v", d)
	}
	quiet := make(chan time.Duration, 16)
	route.OnKeepalive = func(d time.Duration) { quiet <- d }
	local, err := dial(t.Context(), route, testSettings())
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	time.Sleep(5 * shortInterval)
	if len(quiet) != 0 {
		t.Fatal("keepalives over loopback were reported")
	}
}
