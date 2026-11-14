//nolint:testpackage // White-box fixtures verify validated snapshots, rooted files, and bounded SSH bootstrap internals.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func testOptions() *Options {
	return &Options{
		Address:     "localhost:22",
		ArtifactDir: ".",
		Manifest:    testManifest([]byte("artifact")),
		SSHConfig: &ssh.ClientConfig{
			User:            "test",
			HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		},
	}
}

func TestOptionsSecurityLimits(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Options)
	}{
		{"nil-config", func(o *Options) { o.SSHConfig = nil }},
		{"host-key-required", func(o *Options) { o.SSHConfig.HostKeyCallback = nil }},
		{"user-required", func(o *Options) { o.SSHConfig.User = "" }},
		{"address-required", func(o *Options) { o.Address = "localhost" }},
		{"signature-required", func(o *Options) { o.RequireSignature = true }},
		{"relative-directory", func(o *Options) { o.RemoteDirs = []string{"relative"} }},
		{"control-directory", func(o *Options) { o.RemoteDirs = []string{"/tmp/a\nb"} }},
		{"too-many-directories", func(o *Options) { o.RemoteDirs = make([]string, 9) }},
		{"unsafe-owner", func(o *Options) { o.OwnerID = "owner;id" }},
		{"huge-artifact", func(o *Options) { o.MaxArtifactBytes = maxArtifactBytes + 1 }},
		{"negative-timeout", func(o *Options) { o.BootstrapTimeout = -1 }},
		{"unbounded-timeout", func(o *Options) { o.CleanupTimeout = time.Hour }},
		{"unbounded-cache", func(o *Options) { o.Cache = CacheOptions{Enabled: true, MaxEntries: 257} }},
		{"negative-cache", func(o *Options) { o.Cache.MaxBytes = -1 }},
		{"negative-stale", func(o *Options) { o.StaleLimit = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := testOptions()
			tc.mutate(o)
			o.DialContext = func(context.Context, string, string) (net.Conn, error) {
				t.Fatal("invalid options reached network")
				return nil, errors.New("unexpected dial")
			}
			if _, err := Connect(context.Background(), o); err == nil {
				t.Fatal("unsafe options accepted")
			}
		})
	}
	a, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	b, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	if a.Cache.Enabled || a.OwnerID != b.OwnerID || a.StaleLimit != 128 ||
		a.Protocol != (ProtocolRange{Min: 1, Max: 1}) {
		t.Fatal("insecure or unstable defaults")
	}
}

func TestDialHonorsContextDuringSSHHandshake(t *testing.T) {
	t.Parallel()
	local, remote := net.Pipe()
	t.Cleanup(func() { _ = local.Close(); _ = remote.Close() })
	o, err := normalize(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	called := make(chan struct{})
	o.DialContext = func(context.Context, string, string) (net.Conn, error) { close(called); return local, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		client, _, dialErr := dialSSH(ctx, o)
		if client != nil {
			_ = client.Close()
		}
		result <- dialErr
	}()
	<-called
	cancel()
	select {
	case handshakeErr := <-result:
		if !errors.Is(handshakeErr, context.Canceled) {
			t.Fatalf("handshake cancellation: %v", handshakeErr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SSH handshake ignored cancellation")
	}
}

func TestLocalArtifactIntegrityAndRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := []byte("immutable release data")
	manifest := testManifest(data)
	a := &manifest.Artifacts[0]
	if err := os.WriteFile(filepath.Join(dir, a.Name), data, 0600); err != nil {
		t.Fatal(err)
	}
	file, err := openArtifact(context.Background(), dir, a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	_ = file.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("verified file was not rewound: %q %v", got, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if canceledFile, cancelErr := openArtifact(ctx, dir, a); !errors.Is(cancelErr, context.Canceled) {
		if canceledFile != nil {
			_ = canceledFile.Close()
		}
		t.Fatalf("hashing ignored context: %v", cancelErr)
	}
	if writeErr := os.WriteFile(filepath.Join(dir, a.Name), []byte("corrupted release data"), 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	if corruptFile, corruptErr := openArtifact(context.Background(), dir, a); corruptErr == nil {
		_ = corruptFile.Close()
		t.Fatal("corrupt local artifact accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if outsideErr := os.WriteFile(outside, data, 0600); outsideErr != nil {
		t.Fatal(outsideErr)
	}
	if removeErr := os.Remove(filepath.Join(dir, a.Name)); removeErr != nil {
		t.Fatal(removeErr)
	}
	if symlinkErr := os.Symlink(outside, filepath.Join(dir, a.Name)); symlinkErr != nil {
		t.Fatal(symlinkErr)
	}
	if escapedFile, escapeErr := openArtifact(context.Background(), dir, a); escapeErr == nil {
		_ = escapedFile.Close()
		t.Fatal("artifact escaped ArtifactDir through symlink")
	}
}

func TestDiscoveryAndBinaryStatusBoundary(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"SB_DISCOVERY_V1\nlinux\namd64\n6.1\n", "SB_DISCOVERY_V1\r\nwindows\r\narm64\r\n10.0\r\n"} {
		if _, err := parseDiscovery(text); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"banner\nSB_DISCOVERY_V1\nlinux\namd64\n6\n", "SB_DISCOVERY_V1\nlinux\n$(id)\n6\n", "SB_DISCOVERY_V1\nlinux\namd64\n6\x00\n"} {
		if _, err := parseDiscovery(text); err == nil {
			t.Fatalf("untrusted discovery accepted: %q", text)
		}
	}
	payload := []byte{0, 255, 10, 0, 42}
	reader := bufio.NewReader(bytes.NewReader(append([]byte("SB1 RUN token\n"), payload...)))
	line, err := statusLine(reader)
	if err != nil || line != "SB1 RUN token" {
		t.Fatalf("status: %q %v", line, err)
	}
	got, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("bootstrap consumed protocol bytes: %x %v", got, err)
	}
	if _, statusErr := statusLine(
		bufio.NewReader(strings.NewReader(strings.Repeat("x", 257) + "\n")),
	); statusErr == nil {
		t.Fatal("oversized status accepted")
	}
}

func TestBoundedDiagnosticsConcurrent(t *testing.T) {
	t.Parallel()
	buffer := newBoundedBuffer(4096)
	chunk := bytes.Repeat([]byte{'x'}, 31)
	var group sync.WaitGroup
	for range 16 {
		group.Go(func() {
			for range 128 {
				if n, err := buffer.Write(chunk); err != nil || n != len(chunk) {
					t.Errorf("stderr was not drained: %d %v", n, err)
				}
			}
		})
	}
	group.Wait()
	text, truncated := buffer.snapshot()
	if len(text) != 4096 || !truncated {
		t.Fatalf("stderr bound: %d %v", len(text), truncated)
	}
}

func TestPowerShellLoaderBoundAndQuoting(t *testing.T) {
	t.Parallel()
	script := strings.Repeat("# controlled script\n", 2000)
	command, payload := powershellStreamCommand(script)
	if len(command) >= 8191 || string(payload) != script {
		t.Fatal("PowerShell loader exceeded cmd.exe limit or changed payload")
	}
	value := "a';&$b\u2018\u2019"
	quoted := powershellQuote(value)
	const prefix = "([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('"
	const suffix = "')))"
	if !strings.HasPrefix(quoted, prefix) || !strings.HasSuffix(quoted, suffix) {
		t.Fatalf("PowerShell data expression: %s", quoted)
	}
	encoded := strings.TrimSuffix(strings.TrimPrefix(quoted, prefix), suffix)
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || string(decoded) != value || strings.ContainsAny(quoted, "\u2018\u2019") {
		t.Fatalf("PowerShell path did not remain encoded data: %q %v", decoded, err)
	}
}

func FuzzBootstrapStatus(f *testing.F) {
	f.Add([]byte("SB1 RUN token\n\x00\xff"))
	f.Add(bytes.Repeat([]byte{'a'}, 8193))
	f.Fuzz(func(t *testing.T, data []byte) {
		line, err := statusLine(bufio.NewReaderSize(bytes.NewReader(data), bootstrapOutputLimit))
		if err == nil && len(line) > 256 {
			t.Fatal("status exceeds configured limit")
		}
	})
}

func BenchmarkBoundedDiagnostics(b *testing.B) {
	buffer := newBoundedBuffer(stderrLimit)
	data := bytes.Repeat([]byte{'d'}, 1024)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		if _, err := buffer.Write(data); err != nil {
			b.Fatal(err)
		}
	}
}
