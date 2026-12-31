package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	collectionpolicy "github.com/omniviewdev/systems-broker/pkg/policy"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	bootstrapOutputLimit    = 8192
	stderrLimit             = 64 << 10
	errorDiagnosticLimit    = 1024
	statusLineLimit         = 256
	discoveryKernelLimit    = 256
	maxRemotePathBytes      = 1024
	maxRemoteDirectories    = 8
	minOwnerIDBytes         = 8
	maxOwnerIDBytes         = 64
	ownerDigestBytes        = 16
	defaultBootstrapTimeout = 30 * time.Second
	maxBootstrapTimeout     = 10 * time.Minute
	maxBrokerLifetime       = 7 * 24 * time.Hour
	defaultCleanupTimeout   = 5 * time.Second
	minCleanupTimeout       = 100 * time.Millisecond
	maxCleanupTimeout       = 30 * time.Second
	cleanupGraceDivisor     = 2
	defaultMaxArtifactBytes = 128 << 20
	defaultStaleLimit       = 128
	maxStaleLimit           = 1024
	defaultCacheEntries     = 4
	maxCacheEntries         = 256
	defaultCacheBytes       = 256 << 20
	maxCacheBytes           = 16 << 30
)

// CacheOptions enables a private remote, direct-mapped content-addressed cache.
// MaxBytes bounds cached binary payload, not active ephemeral session copies.
// Each of MaxEntries slots has a MaxBytes/MaxEntries byte budget. Collisions
// evict a slot; every hit is copied and fully verified before execution.
type CacheOptions struct {
	Enabled    bool
	Directory  string
	MaxBytes   int64
	MaxEntries int
}

// ExecTransport owns the resource provider's exec lane for one target lease.
// Every Start must run on the same authorized target instance and as the same
// OS identity. Start runs argv without reinterpretation, with distinct binary
// stdin, stdout and stderr, and never a terminal. It drains stderr to the
// supplied writer even after the writer stops retaining diagnostics.
//
// Start honors ctx until it returns. Close must be concurrent-safe, idempotent,
// and promptly unblock pending starts, stream I/O, and waits. Aborting a lane
// must at least close the remote stdin or terminate the owned exec sessions.
// Close must not wait for remote cleanup or serialize behind a stream write.
type ExecTransport interface {
	Start(ctx context.Context, argv []string, stderr io.Writer) (ExecSession, error)
	Close() error
}

// ExecSession is a running command. Stdin.Close sends EOF without closing
// stdout. Wait reports the remote exit or a transport failure; it can run
// alongside stream I/O and must not discard unread stdout. Close aborts this
// session and is safe alongside I/O and Wait. The owning transport must be able
// to interrupt Close. A session can also implement Terminate(context.Context)
// error to request termination of this exact exec after the EOF grace period.
type ExecSession interface {
	Stdin() io.WriteCloser
	Stdout() io.Reader
	Wait() error
	Close() error
}

// ExecOptions configures a verified deployment over owner-authorized exec.
// ConnectExec snapshots validated fields. Do not concurrently mutate the
// options or their referenced values.
type ExecOptions struct {
	// Open opens a fresh, owned transport. Its context bounds opening only.
	// Keep any credentials in the owner; do not expose Open to the renderer.
	Open        func(context.Context) (ExecTransport, error)
	Manifest    Manifest
	ArtifactDir string
	Protocol    ProtocolRange
	// RequireSignature requires a manifest whose signature was verified with
	// any key, including a key of the caller.
	RequireSignature bool
	// RequireReleaseSignature requires a manifest from ParseReleaseManifest:
	// signed by a release key of this project, at the version the caller expects.
	RequireReleaseSignature bool
	// ExpectedOS and ExpectedArch optionally pin discovery before any upload.
	// They do not replace the provider's target identity checks.
	ExpectedOS   string
	ExpectedArch string
	// RemoteDirs are absolute, existing directories, tried in order. Defaults
	// are /tmp then the remote home on POSIX, and TEMP then home on Windows.
	RemoteDirs []string
	// OwnerID is required. Use a stable, non-secret ID scoped to the owner,
	// target, and OS identity. It isolates stale-session reconciliation.
	OwnerID          string
	DisableReconcile bool
	StaleLimit       int
	// BootstrapTimeout bounds each step that is not the upload: opening the
	// lane through the node's discovery and checks, and the node's unpacking
	// and verifying after the last byte. It defaults to 30 s.
	BootstrapTimeout time.Duration
	// UploadIdleTimeout ends an upload when no byte ARRIVES on the node for
	// this long; bytes that only entered the local send window do not count.
	// It defaults to 30 s.
	UploadIdleTimeout time.Duration
	// UploadTimeout is the absolute limit of one upload. It defaults to 15 min.
	UploadTimeout time.Duration
	// OnProgress, when set, receives the phase and the bytes that arrived on
	// the node. It runs on the deployment's goroutine and must return quickly.
	OnProgress func(Progress)
	// MinLinkRate is the slowest link, in bytes per second, that must never
	// stall falsely: a block in flight has UploadIdleTimeout plus its size
	// over this rate to arrive, whatever the link did before. It defaults to
	// 4096 (4 KiB/s, about 33 kbit/s).
	MinLinkRate int64
	// VerifyTimeout bounds the target's unpacking, hashing and start after the
	// last byte arrived. It defaults to 2 minutes: a busy, slow target needs
	// seconds for 16 MB, and this is no total limit on an upload.
	VerifyTimeout time.Duration
	// NoCompression sends the artifact as it is, though the target has gzip.
	NoCompression bool
	// UploadWriter, when set, wraps the writer that carries the upload bytes,
	// for instance to pace them. It sees only the artifact stream. Time that
	// the wrapper spends waiting is not counted against the idle limit; ctx
	// ends with the deployment, so a waiting writer can stop on cancel.
	UploadWriter   func(ctx context.Context, w io.Writer) io.Writer
	CleanupTimeout time.Duration
	// MaxSessionDuration caps a healthy session too. Zero uses the broker default.
	MaxSessionDuration time.Duration
	MaxArtifactBytes   int64
	Cache              CacheOptions
	// FilesystemRoots are explicit native directories granted to the launched
	// broker. Deployment/cache paths never imply filesystem browsing authority.
	FilesystemRoots []filesystem.RootGrant
	// ServiceGrants authorize only exact native service actions.
	// FilesystemRoots and deployment paths never imply service-control authority.
	ServiceGrants []servicecontrol.Grant
	// AllowProcessControl enables independent PID-based process actions.
	// It defaults to false, including when ServiceGrants is nonempty.
	AllowProcessControl bool
	// AllowDeviceDetails opts into read-only device classification and mounted
	// volume metadata on the target. It grants no filesystem browsing rights.
	AllowDeviceDetails bool
	// AllowDriveTopology opts into block topology, drive serial numbers and
	// WWNs, enclosures and slots from sysfs; it sends no command to any
	// device. AllowDeviceDetails does not imply it.
	AllowDriveTopology bool
	// AllowEnclosureQueries also sends read-only SES RECEIVE DIAGNOSTIC
	// commands to enclosure processors. It requires AllowDriveTopology. Some
	// enclosure modules are reported to stall on these commands and reset,
	// dropping disks; known ones (NetApp IOM3/IOM6/IOM12) are refused.
	AllowEnclosureQueries bool
	// AllowProcessDetail permits read-only inspection of a selected process
	// lifetime on supported targets. It does not authorize process control.
	AllowProcessDetail bool
	// AllowProcessInventory permits open-file, connection and thread inspection
	// for one verified lifetime on the target. Neither detail nor control implies it.
	AllowProcessInventory bool
	// AllowProcessIcons permits application icon keys and bounded target-rendered artwork.
	AllowProcessIcons bool
	// AllowServiceProcesses permits native process membership for a selected service.
	// It grants no process inspection, process control, or service mutation rights.
	AllowServiceProcesses bool
	// AllowLogs permits native log discovery, bounded history, and live content under the target's existing permissions.
	AllowLogs bool
	// PackageManagement grants only explicitly selected package authority.
	// Deployment paths never imply grants; bootstrap never starts an owner.
	PackageManagement packagecontrol.Policy
	// CollectionGrants lists the local sources session collection policies may
	// read. Nil grants nothing; policies then validate but read no source.
	CollectionGrants *policyv1alpha1.CollectionGrants
}

type normalizedOptions struct {
	open               func(context.Context) (ExecTransport, error)
	ExpectedOS         string
	ExpectedArch       string
	Manifest           Manifest
	ArtifactDir        string
	Protocol           ProtocolRange
	RemoteDirs         []string
	OwnerID            string
	StaleLimit         int
	BootstrapTimeout   time.Duration
	UploadIdleTimeout  time.Duration
	UploadTimeout      time.Duration
	VerifyTimeout      time.Duration
	MinLinkRate        int64
	NoCompression      bool
	OnProgress         func(Progress)
	UploadWriter       func(context.Context, io.Writer) io.Writer
	CleanupTimeout     time.Duration
	MaxSessionDuration time.Duration
	MaxArtifactBytes   int64
	Cache              CacheOptions
	FilesystemPolicy   string
	ServicePolicy      string
	PackagePolicy      string
	CollectionGrants   string
	ProcessControl     bool
	DeviceDetails      bool
	DriveTopology      bool
	EnclosureQueries   bool
	ProcessDetail      bool
	ProcessInventory   bool
	ProcessIcons       bool
	ServiceProcesses   bool
	Logs               bool
}

// Platform is bootstrap discovery data, not runtime capability attestation.
type Platform struct {
	OS     string
	Arch   string
	Kernel string
}

// ErrUnsupportedTarget is a target that answered discovery, but not as a
// platform this deployment supports: an unexpected or malformed answer, an
// unsupported OS or architecture, or one other than ExpectedOS and
// ExpectedArch. Trying again repeats it. A discovery failure without it, such
// as a transport error, may pass.
var ErrUnsupportedTarget = errors.New("unsupported deployment target")

// Error retains bounded remote diagnostics separately from the wrapped error.
type Error struct {
	Stage           string
	Err             error
	Stderr          string
	StderrTruncated bool
}

func (e *Error) Error() string {
	text := "bootstrap " + e.Stage + ": " + e.Err.Error()
	if e.Stderr != "" {
		diagnostic := e.Stderr
		if len(diagnostic) > errorDiagnosticLimit {
			diagnostic = diagnostic[:errorDiagnosticLimit] + "..."
		}
		text += "; stderr: " + diagnostic
	}
	return text
}
func (e *Error) Unwrap() error { return e.Err }

// Connection carries raw broker protocol bytes after the bootstrap status lines.
// Artifact and Platform describe the selected deployment. Close is idempotent.
// Wait reports broker exit; it is safe to call concurrently with Close.
// Call Close to release the owned transport, even after a natural broker exit.
type Connection struct {
	Artifact Artifact
	Platform Platform
	Cached   bool
	// Uploaded is the bytes that arrived on the node for this start, zero when
	// the node had a copy; Compressed says they were a gzip stream.
	Uploaded       int64
	Compressed     bool
	wd             *watchdog
	abort          context.CancelCauseFunc
	reader         *bufio.Reader
	stdin          io.WriteCloser
	session        ExecSession
	transport      ExecTransport
	stderr         *boundedBuffer
	done           chan struct{}
	writeMu        sync.Mutex
	exitErr        error
	closeErr       error
	closeOnce      sync.Once
	cleanupTimeout time.Duration
	windowsCleanup string
}

var _ io.ReadWriteCloser = (*Connection)(nil)

// ConnectExec discovers the target and deploys a verified artifact over its
// owned exec lane. It runs the broker with --stdio, no agent networking, and
// no protocol handshake. ctx controls bootstrap and the connection lifetime.
// A nil options value wraps [os.ErrInvalid].
func ConnectExec(ctx context.Context, options *ExecOptions) (*Connection, error) {
	o, err := normalizeExec(options)
	if err != nil {
		return nil, err
	}
	return connect(ctx, o)
}

func connect(ctx context.Context, o *normalizedOptions) (*Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	bootCtx, abort := context.WithCancelCause(ctx)
	defer abort(nil)
	wd := newWatchdog(abort, time.Now, o.watchInterval())
	defer wd.close()
	wd.arm(o.BootstrapTimeout, deadlineCause)
	if o.OnProgress != nil {
		o.OnProgress(Progress{Phase: PhaseConnecting})
	}
	transport, err := o.open(bootCtx)
	if err != nil {
		if bootCtx.Err() != nil {
			err = context.Cause(bootCtx)
		}
		return nil, &Error{Stage: "transport", Err: err}
	}
	if transport == nil {
		return nil, &Error{Stage: "transport", Err: errors.New("exec opener returned no transport")}
	}
	stopBootstrap := context.AfterFunc(bootCtx, func() { _ = transport.Close() })
	defer stopBootstrap()
	connection := &Connection{
		transport: transport, stderr: newBoundedBuffer(stderrLimit),
		done: make(chan struct{}), cleanupTimeout: o.CleanupTimeout,
		wd: wd, abort: abort,
	}
	stageErr := connection.deploy(bootCtx, o)
	if stageErr == nil && (!stopBootstrap() || bootCtx.Err() != nil) {
		stageErr = failedStage(bootCtx, "start", bootCtx.Err())
	}
	if connection.session != nil {
		connection.watch(ctx, o.MaxSessionDuration)
	}
	if stageErr != nil {
		if connection.session == nil {
			_ = transport.Close()
		} else {
			err = connection.Close()
		}
		stageErr.Stderr, stageErr.StderrTruncated = connection.stderr.snapshot()
		if err != nil {
			return nil, errors.Join(stageErr, err)
		}
		return nil, stageErr
	}
	return connection, nil
}

func (c *Connection) deploy(ctx context.Context, o *normalizedOptions) *Error {
	platform, err := discover(ctx, c.transport, c.stderr, o.ExpectedOS)
	if err != nil {
		return failedStage(ctx, "discovery", err)
	}
	if o.ExpectedOS != "" && platform.OS != o.ExpectedOS || o.ExpectedArch != "" && platform.Arch != o.ExpectedArch {
		return failedStage(ctx, "discovery", fmt.Errorf(
			"target platform %s/%s does not match expected OS or architecture: %w",
			platform.OS, platform.Arch, ErrUnsupportedTarget,
		))
	}
	c.Platform = platform
	artifact, err := o.Manifest.selectArtifact(platform.OS, platform.Arch, o.Protocol)
	if err != nil {
		return failedStage(ctx, "selection", err)
	}
	if artifact.Size > o.MaxArtifactBytes {
		return failedStage(ctx, "artifact", errors.New("artifact exceeds MaxArtifactBytes"))
	}
	if o.Cache.Enabled && artifact.Size > o.Cache.MaxBytes/int64(o.Cache.MaxEntries) {
		return failedStage(ctx, "cache", errors.New("artifact exceeds per-slot cache byte budget"))
	}
	file, err := openArtifact(ctx, o.ArtifactDir, artifact)
	if err != nil {
		return failedStage(ctx, "local integrity", err)
	}
	defer file.Close()
	var packed []byte
	if platform.OS != platformWindows && !o.NoCompression {
		// Local work is not the node's or the link's delay: the next step
		// starts its limit afresh.
		if packed, err = compressedArtifact(ctx, o.ArtifactDir, artifact, file); err != nil {
			return failedStage(ctx, "local integrity", err)
		}
	}
	c.wd.arm(o.BootstrapTimeout, deadlineCause)
	c.Artifact = *artifact
	return c.launch(ctx, o, file, packed)
}

// failedStage words a failure. A cancelled context gives its cause: the limit
// that ended it, or the cancellation.
func failedStage(ctx context.Context, stage string, cause error) *Error {
	// A possibly sent command keeps its unknown outcome next to the cancellation.
	if ctx.Err() != nil && !errors.Is(cause, ErrOutcomeUnknown) {
		cause = context.Cause(ctx)
	}
	return &Error{Stage: stage, Err: cause}
}

func (c *Connection) launch(ctx context.Context, o *normalizedOptions, file *os.File, packed []byte) *Error {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return failedStage(ctx, "randomness", err)
	}
	token := hex.EncodeToString(nonce[:])
	command, input, err := lifecycleCommand(o, &c.Artifact, c.Platform.OS, token, int64(len(packed)))
	if err != nil {
		return failedStage(ctx, "script", err)
	}
	if c.Platform.OS == platformWindows {
		c.windowsCleanup = windowsCleanup(o, token)
	}
	session, err := c.transport.Start(ctx, command, c.stderr)
	if err != nil {
		return failedStage(ctx, "start", err)
	}
	c.session = session
	c.stdin = session.Stdin()
	c.reader = bufio.NewReaderSize(session.Stdout(), bootstrapOutputLimit)
	if len(input) != 0 {
		if _, err = io.Copy(c.stdin, bytes.NewReader(input)); err != nil {
			return failedStage(ctx, "script upload", err)
		}
	}
	return c.transfer(ctx, o, file, packed, token)
}

func lifecycleCommand(
	o *normalizedOptions,
	artifact *Artifact,
	platform string,
	token string,
	gzipSize int64,
) ([]string, []byte, error) {
	switch platform {
	case platformWindows:
		script, err := windowsLifecycle(o, artifact, token)
		if err != nil {
			return nil, nil, err
		}
		command, input := powershellStreamCommand(script)
		return command, input, nil
	case platformLinux, platformDarwin:
		script, err := posixLifecycle(o, artifact, token, gzipSize)
		if err != nil {
			return nil, nil, err
		}
		return posixCommand(script), nil, nil
	default:
		return nil, nil, errors.New("bootstrap: unsupported deployment platform")
	}
}

func (c *Connection) transfer(
	ctx context.Context,
	o *normalizedOptions,
	file *os.File,
	packed []byte,
	token string,
) *Error {
	line, err := statusLine(c.reader)
	if err != nil {
		return failedStage(ctx, "prepare", err)
	}
	if failure, ok := parseFailure(line, token); ok {
		return failedStage(ctx, "prepare", failure)
	}
	if line == "SB1 CACHE "+token {
		c.Cached = true
		limit := o.VerifyTimeout
		c.wd.arm(limit, func() error { return &Failure{Kind: FailCheckSlow, Limit: limit} })
		return c.awaitRun(ctx, token, nil)
	}
	if line == "SB1 ARGUMENT_LIMIT "+token {
		return failedStage(ctx, "authority", windowsBrokerCommandLineError())
	}
	gzipped, wire, progressive, ok := parseUpload(line, token)
	if !ok {
		return failedStage(ctx, "prepare", errUnexpectedStatus)
	}
	// The node names the form and its size, but the client alone decides what
	// it can send: anything else is refused before a byte leaves.
	var source io.Reader = file
	switch {
	case gzipped && len(packed) != 0 && wire == int64(len(packed)):
		source = bytes.NewReader(packed)
	case !gzipped && (wire == c.Artifact.Size || wire == -1):
		wire = c.Artifact.Size
	default:
		return failedStage(ctx, "prepare", errUnexpectedStatus)
	}
	u := &upload{
		c: c, o: o, total: wire, progressive: progressive, compressed: gzipped,
		copyDone: make(chan error, 1),
	}
	u.begin()
	var frames *framer
	var out io.Writer = &enteredWriter{w: c.stdin, u: u}
	if progressive {
		frames = &framer{u: u, remaining: wire, born: time.Now()}
		out = frames
		stop, ended := make(chan struct{}), make(chan struct{})
		go frames.alive(o.UploadIdleTimeout, stop, ended)
		defer func() {
			close(stop)
			// A write of a sign of life that blocks on a dead channel ends
			// with the transport; only a good start waits for it.
			if frames.done.Load() {
				<-ended
			}
		}()
	}
	var sink io.Writer = out
	if o.UploadWriter != nil {
		sink = &heldWriter{w: o.UploadWriter(ctx, out), u: u}
	}
	if !progressive {
		sink = &acceptedWriter{w: sink, u: u}
	}
	go func() {
		_, copyErr := io.CopyN(sink, source, wire)
		switch {
		case copyErr != nil:
			// Wake the reader below: it may wait on a node that is alive.
			c.abort(copyErr)
		case !progressive:
			u.finish()
		}
		u.copyDone <- copyErr
	}()
	if failed := c.awaitRun(ctx, token, u); failed != nil {
		return failed
	}
	c.Uploaded, c.Compressed = u.arrived.Load(), gzipped
	return nil
}

// awaitRun reads the node's status lines until it starts the broker. During an
// upload they carry progress: bytes that arrived on the node.
func (c *Connection) awaitRun(ctx context.Context, token string, u *upload) *Error {
	stage := func() string {
		if u != nil && !u.isVerifying() {
			return "upload"
		}
		return "remote integrity"
	}
	fail := func(err error) *Error {
		if u == nil {
			return failedStage(ctx, stage(), err)
		}
		return u.failed(ctx, stage(), err)
	}
	for {
		line, err := statusLine(c.reader)
		if err != nil {
			return fail(err)
		}
		if failure, ok := parseFailure(line, token); ok {
			if u != nil {
				failure.Sent, failure.Total, failure.Elapsed = u.arrived.Load(), u.total, time.Since(u.began)
				failure.Compressed = u.compressed
				if failure.Kind == FailStalled && failure.Limit == 0 {
					failure.Block = max(u.entered.Load()-u.arrived.Load(), 0)
					failure.Limit = u.o.receiveTimeout() + time.Duration(failure.Block)*time.Second/time.Duration(u.o.MinLinkRate)
				}
				if failure.Kind == FailIntegrity && u.compressed {
					// A consistent but wrong compressed form is made again at the next start.
					removeKeptGzip(u.o.ArtifactDir, c.Artifact.SHA256)
				}
				if c.wd.frozen.Load() && (failure.Kind == FailStalled || failure.Kind == FailConnectionLost) {
					failure.Kind = FailSuspended
				}
			}
			return failedStage(ctx, stage(), failure)
		}
		if line == "SB1 ARGUMENT_LIMIT "+token {
			return failedStage(ctx, "authority", windowsBrokerCommandLineError())
		}
		if line == "SB1 RUN "+token {
			return c.confirmRun(ctx, u, fail)
		}
		if sent, ok := parseProgress(line, token); ok && u != nil && u.progressive {
			if !u.advance(sent) {
				return failedStage(ctx, "upload", errors.New("unexpected bootstrap progress"))
			}
			continue
		}
		return failedStage(ctx, "remote integrity", errors.New("unexpected bootstrap start status"))
	}
}

// confirmRun accepts the node's start status only once the whole upload has
// been written and, when the node reports progress, has arrived.
func (c *Connection) confirmRun(ctx context.Context, u *upload, fail func(error) *Error) *Error {
	if u == nil {
		return nil
	}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case err := <-u.copyDone:
		if err != nil {
			return fail(err)
		}
	case <-timer.C:
		return failedStage(ctx, "remote integrity", errors.New("unexpected bootstrap start status"))
	case <-ctx.Done():
		return fail(context.Cause(ctx))
	}
	if u.progressive && u.arrived.Load() != u.total {
		return failedStage(ctx, "remote integrity", errors.New("unexpected bootstrap start status"))
	}
	return nil
}

// failed words a failure of the upload or of the node's checks after it: the
// outer cancellation or limit as it is, a failure with its cause as it is, and
// any other end of the lane as a lost connection, with the bytes sent.
func (u *upload) failed(ctx context.Context, stage string, err error) *Error {
	failure := failedStage(ctx, stage, err)
	switch {
	case errors.Is(failure.Err, context.Canceled), errors.Is(failure.Err, context.DeadlineExceeded),
		errors.Is(failure.Err, ErrOutcomeUnknown), errors.Is(failure.Err, bufio.ErrBufferFull),
		errors.Is(failure.Err, errStatusLimit):
	default:
		if _, typed := errors.AsType[*Failure](failure.Err); !typed {
			kind := FailConnectionLost
			if u.c.wd.frozen.Load() {
				kind = FailSuspended
			}
			failure.Err = u.failure(kind, 0, failure.Err)
		}
	}
	return failure
}

func windowsBrokerCommandLineError() error {
	return fmt.Errorf("windows broker command line exceeds 32767 UTF-16 code units: %w", os.ErrInvalid)
}

func (c *Connection) watch(ctx context.Context, maxDuration time.Duration) {
	stopContext := context.AfterFunc(ctx, func() { _ = c.Close() })
	var lifetime *time.Timer
	if maxDuration != 0 {
		lifetime = time.AfterFunc(maxDuration, func() { _ = c.Close() })
	}
	go func() {
		exitErr := c.session.Wait()
		if exitErr != nil {
			text, truncated := c.stderr.snapshot()
			exitErr = &Error{Stage: "broker", Err: exitErr, Stderr: text, StderrTruncated: truncated}
		}
		c.exitErr = exitErr
		close(c.done)
		stopContext()
		if lifetime != nil {
			lifetime.Stop()
		}
	}()
}

func (c *Connection) Read(p []byte) (int, error) { return c.reader.Read(p) }

// Write serializes broker input with shutdown EOF.
func (c *Connection) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	select {
	case <-c.done:
		return 0, io.ErrClosedPipe
	default:
	}
	return c.stdin.Write(p)
}

// Stderr returns the retained prefix and whether additional diagnostics dropped.
// Stderr remains drained even after the retained prefix fills.
func (c *Connection) Stderr() (string, bool) { return c.stderr.snapshot() }

func (c *Connection) Wait() error {
	<-c.done
	return c.exitErr
}

// Close arms a transport abort deadline before waiting for active writes and
// sending EOF. After a bounded grace period it requests termination if supported.
func (c *Connection) Close() error {
	c.closeOnce.Do(func() {
		deadline := time.Now().Add(c.cleanupTimeout)
		timedOut := false
		// Abort cannot queue behind the input lock, EOF or termination.
		// Arm it before attempting any of those operations.
		force := time.AfterFunc(c.cleanupTimeout, func() { _ = c.transport.Close() })
		defer func() {
			if !force.Stop() || timedOut {
				c.closeErr = errors.Join(
					c.closeErr,
					errors.New("bootstrap: cleanup deadline exceeded; remote artifacts may remain"),
				)
			}
			c.closeErr = errors.Join(c.closeErr, c.transport.Close())
		}()
		select {
		case <-c.done:
			return
		default:
		}
		grace := time.NewTimer(c.cleanupTimeout / cleanupGraceDivisor)
		defer grace.Stop()
		c.writeMu.Lock()
		_ = c.stdin.Close()
		c.writeMu.Unlock()
		select {
		case <-c.done:
			return
		case <-grace.C:
		}
		c.requestStop(deadline)
		remaining := time.Until(deadline)
		if remaining > 0 {
			timer := time.NewTimer(remaining)
			select {
			case <-c.done:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		timedOut = true
	})
	return c.closeErr
}

func (c *Connection) requestStop(deadline time.Time) {
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	if c.windowsCleanup == "" {
		if s, ok := c.session.(interface{ Terminate(context.Context) error }); ok {
			_ = s.Terminate(ctx)
		}
		return
	}
	argv, input := powershellStreamCommand(c.windowsCleanup)
	_, cleanupErr := runCommandInput(ctx, c.transport, argv, input, c.stderr)
	if cleanupErr != nil {
		select {
		case <-c.done:
		default:
			c.closeErr = fmt.Errorf("bootstrap Windows cleanup: %w", cleanupErr)
		}
	}
}

func normalizeExec(options *ExecOptions) (*normalizedOptions, error) {
	if options == nil {
		return nil, fmt.Errorf("bootstrap: ExecOptions is required: %w", os.ErrInvalid)
	}
	if options.Open == nil {
		return nil, fmt.Errorf("bootstrap: exec opener is required: %w", os.ErrInvalid)
	}
	if options.ArtifactDir == "" {
		return nil, errors.New("bootstrap: ArtifactDir is required")
	}
	if len(options.RemoteDirs) > maxRemoteDirectories {
		return nil, errors.New("bootstrap: at most eight deployment directories allowed")
	}
	if options.ExpectedOS != "" && !supportedPlatform(options.ExpectedOS) ||
		options.ExpectedArch != "" && !supportedArchitecture(options.ExpectedArch) {
		return nil, errors.New("bootstrap: unsupported expected target OS or architecture")
	}
	filesystemPolicy, err := filesystem.EncodePolicy(options.FilesystemRoots)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: invalid filesystem authority: %w", err)
	}
	servicePolicy, err := servicecontrol.EncodePolicy(options.ServiceGrants)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: invalid service authority: %w", err)
	}
	packagePolicy, err := packagecontrol.EncodePolicy(options.PackageManagement)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: invalid package authority: %w", err)
	}
	if options.AllowEnclosureQueries && !options.AllowDriveTopology {
		return nil, errors.New("bootstrap: AllowEnclosureQueries requires AllowDriveTopology")
	}
	collectionGrants, err := collectionpolicy.EncodeGrants(options.CollectionGrants)
	if err != nil {
		return nil, fmt.Errorf("bootstrap: invalid collection grants: %w", err)
	}
	manifest, err := snapshotManifest(options)
	if err != nil {
		return nil, err
	}
	o := &normalizedOptions{
		open: options.Open, ExpectedOS: options.ExpectedOS, ExpectedArch: options.ExpectedArch,
		Manifest: manifest, ArtifactDir: options.ArtifactDir, Protocol: options.Protocol,
		RemoteDirs: slices.Clone(options.RemoteDirs), OwnerID: options.OwnerID,
		StaleLimit: options.StaleLimit, BootstrapTimeout: options.BootstrapTimeout,
		UploadIdleTimeout: options.UploadIdleTimeout, UploadTimeout: options.UploadTimeout,
		VerifyTimeout: options.VerifyTimeout, MinLinkRate: options.MinLinkRate, NoCompression: options.NoCompression,
		OnProgress: options.OnProgress, UploadWriter: options.UploadWriter,
		CleanupTimeout: options.CleanupTimeout, MaxSessionDuration: options.MaxSessionDuration,
		MaxArtifactBytes: options.MaxArtifactBytes, Cache: options.Cache,
		FilesystemPolicy: filesystemPolicy,
		ServicePolicy:    servicePolicy, ProcessControl: options.AllowProcessControl,
		PackagePolicy: packagePolicy, DeviceDetails: options.AllowDeviceDetails,
		DriveTopology:    options.AllowDriveTopology,
		EnclosureQueries: options.AllowEnclosureQueries,
		CollectionGrants: collectionGrants,
		ProcessDetail:    options.AllowProcessDetail,
		ProcessInventory: options.AllowProcessInventory,
		ProcessIcons:     options.AllowProcessIcons,
		ServiceProcesses: options.AllowServiceProcesses,
		Logs:             options.AllowLogs,
	}
	o.defaults()
	if err = o.validateLimits(); err != nil {
		return nil, err
	}
	if err = o.normalizeDeployment(options.DisableReconcile); err != nil {
		return nil, err
	}
	if err = o.validateCache(); err != nil {
		return nil, err
	}
	return o, nil
}

func snapshotManifest(options *ExecOptions) (Manifest, error) {
	if len(options.Manifest.Artifacts) == 0 || len(options.Manifest.Artifacts) > maxManifestArtifacts {
		return Manifest{}, errors.New("bootstrap: invalid manifest schema or artifact count")
	}
	manifest := options.Manifest
	// Own the artifact records before validation and selection. This clone
	// prevents later caller edits from changing the verified deployment.
	manifest.Artifacts = slices.Clone(manifest.Artifacts)
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	if options.RequireSignature && !manifest.SignatureVerified() {
		return Manifest{}, errors.New("bootstrap: verified manifest signature required")
	}
	if options.RequireReleaseSignature && !manifest.ReleaseSignatureVerified() {
		return Manifest{}, errors.New("bootstrap: manifest signed by a release key required")
	}
	return manifest, nil
}

func (o *normalizedOptions) defaults() {
	if o.Protocol == (ProtocolRange{}) {
		o.Protocol = ProtocolRange{Min: 1, Max: 1}
	}
	if o.BootstrapTimeout == 0 {
		o.BootstrapTimeout = defaultBootstrapTimeout
	}
	if o.UploadIdleTimeout == 0 {
		o.UploadIdleTimeout = defaultUploadIdle
	}
	if o.UploadTimeout == 0 {
		o.UploadTimeout = defaultUploadTimeout
	}
	if o.VerifyTimeout == 0 {
		o.VerifyTimeout = defaultVerifyTimeout
	}
	if o.MinLinkRate == 0 {
		o.MinLinkRate = defaultMinLinkRate
	}
	if o.CleanupTimeout == 0 {
		o.CleanupTimeout = defaultCleanupTimeout
	}
	if o.MaxArtifactBytes == 0 {
		o.MaxArtifactBytes = defaultMaxArtifactBytes
	}
	if o.StaleLimit == 0 {
		o.StaleLimit = defaultStaleLimit
	}
	if o.Cache.MaxEntries == 0 {
		o.Cache.MaxEntries = defaultCacheEntries
	}
	if o.Cache.MaxBytes == 0 {
		o.Cache.MaxBytes = defaultCacheBytes
	}
}

// receiveTimeout is the node's own limit for one chunk: twice the idle limit,
// in whole seconds.
func (o *normalizedOptions) receiveTimeout() time.Duration {
	return (2*o.UploadIdleTimeout + time.Second - 1) / time.Second * time.Second
}

// watchInterval is how often the watchdog looks: a fifth of the shortest limit,
// at most a second.
func (o *normalizedOptions) watchInterval() time.Duration {
	return max(5*time.Millisecond, min(time.Second, o.BootstrapTimeout/5, o.UploadIdleTimeout/5))
}

func (o *normalizedOptions) validateLimits() error {
	if o.Protocol.Min == 0 || o.Protocol.Max < o.Protocol.Min {
		return errors.New("bootstrap: invalid client protocol range")
	}
	if o.UploadIdleTimeout < minUploadIdle || o.UploadIdleTimeout > maxUploadIdle ||
		o.UploadTimeout < o.UploadIdleTimeout || o.UploadTimeout > maxUploadTimeout ||
		o.VerifyTimeout < 0 || o.VerifyTimeout > maxUploadTimeout || o.MinLinkRate < 1 {
		return errors.New("bootstrap: upload timeout outside limits")
	}
	if o.BootstrapTimeout < 0 || o.BootstrapTimeout > maxBootstrapTimeout ||
		o.CleanupTimeout < minCleanupTimeout || o.CleanupTimeout > maxCleanupTimeout ||
		o.MaxSessionDuration < 0 || o.MaxSessionDuration > maxBrokerLifetime {
		return errors.New("bootstrap: timeout outside limits")
	}
	if o.MaxArtifactBytes <= 0 || o.MaxArtifactBytes > maxArtifactBytes {
		return errors.New("bootstrap: MaxArtifactBytes outside limits")
	}
	return nil
}

func (o *normalizedOptions) normalizeDeployment(disableReconcile bool) error {
	for _, dir := range o.RemoteDirs {
		if !remotePath(dir) {
			return errors.New("bootstrap: deployment directories must be absolute bounded paths")
		}
	}
	if len(o.OwnerID) < minOwnerIDBytes || len(o.OwnerID) > maxOwnerIDBytes {
		return errors.New("bootstrap: OwnerID must contain 8 to 64 ASCII letters, digits, hyphens or underscores")
	}
	for _, c := range o.OwnerID {
		if !asciiNameCharacter(c) {
			return errors.New("bootstrap: unsafe OwnerID")
		}
	}
	if o.StaleLimit < 0 || o.StaleLimit > maxStaleLimit {
		return errors.New("bootstrap: StaleLimit outside limits")
	}
	if disableReconcile {
		o.StaleLimit = 0
	}
	return nil
}

func (o *normalizedOptions) validateCache() error {
	if o.Cache.MaxEntries < 1 || o.Cache.MaxEntries > maxCacheEntries ||
		o.Cache.MaxBytes < int64(o.Cache.MaxEntries) || o.Cache.MaxBytes > maxCacheBytes {
		return errors.New("bootstrap: cache limits outside bounds")
	}
	if o.Cache.Directory != "" && !remotePath(o.Cache.Directory) {
		return errors.New("bootstrap: cache directory must be an absolute bounded path")
	}
	return nil
}

func remotePath(path string) bool {
	if len(path) == 0 || len(path) > maxRemotePathBytes || !metadataText(path, maxRemotePathBytes) {
		return false
	}
	return path[0] == '/' ||
		len(path) >= 3 && ((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) && path[1] == ':' &&
			(path[2] == '\\' || path[2] == '/')
}

func openArtifact(ctx context.Context, directory string, artifact *Artifact) (*os.File, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(artifact.Name)
	if err != nil {
		return nil, err
	}
	fail := func(cause error) (*os.File, error) { _ = file.Close(); return nil, cause }
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || info.Size() != artifact.Size {
		return fail(errors.New("artifact is not a regular file of the declared size"))
	}
	hash := sha256.New()
	count, err := io.Copy(hash, &contextReader{ctx: ctx, reader: io.LimitReader(file, artifact.Size+1)})
	if err != nil {
		return fail(err)
	}
	if count != artifact.Size || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return fail(errors.New("local artifact SHA256 mismatch"))
	}
	if _, err = file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return file, nil
}

func discover(
	ctx context.Context,
	transport ExecTransport,
	stderr *boundedBuffer,
	expectedOS string,
) (Platform, error) {
	probe := func(argv []string) (Platform, error) {
		output, err := runCommandInput(ctx, transport, argv, nil, stderr)
		if err != nil {
			return Platform{}, err
		}
		return parseDiscovery(output)
	}
	var posixErr error
	if expectedOS != platformWindows {
		platform, err := probe(posixCommand(posixDiscovery))
		if err == nil || expectedOS != "" || ctx.Err() != nil {
			return platform, err
		}
		posixErr = err
	}
	platform, err := probe(powershellCommand(windowsDiscovery))
	if err == nil {
		return platform, nil
	}
	return Platform{}, errors.Join(posixErr, err)
}

func parseDiscovery(output string) (Platform, error) {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	if len(lines) != 5 || lines[0] != "SB_DISCOVERY_V1" || lines[4] != "" ||
		!metadataText(lines[3], discoveryKernelLimit) ||
		lines[3] == "" {
		return Platform{}, fmt.Errorf("invalid discovery response: %w", ErrUnsupportedTarget)
	}
	if !supportedPlatform(lines[1]) {
		return Platform{}, fmt.Errorf("unsupported remote operating system: %w", ErrUnsupportedTarget)
	}
	if !supportedArchitecture(lines[2]) {
		return Platform{}, fmt.Errorf("unsupported remote architecture: %w", ErrUnsupportedTarget)
	}
	return Platform{OS: lines[1], Arch: lines[2], Kernel: lines[3]}, nil
}

func runCommandInput(
	ctx context.Context,
	transport ExecTransport,
	argv []string,
	input []byte,
	stderr io.Writer,
) (string, error) {
	session, err := transport.Start(ctx, argv, stderr)
	if err != nil {
		return "", err
	}
	defer session.Close()
	stdin := session.Stdin()
	if len(input) != 0 {
		if _, err = io.Copy(stdin, bytes.NewReader(input)); err != nil {
			return "", err
		}
	}
	if err = stdin.Close(); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	output, err := io.ReadAll(io.LimitReader(session.Stdout(), bootstrapOutputLimit+1))
	if err != nil {
		return "", err
	}
	if len(output) > bootstrapOutputLimit {
		return "", errors.New("bootstrap command output exceeds limit")
	}
	if err = session.Wait(); err != nil {
		return "", err
	}
	return string(output), nil
}

var errStatusLimit = errors.New("bootstrap status exceeds limit")

func statusLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	if len(line) > statusLineLimit {
		return "", errStatusLimit
	}
	return strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r"), nil
}

type boundedBuffer struct {
	mu        sync.Mutex
	data      []byte
	limit     int
	truncated bool
}

func newBoundedBuffer(limit int) *boundedBuffer {
	return &boundedBuffer{data: make([]byte, 0, limit), limit: limit}
}
func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	remaining := b.limit - len(b.data)
	if len(p) > remaining {
		b.data = append(b.data, p[:remaining]...)
		b.truncated = true
	} else {
		b.data = append(b.data, p...)
	}
	return len(p), nil
}
func (b *boundedBuffer) snapshot() (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.data), b.truncated
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
