//go:build unix

package sshauth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
)

func TestInMemorySignerAuthenticatesWithFileChecks(t *testing.T) {
	t.Parallel()
	memory := testSigner(t, "credential-store-key")
	target := startTestSSH(t, acceptingPublicKey(memory.PublicKey()))
	client, closer, err := sshauth.Build(t.Context(), &target.profile, nil, sshauth.WithSigners(memory))
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	assertSSHAuthentication(t, target.address, client, target.done)

	weak, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	weakSigner, err := ssh.NewSignerFromKey(weak)
	if err != nil {
		t.Fatal(err)
	}
	for name, signer := range map[string]ssh.Signer{"weak-rsa": weakSigner, "missing": nil} {
		profile := hostProfile(filepath.Join(privateTestDirectory(t), "known_hosts"))
		if _, _, buildErr := sshauth.Build(t.Context(), &profile, nil, sshauth.WithSigners(signer)); buildErr == nil {
			t.Fatalf("%s in-memory signer was accepted", name)
		}
	}
}

func TestPinnedHostKeysReplaceTrustFilesAndNeverEnroll(t *testing.T) {
	t.Parallel()
	host := testSigner(t, "pinned-host").PublicKey()
	// Pins replace trust records; a missing database adds no revocations.
	profile := hostProfile(filepath.Join(privateTestDirectory(t), "missing", "known_hosts"))
	client, closer, err := sshauth.Build(t.Context(), &profile, nil, sshauth.WithPinnedHostKeys(host))
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	if !slices.Equal(client.HostKeyAlgorithms, []string{ssh.KeyAlgoED25519}) {
		t.Fatalf("pinned negotiation offers %v", client.HostKeyAlgorithms)
	}
	if err = client.HostKeyCallback("target.test:22", testRemote(), host); err != nil {
		t.Fatalf("pinned key rejected: %v", err)
	}
	other := testSigner(t, "other-host").PublicKey()
	certified := hostCertificate(t, host, testSigner(t, "host-ca"), "target.test")
	for name, offered := range map[string]ssh.PublicKey{"other": other, "certificate": certified} {
		err = client.HostKeyCallback("target.test:22", testRemote(), offered)
		if !errors.Is(err, sshauth.ErrPinnedHostKeyMismatch) {
			t.Fatalf("%s key against pin: %v", name, err)
		}
		assertNoEnrollment(t, err)
	}
	for name, pins := range map[string][]ssh.PublicKey{
		"empty": {}, "missing": {nil}, "certificate": {certified},
	} {
		if _, _, buildErr := sshauth.Build(
			t.Context(),
			&profile,
			nil,
			sshauth.WithPinnedHostKeys(pins...),
		); buildErr == nil {
			t.Fatalf("%s pin list was accepted", name)
		}
	}
}

func TestPromptsNameTheirTarget(t *testing.T) {
	t.Parallel()
	directory := privateTestDirectory(t)
	identity := filepath.Join(directory, "encrypted_identity")
	writeEncryptedIdentity(t, identity, testPrivateKey("prompt-target"))
	profile := hostProfile(filepath.Join(directory, "known_hosts"))
	profile.Name, profile.IdentityFiles = "node-1", []string{identity}
	var targets []string
	_, closer, err := sshauth.Build(t.Context(), &profile, promptFunc(
		func(_ context.Context, prompt sshauth.Prompt) (string, error) {
			targets = append(targets, prompt.Target)
			return "test-passphrase", nil
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	if !slices.Equal(targets, []string{"node-1"}) {
		t.Fatalf("prompt targets = %q", targets)
	}
}
