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
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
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

// Options uses caller-supplied SSH authentication, including password, private
// keys, or an agent through ssh.PublicKeysCallback. HostKeyCallback is required.
// Connect snapshots validated values; callers must not mutate Options or its
// referenced values concurrently with Connect.
// Connect owns its SSH connection; it never requests a PTY or opens a listener.
type Options struct {
	Address          string
	SSHConfig        *ssh.ClientConfig
	Manifest         Manifest
	ArtifactDir      string
	Protocol         ProtocolRange
	RequireSignature bool
	// RemoteDirs are absolute, existing directories, tried in order. Defaults
	// are /tmp then the remote home on POSIX, and TEMP then home on Windows.
	RemoteDirs []string
	// OwnerID isolates stale-session reconciliation. The default is a stable
	// digest of Address and SSHConfig.User, not an authentication credential.
	OwnerID            string
	DisableReconcile   bool
	StaleLimit         int
	BootstrapTimeout   time.Duration
	CleanupTimeout     time.Duration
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
	// AllowProcessDetail permits read-only inspection of a selected process
	// lifetime on supported targets. It does not authorize process control.
	AllowProcessDetail bool
	// AllowProcessInventory permits open-file, connection and thread inspection
	// for one verified lifetime on the target. Neither detail nor control implies it.
	AllowProcessInventory bool
	// AllowProcessIcons permits application icon keys and bounded target-rendered artwork.
	AllowProcessIcons bool
	// PackageManagement grants only explicitly selected package authority.
	// Deployment paths never imply grants; bootstrap never starts an owner.
	PackageManagement packagecontrol.Policy
	// DialContext supports caller-owned routing, such as a proxy dialer.
	DialContext func(context.Context, string, string) (net.Conn, error)
}

type normalizedOptions struct {
	Address            string
	SSHConfig          *ssh.ClientConfig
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
	ProcessControl     bool
	DeviceDetails      bool
	ProcessDetail      bool
	ProcessInventory   bool
	ProcessIcons       bool
	DialContext        func(context.Context, string, string) (net.Conn, error)
}

// Platform is bootstrap discovery data, not runtime capability attestation.
type Platform struct {
	OS     string
	Arch   string
	Kernel string
}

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
type Connection struct {
	Artifact            Artifact
	Platform            Platform
	Cached              bool
	reader              *bufio.Reader
	stdin               io.WriteCloser
	session             *ssh.Session
	client              *ssh.Client
	transport           net.Conn
	stderr              *boundedBuffer
	done                chan struct{}
	mu                  sync.Mutex
	writeMu             sync.Mutex
	exitErr             error
	closeErr            error
	closeOnce           sync.Once
	cleanupTimeout      time.Duration
	windowsCleanup      string
	windowsCleanupInput []byte
}

var _ io.ReadWriteCloser = (*Connection)(nil)

// Connect authenticates SSH, discovers the host, verifies and deploys an
// artifact, and returns broker --stdio. It does not perform a protocol handshake.
// ctx controls both bootstrap and the entire returned connection lifetime.
// options must not be nil; a nil value wraps [os.ErrInvalid].
func Connect(ctx context.Context, options *Options) (*Connection, error) {
	o, err := normalize(options)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	bootCtx, cancel := context.WithTimeout(ctx, o.BootstrapTimeout)
	defer cancel()
	client, transport, err := dialSSH(bootCtx, o)
	if err != nil {
		return nil, fmt.Errorf("bootstrap SSH: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = client.Close()
		}
	}()
	stopBootstrap := context.AfterFunc(bootCtx, func() { _ = transport.Close() })
	defer stopBootstrap()
	connection, err := deploy(bootCtx, client, transport, o, stopBootstrap)
	if err != nil {
		return nil, err
	}
	connection.watch(ctx, o.MaxSessionDuration)
	keep = true
	return connection, nil
}

func deploy(
	ctx context.Context,
	client *ssh.Client,
	transport net.Conn,
	o *normalizedOptions,
	stopBootstrap func() bool,
) (*Connection, error) {
	connection := &Connection{
		client: client, transport: transport, stderr: newBoundedBuffer(stderrLimit),
		done: make(chan struct{}), cleanupTimeout: o.CleanupTimeout,
	}
	platform, err := discover(ctx, client, connection.stderr)
	if err != nil {
		return nil, connection.failure(ctx, "discovery", err)
	}
	connection.Platform = platform
	artifact, err := o.Manifest.selectArtifact(platform.OS, platform.Arch, o.Protocol)
	if err != nil {
		return nil, connection.failure(ctx, "selection", err)
	}
	if artifact.Size > o.MaxArtifactBytes {
		return nil, connection.failure(ctx, "artifact", errors.New("artifact exceeds MaxArtifactBytes"))
	}
	if o.Cache.Enabled && artifact.Size > o.Cache.MaxBytes/int64(o.Cache.MaxEntries) {
		return nil, connection.failure(ctx, "cache", errors.New("artifact exceeds per-slot cache byte budget"))
	}
	file, err := openArtifact(ctx, o.ArtifactDir, artifact)
	if err != nil {
		return nil, connection.failure(ctx, "local integrity", err)
	}
	defer file.Close()
	connection.Artifact = *artifact
	if err = connection.launch(ctx, o, file, stopBootstrap); err != nil {
		return nil, err
	}
	return connection, nil
}

func (c *Connection) failure(ctx context.Context, stage string, cause error) error {
	text, truncated := c.stderr.snapshot()
	if ctx.Err() != nil {
		cause = ctx.Err()
	}
	return &Error{Stage: stage, Err: cause, Stderr: text, StderrTruncated: truncated}
}

func (c *Connection) launch(
	ctx context.Context,
	o *normalizedOptions,
	file *os.File,
	stopBootstrap func() bool,
) error {
	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return c.failure(ctx, "randomness", err)
	}
	token := hex.EncodeToString(nonce[:])
	command, input, err := lifecycleCommand(o, &c.Artifact, c.Platform.OS, token)
	if err != nil {
		return c.failure(ctx, "script", err)
	}
	if c.Platform.OS == platformWindows {
		c.windowsCleanup, c.windowsCleanupInput = powershellStreamCommand(windowsCleanup(o, token))
	}
	started, err := c.startSession(ctx, command, input)
	keep := false
	defer func() {
		if !keep && c.session != nil {
			_ = c.transport.Close()
			_ = c.session.Close()
			_ = c.client.Close()
			if started {
				_ = c.session.Wait()
			}
		}
	}()
	if err != nil {
		return err
	}
	if err = c.transfer(ctx, file, token); err != nil {
		return err
	}
	stopBootstrap()
	if err = ctx.Err(); err != nil {
		return c.failure(ctx, "start", err)
	}
	keep = true
	return nil
}

func lifecycleCommand(
	o *normalizedOptions,
	artifact *Artifact,
	platform string,
	token string,
) (string, []byte, error) {
	switch platform {
	case platformWindows:
		script, err := windowsLifecycle(o, artifact, token)
		if err != nil {
			return "", nil, err
		}
		command, input := powershellStreamCommand(script)
		return command, input, nil
	case platformLinux, platformDarwin:
		script, err := posixLifecycle(o, artifact, token)
		if err != nil {
			return "", nil, err
		}
		return posixCommand(script), nil, nil
	default:
		return "", nil, errors.New("bootstrap: unsupported deployment platform")
	}
}

func (c *Connection) startSession(ctx context.Context, command string, input []byte) (bool, error) {
	session, err := c.client.NewSession()
	if err != nil {
		return false, c.failure(ctx, "session", err)
	}
	c.session = session
	session.Stderr = c.stderr
	c.stdin, err = session.StdinPipe()
	if err != nil {
		return false, c.failure(ctx, "stdin", err)
	}
	stdout, err := session.StdoutPipe()
	if err != nil {
		return false, c.failure(ctx, "stdout", err)
	}
	if err = session.Start(command); err != nil {
		return false, c.failure(ctx, "start", err)
	}
	if len(input) != 0 {
		if _, err = io.Copy(c.stdin, bytes.NewReader(input)); err != nil {
			return true, c.failure(ctx, "script upload", err)
		}
	}
	c.reader = bufio.NewReaderSize(stdout, bootstrapOutputLimit)
	return true, nil
}

func (c *Connection) transfer(ctx context.Context, file *os.File, token string) error {
	line, err := statusLine(c.reader)
	if err != nil {
		return c.failure(ctx, "prepare", err)
	}
	switch line {
	case "SB1 CACHE " + token:
		c.Cached = true
	case "SB1 ARGUMENT_LIMIT " + token:
		return c.failure(ctx, "authority", windowsBrokerCommandLineError())
	case "SB1 UPLOAD " + token:
		if _, err = io.CopyN(c.stdin, file, c.Artifact.Size); err != nil {
			return c.failure(ctx, "upload", err)
		}
	default:
		return c.failure(ctx, "prepare", errors.New("unexpected bootstrap status"))
	}
	line, err = statusLine(c.reader)
	if err != nil {
		return c.failure(ctx, "remote integrity", err)
	}
	if line == "SB1 ARGUMENT_LIMIT "+token {
		return c.failure(ctx, "authority", windowsBrokerCommandLineError())
	}
	if line != "SB1 RUN "+token {
		return c.failure(ctx, "remote integrity", errors.New("unexpected bootstrap start status"))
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
		c.mu.Lock()
		c.exitErr = exitErr
		c.mu.Unlock()
		close(c.done)
		stopContext()
		if lifetime != nil {
			lifetime.Stop()
		}
		_ = c.client.Close()
	}()
}

func (c *Connection) Read(p []byte) (int, error) { return c.reader.Read(p) }

// Write serializes broker input with shutdown EOF.
func (c *Connection) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.stdin.Write(p)
}

// Stderr returns the retained prefix and whether additional diagnostics dropped.
// SSH stderr is always drained, including after the retained prefix fills.
func (c *Connection) Stderr() (string, bool) { return c.stderr.snapshot() }

func (c *Connection) Wait() error {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exitErr
}

// Close arms a raw-transport deadline before waiting for active writes and EOF.
// A bounded grace period precedes TERM on POSIX or a Windows cleanup channel.
func (c *Connection) Close() error {
	c.closeOnce.Do(func() {
		deadline := time.Now().Add(c.cleanupTimeout)
		timedOut := false
		// Raw transport closure cannot queue behind the input lock or SSH EOF,
		// signal, or channel writes. Arm it before any of those can block.
		force := time.AfterFunc(c.cleanupTimeout, func() { _ = c.transport.Close() })
		defer func() {
			if !force.Stop() || timedOut {
				c.closeErr = errors.Join(
					c.closeErr,
					errors.New("bootstrap: cleanup deadline exceeded; remote artifacts may remain"),
				)
			}
		}()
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
		_ = c.transport.Close()
		_ = c.session.Close()
		_ = c.client.Close()
	})
	return c.closeErr
}

func (c *Connection) requestStop(deadline time.Time) {
	if c.windowsCleanup == "" {
		_ = c.session.Signal(ssh.SIGTERM)
		return
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	_, cleanupErr := runCommandInput(
		ctx,
		c.client,
		c.windowsCleanup,
		bytes.NewReader(c.windowsCleanupInput),
		c.stderr,
	)
	cancel()
	if cleanupErr != nil {
		select {
		case <-c.done:
		default:
			c.closeErr = fmt.Errorf("bootstrap Windows cleanup: %w", cleanupErr)
		}
	}
}

func normalize(options *Options) (*normalizedOptions, error) {
	if options == nil {
		return nil, fmt.Errorf("bootstrap: Options is required: %w", os.ErrInvalid)
	}
	if err := validateConnectionOptions(options); err != nil {
		return nil, err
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
	manifest, err := snapshotManifest(options)
	if err != nil {
		return nil, err
	}
	o := &normalizedOptions{
		Address: options.Address, SSHConfig: snapshotSSHConfig(options.SSHConfig),
		Manifest: manifest, ArtifactDir: options.ArtifactDir, Protocol: options.Protocol,
		RemoteDirs: slices.Clone(options.RemoteDirs), OwnerID: options.OwnerID,
		StaleLimit: options.StaleLimit, BootstrapTimeout: options.BootstrapTimeout,
		CleanupTimeout: options.CleanupTimeout, MaxSessionDuration: options.MaxSessionDuration,
		MaxArtifactBytes: options.MaxArtifactBytes, Cache: options.Cache, DialContext: options.DialContext,
		FilesystemPolicy: filesystemPolicy,
		ServicePolicy:    servicePolicy, ProcessControl: options.AllowProcessControl,
		PackagePolicy: packagePolicy, DeviceDetails: options.AllowDeviceDetails,
		ProcessDetail: options.AllowProcessDetail,
		ProcessInventory: options.AllowProcessInventory,
		ProcessIcons:     options.AllowProcessIcons,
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

func validateConnectionOptions(options *Options) error {
	if options.SSHConfig == nil || options.SSHConfig.HostKeyCallback == nil {
		return errors.New("bootstrap: SSHConfig with HostKeyCallback is required")
	}
	if options.SSHConfig.User == "" {
		return errors.New("bootstrap: SSH user is required")
	}
	host, port, err := net.SplitHostPort(options.Address)
	if err != nil || host == "" || port == "" {
		return errors.New("bootstrap: Address must be host:port")
	}
	if options.ArtifactDir == "" {
		return errors.New("bootstrap: ArtifactDir is required")
	}
	if len(options.RemoteDirs) > maxRemoteDirectories {
		return errors.New("bootstrap: at most eight deployment directories allowed")
	}
	return nil
}

func snapshotManifest(options *Options) (Manifest, error) {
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
	return manifest, nil
}

func snapshotSSHConfig(original *ssh.ClientConfig) *ssh.ClientConfig {
	config := *original
	config.Auth = slices.Clone(config.Auth)
	config.HostKeyAlgorithms = slices.Clone(config.HostKeyAlgorithms)
	config.KeyExchanges = slices.Clone(config.KeyExchanges)
	config.Ciphers = slices.Clone(config.Ciphers)
	config.MACs = slices.Clone(config.MACs)
	return &config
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
		o.CleanupTimeout < minCleanupTimeout || o.CleanupTimeout > maxCleanupTimeout || o.MaxSessionDuration < 0 {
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
	if o.OwnerID == "" {
		digest := sha256.Sum256([]byte(o.Address + "\x00" + o.SSHConfig.User))
		o.OwnerID = hex.EncodeToString(digest[:ownerDigestBytes])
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

func dialSSH(ctx context.Context, o *normalizedOptions) (*ssh.Client, net.Conn, error) {
	config := o.SSHConfig
	dial := o.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: config.Timeout}).DialContext
	}
	conn, err := dial(ctx, "tcp", o.Address)
	if err != nil {
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	connection, channels, requests, err := ssh.NewClientConn(conn, o.Address, config)
	if err != nil {
		_ = conn.Close()
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, err
	}
	if ctx.Err() != nil {
		_ = connection.Close()
		return nil, nil, ctx.Err()
	}
	return ssh.NewClient(connection, channels, requests), conn, nil
}

func discover(ctx context.Context, client *ssh.Client, stderr *boundedBuffer) (Platform, error) {
	output, posixErr := runCommand(ctx, client, posixCommand(posixDiscovery), stderr)
	if posixErr == nil {
		var platform Platform
		platform, posixErr = parseDiscovery(output)
		if posixErr == nil {
			return platform, nil
		}
	}
	if ctx.Err() != nil {
		return Platform{}, ctx.Err()
	}
	output, windowsErr := runCommand(ctx, client, powershellCommand(windowsDiscovery), stderr)
	if windowsErr == nil {
		var platform Platform
		platform, windowsErr = parseDiscovery(output)
		if windowsErr == nil {
			return platform, nil
		}
	}
	return Platform{}, errors.Join(posixErr, windowsErr)
}

func parseDiscovery(output string) (Platform, error) {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	if len(lines) != 5 || lines[0] != "SB_DISCOVERY_V1" || lines[4] != "" ||
		!metadataText(lines[3], discoveryKernelLimit) ||
		lines[3] == "" {
		return Platform{}, errors.New("invalid discovery response")
	}
	if !supportedPlatform(lines[1]) {
		return Platform{}, errors.New("unsupported remote operating system")
	}
	if !supportedArchitecture(lines[2]) {
		return Platform{}, errors.New("unsupported remote architecture")
	}
	return Platform{OS: lines[1], Arch: lines[2], Kernel: lines[3]}, nil
}

func runCommand(ctx context.Context, client *ssh.Client, command string, stderr *boundedBuffer) (string, error) {
	return runCommandInput(ctx, client, command, nil, stderr)
}

func runCommandInput(
	ctx context.Context,
	client *ssh.Client,
	command string,
	input io.Reader,
	stderr *boundedBuffer,
) (string, error) {
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	stdout := newBoundedBuffer(bootstrapOutputLimit)
	session.Stdout, session.Stderr = stdout, stderr
	session.Stdin = input
	err = session.Run(command)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	text, truncated := stdout.snapshot()
	if truncated {
		return "", errors.New("bootstrap command output exceeds limit")
	}
	return text, err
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
