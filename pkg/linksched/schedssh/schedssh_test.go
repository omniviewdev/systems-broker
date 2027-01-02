package schedssh_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedssh"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

const group linksched.Group = "cluster"

func newSched(t *testing.T, places int) *linksched.Scheduler {
	t.Helper()
	s, err := linksched.New(linksched.Config{Places: func(linksched.Group) int { return places }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// server starts an SSH server that answers keep-alives and runs two commands: "cat" echoes its
// input, "hang" runs until its channel closes.
func server(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go serve(c, cfg)
		}
	}()
	return ln.Addr().String()
}

func serve(c net.Conn, cfg *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go func() {
		for r := range reqs {
			_ = r.Reply(r.Type == "keepalive@openssh.com", nil)
		}
	}()
	for nc := range chans {
		ch, creqs, aerr := nc.Accept()
		if aerr != nil {
			continue
		}
		go func() {
			defer ch.Close()
			for r := range creqs {
				if r.Type != "exec" {
					_ = r.Reply(false, nil)
					continue
				}
				_ = r.Reply(true, nil)
				cmd := string(r.Payload[4:])
				if cmd == "cat" {
					_, _ = io.Copy(ch, ch)
				} else {
					_, _ = io.Copy(io.Discard, ch)
				}
				var status [4]byte
				binary.BigEndian.PutUint32(status[:], 0)
				_, _ = ch.SendRequest("exit-status", false, status[:])
				return
			}
		}()
	}
}

func dial(t *testing.T, addr string) *ssh.Client {
	t.Helper()
	cl, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:            "test",
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cl.Close() })
	return cl
}

func free(s *linksched.Scheduler, d time.Duration) bool {
	g, err := s.Acquire(context.Background(), linksched.Request{
		Class: linksched.ClassInteractive, Group: group, MaxWait: d,
	})
	if err != nil {
		return false
	}
	g.Done(linksched.Usage{})
	return true
}

// fakeConn is a Requester that answers after a delay, fails with err, or never answers.
type fakeConn struct {
	delay time.Duration
	err   error
	block chan struct{} // never answers while it is open
}

func (f *fakeConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	if f.block != nil {
		<-f.block
		return false, nil, io.EOF
	}
	time.Sleep(f.delay)
	return true, nil, f.err
}

var errLost = errors.New("connection lost")

func lostCause() error   { return errLost }
func closedCause() error { return nil }

func TestKeepAliveIsARoundTripAndAFailureALostConnectionOnlyByItsCause(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2)
	if _, err := schedssh.KeepAlive(s, group, &fakeConn{delay: time.Millisecond}, time.Second, lostCause); err != nil {
		t.Fatal(err)
	}
	if st := s.State(group); st.Link != linksched.StateNormal {
		t.Fatalf("a quick keep-alive left the group %+v", st)
	}
	closed := newSched(t, 2)
	if _, err := schedssh.KeepAlive(closed, group, &fakeConn{err: io.EOF}, time.Second, closedCause); err == nil {
		t.Fatal("a failed keep-alive succeeded")
	}
	if st := closed.State(group); st.Link != linksched.StateUnknown {
		t.Fatalf("a close by the plugin was a sample: %+v", st)
	}
	lost := newSched(t, 2)
	if _, err := schedssh.KeepAlive(lost, group, &fakeConn{err: io.EOF}, time.Second, lostCause); err == nil {
		t.Fatal("a failed keep-alive succeeded")
	}
	if st := lost.State(group); st.Link != linksched.StateConstrained {
		t.Fatalf("a lost connection was not reported: %+v", st)
	}
}

func TestKeepAliveWithoutAnswerIsNoSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2)
	block := make(chan struct{})
	defer close(block)
	start := time.Now()
	fc := &fakeConn{block: block}
	if _, err := schedssh.KeepAlive(
		s,
		group,
		fc,
		50*time.Millisecond,
		lostCause,
	); !errors.Is(
		err,
		schedssh.ErrNoAnswer,
	) {
		t.Fatalf("error %v, want ErrNoAnswer", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the limit of the keep-alive did not hold: %v", d)
	}
	if st := s.State(group); st.Link != linksched.StateUnknown {
		t.Fatalf("no answer was a sample: %+v", st)
	}
}

func TestKeepAliveOverLoopbackIsNoSample(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2)
	cl := dial(t, server(t))
	if _, err := schedssh.KeepAlive(s, group, cl, 5*time.Second, lostCause); err != nil {
		t.Fatal(err)
	}
	if st := s.State(group); st.Link != linksched.StateUnknown {
		t.Fatalf("a loopback keep-alive was a sample: %+v", st)
	}
}

func TestKeepAliveDoesNotWaitForAPlace(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1)
	hold, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassBulk, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Done(linksched.Usage{})
	cl := dial(t, server(t))
	done := make(chan error, 1)
	go func() { _, kerr := schedssh.KeepAlive(s, group, cl, 5*time.Second, lostCause); done <- kerr }()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a keep-alive waited behind the place of a transfer")
	}
}

func TestRunCountsTheBytesOfTheCommand(t *testing.T) {
	t.Parallel()
	s := newSched(t, 2)
	cl := dial(t, server(t))
	const size = 100 << 10
	var out bytes.Buffer
	err := schedssh.Run(
		context.Background(),
		s,
		linksched.Request{Class: linksched.ClassView, Group: group, Key: "node"},
		nil,
		nil,
		func(st *schedstream.Stream) error {
			sess, serr := cl.NewSession()
			if serr != nil {
				return serr
			}
			defer sess.Close()
			sess.Stdin = st.Outbound(bytes.NewReader(make([]byte, size)))
			sess.Stdout = st.Inbound(&out)
			return sess.Run("cat")
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if out.Len() != size {
		t.Fatalf("the command gave %d bytes", out.Len())
	}
	snap := s.Snapshot()
	if len(snap.Groups) != 1 || snap.Groups[0].Cost[linksched.ClassView] < 2*size {
		t.Fatalf("cost %+v, want both directions", snap.Groups)
	}
}

func TestEndOfTheConnectionFreesThePlaceOfARunningCommand(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cause func() error
		want  linksched.LinkState
	}{
		{"lost", lostCause, linksched.StateConstrained},
		{"closed by the plugin", closedCause, linksched.StateUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			endUnderCommand(t, tc.cause, tc.want)
		})
	}
}

func endUnderCommand(t *testing.T, cause func() error, want linksched.LinkState) {
	t.Helper()
	s := newSched(t, 1)
	cl := dial(t, server(t))
	ended := make(chan struct{})
	started := make(chan struct{})
	res := make(chan error, 1)
	go func() {
		res <- schedssh.Run(context.Background(), s, linksched.Request{Class: linksched.ClassView, Group: group},
			ended, cause, func(*schedstream.Stream) error {
				sess, serr := cl.NewSession()
				if serr != nil {
					return serr
				}
				defer sess.Close()
				in, _ := sess.StdinPipe()
				defer in.Close()
				if serr = sess.Start("hang"); serr != nil {
					return serr
				}
				close(started)
				return sess.Wait()
			})
	}()
	<-started
	if free(s, 20*time.Millisecond) {
		t.Fatal("a running command held no place")
	}
	close(ended) // as sshaccess closes Lease.Ended when the connection is lost
	if !free(s, time.Second) {
		t.Fatal("the end of the connection did not free the place")
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for s.State(group).Link != want && time.Now().Before(deadline) { // reported just after the place is free
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := s.State(group).Link; got != want {
		t.Fatalf("state %v after the end under a command, want %v", got, want)
	}
	_ = cl.Close()
	<-res
}

func TestRunInAnActionDoesNotWait(t *testing.T) {
	t.Parallel()
	s := newSched(t, 1)
	cl := dial(t, server(t))
	action, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
	if err != nil {
		t.Fatal(err)
	}
	defer action.Done(linksched.Usage{})
	ctx, cancel := context.WithTimeout(action.Context(), 5*time.Second)
	defer cancel()
	err = schedssh.Run(
		ctx,
		s,
		linksched.Request{Class: linksched.ClassInteractive, Group: group, Key: "node"},
		nil,
		nil,
		func(st *schedstream.Stream) error {
			sess, serr := cl.NewSession()
			if serr != nil {
				return serr
			}
			defer sess.Close()
			sess.Stdin = st.Outbound(bytes.NewReader([]byte("x")))
			return sess.Run("cat")
		},
	)
	if err != nil {
		t.Fatal(err)
	}
}
