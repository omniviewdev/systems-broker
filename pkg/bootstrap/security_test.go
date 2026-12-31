//nolint:testpackage // Adversarial script and transport fixtures verify private trust checks and cleanup deadlines.
package bootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestConnectRejectsNilOptions(t *testing.T) {
	t.Parallel()
	if _, err := Connect(t.Context(), nil); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("nil options did not return an invalid-argument error: %v", err)
	}
}

func TestNormalizeOwnsValidatedSnapshot(t *testing.T) {
	t.Parallel()
	options := testOptions()
	options.RemoteDirs = []string{"/tmp"}
	options.SSHConfig.Auth = []ssh.AuthMethod{ssh.Password("test fixture")}
	options.SSHConfig.HostKeyAlgorithms = []string{ssh.KeyAlgoED25519}
	options.SSHConfig.Ciphers = []string{"aes128-ctr"}
	snapshot, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	sshSnapshot, err := normalizeSSH(&SSHOptions{Address: options.Address, SSHConfig: options.SSHConfig})
	if err != nil {
		t.Fatal(err)
	}
	options.Manifest.Artifacts[0].Version = "changed"
	options.RemoteDirs[0] = "/changed"
	options.SSHConfig.User = "changed"
	options.SSHConfig.Auth[0] = nil
	options.SSHConfig.HostKeyAlgorithms[0] = "changed"
	options.SSHConfig.Ciphers[0] = "changed"
	if snapshot.Manifest.Artifacts[0].Version != "1.0.0" || snapshot.RemoteDirs[0] != "/tmp" ||
		sshSnapshot.SSHConfig.User != "test" || sshSnapshot.SSHConfig.Auth[0] == nil ||
		sshSnapshot.SSHConfig.HostKeyAlgorithms[0] != ssh.KeyAlgoED25519 || sshSnapshot.SSHConfig.Ciphers[0] != "aes128-ctr" {
		t.Fatal("caller mutation changed the validated deployment snapshot")
	}
	if options.Protocol != (ProtocolRange{}) || options.BootstrapTimeout != 0 || options.Cache.MaxEntries != 0 {
		t.Fatal("normalization changed caller-owned options")
	}
}

func TestCacheSlotChecksBounds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, digest string
		entries      int
	}{
		{"short-digest", "f", 1},
		{"malformed-digest", strings.Repeat("g", 64), 1},
		{"zero-slots", strings.Repeat("f", 64), 0},
		{"negative-slots", strings.Repeat("f", 64), -1},
		{"too-many-slots", strings.Repeat("f", 64), maxCacheEntries + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := cacheSlot(tc.digest, tc.entries); err == nil {
				t.Fatal("invalid cache slot input accepted")
			}
		})
	}
	slot, err := cacheSlot(strings.Repeat("f", 64), maxCacheEntries)
	if err != nil || slot != maxCacheEntries-1 {
		t.Fatalf("maximum digest word changed its direct-mapped slot: %d %v", slot, err)
	}
}

func TestPOSIXRejectsMutableDeploymentChain(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	for _, nested := range []bool{false, true} {
		name := "base"
		if nested {
			name = "ancestor"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unsafe := filepath.Join(t.TempDir(), "cross-user-writable")
			if err := os.Mkdir(unsafe, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(unsafe, 0777); err != nil {
				t.Fatal(err)
			}
			base := unsafe
			if nested {
				base = filepath.Join(unsafe, "private-leaf")
				if err := os.Mkdir(base, 0700); err != nil {
					t.Fatal(err)
				}
			}
			requireLocalDeploymentFailure(
				t,
				localOptions(t, base),
				"no trusted writable executable deployment directory",
			)
		})
	}
}

func TestPOSIXAcceptsStickyDeploymentBase(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0777|os.ModeSticky); err != nil {
		t.Fatal(err)
	}
	deployment := startLocal(t, localOptions(t, base), strings.Repeat("a", 64))
	deployment.finish(t, []byte("sticky-directory binary transport\x00\xff"))
}

func TestPOSIXRejectsMutableCacheChain(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	unsafe := t.TempDir()
	if err := os.Chmod(unsafe, 0777); err != nil {
		t.Fatal(err)
	}
	options := localOptions(t, trustedTempDir(t))
	options.Cache = CacheOptions{
		Enabled:    true,
		Directory:  filepath.Join(unsafe, "cache"),
		MaxEntries: 1,
		MaxBytes:   4096,
	}
	requireLocalDeploymentFailure(t, options, "cache parent directory chain is not trusted")
}

func requireLocalDeploymentFailure(t *testing.T, options *normalizedOptions, diagnostic string) {
	t.Helper()
	manifest := testManifest([]byte(echoFixture))
	manifest.Artifacts[0].Platform = runtime.GOOS
	script, err := posixLifecycle(options, &manifest.Artifacts[0], strings.Repeat("b", 64), 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "sh", "-c", script)
	command.Stdin = strings.NewReader(echoFixture)
	output, err := command.CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte(diagnostic)) {
		t.Fatalf("unsafe directory chain accepted or wrong failure: %v; %s", err, output)
	}
}

func TestPowerShellUnicodePathsRemainData(t *testing.T) {
	t.Parallel()
	var executable string
	for _, name := range []string{"powershell.exe", "pwsh"} {
		if path, err := exec.LookPath(name); err == nil {
			executable = path
			break
		}
	}
	if executable == "" {
		t.Skip("PowerShell required for native Unicode path quoting regression")
	}
	for _, value := range []string{
		"C:\\path'with ASCII quote",
		"C:\\path\u2018;throw 'path escaped literal';#",
		"C:\\path\u2019;throw 'path escaped literal';#",
	} {
		script := "$Value=" + powershellQuote(value) + ";" + windowsDataQuote +
			";$Code=& $Quote $Value;$Actual=& ([ScriptBlock]::Create($Code));" +
			"[Console]::Out.Write([Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($Actual)))"
		arguments := powershellCommand(script)
		// A cold PowerShell runtime can take several seconds to initialize on CI.
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		output, err := exec.CommandContext(ctx, executable, arguments[1:]...).CombinedOutput()
		contextErr := ctx.Err()
		cancel()
		if err != nil {
			t.Fatalf("PowerShell path quoting command failed (context %v): %v; %s", contextErr, err, output)
		}
		decoded, decodeErr := base64.StdEncoding.DecodeString(string(output))
		if decodeErr != nil || string(decoded) != value {
			t.Fatalf("PowerShell quote round trip changed path: %q %v", decoded, decodeErr)
		}
	}
}

func TestCloseBoundsBlockedSSHWrite(t *testing.T) {
	t.Parallel()
	connection, transport := stalledSSHSession(t)
	transport.mu.Lock()
	transport.stalled = true
	transport.mu.Unlock()
	result := make(chan error, 1)
	go func() { result <- connection.Close() }()
	select {
	case <-transport.writing:
	case <-time.After(2 * time.Second):
		_ = transport.Close()
		t.Fatal("SSH EOF did not reach the stalled transport fixture")
	}
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "cleanup deadline exceeded") {
			t.Fatalf("blocked EOF did not report bounded cleanup failure: %v", err)
		}
	case <-time.After(2 * time.Second):
		_ = transport.Close()
		t.Fatal("SSH write blocked Close past its independent transport deadline")
	}
}

type stalledSSHTransport struct {
	net.Conn

	mu        sync.Mutex
	stalled   bool
	writing   chan struct{}
	closed    chan struct{}
	writeOnce sync.Once
	closeOnce sync.Once
}

func (s *stalledSSHTransport) Write(data []byte) (int, error) {
	s.mu.Lock()
	stalled := s.stalled
	s.mu.Unlock()
	if !stalled {
		return s.Conn.Write(data)
	}
	s.writeOnce.Do(func() { close(s.writing) })
	<-s.closed
	return 0, net.ErrClosed
}

func (s *stalledSSHTransport) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return s.Conn.Close()
}

func stalledSSHSession(t *testing.T) (*Connection, *stalledSSHTransport) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{31}, ed25519.SeedSize))
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &ssh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)
	go serveStalledSSH(ctx, listener, serverConfig)
	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	transport := &stalledSSHTransport{Conn: raw, writing: make(chan struct{}), closed: make(chan struct{})}
	t.Cleanup(func() { _ = transport.Close() })
	stop := context.AfterFunc(ctx, func() { _ = transport.Close() })
	t.Cleanup(func() { stop() })
	clientConfig := &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey())}
	clientConn, channels, requests, err := ssh.NewClientConn(transport, listener.Addr().String(), clientConfig)
	if err != nil {
		t.Fatal(err)
	}
	execLane := &sshTransport{
		client: ssh.NewClient(clientConn, channels, requests), raw: transport, closed: make(chan struct{}),
	}
	t.Cleanup(func() { _ = execLane.Close() })
	stderr := newBoundedBuffer(stderrLimit)
	session, err := execLane.Start(ctx, posixCommand("exec systems-broker --stdio"), stderr)
	if err != nil {
		t.Fatal(err)
	}
	connection := &Connection{
		transport: execLane, session: session, stdin: session.Stdin(),
		stderr: stderr, done: make(chan struct{}), cleanupTimeout: minCleanupTimeout,
	}
	connection.watch(ctx, 0)
	return connection, transport
}

func serveStalledSSH(ctx context.Context, listener net.Listener, config *ssh.ServerConfig) {
	raw, err := listener.Accept()
	if err != nil {
		return
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	connection, channels, requests, err := ssh.NewServerConn(raw, config)
	if err != nil {
		return
	}
	defer connection.Close()
	go ssh.DiscardRequests(requests)
	select {
	case incoming := <-channels:
		if incoming == nil {
			return
		}
		channel, channelRequests, acceptErr := incoming.Accept()
		if acceptErr != nil {
			return
		}
		defer channel.Close()
		go acceptStalledSession(channelRequests)
		_ = connection.Wait()
	case <-ctx.Done():
	}
}

func acceptStalledSession(requests <-chan *ssh.Request) {
	for request := range requests {
		var command struct{ Command string }
		accepted := request.Type == "exec" && ssh.Unmarshal(request.Payload, &command) == nil &&
			command.Command == "sh -c 'exec systems-broker --stdio'"
		if request.WantReply {
			if err := request.Reply(accepted, nil); err != nil {
				return
			}
		}
	}
}
