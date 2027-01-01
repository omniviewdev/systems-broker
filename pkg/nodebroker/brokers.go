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
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	// startTimeout bounds the SSH dial and, after the upload, the broker's
	// handshake. It does not bound the upload: that ends by progress, when
	// the file on the node does not grow within bootstrap's idle limit, and at the
	// absolute limit of bootstrap.ExecOptions.UploadTimeout.
	startTimeout = 2 * time.Minute
	// brokerExitWait is how long a failed handshake waits to learn that the
	// broker process ended.
	brokerExitWait = 2 * time.Second
	// failedUploadsToWait is how many failed uploads in a row make a node wait
	// for the person's Retry, even when each failed on the link.
	failedUploadsToWait = 2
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

// Phase is the step of a start that Status reports while State is Starting.
type Phase string

const (
	// PhaseConnecting is the SSH connection, the node's system and its checks.
	PhaseConnecting Phase = "connecting"
	// PhaseUploading is the broker on its way; BytesSent counts what arrived.
	PhaseUploading Phase = "uploading"
	// PhaseVerifying is the node unpacking and checking the broker.
	PhaseVerifying Phase = "verifying"
	// PhaseStarting is the broker answering its handshake.
	PhaseStarting Phase = "starting"
	// PhaseWaiting is the node asking for the broker, and the start waiting
	// for its place among the cluster's uploads.
	PhaseWaiting Phase = "waiting"
)

// Status is the state of one node's broker.
type Status struct {
	Since   time.Time
	RetryAt time.Time // when a view may start the broker again after Failure
	Failure *sshaccess.Error
	State   State
	Version string
	// Phase, BytesSent, BytesTotal and Rate describe a start (State Starting).
	// BytesSent counts bytes that arrived on the node, not bytes that entered
	// the local send window; BytesTotal is the size of the upload, which is
	// the gzip stream when the node has gzip. Rate is bytes per second over
	// the last seconds.
	Phase      Phase
	BytesSent  int64
	BytesTotal int64
	Rate       float64
	// Kept is what the node holds of the broker, and what the last start of
	// this run did about it; see Kept.
	Kept Kept
	// NeedsRetry: Failure would only repeat; nothing starts the broker until
	// the person asks with Retry.
	NeedsRetry bool
}

// Estimate is how long the rest of the upload takes at the present rate, or
// zero when it is not known.
//
//nolint:gocritic // Status is a value that callers hold and compare; a pointer receiver would not be callable on a returned Status.
func (s Status) Estimate() time.Duration {
	if s.State != Starting || s.Phase != PhaseUploading || s.Rate <= 0 || s.BytesTotal <= s.BytesSent {
		return 0
	}
	return time.Duration(float64(s.BytesTotal-s.BytesSent) / s.Rate * float64(time.Second))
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
// service or process control, no package authority. Nothing of the broker stays on a node unless the section sets keep_broker.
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
	// UploadWriter, when set, wraps the writer that carries the broker's
	// bytes to a node, so that a scheduler can pace or count them. It sees
	// only the upload; ctx ends with the start, so a pacing wait can stop on
	// cancel, and time spent in the wrapper is not counted as a stalled link.
	UploadWriter func(ctx context.Context, w io.Writer) io.Writer
	// MaxUploads is how many uploads of the broker run at once in this cluster:
	// one beyond the first waits for its place before its first byte. Zero is
	// one. A start whose node already has the broker does not wait for an
	// upload: an upload gives back its place among the MaxStarts at its
	// first byte.
	MaxUploads int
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
	// startLimit is startTimeout; tests shorten it.
	startLimit time.Duration
	// keep: the section's keep_broker; source is the program's broker;
	// uploads holds the places for uploads.
	keep    bool
	source  *Source
	uploads chan struct{}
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
	// uploadFailures counts the failed uploads in a row: starts that began to
	// send data and did not end in a usable broker, whatever the cause after
	// the first byte. A success and the person's Retry reset it.
	uploadFailures int
	// raw: a gzip upload to this node ended in a checksum mismatch, so its
	// gzip is not to be trusted; later uploads are raw.
	raw bool
	// kept is what the node held when it last said.
	kept keptInfo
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
	// closed is closed once the broker, its SSH session and its lease are gone.
	closed chan struct{}
}

// startSlot is a start's place among MaxStarts; it is given back once, when
// the start ends or when it begins to upload, whichever comes first.
type startSlot struct {
	once sync.Once
	give func()
}

func (s *startSlot) release() { s.once.Do(s.give) }

type slotKey struct{}

type start struct {
	err  error
	done chan struct{}
	// cancel ends the start when its last waiting caller left; canceled
	// is then set, and a new caller waits for the end and starts anew.
	cancel   context.CancelFunc
	waiters  int
	canceled bool
	// progress is the latest report of the start's deployment.
	progress atomic.Pointer[bootstrap.Progress]
	// uploading is set when the start began to send the broker.
	uploading atomic.Bool
}

type progressKey struct{}

// withProgress carries the start's progress sink to deploy, below openFunc.
func withProgress(ctx context.Context, sink func(bootstrap.Progress)) context.Context {
	return context.WithValue(ctx, progressKey{}, sink)
}

func reportProgress(ctx context.Context, p bootstrap.Progress) {
	if sink, ok := ctx.Value(progressKey{}).(func(bootstrap.Progress)); ok {
		sink(p)
	}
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
		nodes: map[string]*node{}, startLimit: startTimeout,
		keep: c.Section != nil && c.Section.Broker.Enabled && c.Section.Broker.KeepBroker, source: c.Source,
		uploads: make(chan struct{}, max(c.MaxUploads, 1)),
	}
	if c.Source != nil {
		b.bundled = c.Source.Bundled
	} else {
		b.bundled = func() error { return ErrNotBundled }
	}
	section, source, grants, owner, cluster := c.Section, c.Source, c.Grants, c.Owner, c.Cluster
	uploadWriter := c.UploadWriter
	b.open = func(ctx, life context.Context, node string, lease *sshaccess.Lease) (conn, string, error) {
		return b.deploy(ctx, life, node, OwnerID(owner, cluster, node, section.NodeUser(node)), source, grants,
			uploadWriter, lease)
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
		status := n.status
		status.Kept = b.keptOf(n)
		if n.start != nil && status.State == Starting {
			status.Phase = PhaseConnecting
			if p := n.start.progress.Load(); p != nil {
				status.Phase = Phase(p.Phase)
				status.BytesSent, status.BytesTotal, status.Rate = p.Sent, p.Total, p.Rate
			}
		}
		return status
	}
	return Status{State: Idle, Kept: Kept{State: KeptUnknown}}
}

// Retry lets the next view start node's broker after a failed start, at
// once: the person asked for it.
func (b *Brokers) Retry(node string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if n, ok := b.nodes[node]; ok && n.failure != nil {
		n.failure, n.failures, n.uploadFailures = nil, 0, 0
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
	// The start has no deadline of its own: its steps have theirs (the SSH
	// dial and the handshake startTimeout, the upload progress and an
	// absolute limit), so a start that makes progress is never cut.
	ctx, cancel := context.WithCancel(b.ctx)
	f := &start{done: make(chan struct{}), cancel: cancel}
	ctx = withProgress(ctx, func(p bootstrap.Progress) {
		if p.Phase == bootstrap.PhaseUploading {
			f.uploading.Store(true)
		}
		f.progress.Store(&p)
	})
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
			b.failed(n, err, f.uploading.Load())
			return
		}
		n.failure, n.failures, n.uploadFailures = nil, 0, 0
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
func (b *Brokers) failed(n *node, err error, uploaded bool) {
	n.failures++
	// One rule: a start that began to send data and did not end in a usable
	// broker is a failed upload, whatever stopped it after the first byte (the
	// link, the node's check, the handshake). Only a computer that was
	// suspended does not count.
	if cause, typed := errors.AsType[*bootstrap.Failure](
		err,
	); uploaded &&
		(!typed || cause.Kind != bootstrap.FailSuspended) {
		n.uploadFailures++
	}
	if cause, typed := errors.AsType[*bootstrap.Failure](
		err,
	); typed && cause.Kind == bootstrap.FailIntegrity &&
		cause.Compressed {
		n.raw = true
	}
	failure, _ := errors.AsType[*sshaccess.Error](err)
	n.failure = err
	// A page must not start a large upload again and again: after two failed
	// uploads the node waits for the person, whatever the cause.
	n.status = Status{
		State: Failed, Since: b.now(), Failure: failure,
		NeedsRetry: !passing(err) || n.uploadFailures >= failedUploadsToWait,
	}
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
// a missing passphrase, an upload that the node refused (no directory that
// allows running programs, no space, a checksum that differs), a node that
// cannot run the broker (it answered as another system or architecture, or
// lacks a tool), a refusal that is local (the cache budget, the local
// artifact's integrity) and every failure not known to pass would only
// repeat, and wait for the person. An upload that failed on the link (it
// stalled, was too slow or the connection ended) and a discovery that failed
// in transport may pass.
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
		if failure, typed := errors.AsType[*bootstrap.Failure](err); typed {
			return failure.Link() || failure.Kind == bootstrap.FailSuspended || failure.Kind == bootstrap.FailKeptSlow
		}
		stage, staged := errors.AsType[*bootstrap.Error](err)
		switch {
		case !staged:
			return true
		case stage.Stage == "discovery":
			// Only a node that answered as another platform repeats; a
			// session refused or lost on the way may pass.
			return !errors.Is(err, bootstrap.ErrUnsupportedTarget)
		}
		switch stage.Stage {
		case "selection", "artifact", "cache", "local integrity", "prepare", "authority", "upload", "script":
			return false
		default:
			return true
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
		slot := &startSlot{give: func() { <-b.starts }}
		defer slot.release()
		ctx = context.WithValue(ctx, slotKey{}, slot)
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
	dial, stopDial := context.WithTimeout(ctx, b.startLimit)
	lease, err := b.ssh.Acquire(dial, node)
	stopDial()
	if err != nil {
		return nil, "", ended(err)
	}
	// Until it is up, the broker ends with the start: when its callers all
	// left.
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
	return &session{conn: running, lease: lease, cancel: stop, closed: make(chan struct{})}, version, nil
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
		defer close(s.closed)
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
	uploadWriter func(context.Context, io.Writer) io.Writer, lease *sshaccess.Lease,
) (conn, string, error) {
	bundle, err := source.Load()
	if err != nil {
		return nil, "", b.loadFailure(node, err)
	}
	options, noReference := b.deployOptions(
		ctx,
		node,
		bundle,
		owner,
		source,
		grants,
		uploadWriter,
		func(context.Context) (bootstrap.ExecTransport, error) {
			return bootstrap.NewSSHTransport(lease.Client()), nil
		},
		lease.Ended(),
	)
	c, err := bootstrap.ConnectExec(life, options)
	if err != nil {
		return nil, "", startFailure(node, err)
	}
	result := c.Kept
	if noReference {
		result = bootstrap.KeptResult{Outcome: bootstrap.KeptNotStored, Reason: bootstrap.KeptNoRef}
	}
	b.noteStart(node, &bundle.Artifact, result)
	reportProgress(ctx, bootstrap.Progress{Phase: bootstrap.Phase(PhaseStarting)})
	// The client lives as long as the broker; startTimeout bounds only its
	// handshake.
	handshake, stopHandshake := context.WithTimeout(ctx, b.startLimit)
	defer stopHandshake()
	abort := context.AfterFunc(handshake, func() { _ = c.Close() })
	cl, err := client.Dial(life, c, client.Options{})
	if !abort() && err == nil {
		_ = cl.Close()
		err = handshake.Err()
	}
	if err != nil {
		// A broker that ended before it answered ends the start with how it
		// ended and its last words, not with the end of the stream.
		if _, spoke := errors.AsType[*client.Error](err); !spoke && ctx.Err() == nil && life.Err() == nil {
			if failure := c.ExitFailure(brokerExitWait); failure != nil {
				// The broker's own last words go to the log only.
				b.log.WarnContext(ctx, "broker ended before it answered", "node", node,
					"exit_status", failure.ExitStatus, "last_words", failure.StderrTail)
				err = &bootstrap.Error{Stage: "start", Err: failure}
			}
		}
		_ = c.Close()
		return nil, "", startFailure(node, err)
	}
	done := make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	return &deployed{conn: c, client: cl, done: done}, bundle.Artifact.Version, nil
}

// deployOptions are the options of one start of node's broker: the program's
// grants, what this run knows of the node (a gzip that failed once is not used
// again), the place among the uploads, and the kept broker. noReference says
// that keep_broker is on but this computer cannot make its installation
// reference.
func (b *Brokers) deployOptions(ctx context.Context, node string, bundle *Bundle, owner string, source *Source,
	grants Grants, uploadWriter func(context.Context, io.Writer) io.Writer,
	open func(context.Context) (bootstrap.ExecTransport, error), ended <-chan struct{},
) (*bootstrap.ExecOptions, bool) {
	options := execOptions(bundle, owner, grants, open, uploadWriter)
	noReference := false
	options.OnProgress = func(p bootstrap.Progress) { reportProgress(ctx, p) }
	b.mu.Lock()
	options.NoCompression = b.nodes[node] != nil && b.nodes[node].raw
	b.mu.Unlock()
	// An upload takes its place among the uploads of the cluster before its
	// first byte and gives back its place among the starts, so that a node
	// whose broker is already there does not wait behind an upload. The wait
	// has no limit and is never a failure: the deployment tells the node that
	// the client is alive while it waits.
	slot, _ := ctx.Value(slotKey{}).(*startSlot)
	options.BeforeUpload = func(waitCtx context.Context) (func(), error) {
		if slot != nil {
			slot.release()
		}
		reportProgress(ctx, bootstrap.Progress{Phase: bootstrap.Phase(PhaseWaiting)})
		select {
		case b.uploads <- struct{}{}:
			return func() { <-b.uploads }, nil
		case <-ended:
			// The connection died while the start waited: a passing failure
			// that costs no upload, found at once.
			return nil, &bootstrap.Failure{Kind: bootstrap.FailConnectionLost}
		case <-waitCtx.Done():
			return nil, context.Cause(waitCtx)
		}
	}
	if b.keep && source != nil {
		if reference, refErr := source.reference(); refErr == nil {
			options.Keep = bootstrap.KeepOptions{Enabled: true, Reference: reference}
		} else {
			noReference = true
		}
	}
	return options, noReference
}

// execOptions are the options of a broker's deployment: the bundled broker, the
// program's grants and no other authority. open makes the exec lane.
func execOptions(
	bundle *Bundle,
	owner string,
	grants Grants,
	open func(context.Context) (bootstrap.ExecTransport, error),
	uploadWriter func(context.Context, io.Writer) io.Writer,
) *bootstrap.ExecOptions {
	return &bootstrap.ExecOptions{
		Open:                  open,
		Manifest:              bundle.Manifest,
		ArtifactDir:           bundle.Dir,
		Protocol:              Protocol(),
		ExpectedOS:            Platform,
		ExpectedArch:          Arch,
		OwnerID:               owner,
		AllowProcessInventory: grants.ProcessInventory,
		AllowDriveTopology:    grants.DriveTopology,
		UploadWriter:          uploadWriter,
	}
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
	// The words follow the cause that the deployment proved: a code that the
	// node's script reported, or a limit that the client measured. Advice about
	// noexec or free space is given only when the node said so.
	if failure, ok := errors.AsType[*bootstrap.Failure](err); ok {
		message, suggestion = failureWords(node, failure, suggestion)
	}
	return brokerError(ClassStart, node, "Broker did not start", message, suggestion, true, err)
}

// failureWords words a proven cause. fallback is the suggestion for a cause
// that has no advice of its own.
func failureWords(node string, f *bootstrap.Failure, fallback string) (string, string) {
	sent := ""
	if f.Total > 0 {
		sent = " (" + byteText(
			f.Sent,
		) + " of " + byteText(
			f.Total,
		) + " sent in " + f.Elapsed.Round(time.Second).
			String() +
			")"
	}
	link := "The connection to the node is slow or was interrupted. Check it, then press Try again."
	switch f.Kind {
	case bootstrap.FailStalled:
		return "Uploading the broker to " + node + " stalled: no data reached the node within " + f.Limit.Round(time.Second).
			String() +
			sent + ".", link
	case bootstrap.FailTooSlow:
		return "Uploading the broker to " + node + " was too slow: it did not finish within " +
			f.Limit.Round(time.Second).String() + sent + heldWords(f.Held) + ".", link
	case bootstrap.FailKeptSlow:
		return node + " needed longer than " + f.Limit.Round(time.Second).String() +
			" to check the broker it kept.", "The node is slow or busy. It is tried again by itself; nothing is uploaded."
	case bootstrap.FailCheckSlow:
		return "All of the broker arrived on " + node + sent + ", but the node needed longer than " +
				f.Limit.Round(time.Second).String() + " to check the program.",
			"The node is slow or busy. Press Try again when it is less loaded."
	case bootstrap.FailSuspended:
		return "This computer was suspended while the broker was uploaded to " + node + sent + ".",
			"Press Try again."
	case bootstrap.FailConnectionLost:
		return "The connection to " + node + " ended while the broker was uploaded" + sent + ".",
			"Check that the node is reachable, then press Try again."
	case bootstrap.FailNoDeployDir:
		return "No directory on " + node + " lets the SSH account run programs from it.",
			"The broker needs a directory that the SSH account can write and run programs from: /tmp or its home directory. " +
				"Check that one of them is writable and not mounted noexec."
	case bootstrap.FailNoSpace:
		return node + " has no space left for the broker" + sent + ".",
			"Free space in /tmp or in the SSH account's home directory, then press Try again."
	case bootstrap.FailWrite:
		return node + " refused to write the broker" + sent + ".",
			"Check that the SSH account can write to /tmp or its home directory, and its quota."
	case bootstrap.FailIntegrity:
		return "The broker did not match its checksum after it reached " + node + sent + ".",
			"Press Try again. If it repeats, check the node's disk and its gzip and sha256sum tools."
	case bootstrap.FailMissingTool:
		return node + " lacks a tool that the broker's deployment needs: " + f.Tool + ".",
			"Install " + f.Tool + " for the SSH account on the node."
	case bootstrap.FailUnsafe:
		return "A directory that the broker would use on " + node + " is not private to the SSH account.",
			"Check the owner and permissions of /tmp and of the SSH account's home directory."
	case bootstrap.FailBrokerExited:
		return "The broker on " + node + strings.TrimPrefix(f.Error(), "the broker"),
			"Check that the node can run the broker (its architecture and system) and read its last words in the log."
	case bootstrap.FailCache, bootstrap.FailRemote:
		return "The deployment script on " + node + " stopped.", fallback
	default:
		return "Starting the broker on " + node + " failed.", fallback
	}
}

const (
	kilobyte = 1_000
	megabyte = 1_000_000
)

// byteText is a size in decimal units, as "15.8 MB".
func byteText(n int64) string {
	switch {
	case n >= megabyte:
		return strconv.FormatFloat(float64(n)/1e6, 'f', 1, 64) + " MB"
	case n >= kilobyte:
		return strconv.FormatFloat(float64(n)/1e3, 'f', 0, 64) + " kB"
	default:
		return strconv.FormatInt(n, 10) + " B"
	}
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

// heldWords names the time that the caller's own writer held the upload back,
// when it was long enough to matter for the limit.
func heldWords(held time.Duration) string {
	if held < time.Second {
		return ""
	}
	return "; the upload was held back for " + held.Round(time.Second).String() + " of that time"
}
