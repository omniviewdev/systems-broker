package schedssh_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedssh"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

// counter counts the bytes that the command gave back.
type counter struct{ n atomic.Int64 }

func (c *counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

// saysNotSent names the error that an adapter reads as "nothing was sent" that err matches, or "".
func saysNotSent(err error) string {
	for _, e := range []error{linksched.ErrClosed, linksched.ErrLinkWait, linksched.ErrInvalidRequest, linksched.ErrDone} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return ""
}

// pauseBulk pauses Bulk by a budget.
func pauseBulk(s *linksched.Scheduler) {
	s.SetBudget(group, linksched.Budget{
		Until: time.Now().Add(time.Minute),
		//nolint:exhaustive // a budget names only the classes that it limits
		PerClass: map[linksched.Class]linksched.Limit{linksched.ClassBulk: {Paused: true}},
	})
}

// cat runs "cat" under Run with its input from a pipe: it writes 1 KiB, waits for the echo, pauses
// Bulk, offers one byte more so that the next read of the input waits for the pace, and calls stop
// 50 ms later. Without stop (RunTimeout), the command ends when its context ends.
func cat(
	ctx context.Context, s *linksched.Scheduler, cl *ssh.Client, r *linksched.Request, stop func(),
) (int64, error) {
	var out counter
	var ran atomic.Bool
	err := schedssh.Run(ctx, s, *r, nil, nil, func(st *schedstream.Stream) error {
		ran.Store(true)
		sess, err := cl.NewSession()
		if err != nil {
			return err
		}
		defer sess.Close()
		pr, pw := io.Pipe()
		defer pw.Close()
		sess.Stdin = st.Outbound(pr)
		sess.Stdout = st.Inbound(&out)
		if err = sess.Start("cat"); err != nil {
			return err
		}
		go func() {
			_, _ = pw.Write(make([]byte, 1024))
			for out.n.Load() < 1024 {
				time.Sleep(time.Millisecond)
			}
			if stop == nil { // RunTimeout: the command holds its place until its context ends
				<-st.Context().Done()
				_ = sess.Close()
				return
			}
			pauseBulk(s)
			// The stop comes whether the next read of the input waits for the pace already or
			// still waits for this byte, which it takes only after its own wait.
			time.AfterFunc(50*time.Millisecond, stop)
			go func() { _, _ = pw.Write([]byte("x")) }()
		}()
		return sess.Wait()
	})
	if !ran.Load() {
		return -1, err
	}
	return out.n.Load(), err
}

// Each way in which the scheduler stops a command after its first byte gives an error that no
// adapter reads as "not sent"; before the command starts, the errors stay bare.
func TestAnErrorAfterTheFirstByteIsNoErrorOfNotSent(t *testing.T) {
	t.Parallel()
	addr := server(t)
	bulk := linksched.Request{Class: linksched.ClassBulk, Group: group, Key: "node"}
	timed := bulk
	timed.RunTimeout = 300 * time.Millisecond
	ways := []struct {
		name string
		r    linksched.Request
		stop func(*linksched.Scheduler, context.CancelFunc)
	}{
		{"the scheduler closed", bulk, func(s *linksched.Scheduler, _ context.CancelFunc) { _ = s.Close() }},
		{
			"a paused budget and an ended context",
			bulk,
			func(_ *linksched.Scheduler, cancel context.CancelFunc) { cancel() },
		},
		{"RunTimeout", timed, nil},
	}
	for _, w := range ways {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			s := newSched(t, 2)
			cl := dial(t, addr)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var stop func()
			if w.stop != nil {
				stop = func() { w.stop(s, cancel) }
			}
			echoed, err := cat(ctx, s, cl, &w.r, stop)
			if err == nil || echoed < 1024 {
				t.Fatalf("error %v after %d bytes came back", err, echoed)
			}
			if e := saysNotSent(err); e != "" {
				t.Fatalf("an error of a command that ran matches %q, which an adapter reads as not sent: %v", e, err)
			}
		})
	}
	t.Run("the command started, before the first byte of the stream", func(t *testing.T) {
		t.Parallel()
		commandStartedBeforeTheFirstByte(t, addr, &bulk)
	})
	t.Run("before the command", func(t *testing.T) {
		t.Parallel()
		s := newSched(t, 1)
		cl := dial(t, addr)
		g, err := s.Acquire(context.Background(), linksched.Request{Class: linksched.ClassInteractive, Group: group})
		if err != nil {
			t.Fatal(err)
		}
		r := bulk
		r.MaxWait = 50 * time.Millisecond
		if ran, werr := cat(
			context.Background(),
			s,
			cl,
			&r,
			nil,
		); !errors.Is(werr, linksched.ErrLinkWait) ||
			ran != -1 {
			t.Fatalf("a wait longer than MaxWait gave %v (ran: %v), want the bare ErrLinkWait", werr, ran != -1)
		}
		g.Done(linksched.Usage{})
		_ = s.Close()
		ran, err := cat(context.Background(), s, cl, &bulk, nil)
		if !errors.Is(err, linksched.ErrClosed) || errors.Is(err, schedstream.ErrOutcomeUnknown) || ran != -1 {
			t.Fatalf("a closed scheduler gave %v (ran: %v), want the bare ErrClosed", err, ran != -1)
		}
	})
}

// commandStartedBeforeTheFirstByte: the command starts through the SSH library; its input waits
// for the pace before its first byte, and the scheduler closes then. The command may have run: the
// error is no "not sent".
func commandStartedBeforeTheFirstByte(t *testing.T, addr string, r *linksched.Request) {
	t.Helper()
	s := newSched(t, 2)
	cl := dial(t, addr)
	started := make(chan struct{})
	go func() {
		select {
		case <-started:
			time.Sleep(50 * time.Millisecond) // the first chunk waits for the pace by then
		case <-time.After(5 * time.Second):
		}
		_ = s.Close()
	}()
	err := schedssh.Run(context.Background(), s, *r, nil, nil, func(st *schedstream.Stream) error {
		sess, serr := cl.NewSession()
		if serr != nil {
			return serr
		}
		defer sess.Close()
		if serr = sess.Start("hang"); serr != nil {
			return serr
		}
		pauseBulk(s) // after the grant: a pause before it would hold back Run's own Acquire
		close(started)
		_, serr = st.Outbound(strings.NewReader("x")).Read(make([]byte, 1))
		return serr
	})
	if e := saysNotSent(err); err == nil || e != "" {
		t.Fatalf("a command that started gave %v, which matches %q", err, e)
	}
}
