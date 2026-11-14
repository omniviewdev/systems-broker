package bootstrap_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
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
)

// TestRealSSHDeployment uses actual release artifacts and an actual SSH server.
// It does not replace host-key verification, authentication, or the executable.
// The separate repository integration harness covers protocol/native telemetry.
func TestRealSSHDeployment(t *testing.T) {
	t.Parallel()
	options := realSSHOptionsFactory(t)
	for _, mode := range []string{"normal-close", "context-cancel"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			runRealSSHDeployment(t, options(), mode)
		})
	}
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
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return func() *bootstrap.Options {
		options := &bootstrap.Options{
			Address: address,
			SSHConfig: &ssh.ClientConfig{
				User: user, Auth: methods, HostKeyCallback: callback, Timeout: 5 * time.Second,
			},
			Manifest: manifest, ArtifactDir: artifactDir,
			BootstrapTimeout: time.Minute, CleanupTimeout: 10 * time.Second,
		}
		if directory != "" {
			options.RemoteDirs = []string{directory}
		}
		return options
	}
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
	connection, err := bootstrap.Connect(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	if connection.Cached {
		t.Fatal("ephemeral deployment unexpectedly used cache")
	}
	exited := make(chan error, 1)
	go func() { exited <- connection.Wait() }()
	select {
	case exitErr := <-exited:
		t.Fatalf("broker exited immediately: %v", exitErr)
	case <-time.After(100 * time.Millisecond):
	}
	switch mode {
	case "context-cancel":
		cancel()
	case "normal-close":
		if closeErr := connection.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
	default:
		t.Fatalf("unknown SSH fixture close mode %q", mode)
	}
	var exitErr error
	select {
	case exitErr = <-exited:
	case <-time.After(12 * time.Second):
		t.Fatal("SSH cancellation left broker session alive")
	}
	if mode == "normal-close" && exitErr != nil {
		t.Fatal(exitErr)
	}
	assertRealSSHClean(t, options, connection.Platform.OS)
}

func assertRealSSHClean(t *testing.T, options *bootstrap.Options, platform string) {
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
	client := ssh.NewClient(connection, channels, requests)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	session.Stdout, session.Stderr = io.Discard, io.Discard
	if err = session.Run(realSSHInspectionCommand(options, platform)); err != nil {
		t.Fatalf("cleanup inspection failed or owned deployment directory remains: %v", err)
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
