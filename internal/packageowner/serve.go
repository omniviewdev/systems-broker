package packageowner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ownedSocketPath holds one basename beneath a checked, private native directory.
// Socket metadata and cleanup stay relative to that descriptor across renames.
type ownedSocketPath struct {
	parent *os.File
	name   string
}

// Serve runs one explicit foreground owner. Cancelling ctx stops admission and
// observations, not already admitted typed workers or their native operations.
func Serve(ctx context.Context, options Options) (err error) {
	if ctx == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "package owner context is required")
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	options, err = prepareOwnerOptions(options, false)
	if err != nil {
		return err
	}
	controller, err := newService(ctx, options)
	if err != nil {
		return err
	}
	// The service retains the permanent listener lock through socket cleanup.
	defer func() { err = errors.Join(err, controller.Close()) }()
	if err = privateDirectory(filepath.Dir(options.SocketPath), true); err != nil {
		return err
	}
	listener, identity, err := listenOwnerSocket(ctx, options.SocketPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = listener.Close()
		err = errors.Join(err, removeOwnedSocket(options.SocketPath, identity))
	}()
	return serveOwnerConnections(ctx, listener, ownerRequestHandler(controller.Handle))
}

// Dial opens only an already running owner. It authenticates the server with
// kernel peer credentials and never starts a process or creates state.
func Dial(ctx context.Context, socket string) (net.Conn, error) {
	if ctx == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "package owner context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSocketPath(socket, true); err != nil {
		return nil, err
	}
	if err := privateDirectory(filepath.Dir(socket), false); err != nil {
		return nil, err
	}
	before, err := validateSocketFile(socket)
	if err != nil {
		return nil, err
	}
	var dialer net.Dialer
	connection, err := dialer.DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("connect to explicit package owner: %w", err)
	}
	unixConnection, ok := connection.(*net.UnixConn)
	if !ok {
		return nil, errors.Join(
			extension.Status(v1.Code_UNSUPPORTED, "package owner requires a native Unix connection"),
			connection.Close(),
		)
	}
	if _, err = authenticatePeer(unixConnection); err != nil {
		return nil, errors.Join(err, connection.Close())
	}
	after, err := validateSocketFile(socket)
	if err != nil || !os.SameFile(before, after) {
		return nil, errors.Join(
			extension.Status(v1.Code_STALE_IDENTITY, "package owner socket changed during connection"),
			err,
			connection.Close(),
		)
	}
	return connection, nil
}

func prepareOwnerOptions(options Options, inspect bool) (Options, error) {
	if _, err := currentNativeUID(); err != nil {
		return Options{}, err
	}
	if err := validateTransportPath(options.StateDirectory); err != nil {
		return Options{}, fmt.Errorf("package owner state directory: %w", err)
	}
	if !inspect {
		if err := validateSocketPath(options.SocketPath, true); err != nil {
			return Options{}, err
		}
		if options.SocketPath == options.StateDirectory ||
			strings.HasPrefix(options.SocketPath, options.StateDirectory+string(filepath.Separator)) {
			return Options{}, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"package owner socket must be outside the durable state store",
			)
		}
	}
	if len(options.Prefixes) == 0 || len(options.Prefixes) > transportMaxPrefixes {
		return Options{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package owner requires between 1 and 16 explicit Homebrew prefixes",
		)
	}
	prefixes := slices.Clone(options.Prefixes)
	seen := make(map[string]struct{}, len(prefixes))
	for index := range prefixes {
		config := &prefixes[index]
		if _, exists := seen[config.Prefix]; exists {
			return Options{}, extension.Status(v1.Code_INVALID_ARGUMENT, "Homebrew prefix is repeated")
		}
		seen[config.Prefix] = struct{}{}
		if err := normalizeOwnerPrefix(options.StateDirectory, config, inspect); err != nil {
			return Options{}, err
		}
	}
	options.Prefixes = prefixes
	if err := privateDirectory(filepath.Dir(options.StateDirectory), false); err != nil {
		return Options{}, err
	}
	return options, nil
}

func normalizeOwnerPrefix(state string, config *homebrewexec.Config, inspect bool) error {
	policy, err := homebrewexec.NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return err
	}
	config.GitTrustPolicy = policy
	if err = validateTransportPath(config.Prefix); err != nil {
		return fmt.Errorf("homebrew prefix: %w", err)
	}
	if !inspect && !config.AllowQueries && !config.AllowFormulaUpgrades {
		return extension.Status(
			v1.Code_POLICY_DENIED,
			"each Homebrew prefix requires an explicit native execution grant",
		)
	}
	if config.AllowFormulaUpgrades && !config.AllowQueries {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"formula upgrades require an explicit query grant",
		)
	}
	if config.ExpectedCodeDigest != "" && !validTransportCodeDigest(config.ExpectedCodeDigest) {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"expected code digest must be a lowercase SHA-256",
		)
	}
	digest := sha256.Sum256([]byte(config.Prefix))
	root := filepath.Join(state, "native", hex.EncodeToString(digest[:]))
	for _, directory := range []struct {
		configured *string
		name       string
	}{
		{&config.Home, "home"}, {&config.Cache, "cache"},
		{&config.Logs, "logs"}, {&config.Temporary, "tmp"},
	} {
		expected := filepath.Join(root, directory.name)
		if *directory.configured != "" && *directory.configured != expected {
			return extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"native execution directories must be private owner-state children",
			)
		}
		if err = validateTransportPath(expected); err != nil {
			return err
		}
		*directory.configured = expected
	}
	return nil
}

func validTransportCodeDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' && character < 'a' || character > 'f' {
			return false
		}
	}
	return true
}

// Store initialization must precede native child creation. The controller holds
// its listener lock before calling this helper; inspection never enrolls prefixes.
func createOwnerNativeDirectories(options Options) error {
	if err := privateDirectory(options.StateDirectory, false); err != nil {
		return err
	}
	if err := privateDirectory(filepath.Join(options.StateDirectory, "native"), true); err != nil {
		return err
	}
	for _, config := range options.Prefixes {
		for _, directory := range []string{filepath.Dir(config.Home), config.Home, config.Cache, config.Logs, config.Temporary} {
			if err := privateDirectory(directory, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateTransportPath(path string) error {
	if path == "" || path == string(filepath.Separator) || len(path) > transportMaxPathBytes ||
		!utf8.ValidString(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "operator path must be an absolute canonical non-root path")
	}
	for _, character := range path {
		if character < ' ' || character == '\x7f' {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "operator path contains control characters")
		}
	}
	return nil
}

func ownerRequestHandler(
	handle func(context.Context, *v1.PackageManagementRequest, int) (*v1.PackageManagementResult, error),
) protocol.Handler {
	return func(ctx context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		if request.GetOperation() != v1.Operation_OPERATION_PACKAGE_MANAGEMENT {
			return extension.Status(v1.Code_UNSUPPORTED, "package owner accepts only package management operation 8")
		}
		if request.GetProbe() != "packages.management" || request.GetPackageManagement() == nil {
			return extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"package owner requires a typed package management request",
			)
		}
		result, err := handle(ctx, request.GetPackageManagement(), extension.ResponseBudget(ctx))
		if err != nil {
			return err
		}
		return emit(&v1.Batch{PackageManagement: result})
	}
}

const (
	ownerProtocolFrameBytes = 1 << 20
	ownerProtocolStreams    = 4
)

func serveOwnerConnections(ctx context.Context, listener *net.UnixListener, handler protocol.Handler) error {
	var incarnation [16]byte
	if _, err := rand.Read(incarnation[:]); err != nil {
		return fmt.Errorf("create package owner listener incarnation: %w", err)
	}
	options := protocol.Options{
		MaxFrame: ownerProtocolFrameBytes, MaxStreams: ownerProtocolStreams, InitialWindow: ownerProtocolFrameBytes,
		InstanceID: hex.EncodeToString(incarnation[:]),
	}
	connectionContext, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(connectionContext, func() { _ = listener.Close() })
	var connections sync.WaitGroup
	defer func() {
		cancel()
		stop()
		_ = listener.Close()
		connections.Wait()
	}()
	slots := make(chan struct{}, transportMaxConnections)
	for {
		connection, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("accept package owner connection: %w", err)
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = connection.Close()
			continue
		}
		if _, err = authenticatePeer(connection); err != nil {
			_ = connection.Close()
			<-slots
			continue
		}
		connections.Go(func() {
			defer func() { <-slots }()
			_ = protocol.Serve(connectionContext, connection, options, handler)
		})
	}
}

// The caller must hold the store's permanent listener lock before calling this.
func listenOwnerSocket(ctx context.Context, path string) (*net.UnixListener, os.FileInfo, error) {
	if err := validateSocketPath(path, true); err != nil {
		return nil, nil, err
	}
	if err := privateDirectory(filepath.Dir(path), false); err != nil {
		return nil, nil, err
	}
	if err := removeStaleSocket(ctx, path); err != nil {
		return nil, nil, err
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, nil, fmt.Errorf("listen on explicit package owner socket: %w", err)
	}
	listener.SetUnlinkOnClose(false)
	identity, err := os.Lstat(path)
	if err != nil {
		return nil, nil, errors.Join(err, listener.Close())
	}
	if err = os.Chmod(path, 0o600); err != nil {
		return nil, nil, errors.Join(err, listener.Close(), removeOwnedSocket(path, identity))
	}
	current, err := validateSocketFile(path)
	if err != nil || !os.SameFile(identity, current) {
		return nil, nil, errors.Join(
			extension.Status(v1.Code_STALE_IDENTITY, "new package owner socket changed"),
			err,
			listener.Close(),
		)
	}
	return listener, identity, nil
}

func removeStaleSocket(ctx context.Context, path string) error {
	before, err := validateSocketFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	probeContext, cancel := context.WithTimeout(ctx, transportSocketProbeTimeout)
	defer cancel()
	var dialer net.Dialer
	connection, err := dialer.DialContext(probeContext, "unix", path)
	if err == nil {
		return errors.Join(
			extension.Status(v1.Code_RESOURCE_EXHAUSTED, "package owner socket already has a live listener"),
			connection.Close(),
		)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("existing package owner socket is not proven inactive: %w", err)
	}
	return removeOwnedSocket(path, before)
}

func removeOwnedSocket(path string, identity os.FileInfo) (err error) {
	socket, err := openOwnedSocketPath(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, socket.parent.Close()) }()
	if err = socket.removeFile(identity); err != nil {
		return fmt.Errorf("remove owned package owner socket: %w", err)
	}
	return nil
}

func transportWorkerPathFits(path string, limit int, reserveWorker bool) bool {
	if len(path) > limit {
		return false
	}
	return !reserveWorker ||
		len(strings.TrimSuffix(filepath.Dir(path), string(filepath.Separator)))+1+transportWorkerNameBytes <= limit
}
