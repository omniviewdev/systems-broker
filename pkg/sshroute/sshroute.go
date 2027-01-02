// Package sshroute dials an SSH target directly or through jump hosts and
// returns the authenticated client, so one connection can carry both a broker
// bootstrap and interactive sessions. Every hop is a separate SSH handshake
// that verifies that hop's own host key with its own client configuration;
// a jump never borrows the target's trust or credentials. Hops come from
// structured data ([Hop]) or from OpenSSH ProxyJump references ([ResolveJumps]).
// A [Conn] probes its own connection with keepalives and closes it when the
// server stops answering; it never reconnects.
package sshroute

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshsession"
	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// clockStep is the time that a measurement of zero reports: it was below the step of the clock
// (up to about 15 ms on Windows). Zero means "not measured" in ConnectTime, and a fast link must
// give its round trips on Windows too.
const clockStep = time.Millisecond

// measured returns d, or clockStep when d is below the clock's step.
func measured(d time.Duration) time.Duration { return max(d, clockStep) }

// MaxHops bounds the jump hosts of one route, including nested ProxyJump chains.
const MaxHops = 4

const (
	defaultDialLimit  = 30 * time.Second
	keepaliveInterval = 15 * time.Second
	keepaliveMisses   = 3
	closeTimeout      = 2 * time.Second
	keepaliveRequest  = "keepalive@openssh.com"
)

var (
	// ErrConnectionLost is wrapped by [Conn.Wait] when the connection ended
	// without Close. Session errors from [sshshell] and the bootstrap SSH
	// transport wrap the same value.
	ErrConnectionLost = sshsession.ErrConnectionLost
	// ErrKeepaliveTimeout reports a connection that stopped answering
	// keepalives and was closed. It wraps [ErrConnectionLost].
	ErrKeepaliveTimeout = fmt.Errorf("sshroute: the server stopped answering keepalives: %w", ErrConnectionLost)
	// ErrDialTimeout reports a dial whose servers did not answer in time.
	// Time spent waiting for the user in a prompt does not count.
	ErrDialTimeout = errors.New("sshroute: dial time limit exceeded")
)

// Hop is one SSH endpoint of a route. Config authenticates and verifies only
// this hop, typically from [sshauth.Build] for Target. Target supplies the
// dialed address and the label used in errors. Credentials, when set, are
// those Build returned with Config: Dial then binds the hop's prompts to the
// dial and explains authentication failures with [sshauth.Credentials.Hints].
//
// CheckAddress, when set, runs for every address that this computer dials
// for the hop itself: the first hop of a route without Parent. A refused
// address is never connected to, and the next address may be. After the
// connect, before the SSH handshake, the check runs again on the address
// reached, and a connection whose local and remote addresses are equal is
// refused, because it reaches this computer; either closes the connection
// before any host key is offered and ends the dial without trying the next
// address. When the TCP dial fails, also at the time
// limit, and the check refused an address, the error is an
// [*AddressRefusedError] that names the refused and the dialled addresses. A
// hop that a jump host or Parent dials is never checked, because that host
// resolves and dials the address out of this computer's sight. Without a
// check, every address is dialled.
type Hop struct {
	Target       *sshtarget.Target
	Config       *ssh.ClientConfig
	Credentials  *sshauth.Credentials
	CheckAddress AddressCheck
}

// Route reaches Target through Jumps in order. Parent, when set, is an
// authenticated client the caller keeps owning: the first hop is dialed
// through it, and the route never closes it. Without Parent, the first hop is
// a TCP connection from this host.
type Route struct {
	Parent *ssh.Client
	Jumps  []Hop
	Target Hop
	// OnKeepalive, when set, is called with the answer time of each keepalive that the
	// connection sends on its target, every 15 seconds, at least 1 ms (an answer below the
	// clock's step); a keepalive that fails or gets no answer gives no call. It must not block.
	OnKeepalive func(time.Duration)
}

// Conn owns the clients, forwarded channels, and TCP connection of one route.
// Close releases all of them, never the route's Parent.
type Conn struct {
	client   *ssh.Client
	root     net.Conn
	detached *detachedConn
	// guard is the address check of the direct dial of the first hop, or
	// nil.
	guard     *addressGuard
	parent    *ssh.Client
	closeErr  error
	lost      error
	done      chan struct{}
	finished  chan struct{}
	clients   []*ssh.Client
	channels  []net.Conn
	progress  progress
	received  atomic.Uint64
	sent      atomic.Uint64
	moved     chan struct{}
	mu        sync.Mutex
	closed    bool
	closeOnce sync.Once
	// connectTime is the TCP connect of a direct first hop to the target (no jump, no parent,
	// not loopback), without name resolution; zero otherwise.
	connectTime time.Duration
	onKeepalive func(time.Duration)
}

// Local says whether the connection goes to a loopback address of this computer (a forward, a
// local proxy): its times are no round trips of a link.
func (c *Conn) Local() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	tc, ok := c.root.(*net.TCPConn)
	if !ok {
		return false
	}
	a, ok := tc.RemoteAddr().(*net.TCPAddr)
	return ok && a.IP.IsLoopback()
}

// SocketRTT returns the round trip that the operating system keeps for the TCP connection of a
// direct dial to the target (Linux, macOS), as ConnectTime is given: not through a jump host or a
// parent, not to a loopback address. It sends nothing. The value follows the bytes that the
// connection sent: it shows a queue of the link as it grows.
func (c *Conn) SocketRTT() (time.Duration, bool) {
	c.mu.Lock()
	direct := c.connectTime > 0
	tc, ok := c.root.(*net.TCPConn)
	c.mu.Unlock()
	if !direct || !ok {
		return 0, false
	}
	rc, err := tc.SyscallConn()
	if err != nil {
		return 0, false
	}
	return socketRTT(rc)
}

// ConnectTime returns the time of the TCP connect to the target, one round trip of the path, when
// this computer dialed the target itself over a network (no jump host, no parent, not a loopback
// address); it is zero otherwise, where it would be the first hop only.
func (c *Conn) ConnectTime() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connectTime
}

type settings struct {
	limit     time.Duration
	keepalive time.Duration
	misses    int
	// resolver resolves the host of a direct dial; nil is Go's default.
	resolver *net.Resolver
	// sampleLoopback reports keepalives of a connection to a loopback address too, for tests.
	sampleLoopback bool
}

// Received is how many bytes the target connection has received so far:
// data, answers and keepalive replies alike. A caller that sees it grow
// knows the connection is alive without sending anything.
func (c *Conn) Received() uint64 { return c.received.Load() }

// Sent is how many bytes the target connection has sent so far.
func (c *Conn) Sent() uint64 { return c.sent.Load() }

// Moved gets a signal when the target connection sent or received bytes since the last one was
// taken: a watcher of the link sleeps on it while nothing moves.
func (c *Conn) Moved() <-chan struct{} { return c.moved }

// Client returns the authenticated target client. Closing it directly leaves
// the jump connections open; call [Conn.Close] instead.
func (c *Conn) Client() *ssh.Client { return c.client }

// Dial connects every hop of route in order and returns at once when ctx
// ends. The whole route may spend at most 30 seconds waiting for its
// servers; time a prompt waits for the user does not count, so only ctx
// bounds a dial with prompts. Prompts of hops with Credentials end when Dial
// returns. Errors name the hop and wrap the cause, such as an
// [sshauth.UnknownHostError] for that hop.
//
// The returned Conn sends a keepalive every 15 seconds on its target
// connection, never on a borrowed Parent. Received data or any answer counts
// as life; after three intervals with a probe outstanding and nothing
// received, it closes the route, and [Conn.Wait] and the sessions on it
// report a lost connection ([ErrKeepaliveTimeout]). Suspended time does not
// count.
func Dial(ctx context.Context, route *Route) (*Conn, error) {
	return dial(ctx, route, settings{limit: defaultDialLimit, keepalive: keepaliveInterval, misses: keepaliveMisses})
}

func dial(ctx context.Context, route *Route, s settings) (*Conn, error) {
	if err := validate(route); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	clock := newDialClock(s.limit, func() { cancel(ErrDialTimeout) })
	defer clock.stop()
	conn := &Conn{
		parent: route.Parent, done: make(chan struct{}), finished: make(chan struct{}),
		clients:     make([]*ssh.Client, 0, len(route.Jumps)+1),
		channels:    make([]net.Conn, 0, len(route.Jumps)+1),
		onKeepalive: route.OnKeepalive,
		moved:       make(chan struct{}, 1),
	}
	result := make(chan error, 1)
	go func() { result <- conn.connect(ctx, route, clock, s.resolver) }()
	select {
	case err := <-result:
		if err != nil {
			conn.abandon()
			return nil, err
		}
		if len(route.Jumps) != 0 || route.Parent != nil {
			conn.mu.Lock()
			conn.connectTime = 0 // the first hop only
			conn.mu.Unlock()
		}
		if !s.sampleLoopback && conn.Local() {
			conn.onKeepalive = nil // a forward on this computer: its answers are no round trip of a link
		}
		go conn.keepalive(s.keepalive, s.misses)
		return conn, nil
	case <-ctx.Done():
		// Closing the native socket interrupts key exchange and unanswered
		// channel opens. The dialing goroutine releases anything opened later.
		conn.abandon()
		return nil, conn.progress.failure(route, conn.unfinished(ctx))
	}
}

// unfinished is the error of a dial that ctx ended: its cause, with what
// the address check refused when the time limit ended the TCP dial of the
// first hop.
func (c *Conn) unfinished(ctx context.Context) error {
	c.mu.Lock()
	guard, connected := c.guard, c.root != nil
	c.mu.Unlock()
	if guard == nil || connected {
		return context.Cause(ctx)
	}
	return dialFailure(ctx, guard, context.Cause(ctx))
}

// abandon closes a failed dial without waiting on a stalled parent.
func (c *Conn) abandon() {
	go func() { _ = c.Close() }()
}

func validate(route *Route) error {
	if route == nil {
		return fmt.Errorf("sshroute: route is required: %w", os.ErrInvalid)
	}
	if len(route.Jumps) > MaxHops {
		return fmt.Errorf("sshroute: a route supports at most %d jump hosts", MaxHops)
	}
	for _, hop := range append(slices.Clip(route.Jumps), route.Target) {
		if hop.Target == nil || hop.Target.Host == "" || hop.Target.Port == 0 {
			return fmt.Errorf("sshroute: every hop needs a host and nonzero port: %w", os.ErrInvalid)
		}
		if hop.Config == nil || hop.Config.HostKeyCallback == nil {
			return fmt.Errorf("sshroute: hop %q needs a client configuration that verifies host keys: %w",
				hop.Target.Label(), os.ErrInvalid)
		}
	}
	if len(route.Target.Target.ProxyJump) != 0 && len(route.Jumps) == 0 && route.Parent == nil {
		return fmt.Errorf("sshroute: target %q has ProxyJump %q; resolve it with ResolveJumps into Jumps: %w",
			route.Target.Target.Label(), strings.Join(route.Target.Target.ProxyJump, ","), os.ErrInvalid)
	}
	return nil
}

func (c *Conn) connect(ctx context.Context, route *Route, clock *dialClock, resolver *net.Resolver) error {
	hops := append(slices.Clip(route.Jumps), route.Target)
	c.progress.set(0, "connecting")
	connection, err := c.first(ctx, route.Parent, &hops[0], clock, resolver)
	if err != nil {
		return c.progress.failure(route, err)
	}
	for index := range hops {
		hop := &hops[index]
		if index == len(hops)-1 {
			// Every byte the target connection receives shows it is alive.
			connection = &countingConn{Conn: connection, received: &c.received, sent: &c.sent, moved: c.moved}
		}
		c.progress.set(index, "authenticating")
		client, handshakeErr := handshake(ctx, connection, hop, clock)
		if handshakeErr != nil {
			return c.progress.failure(route, handshakeErr)
		}
		if !c.keep(client, nil) {
			return net.ErrClosed
		}
		if index == len(hops)-1 {
			c.client = client
			return context.Cause(ctx)
		}
		// The synchronous API is safe: closing the route's first connection
		// interrupts an unanswered channel open.
		c.progress.set(index, "opening the next SSH channel")
		clock.waiting()
		connection, err = client.Dial("tcp", hops[index+1].Target.Address())
		clock.answered()
		if err != nil {
			return c.progress.failure(route, err)
		}
		if !c.keep(nil, connection) {
			return net.ErrClosed
		}
		c.progress.set(index+1, "connecting")
	}
	return nil
}

// handshake authenticates one hop. The clock runs while the client waits for
// the server and pauses while a prompt waits for the user.
func handshake(ctx context.Context, connection net.Conn, hop *Hop, clock *dialClock) (*ssh.Client, error) {
	config := hop.Config
	if hop.Credentials != nil {
		config = hop.Credentials.ForDial(ctx, config, clock)
	}
	var verified atomic.Bool
	bound := *config
	verify := config.HostKeyCallback
	bound.HostKeyCallback = func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		err := verify(hostname, remote, key)
		verified.Store(err == nil)
		return err
	}
	clock.waiting()
	defer clock.answered()
	transport, channels, requests, err := ssh.NewClientConn(connection, hop.Target.Address(), &bound)
	if err != nil {
		if verified.Load() && hop.Credentials != nil {
			if hints := hop.Credentials.Hints(); len(hints) != 0 {
				err = fmt.Errorf("%w; %s", err, strings.Join(hints, "; "))
			}
		}
		return nil, err
	}
	return ssh.NewClient(transport, channels, requests), nil
}

func (c *Conn) first(
	ctx context.Context,
	parent *ssh.Client,
	hop *Hop,
	clock *dialClock,
	resolver *net.Resolver,
) (net.Conn, error) {
	clock.waiting()
	defer clock.answered()
	address := hop.Target.Address()
	if parent != nil {
		channel, err := parent.DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		detached := detach(channel)
		if !c.keep(nil, detached) {
			return nil, net.ErrClosed
		}
		c.mu.Lock()
		c.detached = detached
		c.mu.Unlock()
		return detached, nil
	}
	dialer := net.Dialer{Resolver: resolver}
	var guard *addressGuard
	if hop.CheckAddress != nil {
		guard = &addressGuard{check: hop.CheckAddress, address: address}
		c.mu.Lock()
		c.guard = guard
		c.mu.Unlock()
	}
	// The connect begins when the socket of the last address tried is made: name resolution and
	// the addresses before it are not part of the round trip.
	began := time.Now()
	var connectAt atomic.Int64 // when the socket of the last address was made, in ns after began
	dialer.ControlContext = func(ctx context.Context, network, address string, rc syscall.RawConn) error {
		connectAt.Store(max(int64(time.Since(began)), 1))
		if guard != nil {
			return guard.control(ctx, network, address, rc)
		}
		return nil
	}
	raw, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, dialFailure(ctx, guard, err)
	}
	took := measured(time.Since(began) - time.Duration(connectAt.Load()))
	if a, ok := raw.RemoteAddr().(*net.TCPAddr); ok && !a.IP.IsLoopback() && connectAt.Load() != 0 {
		c.mu.Lock()
		c.connectTime = took
		c.mu.Unlock()
	}
	boundUnsent(raw)
	if guard != nil {
		if err = guard.connected(ctx, raw); err != nil {
			// Closed before the SSH handshake: no host key is offered.
			_ = raw.Close()
			return nil, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.Join(net.ErrClosed, raw.Close())
	}
	c.root = raw
	return raw, nil
}

// keep records a client or channel, or closes it when the route already closed.
// It never closes while holding the lock, so Close can always reach the socket.
func (c *Conn) keep(client *ssh.Client, channel net.Conn) bool {
	c.mu.Lock()
	closed := c.closed
	if !closed {
		if client != nil {
			c.clients = append(c.clients, client)
		}
		if channel != nil {
			c.channels = append(c.channels, channel)
		}
	}
	c.mu.Unlock()
	if closed {
		if client != nil {
			_ = client.Close()
		}
		if channel != nil {
			_ = channel.Close()
		}
	}
	return !closed
}

// Close releases the route in reverse order, starting with its TCP
// connection because closing a channel can block on a stalled SSH write.
// Through a Parent there is no own TCP connection, so Close waits at most two
// seconds and leaves the rest to finish when the parent answers or closes.
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		close(c.done)
		c.mu.Unlock()
		released := make(chan struct{})
		go func() {
			defer close(released)
			c.release()
		}()
		timer := time.NewTimer(closeTimeout)
		defer timer.Stop()
		select {
		case <-released:
		case <-timer.C:
			c.mu.Lock()
			c.closeErr = errors.Join(c.closeErr, errors.New(
				"sshroute: closing the route did not finish; the parent connection is not answering",
			))
			c.mu.Unlock()
		}
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

func (c *Conn) release() {
	c.mu.Lock()
	root, detached, clients, channels := c.root, c.detached, c.clients, c.channels
	c.mu.Unlock()
	var err error
	// The route's own end goes first: the TCP socket, or the detached parent
	// channel, which ends local I/O at once. Closing a client first could block
	// on a write to a stalled parent before the route's end is reached.
	if root != nil {
		err = errors.Join(err, closeError(root.Close()))
	}
	if detached != nil {
		err = errors.Join(err, closeError(detached.Close()))
	}
	for _, client := range slices.Backward(clients) {
		err = errors.Join(err, closeError(client.Close()))
	}
	for _, channel := range slices.Backward(channels) {
		err = errors.Join(err, closeError(channel.Close()))
	}
	c.mu.Lock()
	c.closeErr = errors.Join(c.closeErr, err)
	c.mu.Unlock()
}

// Wait blocks until the target connection ends. It returns nil after Close,
// [ErrKeepaliveTimeout] when keepalives went unanswered, and otherwise an
// error wrapping [ErrConnectionLost] and the cause.
func (c *Conn) Wait() error {
	err := c.client.Wait()
	<-c.finished
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.lost != nil:
		return c.lost
	case c.closed:
		return nil
	default:
		return errors.Join(ErrConnectionLost, err)
	}
}

// keepalive probes the target connection. One probe is outstanding at a
// time. Any byte received, including the probe's answer, a failure reply, or
// session data, clears the misses; each interval with a probe outstanding and
// nothing received is a miss. RFC 4254 requires an answer to every global
// request that wants one, and OpenSSH servers always answer, so an idle server
// that neither answers nor sends anything for the misses is treated as dead.
// Timers measure awake time, so a suspended laptop adds no misses.
func (c *Conn) keepalive(interval time.Duration, misses int) {
	defer close(c.finished)
	ended := make(chan struct{})
	go func() {
		_ = c.client.Wait()
		close(ended)
	}()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	var pending chan struct{}
	var seen uint64
	missed := 0
	for {
		select {
		case <-c.done:
			return
		case <-ended:
			return
		case <-pending:
			pending = nil
		case <-ticker.C:
			if received := c.received.Load(); received != seen {
				seen, missed = received, 0
			} else if pending != nil {
				missed++
			}
			if pending == nil {
				pending = make(chan struct{}, 1)
				go func(reply chan<- struct{}) {
					// Its answer, like any other received byte, counts through received.
					sent := time.Now()
					_, _, err := c.client.SendRequest(keepaliveRequest, true, nil)
					if err == nil && c.onKeepalive != nil {
						c.onKeepalive(measured(time.Since(sent)))
					}
					reply <- struct{}{}
				}(pending)
				continue
			}
			if missed >= misses {
				c.mu.Lock()
				c.lost = ErrKeepaliveTimeout
				c.mu.Unlock()
				_ = c.Close()
				return
			}
		}
	}
}

// progress records which hop a dial is working on, so every failure,
// including a timeout or cancellation, names it.
type progress struct {
	mu        sync.Mutex
	operation string
	index     int
}

func (p *progress) set(index int, operation string) {
	p.mu.Lock()
	p.index, p.operation = index, operation
	p.mu.Unlock()
}

func (p *progress) failure(route *Route, cause error) error {
	p.mu.Lock()
	index, operation := p.index, p.operation
	p.mu.Unlock()
	role, hop := "jump", route.Target
	if index >= len(route.Jumps) {
		role = "target"
	} else {
		hop = route.Jumps[index]
	}
	return fmt.Errorf("sshroute: %s %q %s: %w", role, hop.Target.Label(), operation, cause)
}

func closeError(err error) error {
	if errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrClosed) || errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrClosedPipe) {
		return nil
	}
	return err
}
