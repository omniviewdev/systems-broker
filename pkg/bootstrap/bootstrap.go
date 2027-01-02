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
	"sync/atomic"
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
)

// KeepOptions lets the broker stay on a Linux node between starts, in one
// private directory of the account, $HOME/.systems-broker-kept-v1: one
// executable per SHA-256, and one small reference file per program and
// installation. With Enabled false nothing stays after the broker stops, as
// before. Elsewhere than Linux the start reports that the copy was not kept
// and runs the broker as usual.
//
// A start reuses a copy only after the directory, its parent chain and the
// file pass the node's checks and a private copy in the session directory
// matches the manifest's size and SHA-256; the checksum is the program's, never
// the node's. Otherwise the copy is removed when it is the account's own, and
// the broker is uploaded as usual.
type KeepOptions struct {
	Enabled bool
	// Reference names this installation of the program: 32 lower-case
	// hexadecimal digits made once, at random, in the program's own cache
	// directory on this computer. It is no host or user name. Required when
	// Enabled; the node keeps a version while a reference names it.
	Reference string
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
	// UploadIdleTimeout ends an upload when the file on the node does not grow
	// for this long; bytes that only entered the local send window do not
	// count. The idle clock stands while UploadWriter or BeforeUpload holds the
	// upload back: the client decides on a stall, as it knows that it waits.
	// It defaults to 30 s.
	UploadIdleTimeout time.Duration
	// UploadTimeout is the absolute limit of one upload, also of one that
	// moves, and it counts the time that UploadWriter holds the upload back
	// (not the wait in BeforeUpload). It defaults to 15 min: with it the slowest
	// link that works is about 7 KiB/s for the compressed form (6.2 MB) and
	// 18 KiB/s for the raw one.
	UploadTimeout time.Duration
	// OnProgress, when set, receives the phase and the bytes that arrived on
	// the node. It runs on the deployment's goroutine and must return quickly.
	OnProgress func(Progress)
	// MinLinkRate has no effect since 0.4.1, whatever its value: an upload has
	// no blocks, and its limits are UploadIdleTimeout and UploadTimeout. The
	// field stays so that callers still build.
	//
	// Deprecated: set UploadTimeout for the slowest link that must work.
	MinLinkRate int64
	// VerifyTimeout bounds the target's unpacking, hashing and start after the
	// last byte arrived. It defaults to 2 minutes: a busy, slow target needs
	// seconds for 16 MB, and this is no total limit on an upload.
	VerifyTimeout time.Duration
	// NoCompression sends the artifact as it is, though the target has gzip.
	NoCompression bool
	// BeforeUpload, when set, is called when the target has asked for the
	// artifact and before the first byte, with no limit of this package running
	// while it waits (the target waits up to UploadTimeout for the first
	// byte). It may block, for instance for a place among other uploads, and
	// returns a release that runs once the last byte has arrived or the
	// start failed. An error ends the start; ctx's cause is kept.
	BeforeUpload func(ctx context.Context) (release func(), err error)
	// UploadWriter, when set, wraps the writer that carries the upload bytes,
	// for instance to pace them. It sees only the artifact stream. Time that
	// the wrapper spends waiting is not counted against the idle limit, however
	// long it lasts, also in the middle of the upload; it does count into
	// UploadTimeout, and a failure of that says how long the writer held the
	// upload back. ctx ends with the deployment, so a waiting writer can stop on cancel.
	// A writer that has a method Arrived(sent int64) is told each count of the bytes
	// that arrived on the node, when it comes; it must not block.
	UploadWriter func(ctx context.Context, w io.Writer) io.Writer
	// Keep leaves the broker on a Linux node for the next start; see
	// KeepOptions. The zero value leaves nothing.
	Keep           KeepOptions
	CleanupTimeout time.Duration
	// MaxSessionDuration caps a healthy session too. Zero uses the broker default.
	MaxSessionDuration time.Duration
	MaxArtifactBytes   int64
	// FilesystemRoots are explicit native directories granted to the launched
	// broker. Deployment and kept-copy paths never imply filesystem browsing authority.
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
	open              func(context.Context) (ExecTransport, error)
	ExpectedOS        string
	ExpectedArch      string
	Manifest          Manifest
	ArtifactDir       string
	Protocol          ProtocolRange
	RemoteDirs        []string
	OwnerID           string
	StaleLimit        int
	BootstrapTimeout  time.Duration
	UploadIdleTimeout time.Duration
	UploadTimeout     time.Duration
	VerifyTimeout     time.Duration
	// nodeIdle replaces nodeIdleLimit in tests.
	nodeIdle           time.Duration
	NoCompression      bool
	BeforeUpload       func(context.Context) (func(), error)
	OnProgress         func(Progress)
	UploadWriter       func(context.Context, io.Writer) io.Writer
	Keep               KeepOptions
	now                func() time.Time
	CleanupTimeout     time.Duration
	MaxSessionDuration time.Duration
	MaxArtifactBytes   int64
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
	// Cached says that the node already held a verified copy, so that nothing
	// was uploaded: the kept copy of KeepOptions was reused.
	Cached bool
	// Kept is what the start did about a kept copy, from the node's own
	// answer: reused, uploaded and kept, uploaded and not kept (with the
	// reason), or the option off.
	Kept KeptResult
	// Uploaded is the bytes that arrived on the node for this start, zero when
	// the node had a copy; Compressed says they were a gzip stream.
	Uploaded   int64
	Compressed bool
	wd         *watchdog
	abort      context.CancelCauseFunc
	// waited is closed, with the result in waitErr, when the session ended.
	waited         chan struct{}
	waitErr        error
	waitOnce       sync.Once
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
	exit           *exitScanner
	forced         atomic.Bool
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
	localLink := startRoundTrip(ctx, c.transport)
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
	file, err := openArtifact(ctx, o.ArtifactDir, artifact)
	if err != nil {
		return failedStage(ctx, "local integrity", err)
	}
	defer file.Close()
	var packed []byte
	if platform.OS != platformWindows && !o.NoCompression && !localLink() {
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
	c.exit = newExitScanner(c.stderr, token)
	session, err := c.transport.Start(ctx, command, c.exit)
	if err != nil {
		return failedStage(ctx, "start", err)
	}
	c.session = session
	c.startWaiter()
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
		command, input := powershellStreamCommand(windowsLifecycle(o, artifact, token))
		return command, input, nil
	case platformLinux, platformDarwin:
		return posixCommand(posixLifecycle(o, artifact, token, gzipSize)), nil, nil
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
	if o.Keep.Enabled {
		// The node checks a kept copy before it says anything: a slow check has
		// its own limit and words.
		limit := o.VerifyTimeout
		c.wd.arm(limit, func() error { return &Failure{Kind: FailKeptSlow, Limit: limit} })
	}
	line, err := statusLine(c.reader)
	if err != nil {
		return failedStage(ctx, "prepare", err)
	}
	if failure, ok := parseFailure(line, token); ok {
		return failedStage(ctx, "prepare", failure)
	}
	if line == "SB1 CACHE "+token {
		return c.reuse(ctx, o, token)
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
		copyDone: make(chan error, 1), release: func() {},
	}
	defer func() { u.release() }()
	if failed := u.waitForPlace(ctx); failed != nil {
		return failed
	}
	u.begin()
	var sink io.Writer = &enteredWriter{w: c.stdin, u: u}
	if o.UploadWriter != nil {
		w := o.UploadWriter(ctx, sink)
		u.arrivals, _ = w.(arrivals)
		sink = &heldWriter{w: w, u: u}
	}
	if !progressive {
		sink = &acceptedWriter{w: sink, u: u}
	}
	go u.copy(sink, source, wire)
	if failed := c.awaitRun(ctx, token, u); failed != nil {
		return failed
	}
	c.Uploaded, c.Compressed = u.arrived.Load(), gzipped
	c.noteKept(o)
	return nil
}

// copy writes the upload into sink and says how it ended on copyDone.
func (u *upload) copy(sink io.Writer, source io.Reader, wire int64) {
	_, copyErr := io.CopyN(sink, source, wire)
	switch {
	case copyErr != nil:
		// Wake the reader: it may wait on a node that is alive.
		u.c.abort(copyErr)
	case !u.progressive:
		u.finish()
	}
	u.copyDone <- copyErr
}

// reuse follows a start that the node says runs from a copy that it keeps.
func (c *Connection) reuse(ctx context.Context, o *normalizedOptions, token string) *Error {
	c.Cached = true
	limit := o.VerifyTimeout
	c.wd.arm(limit, func() error { return &Failure{Kind: FailKeptSlow, Limit: limit} })
	failed := c.awaitRun(ctx, token, nil)
	if failed == nil {
		c.noteKept(o)
	}
	return failed
}

// noteKept sets what the start reports about a kept copy when the node did not
// say, as on Windows, where only Linux nodes keep one.
func (c *Connection) noteKept(o *normalizedOptions) {
	if c.Kept.Outcome == KeptUnknown {
		if o.Keep.Enabled {
			c.Kept = KeptResult{Outcome: KeptNotStored, Reason: KeptPlatform}
		} else {
			c.Kept = KeptResult{Outcome: KeptOff}
		}
	}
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
		if done, failed := c.handleStatus(ctx, token, u, line, stage(), fail); done {
			return failed
		}
	}
}

// handleStatus acts on one status line of the start. done is false for a line
// that only informs (progress, the kept result); failed is nil for a good end.
func (c *Connection) handleStatus(
	ctx context.Context, token string, u *upload, line, stage string, fail func(error) *Error,
) (bool, *Error) {
	failure, isFailure := parseFailure(line, token)
	kept, isKept := parseKept(line, token)
	sent, isProgress := parseProgress(line, token)
	switch {
	case isFailure:
		if u != nil {
			u.describe(failure)
		}
		return true, failedStage(ctx, stage, failure)
	case line == "SB1 ARGUMENT_LIMIT "+token:
		return true, failedStage(ctx, "authority", windowsBrokerCommandLineError())
	case isKept:
		if !c.acceptKept(kept, u) {
			return true, failedStage(ctx, "remote integrity", errStartStatus)
		}
		return false, nil
	case line == "SB1 RUN "+token:
		return true, c.confirmRun(ctx, u, fail)
	case isProgress && u != nil && u.progressive:
		if !u.advance(sent) {
			return true, failedStage(ctx, "upload", errors.New("unexpected bootstrap progress"))
		}
		return false, nil
	default:
		return true, failedStage(ctx, "remote integrity", errStartStatus)
	}
}

var errStartStatus = errors.New("unexpected bootstrap start status")

// acceptKept notes what the node said about its kept copy. The node says it
// once, after it has checked what it holds, and never during an upload.
func (c *Connection) acceptKept(kept KeptResult, u *upload) bool {
	if c.Kept.Outcome != KeptUnknown || u != nil && !u.isVerifying() {
		return false
	}
	c.Kept = kept
	return true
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
		return failedStage(ctx, "remote integrity", errStartStatus)
	case <-ctx.Done():
		return fail(context.Cause(ctx))
	}
	if u.progressive && u.arrived.Load() != u.total {
		return failedStage(ctx, "remote integrity", errStartStatus)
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

// startWaiter waits for the end of the session once, for all who ask.
func (c *Connection) startWaiter() {
	c.waitOnce.Do(func() {
		c.waited = make(chan struct{})
		go func() {
			c.waitErr = c.session.Wait()
			close(c.waited)
		}()
	})
}

func (c *Connection) watch(ctx context.Context, maxDuration time.Duration) {
	stopContext := context.AfterFunc(ctx, func() { _ = c.Close() })
	var lifetime *time.Timer
	if maxDuration != 0 {
		lifetime = time.AfterFunc(maxDuration, func() { _ = c.Close() })
	}
	if c.exit != nil {
		go c.closeAfterExit()
	}
	go func() {
		c.startWaiter()
		<-c.waited
		exitErr := c.waitErr
		if c.exit != nil {
			c.exit.flush()
			exitErr = c.exitError(exitErr)
		}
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

// closeAfterExit ends the session when the node said that the broker ended
// and the session did not end by itself within exitGrace.
func (c *Connection) closeAfterExit() {
	select {
	case <-c.done:
		return
	case <-c.exit.seen:
	}
	timer := time.NewTimer(exitGrace)
	defer timer.Stop()
	select {
	case <-c.done:
	case <-timer.C:
		c.forced.Store(true)
		_ = c.session.Close()
	}
}

// exitError is the end of the session as the node's own word says it, when the
// session was closed here because the server kept the channel open.
func (c *Connection) exitError(waitErr error) error {
	status, ok := c.exit.result()
	if !ok || !c.forced.Load() {
		return waitErr
	}
	if status == 0 {
		return nil
	}
	return &Failure{Kind: FailBrokerExited, ExitStatus: status}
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
		VerifyTimeout: options.VerifyTimeout, NoCompression: options.NoCompression,
		BeforeUpload: options.BeforeUpload,
		OnProgress:   options.OnProgress, UploadWriter: options.UploadWriter,
		CleanupTimeout: options.CleanupTimeout, MaxSessionDuration: options.MaxSessionDuration,
		MaxArtifactBytes: options.MaxArtifactBytes, Keep: options.Keep, now: time.Now,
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
	if err = o.validateKeep(); err != nil {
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
	if o.CleanupTimeout == 0 {
		o.CleanupTimeout = defaultCleanupTimeout
	}
	if o.MaxArtifactBytes == 0 {
		o.MaxArtifactBytes = defaultMaxArtifactBytes
	}
	if o.StaleLimit == 0 {
		o.StaleLimit = defaultStaleLimit
	}
}

// clientNow is the client's clock: the time that kept references record.
func (o *normalizedOptions) clientNow() time.Time {
	if o.now == nil {
		return time.Now()
	}
	return o.now()
}

const (
	referenceLength = 32
	// nodeIdleLimit is how long the node lets its file stand still.
	nodeIdleLimit    = 10 * time.Minute
	watchFraction    = 5
	minWatchInterval = 5 * time.Millisecond
)

// receiveTimeout is the node's own idle limit: how long its file may not grow
// before it ends the reader. It is for a client that is gone without closing
// its end; the client decides on a stall by itself, and much sooner.
func (o *normalizedOptions) receiveTimeout() time.Duration {
	if o.nodeIdle > 0 {
		return o.nodeIdle
	}
	return nodeIdleLimit
}

// watchInterval is how often the watchdog looks: a fifth of the shortest limit,
// at most a second.
func (o *normalizedOptions) watchInterval() time.Duration {
	return max(minWatchInterval, min(time.Second, o.BootstrapTimeout/watchFraction, o.UploadIdleTimeout/watchFraction))
}

func (o *normalizedOptions) validateLimits() error {
	if o.Protocol.Min == 0 || o.Protocol.Max < o.Protocol.Min {
		return errors.New("bootstrap: invalid client protocol range")
	}
	if o.UploadIdleTimeout < minUploadIdle || o.UploadIdleTimeout > maxUploadIdle ||
		o.UploadTimeout < o.UploadIdleTimeout || o.UploadTimeout > maxUploadTimeout ||
		o.VerifyTimeout < 0 || o.VerifyTimeout > maxUploadTimeout {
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

func (o *normalizedOptions) validateKeep() error {
	if o.Keep.Enabled && !validReference(o.Keep.Reference) {
		return errors.New("bootstrap: Keep.Reference needs 32 lower-case hexadecimal digits")
	}
	return nil
}

// validReference reports whether id is 32 lower-case hexadecimal digits.
func validReference(id string) bool {
	if len(id) != referenceLength {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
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
	// A node that hangs ends with the context: the session is closed, which
	// unblocks every read and write below.
	defer context.AfterFunc(ctx, func() { _ = session.Close() })()
	output, err := exchange(session, input)
	if ctx.Err() != nil {
		return "", context.Cause(ctx)
	}
	return output, err
}

// exchange sends input to session, closes its stdin and reads its output to the end.
func exchange(session ExecSession, input []byte) (string, error) {
	stdin := session.Stdin()
	if len(input) != 0 {
		if _, err := io.Copy(stdin, bytes.NewReader(input)); err != nil {
			return "", err
		}
	}
	if err := stdin.Close(); err != nil && !errors.Is(err, io.EOF) {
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
