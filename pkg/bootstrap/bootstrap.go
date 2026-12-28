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
	BootstrapTimeout time.Duration
	CleanupTimeout   time.Duration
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
	Artifact       Artifact
	Platform       Platform
	Cached         bool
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
	bootCtx, cancel := context.WithTimeout(ctx, o.BootstrapTimeout)
	defer cancel()
	transport, err := o.open(bootCtx)
	if err != nil {
		if bootCtx.Err() != nil {
			err = bootCtx.Err()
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
	c.Artifact = *artifact
	return c.launch(ctx, o, file)
}

func failedStage(ctx context.Context, stage string, cause error) *Error {
	// A possibly sent command keeps its unknown outcome next to the cancellation.
	if ctx.Err() != nil && !errors.Is(cause, ErrOutcomeUnknown) {
		cause = ctx.Err()
	}
	return &Error{Stage: stage, Err: cause}
}

func (c *Connection) launch(ctx context.Context, o *normalizedOptions, file *os.File) *Error {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return failedStage(ctx, "randomness", err)
	}
	token := hex.EncodeToString(nonce[:])
	command, input, err := lifecycleCommand(o, &c.Artifact, c.Platform.OS, token)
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
	return c.transfer(ctx, file, token)
}

func lifecycleCommand(
	o *normalizedOptions,
	artifact *Artifact,
	platform string,
	token string,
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
		script, err := posixLifecycle(o, artifact, token)
		if err != nil {
			return nil, nil, err
		}
		return posixCommand(script), nil, nil
	default:
		return nil, nil, errors.New("bootstrap: unsupported deployment platform")
	}
}

func (c *Connection) transfer(ctx context.Context, file *os.File, token string) *Error {
	line, err := statusLine(c.reader)
	if err != nil {
		return failedStage(ctx, "prepare", err)
	}
	switch line {
	case "SB1 CACHE " + token:
		c.Cached = true
	case "SB1 ARGUMENT_LIMIT " + token:
		return failedStage(ctx, "authority", windowsBrokerCommandLineError())
	case "SB1 UPLOAD " + token:
		if _, err = io.CopyN(c.stdin, file, c.Artifact.Size); err != nil {
			return failedStage(ctx, "upload", err)
		}
	default:
		return failedStage(ctx, "prepare", errors.New("unexpected bootstrap status"))
	}
	line, err = statusLine(c.reader)
	if err != nil {
		return failedStage(ctx, "remote integrity", err)
	}
	if line == "SB1 ARGUMENT_LIMIT "+token {
		return failedStage(ctx, "authority", windowsBrokerCommandLineError())
	}
	if line != "SB1 RUN "+token {
		return failedStage(ctx, "remote integrity", errors.New("unexpected bootstrap start status"))
	}
	return nil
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

func (o *normalizedOptions) validateLimits() error {
	if o.Protocol.Min == 0 || o.Protocol.Max < o.Protocol.Min {
		return errors.New("bootstrap: invalid client protocol range")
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

func statusLine(reader *bufio.Reader) (string, error) {
	line, err := reader.ReadSlice('\n')
	if err != nil {
		return "", err
	}
	if len(line) > statusLineLimit {
		return "", errors.New("bootstrap status exceeds limit")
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
