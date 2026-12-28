// Package nodebroker runs the systems broker on the nodes of a cluster for a
// program that reaches them with pkg/sshaccess: at most one broker per node,
// over the node's shared SSH connection, started when a view first needs it
// and closed when no view used it for a while. A failed start is tried again
// only after a delay, or, when a retry would only repeat it, when the person
// asks. The program gives the broker's grants, the embedded build and the
// words that name its own configuration; this package names no program.
package nodebroker

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/sshaccess"
	"github.com/omniviewdev/systems-broker/pkg/sshsection"
)

// Limits of the brokers of one cluster.
const (
	// IdleTimeout closes a broker that no view has used for this long.
	IdleTimeout = 5 * time.Minute
	// MaxOpen is the most brokers running at once; above it the least
	// recently used idle one closes.
	MaxOpen = 8
	// MaxStarts is the most brokers starting at once: each uploads the
	// broker and runs on one of the node's SSH sessions.
	MaxStarts = 3
	// startTimeout bounds the SSH dial, upload and handshake of one start.
	startTimeout = 2 * time.Minute
)

// retryDelay is the wait after failures failed starts in a row before a view
// may start the broker again: 5 s, 15 s, 1 min, then 5 min. A start that a
// retry would only repeat (a refused login or key, a failed upload) waits
// for the person's Retry instead.
func retryDelay(failures int) time.Duration {
	delays := [...]time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 5 * time.Minute}
	return delays[min(failures, len(delays))-1]
}

// State is what a person sees of a node's broker.
type State string

const (
	// Off means that the cluster's ssh section does not set broker.enabled.
	Off State = "off"
	// NotBundled means that this build of the program has no broker.
	NotBundled State = "not_bundled"
	// Idle means not running; it starts when a view needs it.
	Idle State = "idle"
	// Starting means being uploaded and started.
	Starting State = "starting"
	// Ready means running.
	Ready State = "ready"
	// Failed means that the last start failed; Failure says why.
	Failed State = "failed"
	// Lost means that it stopped while running; Failure says why.
	Lost State = "lost"
)

// Status is the state of one node's broker.
type Status struct {
	Since   time.Time
	RetryAt time.Time // when a view may start the broker again after Failure
	Failure *sshaccess.Error
	State   State
	Version string
	// NeedsRetry: Failure would only repeat; nothing starts the broker until
	// the person asks with Retry.
	NeedsRetry bool
}

// Class values of the broker's own failures, next to sshaccess's.
const (
	ClassOff        sshaccess.Class = "broker_off"
	ClassNotBundled sshaccess.Class = "broker_not_bundled"
	ClassCache      sshaccess.Class = "broker_cache"
	ClassStart      sshaccess.Class = "broker_start_failed"
	ClassLost       sshaccess.Class = "broker_lost"
	ClassLimit      sshaccess.Class = "broker_limit"
	ClassClosed     sshaccess.Class = "broker_closed"
)

// Grants are the broker's optional read authority. Each is off unless the
// program sets it; the broker gets nothing else: no filesystem roots, no
// service or process control, no package authority and no remote cache.
type Grants struct {
	ProcessInventory bool
	DriveTopology    bool
}

// Texts are the program's words in the failures of its brokers. Each is a
// whole sentence.
type Texts struct {
	// Enable says how a person turns the broker on, as "Set broker:
	// {enabled: true} in the cluster's ssh section in clusters.yaml and
	// restart the program."
	Enable string
	// Install says how to get a build with the broker, as "Install a
	// release, or build it with make broker."
	Install string
	// Closed says that the program's connection to the cluster stopped, and
	// Reconnect what to do then.
	Closed    string
	Reconnect string
}

// Config is what New needs.
type Config struct {
	// SSH is the cluster's shared SSH connections; a broker runs on a lease.
	SSH *sshaccess.Manager
	// Section is the cluster's ssh section. Without broker.enabled every
	// Acquire fails with ClassOff.
	Section *sshsection.Section
	// Source is the broker this program embeds.
	Source *Source
	// Log takes the records of starts and losses; nil discards them.
	Log *slog.Logger
	// Owner names the program in its broker sessions, as "example-program";
	// bootstrap's cleanup of stale sessions never touches another owner's.
	// It has 1 to 39 ASCII letters, digits, hyphens or underscores.
	Owner string
	// Cluster names the cluster in the owner of its sessions.
	Cluster string
	// Texts are the program's sentences; none may be empty.
	Texts  Texts
	Grants Grants
}

// maxOwnerBytes leaves room for the hash that OwnerID adds, within the 64
// bytes that bootstrap permits.
const maxOwnerBytes = 39

// check refuses what a program can only get wrong in its source code.
func (c *Config) check() error {
	valid := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
	}
	if c.Owner == "" || len(c.Owner) > maxOwnerBytes ||
		strings.ContainsFunc(c.Owner, func(r rune) bool { return !valid(r) }) {
		return fmt.Errorf("nodebroker: Owner %q needs 1 to %d ASCII letters, digits, hyphens or underscores",
			c.Owner, maxOwnerBytes)
	}
	if c.Texts.Enable == "" || c.Texts.Install == "" || c.Texts.Closed == "" || c.Texts.Reconnect == "" {
		return errors.New("nodebroker: every sentence of Texts is required")
	}
	return nil
}

// conn is a running broker: its client, and its end.
type conn interface {
	Client() *client.Client
	// Done is closed when the broker or its transport ended.
	Done() <-chan struct{}
	Close()
}

// openFunc starts the broker of node over lease. life bounds the broker's
// whole run; ctx bounds the start.
type openFunc func(ctx, life context.Context, node string, lease *sshaccess.Lease) (conn, string, error)

// Brokers runs at most one broker per node of a cluster, over the node's
// shared SSH connection: started when a view first needs it, by one start
// that every waiting view shares, and closed when no view used it for
// IdleTimeout, when its SSH connection ends, or with Close. A broker's
// failures are only its own views' failures.
type Brokers struct {
	ctx    context.Context
	cancel context.CancelFunc
	ssh    *sshaccess.Manager
	open   openFunc
	// bundled reports whether this build has the broker.
	bundled func() error
	log     *slog.Logger
	starts  chan struct{}
	now     func() time.Time
	nodes   map[string]*node
	texts   Texts
	wg      sync.WaitGroup
	idle    time.Duration
	maxOpen int
	mu      sync.Mutex
	off     bool
	closed  bool
}

type node struct {
	current *session
	start   *start
	// failure is the last start's failure, kept until its retry time or the
	// person's Retry; failures counts the failed starts in a row.
	failure  error
	name     string
	status   Status
	failures int
}

type session struct {
	conn     conn
	lastUsed time.Time
	lease    *sshaccess.Lease
	cancel   context.CancelFunc
	idle     *time.Timer
	// memo holds what views keep about this broker run, such as the last
	// sample that rates are measured from; it ends with the run.
	memo  sync.Map
	users int
	ended bool
}

type start struct {
	err  error
	done chan struct{}
	// cancel ends the start when its last waiting caller left; canceled
	// is then set, and a new caller waits for the end and starts anew.
	cancel   context.CancelFunc
	waiters  int
	canceled bool
}

// New builds the brokers of a cluster. It starts nothing. It panics when Owner
// or Texts are not valid: a program sets them in its source code.
func New(c *Config) *Brokers {
	if err := c.check(); err != nil {
		panic(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	log := c.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	b := &Brokers{
		ctx: ctx, cancel: cancel, ssh: c.SSH, log: log, texts: c.Texts,
		off:  c.Section == nil || !c.Section.Broker.Enabled,
		idle: IdleTimeout, maxOpen: MaxOpen, starts: make(chan struct{}, MaxStarts), now: time.Now,
		nodes: map[string]*node{},
	}
	if c.Source != nil {
		b.bundled = c.Source.Bundled
	} else {
		b.bundled = func() error { return ErrNotBundled }
	}
	section, source, grants, owner, cluster := c.Section, c.Source, c.Grants, c.Owner, c.Cluster
	b.open = func(ctx, life context.Context, node string, lease *sshaccess.Lease) (conn, string, error) {
		return b.deploy(ctx, life, node, OwnerID(owner, cluster, node, section.NodeUser(node)), source, grants, lease)
	}
	return b
}

// Lease is a share of a node's running broker.
type Lease struct {
	b    *Brokers
	n    *node
	s    *session
	once sync.Once
}

// Client is the broker client. Never close it: other views use it.
func (l *Lease) Client() *client.Client { return l.s.conn.Client() }

// Memo is a store for this broker run: values kept here are gone when the
// broker stops, so a new run starts without old baselines.
func (l *Lease) Memo() *sync.Map { return &l.s.memo }

// Release gives the lease back. It is safe to call more than once.
func (l *Lease) Release() { l.once.Do(func() { l.b.release(l.n, l.s) }) }

// Acquire returns a lease on node's broker, starting it when none runs.
// Callers that wait for the same node share one start. Errors are
// *sshaccess.Error, or ctx's error.
func (b *Brokers) Acquire(ctx context.Context, node string) (*Lease, error) {
	if b.off {
		return nil, b.offError(node)
	}
	if !sshsection.ValidNodeName(node) {
		return nil, brokerError(
			sshaccess.ClassInvalidNode,
			node,
			"Invalid node",
			"The node name is not valid.",
			"",
			false,
			nil,
		)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for {
		if b.closed {
			return nil, b.closedError(node)
		}
		n := b.node(node)
		if lease := b.share(n); lease != nil {
			return lease, nil
		}
		f := n.start
		if f != nil && f.canceled {
			// Every caller of this start left: it ends for nobody. A new
			// caller starts again once it has wound down.
			if err := b.unlockedUntil(ctx, f.done); err != nil {
				return nil, err
			}
			continue
		}
		if f == nil {
			var err error
			if f, err = b.startFor(n); err != nil {
				return nil, err
			}
		}
		if err := b.await(ctx, f); err != nil {
			return nil, err
		}
	}
}

// share is a lease on n's running broker, or nil when none runs. The caller
// holds b.mu.
func (b *Brokers) share(n *node) *Lease {
	s := n.current
	if s == nil || s.ended {
		return nil
	}
	s.users++
	s.lastUsed = b.now()
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	return &Lease{b: b, n: n, s: s}
}

// unlockedUntil lets go of b.mu until done is closed or ctx ends, and
// returns ctx's error. The caller holds b.mu.
func (b *Brokers) unlockedUntil(ctx context.Context, done <-chan struct{}) error {
	b.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	b.mu.Lock()
	return ctx.Err()
}

// startFor begins n's broker unless its last failure still holds. The
// caller holds b.mu.
func (b *Brokers) startFor(n *node) (*start, error) {
	if n.failure != nil && (n.status.NeedsRetry || b.now().Before(n.status.RetryAt)) {
		return nil, n.failure
	}
	if err := b.makeRoom(n); err != nil {
		return nil, err
	}
	return b.begin(n), nil
}

// await waits for f with the other callers of the start. A caller whose ctx
// ends leaves; the last to leave ends the start. The caller holds b.mu.
func (b *Brokers) await(ctx context.Context, f *start) error {
	f.waiters++
	_ = b.unlockedUntil(ctx, f.done)
	f.waiters--
	select {
	case <-f.done:
		return f.err
	default:
		// The start goes on while another caller waits for it.
		if f.waiters == 0 {
			f.cancel()
			f.canceled = true
		}
		return ctx.Err()
	}
}

// Status is the state of node's broker. It starts nothing.
func (b *Brokers) Status(node string) Status {
	if b.off {
		return Status{State: Off}
	}
	if err := b.bundled(); err != nil {
		return Status{State: NotBundled, Failure: b.notBundled(node, err)}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.nodes[node]; ok {
		return n.status
	}
	return Status{State: Idle}
}

// Retry lets the next view start node's broker after a failed start, at
// once: the person asked for it.
func (b *Brokers) Retry(node string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.nodes[node]; ok && n.failure != nil {
		n.failure, n.failures = nil, 0
		n.status = Status{State: Idle, Since: b.now()}
	}
}

// Close stops every broker and start, and waits until they are gone.
func (b *Brokers) Close() {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		b.wg.Wait()
		return
	}
	b.closed = true
	b.cancel()
	for _, n := range b.nodes {
		if s := n.current; s != nil {
			b.end(n, s, Idle, nil)
		}
	}
	b.mu.Unlock()
	b.wg.Wait()
}

func (b *Brokers) node(name string) *node {
	n := b.nodes[name]
	if n == nil {
		n = &node{name: name, status: Status{State: Idle, Since: b.now()}}
		b.nodes[name] = n
	}
	return n
}

// makeRoom closes the least recently used idle broker when MaxOpen run. The
// caller holds b.mu.
func (b *Brokers) makeRoom(starting *node) error {
	open := 0
	var oldest *node
	for _, n := range b.nodes {
		if n == starting || (n.current == nil || n.current.ended) && n.start == nil {
			continue
		}
		open++
		if s := n.current; s != nil && !s.ended && s.users == 0 &&
			(oldest == nil || s.lastUsed.Before(oldest.current.lastUsed)) {
			oldest = n
		}
	}
	if open < b.maxOpen {
		return nil
	}
	if oldest == nil {
		return brokerError(ClassLimit, starting.name, "Too many brokers running",
			"At most "+strconv.Itoa(b.maxOpen)+" brokers run in one cluster, and every one is in use.",
			"Close the views of another node, then try again.", true, nil)
	}
	b.end(oldest, oldest.current, Idle, nil)
	return nil
}

// begin starts n's broker in the background. The caller holds b.mu.
func (b *Brokers) begin(n *node) *start {
	ctx, cancel := context.WithTimeout(b.ctx, startTimeout)
	f := &start{done: make(chan struct{}), cancel: cancel}
	n.start, n.status = f, Status{State: Starting, Since: b.now()}
	b.wg.Go(func() {
		defer cancel()
		session, version, err := b.run(ctx, n.name)
		b.mu.Lock()
		defer b.mu.Unlock()
		defer close(f.done)
		n.start = nil
		if err == nil && b.closed {
			session.conn.Close()
			session.cancel()
			session.lease.Release()
			err = b.closedError(n.name)
		}
		if err != nil {
			f.err = err
			if b.closed || errors.Is(err, context.Canceled) {
				n.status = Status{State: Idle, Since: b.now()}
				return
			}
			b.failed(n, err)
			return
		}
		n.failure, n.failures = nil, 0
		session.lastUsed = b.now()
		n.current, n.status = session, Status{State: Ready, Since: b.now(), Version: version}
		b.idleLater(n, session)
		b.wg.Go(func() { b.watch(n, session) })
		b.log.InfoContext(b.ctx, "broker started", "node", n.name, "version", version)
	})
	return f
}

// failed keeps a start's failure and when a view may start again. The
// caller holds b.mu.
func (b *Brokers) failed(n *node, err error) {
	n.failures++
	failure, _ := errors.AsType[*sshaccess.Error](err)
	n.failure = err
	n.status = Status{State: Failed, Since: b.now(), Failure: failure, NeedsRetry: !passing(err)}
	if !n.status.NeedsRetry {
		n.status.RetryAt = b.now().Add(retryDelay(n.failures))
	}
	if failure != nil && failure.Class == ClassNotBundled {
		n.status.State = NotBundled
	}
	b.log.WarnContext(b.ctx, "broker start failed", "node", n.name, "error_class", string(classOf(err)),
		"needs_retry", n.status.NeedsRetry)
}

// passing reports whether a failed start may pass by itself: the network,
// a busy node or a broker that did not come up. A refused login or host key,
// a missing passphrase, a failed upload, a node that cannot run the broker
// (it answered as another system or architecture, or has no sha256sum or
// shasum, which ends the deployment as it prepares the upload) and every
// failure not known to pass would only repeat, and wait for the person. A
// discovery that failed in transport may pass.
func passing(err error) bool {
	e, ok := errors.AsType[*sshaccess.Error](err)
	if !ok {
		return false
	}
	//nolint:exhaustive // Every other class would only repeat, so it waits for the person.
	switch e.Class {
	case sshaccess.ClassNetwork, sshaccess.ClassConnectionLost, sshaccess.ClassNotAnswering,
		sshaccess.ClassSessionLimit, sshaccess.ClassTooManyNodes, ClassLimit:
		return true
	case ClassStart:
		if _, refused := errors.AsType[*client.Error](err); refused {
			return false
		}
		stage, staged := errors.AsType[*bootstrap.Error](err)
		switch {
		case !staged:
			return true
		case stage.Stage == "discovery":
			// Only a node that answered as another platform repeats; a
			// session refused or lost on the way may pass.
			return !errors.Is(err, bootstrap.ErrUnsupportedTarget)
		case stage.Stage == "selection":
			return false
		default:
			return stageWords(stage.Stage) != stageWords("upload")
		}
	default:
		return false
	}
}

// run starts the broker of node: an SSH lease, then the deployment over it.
// ctx bounds the start; it ends when the start's callers all left.
func (b *Brokers) run(ctx context.Context, node string) (*session, string, error) {
	if err := b.bundled(); err != nil {
		return nil, "", b.notBundled(node, err)
	}
	select {
	case b.starts <- struct{}{}:
		defer func() { <-b.starts }()
	case <-b.ctx.Done():
		return nil, "", b.closedError(node)
	case <-ctx.Done():
		return nil, "", context.Canceled
	}
	ended := func(err error) error {
		switch {
		case b.ctx.Err() != nil:
			return b.closedError(node)
		case errors.Is(ctx.Err(), context.Canceled):
			return context.Canceled
		default:
			return err
		}
	}
	lease, err := b.ssh.Acquire(ctx, node)
	if err != nil {
		return nil, "", ended(err)
	}
	// Until it is up, the broker ends with the start: at its deadline, or
	// when its callers all left.
	life, stop := context.WithCancel(b.ctx)
	unlink := context.AfterFunc(ctx, stop)
	running, version, err := b.open(ctx, life, node, lease)
	if err == nil && !unlink() {
		running.Close()
		err = ctx.Err()
	}
	if err != nil {
		stop()
		lease.Release()
		return nil, "", ended(err)
	}
	return &session{conn: running, lease: lease, cancel: stop}, version, nil
}

// watch ends s when the broker or its SSH connection ends.
func (b *Brokers) watch(n *node, s *session) {
	var failure *sshaccess.Error
	select {
	case <-s.conn.Done():
		failure = brokerError(ClassLost, n.name, "Broker stopped",
			"The broker on "+n.name+" stopped.", "Open the view again to start it again.", true, nil)
	case <-s.lease.Ended():
		failure = brokerError(
			ClassLost,
			n.name,
			"Broker stopped",
			"The SSH connection to "+n.name+" ended, and the broker with it.",
			"Open the view again.",
			true,
			s.lease.Err(),
		)
	case <-b.ctx.Done():
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.ended || b.closed {
		return
	}
	b.log.WarnContext(b.ctx, "broker lost", "node", n.name)
	b.end(n, s, Lost, failure)
}

// end stops s and records state. The caller holds b.mu.
func (b *Brokers) end(n *node, s *session, state State, failure *sshaccess.Error) {
	if s.ended {
		return
	}
	s.ended = true
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	if n.current == s {
		n.current = nil
		n.status = Status{State: state, Since: b.now(), Failure: failure}
	}
	b.wg.Go(func() {
		s.conn.Close()
		s.cancel()
		s.lease.Release()
	})
}

func (b *Brokers) release(n *node, s *session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s.users--
	s.lastUsed = b.now()
	if s.users == 0 && !s.ended && !b.closed {
		b.idleLater(n, s)
	}
}

// idleLater closes s after the idle timeout unless a lease takes it first.
// The caller holds b.mu.
func (b *Brokers) idleLater(n *node, s *session) {
	if s.idle != nil {
		s.idle.Stop()
	}
	s.idle = time.AfterFunc(b.idle, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if s.users == 0 && !s.ended && !b.closed {
			b.log.DebugContext(b.ctx, "broker idle, closing", "node", n.name)
			b.end(n, s, Idle, nil)
		}
	})
}

// OwnerID names program's broker sessions of one cluster, node and account
// on the node, so that bootstrap's cleanup of stale sessions never touches
// another program's.
func OwnerID(program, cluster, node, user string) string {
	digest := sha256.Sum256([]byte(cluster + "\x00" + node + "\x00" + user))
	return program + "-" + hex.EncodeToString(digest[:12])
}

// deploy writes the bundled broker over lease's SSH client and dials it,
// with grants and no other authority.
func (b *Brokers) deploy(ctx, life context.Context, node, owner string, source *Source, grants Grants,
	lease *sshaccess.Lease,
) (conn, string, error) {
	bundle, err := source.Load()
	if err != nil {
		return nil, "", b.loadFailure(node, err)
	}
	c, err := bootstrap.ConnectExec(life, &bootstrap.ExecOptions{
		Open: func(context.Context) (bootstrap.ExecTransport, error) {
			return bootstrap.NewSSHTransport(lease.Client()), nil
		},
		Manifest:              bundle.Manifest,
		ArtifactDir:           bundle.Dir,
		Protocol:              Protocol(),
		ExpectedOS:            Platform,
		ExpectedArch:          Arch,
		OwnerID:               owner,
		AllowProcessInventory: grants.ProcessInventory,
		AllowDriveTopology:    grants.DriveTopology,
	})
	if err != nil {
		return nil, "", startFailure(node, err)
	}
	// The client lives as long as the broker; the start's deadline bounds
	// only its handshake.
	abort := context.AfterFunc(ctx, func() { _ = c.Close() })
	cl, err := client.Dial(life, c, client.Options{})
	if !abort() && err == nil {
		_ = cl.Close()
		err = ctx.Err()
	}
	if err != nil {
		_ = c.Close()
		return nil, "", startFailure(node, err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	return &deployed{conn: c, client: cl, done: done}, bundle.Artifact.Version, nil
}

type deployed struct {
	conn   *bootstrap.Connection
	client *client.Client
	done   chan struct{}
}

func (d *deployed) Client() *client.Client { return d.client }
func (d *deployed) Done() <-chan struct{}  { return d.done }
func (d *deployed) Close() {
	_ = d.client.Close()
	_ = d.conn.Close()
}

func brokerError(
	class sshaccess.Class,
	node, title, message, suggestion string,
	retryable bool,
	err error,
) *sshaccess.Error {
	return &sshaccess.Error{
		Class: class, Node: node, Title: title, Message: message, Suggestion: suggestion,
		Retryable: retryable, Err: err,
	}
}

func (b *Brokers) offError(node string) *sshaccess.Error {
	return brokerError(ClassOff, node, "Broker not enabled",
		"This cluster's ssh section does not let the broker run on its nodes.", b.texts.Enable, false, nil)
}

func (b *Brokers) notBundled(node string, err error) *sshaccess.Error {
	return brokerError(ClassNotBundled, node, "Broker not bundled",
		"This build does not contain the broker.", b.texts.Install, false, err)
}

// loadFailure words a broker that could not be written to this computer's
// cache for a start: a build without it is not bundled; a cache that cannot
// take it says where, with the home directory written as ~.
func (b *Brokers) loadFailure(node string, err error) *sshaccess.Error {
	cache, ok := errors.AsType[*CacheError](err)
	if !ok {
		return b.notBundled(node, err)
	}
	dir := "the user cache directory"
	if cache.Dir != "" {
		dir = cache.Dir
		if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
			if rest, below := strings.CutPrefix(dir, home+string(filepath.Separator)); below {
				dir = filepath.Join("~", rest)
			}
		}
	}
	return brokerError(
		ClassCache,
		node,
		"Broker cache not writable",
		"The broker could not be written to "+dir+" on this computer before starting it on "+node+".",
		"Check that this account can write there and that no other file or directory is in the way, then press Try again.",
		false,
		err,
	)
}

func (b *Brokers) closedError(node string) *sshaccess.Error {
	return brokerError(ClassClosed, node, "Connection stopped", b.texts.Closed, b.texts.Reconnect, false, nil)
}

// startFailure words a failed deployment or handshake. The node's own text
// (stderr) is never shown; the stage is.
func startFailure(node string, err error) *sshaccess.Error {
	message := "Starting the broker on " + node + " failed."
	if stage, ok := errors.AsType[*bootstrap.Error](err); ok {
		message = "Starting the broker on " + node + " failed while " + stageWords(stage.Stage) + "."
	}
	if remote, ok := errors.AsType[*client.Error](err); ok {
		message = "The broker on " + node + " refused the client (" + remote.Code.String() + ")."
	}
	suggestion := "Check that the node runs Linux on amd64 and that its SSH account can write to /tmp or its home directory."
	if stage, ok := errors.AsType[*bootstrap.Error](err); ok && stageWords(stage.Stage) == stageWords("upload") {
		suggestion = "The broker needs a directory that the SSH account can write and run programs from: /tmp or its home directory. " +
			"Check that one of them is not mounted noexec and has free space."
	}
	return brokerError(ClassStart, node, "Broker did not start", message, suggestion, true, err)
}

func stageWords(stage string) string {
	switch stage {
	case "discovery", "selection":
		return "checking the node's system"
	case "prepare", "upload", "artifact":
		return "uploading the broker"
	case "transport", "start", "script", "authority":
		return "starting it"
	default:
		return "in stage " + stage
	}
}

func classOf(err error) sshaccess.Class {
	if e, ok := errors.AsType[*sshaccess.Error](err); ok {
		return e.Class
	}
	return "other"
}
