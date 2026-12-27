//go:build unix

package sshauth_test

import (
	"crypto/rand"
	"crypto/rsa"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
)

func TestConfiguredAlgorithmListsRestrictNegotiation(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	profile := hostProfile(path)
	profile.Ciphers = []string{"aes128-cbc", "aes256-gcm@openssh.com", "chacha20-poly1305@openssh.com"}
	profile.MACs = []string{"hmac-sha2-512-etm@openssh.com"}
	profile.KeyExchanges = []string{"curve25519-sha256"}
	profile.HostKeyAlgorithms = []string{"ssh-rsa", "rsa-sha2-512", "ssh-ed25519"}
	client := buildConfig(t, &profile)
	if !slices.Equal(client.Ciphers, []string{"aes256-gcm@openssh.com", "chacha20-poly1305@openssh.com"}) ||
		!slices.Equal(client.MACs, []string{"hmac-sha2-512-etm@openssh.com"}) ||
		!slices.Equal(client.KeyExchanges, []string{"curve25519-sha256"}) ||
		!slices.Equal(client.HostKeyAlgorithms, []string{"ssh-ed25519", "rsa-sha2-512"}) {
		t.Fatalf("restricted %v %v %v %v", client.Ciphers, client.MACs, client.KeyExchanges, client.HostKeyAlgorithms)
	}
	for name, configure := range map[string]func(){
		"ciphers":    func() { profile.Ciphers = []string{"aes128-cbc", "3des-cbc"} },
		"host-keys":  func() { profile.Ciphers, profile.HostKeyAlgorithms = nil, []string{"ssh-rsa"} },
		"public-key": func() { profile.HostKeyAlgorithms, profile.PublicKeyAlgorithms = nil, []string{"ssh-dss"} },
	} {
		configure()
		if _, _, err := sshauth.Build(t.Context(), &profile, nil); err == nil {
			t.Fatalf("%s: a list without supported secure algorithms was accepted", name)
		}
	}
}

func TestPublicKeyAlgorithmsAndRSASizeLimitOfferedKeys(t *testing.T) {
	t.Parallel()
	memory := testSigner(t, "restricted-key")
	target := startTestSSH(t, acceptingPublicKey(memory.PublicKey()))
	target.profile.PublicKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512}
	client, credentials, err := sshauth.Build(t.Context(), &target.profile, nil, sshauth.WithSigners(memory))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	if err = testSSHHandshake(target.address, client); err == nil {
		t.Fatal("an Ed25519 key was offered although only rsa-sha2-512 is accepted")
	}
}

func TestRequiredRSASizeAndCASignaturesLimitHostKeys(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaHost, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	ca := testSigner(t, "policy-ca")
	writeTestFile(t, path, []byte(hostLine("target.test", rsaHost.PublicKey())+
		"@cert-authority *.test "+string(ssh.MarshalAuthorizedKey(ca.PublicKey()))))
	profile := hostProfile(path)
	profile.RequiredRSASize = 3072
	if err = buildConfig(
		t,
		&profile,
	).HostKeyCallback("target.test:22", testRemote(), rsaHost.PublicKey()); err == nil ||
		!strings.Contains(err.Error(), "3072") {
		t.Fatalf("a 2048-bit RSA host key passed RequiredRSASize 3072: %v", err)
	}
	profile.RequiredRSASize = 0
	certificate := hostCertificate(t, testSigner(t, "certified-host").PublicKey(), ca, "target.test")
	if err = buildConfig(t, &profile).HostKeyCallback("target.test:22", testRemote(), certificate); err != nil {
		t.Fatalf("CA-signed host certificate: %v", err)
	}
	profile.CASignatureAlgorithms = []string{ssh.KeyAlgoRSASHA512}
	err = buildConfig(t, &profile).HostKeyCallback("target.test:22", testRemote(), certificate)
	if err == nil {
		t.Fatal("an Ed25519 CA signature passed CASignatureAlgorithms rsa-sha2-512")
	}
	assertNoEnrollment(t, err)
}

func TestPlainKeyUnderOnlyACertificateAuthorityIsNotChanged(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	ca := testSigner(t, "only-ca")
	writeTestFile(t, path, []byte("@cert-authority * "+string(ssh.MarshalAuthorizedKey(ca.PublicKey()))))
	profile := hostProfile(path)
	err := buildConfig(t, &profile).HostKeyCallback("target.test:22", testRemote(), testSigner(t, "plain").PublicKey())
	if err == nil || strings.Contains(err.Error(), "changed") ||
		!strings.Contains(err.Error(), "no trusted host certificate") {
		t.Fatalf("plain key under a CA-only record: %v", err)
	}
	assertNoEnrollment(t, err)
}

func TestEmptyAlgorithmListsAreUnset(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	profile := hostProfile(path)
	profile.Ciphers, profile.MACs, profile.KeyExchanges = []string{}, []string{}, []string{}
	profile.HostKeyAlgorithms, profile.PublicKeyAlgorithms, profile.CASignatureAlgorithms = []string{}, []string{}, []string{}
	client := buildConfig(t, &profile)
	if !slices.Equal(client.Ciphers, ssh.SupportedAlgorithms().Ciphers) || len(client.HostKeyAlgorithms) == 0 {
		t.Fatalf("empty lists were not treated as unset: %v %v", client.Ciphers, client.HostKeyAlgorithms)
	}
}

func TestHintsNameKeysThatAPolicyExcluded(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	small, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	profile := hostProfile(path)
	profile.RequiredRSASize = 3072
	profile.PublicKeyAlgorithms = []string{ssh.KeyAlgoRSASHA512}
	_, credentials, err := sshauth.Build(t.Context(), &profile, nil,
		sshauth.WithSigners(small, testSigner(t, "excluded-ed25519")))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	hints := strings.Join(credentials.Hints(), "\n")
	if !strings.Contains(hints, ssh.FingerprintSHA256(small.PublicKey())) ||
		!strings.Contains(hints, "RequiredRSASize") ||
		!strings.Contains(hints, "PubkeyAcceptedAlgorithms") {
		t.Fatalf("hints do not name the excluded keys: %q", hints)
	}
}

func TestHashedTypedRecordIsFoundBesideACertificateAuthority(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	ca, trusted := testSigner(t, "wildcard-ca"), testSigner(t, "typed-host")
	writeTestFile(t, path, []byte("@cert-authority * "+string(ssh.MarshalAuthorizedKey(ca.PublicKey()))+
		hostLine(knownhosts.HashHostname("0:0:0:0:0:0:0:1"), trusted.PublicKey())))
	profile := hostProfile(path)
	profile.Host = "0:0:0:0:0:0:0:1"
	callback := buildConfig(t, &profile).HostKeyCallback
	if err := callback(net.JoinHostPort(profile.Host, "22"), testRemote(), trusted.PublicKey()); err != nil {
		t.Fatalf("a key hashed under the typed name was refused beside a CA line: %v", err)
	}
	err := callback(net.JoinHostPort(profile.Host, "22"), testRemote(), testSigner(t, "other").PublicKey())
	if err == nil || !strings.Contains(err.Error(), "changed") {
		t.Fatalf("a different key for the typed record: %v", err)
	}
}
