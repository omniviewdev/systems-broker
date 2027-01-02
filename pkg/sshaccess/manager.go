// Package sshaccess keeps the SSH connections of one cluster that a plugin
// reaches over SSH: at most one per node, opened when a lease needs it, shared
// by every lease on that node, and closed when the last one ends and the node
// stays idle, or when the manager closes. docs/ssh-access.md describes the
// lifetime and trust rules.
//
// Authentication, host-key trust, routes and keepalives come from the shared
// systems-broker packages (sshauth, sshconfig, sshroute). The plugin never
// accepts an unknown host key by itself: a dial that meets one fails with
// ClassHostKeyUnknown and keeps the offer, which only [Manager.Trust], called
// for a person's explicit approval, writes to the known-hosts file.
package sshaccess

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshroute"

	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// Limits of one manager.
const (
	// IdleTimeout is how long a node's connection stays open with nothing on it.
	IdleTimeout = time.Minute
	// MaxSessionsPerNode is the most leases one node connection carries:
	// eight shells and a broker, which holds a lease of its own. OpenSSH
	// allows 10 sessions per connection by default; the rest is left for the
	// short sessions of a broker's start.
	MaxSessionsPerNode = 9
	// MaxOpenNodes is the most nodes connected or connecting at once.
	MaxOpenNodes = 16
	// MaxConcurrentDials bounds handshakes in flight, below OpenSSH's
	// MaxStartups, which drops unauthenticated connections above 10.
	MaxConcurrentDials = 3
	// PendingKeyTTL is how long an offered host key can be approved.
	PendingKeyTTL = 10 * time.Minute
	// ProbeAfter is how long a connection may be quiet before a new lease
	// checks that it still answers.
	ProbeAfter = 5 * time.Second
	// ProbeTimeout is how long that check waits for the answer.
	ProbeTimeout = 10 * time.Second
	// CloseWait bounds how long Close waits for dials and connections to
	// end.
	CloseWait = 5 * time.Second
)

// State is the state of a node's SSH connection.
type State string

const (
	StateIdle           State = "idle"
	StateConnecting     State = "connecting"
	StateConnected      State = "connected"
	StateHostKeyUnknown State = "host_key_unknown"
	StateFailed         State = "failed"
	StateLost           State = "lost"
)

// Config is what a manager is built from.
type Config struct {
	// Section is the cluster's ssh section; nil means SSH is not configured.
	Section *sshsection.Section
	// Resolver tells where the nodes are.
	Resolver Resolver
	// Log receives the manager's records, never secrets or server text. Nil
	// discards them.
	Log *slog.Logger
	// Texts are the caller's words in messages.
	Texts Texts
	// Samples, when set, receives what the manager measures of each node's link with
	// the traffic that it has anyway: the TCP connect of a direct dial, the round
	// trip of its socket while it moves bytes, the answer time of each keepalive, and
	// a lost connection. Through a jump host it sends one keepalive after the dial. It
	// is called on the manager's goroutines, never under its lock, and must not block.
	// A link scheduler takes them as its samples.
	Samples func(node string, s LinkSample)
}

// Texts are the words of the calling plugin that messages use.
type Texts struct {
	// ConfigFile names the file that holds the section, as "clusters.yaml".
	ConfigFile string
	// Compare says where a person sees a node's own host key, as "the
	// node's own console (Shell > Console (API), or a local login)".
	Compare string
	// Approve says where a person approves a key, as a sentence.
	Approve string
}

// Manager owns the SSH connections of one started connection.
type Manager struct {
	ctx     context.Context
	cancel  context.CancelFunc
	samples func(node string, s LinkSample)
	// sampleLocal gives samples of loopback connections too, for tests.
	sampleLocal bool
	// connectOf reads the connect time of a new connection; nil is Conn.ConnectTime. Tests set
	// it: a connection to the loopback address of a test server has none.
	connectOf func(*sshroute.Conn) time.Duration
	// atDecision runs under m.mu when a dial ended, before its flight is decided; nil is none.
	// Tests set it to cancel a caller at that moment, without an order of sleeps.
	atDecision func()
	ssh        *sshsection.Section
	api        Resolver
	log        *slog.Logger
	texts      Texts
	dials      chan struct{}

	idleTimeout time.Duration
	maxSessions int
	maxOpen     int
	pendingTTL  time.Duration
	// probeAfter is how long a connection may be quiet before a new lease
	// asks it for one keepalive answer; probeTimeout bounds that answer.
	probeAfter   time.Duration
	probeTimeout time.Duration
	// closeWait bounds how long Close waits for dials and closes.
	closeWait time.Duration
	now       func() time.Time

	mu     sync.Mutex
	nodes  map[string]*node
	closed bool
	wg     sync.WaitGroup
}

// node is the state of one node.
type node struct {
	name     string
	current  *connection
	flight   *flight
	state    State
	endpoint *Endpoint
	failure  *Error
	pending  *pendingKey
	since    time.Time
}

// connection is one SSH connection to a node and the leases on it.
type connection struct {
	conn     *sshroute.Conn
	leases   int
	idle     *time.Timer
	lastUsed time.Time
	// alive is when the connection last showed that it answers, and
	// received what sshroute had counted then.
	alive    time.Time
	received uint64
	// ended is closed, and err set, when the connection is over.
	ended chan struct{}
	err   error
	once  sync.Once
}

// end records why c is over, once: the first cause wins. Close ends its
// connections before it closes them, so a shell that sees its connection go
// always reads that the connection was stopped, never that it was lost.
func (c *connection) end(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.ended)
	})
}

// flight is one dial that every caller waiting for the node shares.
type flight struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
	// canceled is set when every waiter left: a caller that comes later
	// starts a new dial instead of joining this one.
	canceled bool
	waiters  int
	// waiting are the waiters now, so that the dial can see under m.mu that
	// every one of them was canceled, before any of them took the lock to say so.
	waiting []*waiter
}

// waiter is one caller that waits for a dial. The flight finds it by its
// pointer: a context of a type that cannot be compared is no key.
type waiter struct {
	ctx context.Context
}

// abandoned reports whether every waiter was canceled. The caller holds m.mu.
func (f *flight) abandoned() bool {
	if len(f.waiting) == 0 {
		return false
	}
	for _, w := range f.waiting {
		if w.ctx.Err() == nil {
			return false
		}
	}
	return true
}

// leave takes w out of the waiters. The caller holds m.mu.
func (f *flight) leave(w *waiter) {
	if i := slices.Index(f.waiting, w); i >= 0 {
		f.waiting = slices.Delete(f.waiting, i, i+1)
	}
}

type pendingKey struct {
	unknown *sshauth.UnknownHostError
	key     HostKey
	at      time.Time
}

// ErrClosed is the cause of a lease's end when its manager closed.
var ErrClosed = errors.New("sshaccess: the connection was stopped")

// errNoResolver refuses a Config without a Resolver.
var errNoResolver = errors.New("sshaccess: Config.Resolver is required")

// NewManager builds the manager of a started connection. It connects to
// nothing until a lease is acquired. A Config without a Resolver is an
// error.
func NewManager(cfg *Config) (*Manager, error) {
	if cfg.Resolver == nil {
		return nil, errNoResolver
	}
	ctx, cancel := context.WithCancel(context.Background())
	logger := cfg.Log
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Manager{
		ctx: ctx, cancel: cancel, ssh: cfg.Section, api: cfg.Resolver, texts: cfg.Texts, log: logger,
		samples:     cfg.Samples,
		dials:       make(chan struct{}, MaxConcurrentDials),
		idleTimeout: IdleTimeout, maxSessions: MaxSessionsPerNode, maxOpen: MaxOpenNodes, pendingTTL: PendingKeyTTL,
		probeAfter: ProbeAfter, probeTimeout: ProbeTimeout, closeWait: CloseWait,
		now:   time.Now,
		nodes: map[string]*node{},
	}, nil
}

// Lease is a share of a node's SSH connection. A shell opens its session
// channel on Client and releases the lease when it ends; a broker can later
// do the same, so one connection serves both. The connection closes once no
// lease holds it and it stays idle.
type Lease struct {
	m    *Manager
	n    *node
	c    *connection
	once sync.Once
}

// Client is the authenticated SSH client. Never close it: other leases use it.
func (l *Lease) Client() *ssh.Client { return l.c.conn.Client() }

// Ended is closed when the connection is over: lost, closed for being idle
// after the last release, or stopped with the manager.
func (l *Lease) Ended() <-chan struct{} { return l.c.ended }

// Err is why the connection ended, or nil while it lasts: ErrClosed after
// the manager closed, else an *Error of ClassConnectionLost.
func (l *Lease) Err() error {
	select {
	case <-l.c.ended:
		return l.c.err
	default:
		return nil
	}
}

// Release gives the lease back. It is safe to call more than once.
func (l *Lease) Release() {
	l.once.Do(func() { l.m.release(l.n, l.c) })
}

// Acquire returns a lease on node's connection, dialing it when there is
// none. Callers waiting for the same node share one dial. A dial runs as
// long as anyone waits for it; when ctx ends and nobody else waits, the dial
// stops. Errors are *Error, or ctx's error.
func (m *Manager) Acquire(ctx context.Context, name string) (*Lease, error) {
	if m.ssh == nil {
		return nil, m.notConfigured(name)
	}
	if !sshsection.ValidNodeName(name) {
		return nil, newError(
			ClassInvalidNode,
			name,
			"Invalid node",
			"The node name is not valid.",
			"Open the shell from a node of the cluster.",
			false,
			nil,
		)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var probed *connection
	for {
		if m.closed {
			return nil, closedError(name)
		}
		n := m.node(name)
		c := n.current
		if c == nil {
			if err := m.await(ctx, n); err != nil {
				return nil, err
			}
			continue
		}
		if c != probed && m.quiet(c) {
			if err := m.probe(ctx, n, c); err != nil {
				return nil, err
			}
			probed = c
			continue
		}
		return m.lease(n, c)
	}
}

// lease takes a share of c. The caller holds m.mu.
func (m *Manager) lease(n *node, c *connection) (*Lease, error) {
	if c.leases >= m.maxSessions {
		return nil, newError(
			ClassSessionLimit,
			n.name,
			"Too many shells on this node",
			"The plugin opens at most "+strconv.Itoa(
				m.maxSessions,
			)+" sessions on one node's SSH connection: shells, and a broker when one runs.",
			"Close another shell on "+n.name+", then try again.",
			true,
			nil,
		)
	}
	c.leases++
	c.lastUsed = m.now()
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	return &Lease{m: m, n: n, c: c}, nil
}

// await joins the dial of n, starting one when there is none, and waits
// for it. It returns nil when the caller should look again: the dial
// connected, or it stopped because its earlier waiters left while this
// caller still waits. The caller holds m.mu; await releases it while it
// waits.
func (m *Manager) await(ctx context.Context, n *node) error {
	f := n.flight
	if f == nil || f.canceled {
		if err := m.makeRoom(n); err != nil {
			return err
		}
		f = m.start(n)
	}
	f.waiters++
	w := &waiter{ctx: ctx}
	f.waiting = append(f.waiting, w)
	m.mu.Unlock()
	select {
	case <-f.done:
	case <-ctx.Done():
	}
	m.mu.Lock()
	f.waiters--
	f.leave(w)
	if err := ctx.Err(); err != nil {
		// The caller that canceled gets the cancel, whatever the dial did
		// meanwhile: when both are ready, chance must not decide.
		select {
		case <-f.done:
		default:
			// Stop the dial if nobody else waits for it.
			if f.waiters == 0 {
				f.canceled = true
				f.cancel()
			}
		}
		return err
	}
	if _, failed := errors.AsType[*Error](f.err); failed {
		return f.err
	}
	return nil
}

// makeRoom closes the least recently used idle connection when the manager
// is at its limit of open nodes. The node to dial does not count: a
// canceled dial of it is replaced by the new one. The caller holds m.mu.
func (m *Manager) makeRoom(dialing *node) error {
	name := dialing.name
	open := 0
	var oldest *node
	for _, n := range m.nodes {
		if n == dialing || n.current == nil && n.flight == nil {
			continue
		}
		open++
		if c := n.current; c != nil && c.leases == 0 && (oldest == nil || c.lastUsed.Before(oldest.current.lastUsed)) {
			oldest = n
		}
	}
	if open < m.maxOpen {
		return nil
	}
	if oldest == nil {
		return newError(ClassTooManyNodes, name, "Too many nodes open",
			"The plugin keeps at most "+strconv.Itoa(m.maxOpen)+" node connections open, and every one has a shell.",
			"Close the shells on another node, then try again.", true, nil)
	}
	m.drop(oldest, StateIdle)
	return nil
}

// quiet reports whether c has shown no life for probeAfter: no data and no
// answer received since it last did. Bytes received since the last look
// are life, so a busy connection is never probed. The caller holds m.mu.
func (m *Manager) quiet(c *connection) bool {
	if received := c.conn.Received(); received != c.received {
		c.received, c.alive = received, m.now()
		return false
	}
	return m.now().Sub(c.alive) >= m.probeAfter
}

// probe asks a quiet connection for one keepalive answer before a new lease
// trusts it. An answer, or any bytes that arrive meanwhile, is life. No
// life within probeTimeout is this caller's failure alone: the connection
// and its leases stay until sshroute's keepalive rule ends it, so a slow
// link never loses its shells to a probe. The caller holds m.mu; probe
// releases it while it waits.
func (m *Manager) probe(ctx context.Context, n *node, c *connection) error {
	client, before := c.conn.Client(), c.conn.Received()
	answered := make(chan error, 1)
	m.mu.Unlock()
	go func() {
		sent := time.Now()
		_, _, err := client.SendRequest(keepaliveRequest, true, nil)
		if err == nil {
			m.sampleOf(n.name, c, LinkSample{Kind: SampleKeepalive, Time: time.Since(sent)})
		}
		answered <- err
	}()
	alive := m.waitForLife(ctx, c, before, answered)
	m.mu.Lock()
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case alive:
		c.alive, c.received = m.now(), c.conn.Received()
		return nil
	case n.current != c:
		// The connection ended meanwhile; the caller looks again.
		return nil
	}
	m.log.WarnContext(ctx, "ssh connection not answering", "node", n.name)
	return newError(ClassNotAnswering, n.name, "Node not answering",
		"The SSH connection to "+n.name+" has not answered for "+m.probeTimeout.String()+
			". It may be lost; its shells stay open until keepalives decide, within about a minute.",
		"Try again in a minute.", true, errNoAnswer)
}

// waitForLife waits up to probeTimeout for an answer or for received bytes,
// and reports whether either came. A failed request is no answer: it waits
// on, for the end of c or the full time. It returns false when ctx or c
// ends.
func (m *Manager) waitForLife(ctx context.Context, c *connection, before uint64, answered <-chan error) bool {
	timer := time.NewTimer(m.probeTimeout)
	defer timer.Stop()
	tick := time.NewTicker(probeTick)
	defer tick.Stop()
	for {
		select {
		case err := <-answered:
			if err == nil {
				return true
			}
			// The request failed: the connection is ending, or the send
			// failed for another reason. Either the end comes, and the
			// caller dials again, or the full wait decides.
			answered = nil
		case <-tick.C:
			if c.conn.Received() != before {
				return true
			}
		case <-timer.C:
			return false
		case <-c.ended:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

// probeTick is how often a probe looks for received bytes.
const probeTick = 50 * time.Millisecond

// keepaliveRequest is OpenSSH's keepalive. Any answer, even a refusal,
// shows the connection is alive.
const keepaliveRequest = "keepalive@openssh.com"

// errNoAnswer is the cause of a probe that got no life in time.
var errNoAnswer = errors.New("sshaccess: no answer to a keepalive")

// drop detaches n's connection and closes it in the background. The caller
// holds m.mu.
func (m *Manager) drop(n *node, state State) {
	c := n.current
	n.current, n.state, n.since = nil, state, m.now()
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	m.wg.Go(func() { _ = c.conn.Close() })
}

func (m *Manager) node(name string) *node {
	n := m.nodes[name]
	if n == nil {
		n = &node{name: name, state: StateIdle, since: m.now()}
		m.nodes[name] = n
	}
	return n
}

// start begins the dial of n. The caller holds m.mu.
// connectSample returns the connect time of the new connection of f to give as a sample, or zero:
// only a dial that succeeded and that a caller still waits for gives one. The caller holds m.mu.
func (m *Manager) connectSample(f *flight, conn *sshroute.Conn, err error) time.Duration {
	switch {
	case err != nil || m.samples == nil || f.canceled || f.abandoned():
		return 0
	case m.connectOf != nil:
		return m.connectOf(conn)
	}
	return conn.ConnectTime()
}

// decisionHook runs atDecision, if a test set it. The caller holds m.mu.
func (m *Manager) decisionHook() {
	if m.atDecision != nil {
		m.atDecision()
	}
}

// giveConnect gives a connect time of node as a sample; zero is none.
func (m *Manager) giveConnect(node string, d time.Duration) {
	if d > 0 {
		m.sample(node, LinkSample{Kind: SampleConnect, Time: d})
	}
}

func (m *Manager) start(n *node) *flight {
	ctx, cancel := context.WithCancel(m.ctx)
	f := &flight{done: make(chan struct{}), cancel: cancel}
	n.flight, n.state, n.since = f, StateConnecting, m.now()
	m.wg.Go(func() {
		started := m.now()
		conn, endpoint, err := m.dial(ctx, n.name)
		cancel()
		// The connect is a sample only of a dial that a caller still waits for, given after the
		// lock: an attempt that every caller left says nothing that anyone asked for.
		var connect time.Duration
		defer func() { m.giveConnect(n.name, connect) }()
		m.mu.Lock()
		defer m.mu.Unlock()
		defer close(f.done)
		m.decisionHook()
		if n.flight != f {
			// A later dial replaced this canceled one and owns the node.
			if err == nil {
				m.wg.Go(func() { _ = conn.Close() })
			}
			f.err = context.Canceled
			return
		}
		n.flight, n.since = nil, m.now()
		if endpoint != nil {
			n.endpoint = endpoint
		}
		switch {
		case err == nil && m.closed:
			m.wg.Go(func() { _ = conn.Close() })
			err = closedError(n.name)
		case err != nil && m.closed:
			err = closedError(n.name)
		case err != nil && (f.canceled || f.abandoned()):
			// Every waiter left before the dial ended, so its failure is
			// nobody's: a dial can fail after its last caller canceled and
			// before it sees that cancel.
			if failure, found := errors.AsType[*Error](err); found {
				m.log.Debug("ssh connect failed after its last caller left",
					"node", n.name, "error_class", string(failure.Class))
			}
			err = context.Canceled
		}
		f.err = err
		connect = m.connectSample(f, conn, err)
		m.record(n, conn, err, started)
	})
	return f
}

// record sets the state of n after its dial ended with conn or err. The
// caller holds m.mu.
func (m *Manager) record(n *node, conn *sshroute.Conn, err error, started time.Time) {
	var failure *Error
	switch {
	case err == nil:
		c := &connection{
			conn:     conn,
			lastUsed: m.now(),
			alive:    m.now(),
			received: conn.Received(),
			ended:    make(chan struct{}),
		}
		n.current, n.state, n.failure, n.pending = c, StateConnected, nil, nil
		m.idleLater(n, c)
		m.wg.Go(func() { m.watch(n, c) })
		if m.samples != nil {
			m.wg.Go(func() { m.watchLink(n.name, c) })
		}
		m.log.Info("ssh connected", "node", n.name, "duration_ms", m.now().Sub(started).Milliseconds())
	case errors.As(err, &failure):
		n.failure, n.state = failure, StateFailed
		if failure.Class == ClassClosed {
			n.state = StateIdle
		}
		var unknown *sshauth.UnknownHostError
		if failure.Class == ClassHostKeyUnknown && failure.HostKey != nil && errors.As(err, &unknown) {
			n.state = StateHostKeyUnknown
			n.pending = &pendingKey{unknown: unknown, key: *failure.HostKey, at: m.now()}
		}
		m.log.Warn("ssh connect failed", "node", n.name, "error_class", string(failure.Class))
	default:
		// The dial stopped because every waiter left.
		n.state = StateIdle
		m.log.Debug("ssh connect canceled", "node", n.name)
	}
}

// watch records the end of c: a keepalive timeout, a lost connection, or
// the close it was given.
func (m *Manager) watch(n *node, c *connection) {
	err := c.conn.Wait()
	var lost *Error
	defer func() { // after the lock is given back
		if lost != nil {
			m.sampleOf(n.name, c, LinkSample{Kind: SampleLost})
		}
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.closed:
		c.end(ErrClosed)
	case err != nil:
		message := "The SSH connection to " + n.name + " was lost."
		if errors.Is(err, sshroute.ErrKeepaliveTimeout) {
			message = "The SSH connection to " + n.name + " was lost: it stopped answering keepalives."
		}
		lost = newError(ClassConnectionLost, n.name, "Connection lost", message, "Open the shell again.", true, err)
		c.end(lost)
	default:
		c.end(
			newError(
				ClassConnectionLost,
				n.name,
				"Connection closed",
				"The SSH connection to "+n.name+" was closed.",
				"Open the shell again.",
				true,
				nil,
			),
		)
	}
	if n.current != c {
		return
	}
	n.current, n.since = nil, m.now()
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	if lost != nil {
		n.state, n.failure = StateLost, lost
		m.log.Warn("ssh connection lost", "node", n.name, "keepalive", errors.Is(err, sshroute.ErrKeepaliveTimeout))
		return
	}
	n.state = StateIdle
}

func (m *Manager) release(n *node, c *connection) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.leases--
	c.lastUsed = m.now()
	if n.current == c && c.leases == 0 && !m.closed {
		m.idleLater(n, c)
	}
}

// idleLater closes c after the idle timeout unless a lease takes it first.
// The caller holds m.mu.
func (m *Manager) idleLater(n *node, c *connection) {
	if c.idle != nil {
		c.idle.Stop()
	}
	c.idle = time.AfterFunc(m.idleTimeout, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if n.current == c && c.leases == 0 && !m.closed {
			m.log.Debug("ssh connection idle, closing", "node", n.name)
			m.drop(n, StateIdle)
		}
	})
}

// Close ends every dial and connection, and with them every shell on them,
// and waits until they are gone, at most CloseWait: a Resolver that ignores
// its context can keep its dial past that, and the dial then closes what it
// opened. Later calls do the same wait.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		m.waitClosed()
		return
	}
	m.closed = true
	m.cancel()
	for _, n := range m.nodes {
		if n.current != nil {
			n.current.end(ErrClosed)
			m.drop(n, StateIdle)
		}
		n.pending = nil
	}
	m.mu.Unlock()
	m.waitClosed()
}

func (m *Manager) waitClosed() {
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	timer := time.NewTimer(m.closeWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		m.log.WarnContext(m.ctx, "ssh close did not finish in time")
	}
}
