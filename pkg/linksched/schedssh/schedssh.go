package schedssh

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
	"github.com/omniviewdev/systems-broker/pkg/linksched/internal/linkgate"
	"github.com/omniviewdev/systems-broker/pkg/linksched/schedstream"
)

// Requester sends a global request on an SSH connection; *ssh.Client of golang.org/x/crypto/ssh
// has the method.
type Requester interface {
	SendRequest(name string, wantReply bool, payload []byte) (bool, []byte, error)
}

// keepAlive is the name of the request that OpenSSH sends as its keep-alive. A server that does not
// know it answers with a failure, which is an answer too.
const keepAlive = "keepalive@openssh.com"

// ErrNoAnswer is the error of a keep-alive that got no answer within its limit. It is no sample: a
// link that is slow to answer is not lost, and the rule of the connection decides when it is.
var ErrNoAnswer = errors.New("schedssh: no answer to the keep-alive in time")

// KeepAlive sends one keep-alive on c and reports its answer time as a round trip of group g. It
// never waits for a place: a keep-alive that waited behind a command that hangs would declare a
// live connection dead. It waits at most limit for the answer (no limit when limit is zero or
// less) and then returns [ErrNoAnswer] without a sample; the request goes on in the background
// until the connection answers or ends. A failed request is a lost connection only when cause,
// asked then, returns an error: cause tells a loss from a close by the plugin (a nil cause counts
// no failure as a loss).
func KeepAlive(
	s *linksched.Scheduler,
	g linksched.Group,
	c Requester,
	limit time.Duration,
	cause func() error,
) (time.Duration, error) {
	if a, ok := c.(interface{ RemoteAddr() net.Addr }); ok && linkgate.Local(a.RemoteAddr()) {
		s = nil // a connection that does not cross the link gives no sample
	}
	st := time.Now()
	res := make(chan error, 1)
	go func() {
		_, _, err := c.SendRequest(keepAlive, true, nil)
		res <- err
	}()
	var timeout <-chan time.Time
	if limit > 0 {
		t := time.NewTimer(limit)
		defer t.Stop()
		timeout = t.C
	}
	select {
	case err := <-res:
		d := time.Since(st)
		switch {
		case s == nil:
		case err != nil:
			if cause != nil && cause() != nil {
				linkgate.Lost(s, g)
			}
		default:
			linkgate.RoundTrip(s, g, d)
		}
		return d, err
	case <-timeout:
		return time.Since(st), ErrNoAnswer
	}
}

// RoundTrip reports a round trip of group g that the plugin's SSH layer measured anyway: the TCP
// connect of a direct dial, or the answer time of a keep-alive that it sent (pkg/sshaccess
// Config.Samples gives both). It keeps the value as the gap between two lost connections.
func RoundTrip(s *linksched.Scheduler, g linksched.Group, d time.Duration) {
	linkgate.RoundTrip(s, g, d)
}

// Lost reports a lost connection of group g that the plugin's SSH layer saw, not a close by the
// plugin. The group gets at most one per second, or per round trip when that is longer, from all
// wrappers together: the end of a connection that Run and pkg/sshaccess both see is one sample.
func Lost(s *linksched.Scheduler, g linksched.Group) {
	linkgate.Lost(s, g)
}

// Run runs fn under a grant for r: fn opens its session and runs one remote command, with its
// input through st.Outbound and its output through st.Inbound so that they are counted, and paced
// for Bulk. fn runs under st.Context(), which carries the grant: SSH or HTTP work of the same
// group in it nests. The grant ends when fn returns, or at once when ended is closed first (the
// connection ended): the place is free then, and fn runs on without a place until it returns. A
// nil ended is never closed.
//
// The end of the connection is a lost connection only when cause, asked then, returns an error
// and ctx has not ended: a close by the plugin, a cancel or a page that leaves is none. With
// pkg/sshaccess, ended is Lease.Ended, and cause returns Lease.Err unless it is
// sshaccess.ErrClosed. One end of a connection under many commands is one sample.
//
// The errors are those of [linksched.Scheduler.Acquire], bare, before fn runs, or the error of fn.
// An error of the scheduler out of fn comes as [schedstream.ErrOutcomeUnknown], also before a
// byte of its streams: the command may have started, and it is not "not sent".
func Run(
	ctx context.Context,
	s *linksched.Scheduler,
	r linksched.Request, //nolint:gocritic // the request is the core's value type
	ended <-chan struct{},
	cause func() error,
	fn func(st *schedstream.Stream) error,
) error {
	st, err := schedstream.Start(ctx, s, r)
	if err != nil {
		return err
	}
	if ended != nil {
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			select {
			case <-ended:
				// Done first: it is true only while fn still ran, so the end came under the command.
				if st.Done() && ctx.Err() == nil && cause != nil && cause() != nil {
					linkgate.Lost(s, r.Group)
				}
			case <-stop:
			}
		}()
	}
	defer st.Done()
	// fn starts its command through the SSH library, not through the stream: an error of the
	// scheduler out of it may come after the command started, also before a byte of the stream.
	return schedstream.Started(fn(st))
}
