package bootstrap

import (
	"context"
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

	policyv1alpha1 "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/internal/sshsession"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// Options configures the SSH convenience path. See [ExecOptions] for shared
// deployment and grant semantics. The caller must not mutate these options or
// referenced values concurrently with Connect.
type Options struct {
	Address          string
	SSHConfig        *ssh.ClientConfig
	Manifest         Manifest
	ArtifactDir      string
	Protocol         ProtocolRange
	RequireSignature bool
	// RequireReleaseSignature has the meaning of ExecOptions.RequireReleaseSignature.
	RequireReleaseSignature bool
	RemoteDirs              []string
	// OwnerID defaults to a stable digest of Address and SSHConfig.User.
	OwnerID               string
	DisableReconcile      bool
	StaleLimit            int
	BootstrapTimeout      time.Duration
	UploadIdleTimeout     time.Duration
	UploadTimeout         time.Duration
	OnProgress            func(Progress)
	VerifyTimeout         time.Duration
	MinLinkRate           int64
	NoCompression         bool
	BeforeUpload          func(context.Context) (func(), error)
	UploadWriter          func(context.Context, io.Writer) io.Writer
	Keep                  KeepOptions
	CleanupTimeout        time.Duration
	MaxSessionDuration    time.Duration
	MaxArtifactBytes      int64
	FilesystemRoots       []filesystem.RootGrant
	ServiceGrants         []servicecontrol.Grant
	AllowProcessControl   bool
	AllowDeviceDetails    bool
	AllowDriveTopology    bool
	AllowEnclosureQueries bool
	AllowProcessDetail    bool
	AllowProcessInventory bool
	AllowProcessIcons     bool
	AllowServiceProcesses bool
	AllowLogs             bool
	PackageManagement     packagecontrol.Policy
	// CollectionGrants lists the local sources session collection policies may read.
	CollectionGrants *policyv1alpha1.CollectionGrants
	// DialContext supports caller-owned routing, such as a proxy dialer.
	DialContext func(context.Context, string, string) (net.Conn, error)
}

// SSHOptions configures an owned SSH exec transport. Use a verified target host
// key and caller-supplied authentication. Bootstrap never forwards an agent.
type SSHOptions struct {
	Address     string
	SSHConfig   *ssh.ClientConfig
	DialContext func(context.Context, string, string) (net.Conn, error)
}

// Connect authenticates SSH and deploys a broker over [ConnectExec]'s staging
// path. ctx governs bootstrap and the returned connection lifetime. A nil
// options value wraps [os.ErrInvalid].
func Connect(ctx context.Context, options *Options) (*Connection, error) {
	o, err := normalize(options)
	if err != nil {
		return nil, err
	}
	return connect(ctx, o)
}

// OpenSSH authenticates SSH and returns an exec transport for [ExecOptions.Open].
// ctx bounds dialing and authentication, not later exec sessions. options and
// its referenced values must not be mutated concurrently with OpenSSH.
func OpenSSH(ctx context.Context, options *SSHOptions) (ExecTransport, error) {
	o, err := normalizeSSH(options)
	if err != nil {
		return nil, err
	}
	return o.open(ctx)
}

func normalize(options *Options) (*normalizedOptions, error) {
	if options == nil {
		return nil, fmt.Errorf("bootstrap: Options is required: %w", os.ErrInvalid)
	}
	sshOptions, err := normalizeSSH(&SSHOptions{
		Address: options.Address, SSHConfig: options.SSHConfig, DialContext: options.DialContext,
	})
	if err != nil {
		return nil, err
	}
	owner := options.OwnerID
	if owner == "" {
		digest := sha256.Sum256([]byte(sshOptions.Address + "\x00" + sshOptions.SSHConfig.User))
		owner = hex.EncodeToString(digest[:ownerDigestBytes])
	}
	return normalizeExec(&ExecOptions{
		Open: sshOptions.open, OwnerID: owner,
		Manifest: options.Manifest, ArtifactDir: options.ArtifactDir,
		Protocol: options.Protocol, RequireSignature: options.RequireSignature,
		RequireReleaseSignature: options.RequireReleaseSignature,
		RemoteDirs:              options.RemoteDirs, DisableReconcile: options.DisableReconcile,
		StaleLimit: options.StaleLimit, BootstrapTimeout: options.BootstrapTimeout,
		UploadIdleTimeout: options.UploadIdleTimeout, UploadTimeout: options.UploadTimeout,
		OnProgress: options.OnProgress, UploadWriter: options.UploadWriter,
		CleanupTimeout: options.CleanupTimeout, MaxSessionDuration: options.MaxSessionDuration,
		MaxArtifactBytes: options.MaxArtifactBytes, Keep: options.Keep,
		FilesystemRoots: options.FilesystemRoots, ServiceGrants: options.ServiceGrants,
		AllowProcessControl: options.AllowProcessControl, AllowDeviceDetails: options.AllowDeviceDetails,
		AllowDriveTopology: options.AllowDriveTopology, AllowEnclosureQueries: options.AllowEnclosureQueries,
		AllowProcessDetail: options.AllowProcessDetail, AllowProcessInventory: options.AllowProcessInventory,
		AllowProcessIcons: options.AllowProcessIcons, PackageManagement: options.PackageManagement,
		AllowServiceProcesses: options.AllowServiceProcesses,
		AllowLogs:             options.AllowLogs,
		CollectionGrants:      options.CollectionGrants,
	})
}

func normalizeSSH(options *SSHOptions) (*SSHOptions, error) {
	if options == nil || options.SSHConfig == nil || options.SSHConfig.HostKeyCallback == nil {
		return nil, errors.New("bootstrap: SSHConfig with HostKeyCallback is required")
	}
	if options.SSHConfig.User == "" {
		return nil, errors.New("bootstrap: SSH user is required")
	}
	host, port, err := net.SplitHostPort(options.Address)
	if err != nil || host == "" || port == "" {
		return nil, errors.New("bootstrap: Address must be host:port")
	}
	config := *options.SSHConfig
	config.Auth = slices.Clone(config.Auth)
	config.HostKeyAlgorithms = slices.Clone(config.HostKeyAlgorithms)
	config.KeyExchanges = slices.Clone(config.KeyExchanges)
	config.Ciphers = slices.Clone(config.Ciphers)
	config.MACs = slices.Clone(config.MACs)
	return &SSHOptions{Address: options.Address, SSHConfig: &config, DialContext: options.DialContext}, nil
}

func (o *SSHOptions) open(ctx context.Context) (ExecTransport, error) {
	dial := o.DialContext
	if dial == nil {
		dial = (&net.Dialer{Timeout: o.SSHConfig.Timeout}).DialContext
	}
	conn, err := dial(ctx, "tcp", o.Address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	connection, channels, requests, err := ssh.NewClientConn(conn, o.Address, o.SSHConfig)
	stop()
	if ctx.Err() != nil {
		_ = conn.Close()
		return nil, ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return &sshTransport{
		client: ssh.NewClient(connection, channels, requests), raw: conn, closed: make(chan struct{}),
	}, nil
}

type sshTransport struct {
	client    *ssh.Client
	closed    chan struct{}
	raw       net.Conn
	closeOnce sync.Once
	closeErr  error
}

// Start never sends the exec request after ctx ended or Close ran; see
// [ErrOutcomeUnknown] for a request that may already have been sent.
func (t *sshTransport) Start(ctx context.Context, argv []string, stderr io.Writer) (ExecSession, error) {
	command, err := sshExecCommand(argv)
	if err != nil {
		return nil, err
	}
	var stdin io.WriteCloser
	var stdout io.Reader
	session, err := sshsession.Start(ctx, t.closed, t.client, sshsession.Steps{
		Prepare: func(session *ssh.Session) error {
			session.Stderr = stderr
			var pipeErr error
			if stdin, pipeErr = session.StdinPipe(); pipeErr != nil {
				return pipeErr
			}
			stdout, pipeErr = session.StdoutPipe()
			return pipeErr
		},
		Run: func(session *ssh.Session) error { return session.Start(command) },
	})
	if err != nil {
		return nil, err
	}
	return &sshSession{Session: session, stdin: stdin, stdout: stdout}, nil
}

// Ping returns when the server answered a keepalive request; ctx ends the wait.
func (t *sshTransport) Ping(ctx context.Context) error { return pingClient(ctx, t.client, t.closed) }

// pingClient sends the keepalive request that any SSH server answers, with
// success or failure, and returns when the answer came, the transport closed
// or ctx ended.
func pingClient(ctx context.Context, client *ssh.Client, closed <-chan struct{}) error {
	done := make(chan error, 1)
	go func() {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-closed:
		return net.ErrClosed
	}
}

// Close must interrupt even a blocked channel write. Do not send an SSH request.
func (t *sshTransport) Close() error {
	t.closeOnce.Do(func() {
		close(t.closed)
		if err := t.raw.Close(); !errors.Is(err, net.ErrClosed) {
			t.closeErr = err
		}
	})
	return t.closeErr
}

type sshSession struct {
	*ssh.Session

	stdin  io.WriteCloser
	stdout io.Reader
}

func (s *sshSession) Stdin() io.WriteCloser { return s.stdin }
func (s *sshSession) Stdout() io.Reader     { return s.stdout }

func (s *sshSession) Terminate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.Signal(ssh.SIGTERM)
}

func sshExecCommand(argv []string) (string, error) {
	switch {
	case len(argv) == 3 && argv[0] == "sh" && argv[1] == "-c":
		return "sh -c " + shellQuote(argv[2]), nil
	case len(argv) == 8 && slices.Equal(argv[:6], powershellPrefix()):
		// Keep the exact Windows SSH command line for both cmd.exe and
		// PowerShell server shells. Only the generated loader needs quotes.
		switch argv[6] {
		case "-EncodedCommand":
			if argv[7] != "" && strings.IndexFunc(argv[7], func(c rune) bool {
				return (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') &&
					c != '+' && c != '/' && c != '='
			}) == -1 {
				return strings.Join(argv, " "), nil
			}
		case "-Command":
			if argv[7] != "" && strings.IndexFunc(argv[7], func(c rune) bool {
				return c < ' ' || c > '~' || strings.ContainsRune("\"$`%!", c)
			}) == -1 {
				return strings.Join(argv[:7], " ") + ` "` + argv[7] + `"`, nil
			}
		}
	}
	return "", errors.New("bootstrap: unsupported SSH exec arguments")
}
