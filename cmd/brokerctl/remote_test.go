package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestParseSSHTarget(t *testing.T) {
	t.Parallel()
	cases := []struct {
		value   string
		user    string
		address string
	}{
		{value: "example.test", user: "default-user", address: "example.test:22"},
		{value: "operator@example.test:2222", user: "operator", address: "example.test:2222"},
		{value: "operator@192.0.2.1", user: "operator", address: "192.0.2.1:22"},
		{value: "operator@::1", user: "operator", address: "[::1]:22"},
		{value: "operator@[::1]", user: "operator", address: "[::1]:22"},
		{value: "operator@[::1]:2222", user: "operator", address: "[::1]:2222"},
		{value: "operator@fe80::1%en0", user: "operator", address: "[fe80::1%en0]:22"},
	}
	for _, test := range cases {
		t.Run(test.value, func(t *testing.T) {
			t.Parallel()
			target, err := parseSSHTarget(test.value, "default-user")
			if err != nil {
				t.Fatal(err)
			}
			if target.user != test.user || target.address != test.address {
				t.Fatalf("got %+v; want %s@%s", target, test.user, test.address)
			}
		})
	}
}

func TestParseSSHTargetRejectsMalformedAddress(t *testing.T) {
	t.Parallel()
	for _, value := range []string{
		"", "@example.test", "operator@", "operator@example.test:0",
		"operator@example.test:65536", "operator@example.test:noport",
		"operator@[::1", "operator@::1]", "operator@[]", "operator@bad/host", "operator@bad host",
	} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			if _, err := parseSSHTarget(value, "default-user"); err == nil {
				t.Fatal("malformed SSH target accepted")
			}
		})
	}
	if _, err := parseSSHTarget("example.test", ""); err == nil {
		t.Fatal("missing SSH identity accepted")
	}
}

func TestReadBounded(t *testing.T) {
	t.Parallel()
	for _, size := range []int{0, 4, 5} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "input")
			data := bytes.Repeat([]byte("x"), size)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := readBounded(path, 4)
			if size > 4 {
				if err == nil {
					t.Fatal("oversized file accepted")
				}
				return
			}
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("bounded read = %q, %v; want %q", got, err, data)
			}
		})
	}
	if _, err := readBounded(t.TempDir(), 4); err == nil {
		t.Fatal("directory accepted as config file")
	}
	for _, limit := range []int64{-1, math.MaxInt64} {
		if _, err := readBounded("unused", limit); err == nil {
			t.Fatalf("invalid limit %d accepted", limit)
		}
	}
}

func TestReadRegularFileReadsToEOF(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := file.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if _, seekErr := file.Seek(3, io.SeekStart); seekErr != nil {
		t.Fatal(seekErr)
	}
	data, err := readRegularFile(file, 6)
	if err != nil || string(data) != "def" {
		t.Fatalf("read based on stale stat size instead of EOF: %q, %v", data, err)
	}
}

func TestHostKeyCallbackRejectsUnknownAndChangedKeys(t *testing.T) {
	t.Parallel()
	trusted := testSSHSigner(t)
	changed := testSSHSigner(t)
	path := filepath.Join(t.TempDir(), "known_hosts")
	line := knownhosts.Line([]string{"example.test"}, trusted.PublicKey()) + "\n"
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	callback, err := hostKeyCallback(path)
	if err != nil {
		t.Fatal(err)
	}
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 22}
	if verifyErr := callback("example.test:22", remote, trusted.PublicKey()); verifyErr != nil {
		t.Fatalf("trusted key rejected: %v", verifyErr)
	}
	for _, test := range []struct {
		host string
		key  ssh.PublicKey
	}{
		{host: "example.test:22", key: changed.PublicKey()},
		{host: "unknown.test:22", key: trusted.PublicKey()},
	} {
		var keyErr *knownhosts.KeyError
		if verifyErr := callback(test.host, remote, test.key); !errors.As(verifyErr, &keyErr) {
			t.Fatalf("untrusted host/key accepted or loses verification error: %v", verifyErr)
		}
	}
}

func TestLoadSSHAuthenticationUsesExplicitKey(t *testing.T) {
	t.Parallel()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(privateKey, "test key")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "private_key")
	if writeErr := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}
	authentication, err := loadSSHAuthentication(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	if authentication.method == nil || authentication.connection != nil {
		t.Fatal("explicit key did not select local public-key authentication")
	}
	if closeErr := authentication.close(); closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestLoadSSHAuthenticationRequiresKeyOrAgent(t *testing.T) {
	t.Setenv("SSH_AUTH_SOCK", "")
	if _, err := loadSSHAuthentication(t.Context(), ""); err == nil {
		t.Fatal("unauthenticated connection accepted")
	}
	path := filepath.Join(t.TempDir(), "invalid_key")
	if err := os.WriteFile(path, []byte("not a private key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSSHAuthentication(t.Context(), path); err == nil {
		t.Fatal("invalid explicit key accepted")
	}
}

func testSSHSigner(t *testing.T) ssh.Signer {
	t.Helper()
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}
