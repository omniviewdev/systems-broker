package bootstrap_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// TestRealSSHDeployment uses actual release artifacts and an actual SSH server.
// It does not replace host-key verification, authentication, or the executable.
// On Linux it also negotiates the binary protocol and reads native memory.
func TestRealSSHDeployment(t *testing.T) {
	t.Parallel()
	options := realSSHOptionsFactory(t)
	for _, mode := range []string{"normal-close", "context-cancel", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			runRealSSHDeployment(t, options(), mode)
		})
	}
	t.Run("host-key-rejection", func(t *testing.T) {
		t.Parallel()
		setting := options()
		mismatch := errors.New("target host key mismatch")
		setting.SSHConfig.HostKeyCallback = func(string, net.Addr, ssh.PublicKey) error { return mismatch }
		connection, err := bootstrap.Connect(t.Context(), setting)
		if connection != nil {
			_ = connection.Close()
			t.Fatal("untrusted host key allowed bootstrap")
		}
		if !errors.Is(err, mismatch) {
			t.Fatalf("untrusted host key did not fail authentication: %v", err)
		}
	})
}

func realSSHOptionsFactory(t *testing.T) func() *bootstrap.Options {
	t.Helper()
	address := os.Getenv("BROKER_SSH_ADDRESS")
	if address == "" {
		t.Skip("set BROKER_SSH_ADDRESS for real SSH deployment tests")
	}
	user := os.Getenv("BROKER_SSH_USER")
	knownHosts := os.Getenv("BROKER_SSH_KNOWN_HOSTS")
	artifactDir := os.Getenv("BROKER_SSH_ARTIFACT_DIR")
	manifestPath := os.Getenv("BROKER_SSH_MANIFEST")
	directory := os.Getenv("BROKER_SSH_REMOTE_DIR")
	if user == "" || knownHosts == "" || artifactDir == "" || manifestPath == "" {
		t.Fatal("SSH integration requires USER, KNOWN_HOSTS, ARTIFACT_DIR, and MANIFEST configuration")
	}
	callback, err := knownhosts.New(knownHosts)
	if err != nil {
		t.Fatal(err)
	}
	methods := realSSHAuth(t)
	keyPath := os.Getenv("BROKER_SSH_MANIFEST_PUBLIC_KEY")
	signaturePath := os.Getenv("BROKER_SSH_MANIFEST_SIGNATURE")
	manifest := readIntegrationManifest(t, manifestPath, keyPath, signaturePath)
	var hostKeyAlgorithms []string
	if algorithms := os.Getenv("BROKER_SSH_HOST_KEY_ALGORITHMS"); algorithms != "" {
		hostKeyAlgorithms = strings.Split(algorithms, ",")
	}
	return func() *bootstrap.Options {
		options := &bootstrap.Options{
			Address: address,
			SSHConfig: &ssh.ClientConfig{
				User: user, Auth: methods, HostKeyCallback: callback, Timeout: 5 * time.Second,
				HostKeyAlgorithms: hostKeyAlgorithms,
			},
			Manifest: manifest, ArtifactDir: artifactDir,
			RequireSignature: keyPath != "" || signaturePath != "",
			BootstrapTimeout: time.Minute, CleanupTimeout: 10 * time.Second,
		}
		if directory != "" {
			options.RemoteDirs = []string{directory}
		}
		return options
	}
}

func readIntegrationManifest(t *testing.T, manifestPath, keyPath, signaturePath string) bootstrap.Manifest {
	t.Helper()
	read := func(path string) []byte {
		if path == "" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	manifest, err := bootstrap.ParseManifest(read(manifestPath), ed25519.PublicKey(read(keyPath)), read(signaturePath))
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func realSSHAuth(t *testing.T) []ssh.AuthMethod {
	t.Helper()
	var methods []ssh.AuthMethod
	if path := os.Getenv("BROKER_SSH_IDENTITY"); path != "" {
		methods = append(methods, ssh.PublicKeys(realSSHSigner(t, path)))
	}
	if socket := os.Getenv("BROKER_SSH_AGENT_SOCK"); socket != "" {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		connection, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = connection.Close() })
		methods = append(methods, ssh.PublicKeysCallback(agent.NewClient(connection).Signers))
	}
	if password := os.Getenv("BROKER_SSH_PASSWORD"); password != "" {
		methods = append(methods, ssh.Password(password))
	}
	if len(methods) == 0 {
		t.Fatal("configure IDENTITY, AGENT_SOCK, or PASSWORD for SSH integration")
	}
	return methods
}

func realSSHSigner(t *testing.T, path string) ssh.Signer {
	t.Helper()
	key, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var signer ssh.Signer
	if passphrase := os.Getenv("BROKER_SSH_IDENTITY_PASSPHRASE"); passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(key, []byte(passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey(key)
	}
	if err != nil {
		t.Fatal("cannot parse configured SSH integration key")
	}
	return signer
}

func runRealSSHDeployment(t *testing.T, options *bootstrap.Options, mode string) {
	t.Helper()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	options.OwnerID = "integration-" + hex.EncodeToString(nonce[:])
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var raw net.Conn
	if mode == "disconnect" {
		// The routed socket may stop delivering data without delivering EOF to
		// the guest. A short test-only broker lease still bounds target cleanup.
		options.MaxSessionDuration = 5 * time.Second
		options.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			var err error
			raw, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
			return raw, err
		}
	}
	connection, err := bootstrap.Connect(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if connection.Cached {
		t.Fatal("ephemeral deployment unexpectedly used cache")
	}
	if mode == "disconnect" && connection.Platform.OS != "linux" {
		t.Skip("abrupt-disconnect cleanup assertion requires Linux")
	}
	broker, err := client.Dial(ctx, connection, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	if connection.Platform.OS == "linux" {
		verifyLinuxHostMemory(ctx, t, broker)
	}
	switch mode {
	case "context-cancel":
		cancel()
	case "normal-close":
		if closeErr := broker.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	case "disconnect":
		if closeErr := raw.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	default:
		t.Fatalf("unknown SSH fixture close mode %q", mode)
	}
	exitErr := waitIntegrationBroker(t, connection)
	if mode == "normal-close" && exitErr != nil {
		t.Fatal(exitErr)
	}
	if mode == "disconnect" && exitErr == nil {
		t.Fatal("SSH disconnect did not report a transport failure")
	}
	if mode != "disconnect" {
		if closeErr := connection.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	}
	assertRealSSHClean(t, options, connection.Platform.OS, mode == "disconnect")
}

func waitIntegrationBroker(t *testing.T, connection *bootstrap.Connection) error {
	t.Helper()
	exited := make(chan error, 1)
	go func() { exited <- connection.Wait() }()
	select {
	case err := <-exited:
		return err
	case <-time.After(12 * time.Second):
		t.Fatal("bootstrap broker did not exit after shutdown")
		return nil
	}
}

func verifyLinuxHostMemory(ctx context.Context, t *testing.T, broker *client.Client) uint64 {
	t.Helper()
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	batch, err := broker.HostMetrics(probeCtx)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || batch.GetInstanceId() != broker.InstanceID() ||
		batch.GetMetadata().GetBootId() == "" {
		t.Fatal("no source-identified host metrics record")
	}
	host := batch.GetRecords()[0].GetHost()
	total, available := host.GetMemoryTotalBytes(), host.GetMemoryAvailableBytes()
	if host.GetOs() != "linux" || total == 0 || available > total {
		t.Fatalf("invalid Linux host memory: total=%d available=%d", total, available)
	}
	t.Logf("Linux host memory over broker stdio: total=%d available=%d bytes", total, available)
	return total
}

func assertRealSSHClean(t *testing.T, options *bootstrap.Options, platform string, waitForExpiry bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	transport, err := (&net.Dialer{}).DialContext(ctx, "tcp", options.Address)
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	stop := context.AfterFunc(ctx, func() { _ = transport.Close() })
	defer stop()
	connection, channels, requests, err := ssh.NewClientConn(transport, options.Address, options.SSHConfig)
	if err != nil {
		t.Fatal(err)
	}
	observer := ssh.NewClient(connection, channels, requests)
	defer observer.Close()
	command := realSSHInspectionCommand(options, platform)
	for {
		session, newSessionErr := observer.NewSession()
		if newSessionErr != nil {
			t.Fatal(newSessionErr)
		}
		session.Stdout, session.Stderr = io.Discard, io.Discard
		newSessionErr = session.Run(command)
		_ = session.Close()
		if newSessionErr == nil {
			return
		}
		exit, ok := errors.AsType[*ssh.ExitError](newSessionErr)
		if !waitForExpiry || !ok || exit.ExitStatus() != 1 {
			t.Fatalf("cleanup inspection failed or owned deployment directory remains: %v", newSessionErr)
		}
		select {
		case <-ctx.Done():
			t.Fatal("owned deployment directory remains after SSH teardown")
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func realSSHInspectionCommand(options *bootstrap.Options, platform string) string {
	if platform == "windows" {
		bases := `@([IO.Path]::GetTempPath(),[Environment]::GetFolderPath('LocalApplicationData'),[Environment]::GetFolderPath('UserProfile'))`
		if len(options.RemoteDirs) != 0 {
			parts := make([]string, len(options.RemoteDirs))
			for i, dir := range options.RemoteDirs {
				parts[i] = inspectionPowerShellData(dir)
			}
			bases = "@(" + strings.Join(parts, ",") + ")"
		}
		script := "$ErrorActionPreference='Stop';$Owner=" + inspectionPowerShellData(options.OwnerID) +
			";$Bases=" + bases +
			`;foreach($Base in $Bases){if($Base -and [IO.Directory]::Exists($Base)){if(Get-ChildItem -LiteralPath $Base -Directory -Force -Filter ".systems-broker-$Owner-*" | Select-Object -First 1){throw 'Owned deployment directory remains'}}}`
		return inspectionPowerShellCommand(script)
	}
	bases := `/tmp "${HOME:-}"`
	if len(options.RemoteDirs) != 0 {
		parts := make([]string, len(options.RemoteDirs))
		for i, dir := range options.RemoteDirs {
			parts[i] = inspectionShellQuote(dir)
		}
		bases = strings.Join(parts, " ")
	}
	pattern := inspectionShellQuote(".systems-broker-" + options.OwnerID + "-*")
	script := "for base in " + bases + `; do [ -d "$base" ] || continue; if [ -n "$(find "$base/." ! -name . -prune -name ` +
		pattern + ` -type d -print 2>/dev/null | head -n 1)" ]; then exit 1; fi; done`
	return "sh -c " + inspectionShellQuote(script)
}

func inspectionShellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func inspectionPowerShellData(value string) string {
	return "([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" +
		base64.StdEncoding.EncodeToString([]byte(value)) + "')))"
}

func inspectionPowerShellCommand(script string) string {
	const utf16UnitBytes = 2
	units := utf16.Encode([]rune(script))
	data := make([]byte, len(units)*utf16UnitBytes)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(data[i*utf16UnitBytes:], unit)
	}
	return "powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand " + base64.StdEncoding.EncodeToString(
		data,
	)
}
