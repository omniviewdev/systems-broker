package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

func testHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func TestPinnedHost(t *testing.T) {
	t.Parallel()
	address := "127.0.0.1:23456"
	key := testHostKey(t)
	line := knownhosts.Line([]string{address}, key) + "\n"
	callback, err := pinnedHost(address, []byte(line))
	if err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 23456}
	if err = callback(address, remote, key); err != nil {
		t.Fatal(err)
	}
	if err = callback(address, remote, testHostKey(t)); err == nil {
		t.Fatal("accepted a different server key")
	}
	for name, data := range map[string]string{
		"wrong_address": knownhosts.Line([]string{"127.0.0.1:23457"}, key) + "\n",
		"multiple_keys": line + line,
		"authority":     "@cert-authority " + line,
		"wildcard":      knownhosts.Line([]string{"*"}, key) + "\n",
		"empty":         "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, pinErr := pinnedHost(address, []byte(data)); pinErr == nil {
				t.Fatal("accepted a non-fixture host-key entry")
			}
		})
	}
}

func TestReadBounded(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	path := filepath.Join(directory, "input")
	if err := os.WriteFile(path, []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := readBounded(path, 4)
	if err != nil || string(data) != "1234" {
		t.Fatalf("exact bound: data=%q error=%v", data, err)
	}
	if _, err = readBounded(path, 3); err == nil {
		t.Fatal("accepted an oversized input")
	}
	if _, err = readBounded(directory, 100); err == nil {
		t.Fatal("accepted a directory")
	}
	// Match the existing bootstrap confinement test: Windows symlink creation
	// requires privileges not provided by ordinary native test accounts.
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(directory, "escape")
	outside := filepath.Join(t.TempDir(), "input")
	if err = os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err = readBounded(link, 100); err == nil {
		t.Fatal("accepted a symlink outside the input root")
	}
}

func TestOpenArtifactIntegrity(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	data := []byte("artifact integrity test\n")
	hash := sha256.Sum256(data)
	artifact := bootstrap.Artifact{
		Name:   "broker-linux-amd64",
		Size:   int64(len(data)),
		SHA256: hex.EncodeToString(hash[:]),
	}
	if err := os.WriteFile(filepath.Join(directory, artifact.Name), data, 0o755); err != nil {
		t.Fatal(err)
	}
	file, err := openArtifact(directory, &artifact)
	if err != nil {
		t.Fatal(err)
	}
	position, err := file.Seek(0, 1)
	if err != nil || position != 0 {
		t.Fatalf("verified artifact was not rewound: offset=%d error=%v", position, err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	for name, changed := range map[string]bootstrap.Artifact{
		"hash": {Name: artifact.Name, Size: artifact.Size, SHA256: strings.Repeat("0", 64)},
		"size": {Name: artifact.Name, Size: artifact.Size + 1, SHA256: artifact.SHA256},
		"cap":  {Name: artifact.Name, Size: maxArtifactBytes + 1, SHA256: artifact.SHA256},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if invalidFile, artifactErr := openArtifact(directory, &changed); artifactErr == nil {
				_ = invalidFile.Close()
				t.Fatal("accepted an invalid executable artifact")
			}
		})
	}
}

func TestStatusLineBound(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{
		"oversized":  strings.Repeat("x", maxStatusBytes) + "\n",
		"incomplete": "READY",
		"missing":    "",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reader := bufio.NewReaderSize(strings.NewReader(value), maxStatusBytes)
			if _, err := statusLine(reader); err == nil {
				t.Fatal("accepted an invalid bounded status")
			}
		})
	}
	reader := bufio.NewReaderSize(strings.NewReader("READY\n"), maxStatusBytes)
	if line, err := statusLine(reader); err != nil || line != "READY" {
		t.Fatalf("valid status: line=%q error=%v", line, err)
	}
}

func TestDelayBounds(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"0", "50", "250"} {
		if _, err := parseDelay(text); err != nil {
			t.Fatalf("valid delay %q: %v", text, err)
		}
	}
	for _, text := range []string{"", "-1", "251", "00", " 1", "1\n", "1.5"} {
		if _, err := parseDelay(text); err == nil {
			t.Fatalf("accepted invalid delay %q", text)
		}
	}
}
