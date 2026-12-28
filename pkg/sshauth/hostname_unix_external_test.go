//go:build unix

package sshauth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
)

// TestHostNameCaseAndIPFormCannotMakeAChangedKeyEnrollable shows that a
// recorded key is found under any letter case or IP literal form, in plain
// and hashed records, so a different key is "changed", never "unknown".
func TestHostNameCaseAndIPFormCannotMakeAChangedKeyEnrollable(t *testing.T) {
	t.Parallel()
	trusted, attacker := testSigner(t, "case-trusted"), testSigner(t, "case-attacker")
	cases := []struct {
		name, record, host, alias string
	}{
		{name: "upper-target", record: "prod.example.com", host: "Prod.Example.COM"},
		{name: "upper-record", record: "PROD.example.com", host: "prod.example.com"},
		{name: "upper-alias", record: "node-1", host: "10.0.0.1", alias: "NODE-1"},
		{name: "hashed-record", record: knownhosts.HashHostname("prod.example.com"), host: "PROD.example.com"},
		{name: "ipv6-forms", record: "0:0:0:0:0:0:0:1", host: "::1"},
		{name: "ipv6-hashed-typed", record: knownhosts.HashHostname("0:0:0:0:0:0:0:1"), host: "0:0:0:0:0:0:0:1"},
		{name: "ipv6-bracket-port", record: "[0:0:0:0:0:0:0:1]:2222", host: "::1"},
		{name: "trailing-dot-target", record: "prod.example.com", host: "prod.example.com."},
		{name: "trailing-dot-record", record: "Prod.Example.com.", host: "prod.example.com"},
		{name: "ipv4-mapped", record: "10.0.0.1", host: "::ffff:10.0.0.1"},
		{name: "ipv4-mapped-record", record: "[::ffff:10.0.0.1]:22", host: "10.0.0.1"},
		{name: "unicode-space-pattern", record: "a\u00a0b,target.test", host: "target.test"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(privateTestDirectory(t), "known_hosts")
			writeTestFile(t, path, []byte(test.record+" "+string(ssh.MarshalAuthorizedKey(trusted.PublicKey()))))
			profile := hostProfile(path)
			profile.Host, profile.HostKeyAlias = test.host, test.alias
			if test.name == "ipv6-bracket-port" {
				profile.Port = 2222
			}
			client := buildConfig(t, &profile)
			address := profile.Address()
			if err := client.HostKeyCallback(address, testRemote(), trusted.PublicKey()); err != nil {
				t.Fatalf("recorded key under another spelling: %v", err)
			}
			err := client.HostKeyCallback(address, testRemote(), attacker.PublicKey())
			assertNoEnrollment(t, err)
			if !strings.Contains(err.Error(), "changed") {
				t.Fatalf("different key under another spelling: %v", err)
			}
		})
	}
}

func TestEnrollmentRecordsTheCanonicalName(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	host := testSigner(t, "canonical-host").PublicKey()
	for name, profileHost := range map[string]string{
		"case": "Node-1.Example.", "ipv6": "0:0:0:0:0:0:0:1", "mapped": "::FFFF:10.0.0.1",
	} {
		profile := hostProfile(path)
		profile.Host = profileHost
		client := buildConfig(t, &profile)
		unknown := expectUnknown(t, client.HostKeyCallback(profile.Address(), testRemote(), host))
		want := map[string]string{"case": "node-1.example", "ipv6": "::1", "mapped": "10.0.0.1"}[name]
		if unknown.Host != want || !strings.HasPrefix(unknown.KnownHostsLine, want+" ") {
			t.Fatalf("%s enrollment records %q / %q, want %q", name, unknown.Host, unknown.KnownHostsLine, want)
		}
	}
}

func TestHashKnownHostsRecordsAHashedName(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	host := testSigner(t, "hashed-host").PublicKey()
	profile := hostProfile(path)
	profile.HashKnownHosts = true
	unknown := expectUnknown(t, buildConfig(t, &profile).HostKeyCallback("target.test:22", testRemote(), host))
	if !strings.HasPrefix(unknown.KnownHostsLine, "|1|") || strings.Contains(unknown.KnownHostsLine, "target.test") {
		t.Fatalf("hashed enrollment line %q", unknown.KnownHostsLine)
	}
	if err := sshauth.TrustHost(t.Context(), unknown); err != nil {
		t.Fatal(err)
	}
	if err := buildConfig(t, &profile).HostKeyCallback("target.test:22", testRemote(), host); err != nil {
		t.Fatalf("hashed record did not verify: %v", err)
	}
}

func TestHostKeyAlgorithmsPreferRecordedKeys(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaSigner, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	ca := testSigner(t, "algorithm-ca")
	cases := map[string]algorithmCase{
		"none":    {first: ssh.KeyAlgoED25519, last: "-cert-"},
		"ed25519": {records: hostLine("target.test", testSigner(t, "ed").PublicKey()), first: ssh.KeyAlgoED25519},
		"rsa":     {records: hostLine("target.test", rsaSigner.PublicKey()), first: ssh.KeyAlgoRSASHA512},
		"ca":      {records: "@cert-authority *.test " + string(ssh.MarshalAuthorizedKey(ca.PublicKey()))},
		"ca-before-plain": {
			records: "@cert-authority * " + string(ssh.MarshalAuthorizedKey(rsaSigner.PublicKey())) +
				hostLine("target.test", testSigner(t, "plain-after-ca").PublicKey()),
			plain: ssh.KeyAlgoED25519,
		},
		"hashed-typed-ip": {
			records: hostLine(knownhosts.HashHostname("0:0:0:0:0:0:0:1"), rsaSigner.PublicKey()),
			host:    "0:0:0:0:0:0:0:1", first: ssh.KeyAlgoRSASHA512,
		},
		"other-ca": {
			records: "@cert-authority other.example " + string(ssh.MarshalAuthorizedKey(ca.PublicKey())),
			first:   ssh.KeyAlgoED25519,
		},
	}
	for name, test := range cases {
		checkAlgorithmOrder(t, name, &test)
	}
}

type algorithmCase struct {
	records string
	first   string
	last    string
	plain   string
	host    string
}

func checkAlgorithmOrder(t *testing.T, name string, test *algorithmCase) {
	t.Helper()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	writeTestFile(t, path, []byte(test.records))
	profile := hostProfile(path)
	if test.host != "" {
		profile.Host = test.host
	}
	algorithms := buildConfig(t, &profile).HostKeyAlgorithms
	for _, algorithm := range algorithms {
		if algorithm == ssh.KeyAlgoRSA {
			t.Fatalf("%s offers SHA-1 RSA: %v", name, algorithms)
		}
	}
	certificate := func(algorithm string) bool { return strings.Contains(algorithm, "-cert-") }
	switch {
	case test.plain != "":
		if algorithms[slices.IndexFunc(algorithms, func(a string) bool { return !certificate(a) })] != test.plain {
			t.Fatalf("%s: first plain algorithm in %v", name, algorithms)
		}
	case name == "ca":
		if !certificate(algorithms[0]) {
			t.Fatalf("matching CA does not offer certificates first: %v", algorithms)
		}
	case algorithms[0] != test.first || test.last != "" && !strings.Contains(algorithms[len(algorithms)-1], test.last):
		t.Fatalf("%s: algorithms %v", name, algorithms)
	}
}

// TestKnownEd25519HostWithSeveralKeysConnects reproduces an OpenSSH
// known_hosts file that records only Ed25519 for a server that also has RSA.
func TestKnownEd25519HostWithSeveralKeysConnects(t *testing.T) {
	t.Parallel()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaHost, err := ssh.NewSignerFromKey(rsaKey)
	if err != nil {
		t.Fatal(err)
	}
	user := testSigner(t, "several-keys-user")
	server := acceptingPublicKey(user.PublicKey())
	server.AddHostKey(rsaHost)
	target := startTestSSH(t, server)
	client, credentials, err := sshauth.Build(t.Context(), &target.profile, nil, sshauth.WithSigners(user))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	assertSSHAuthentication(t, target.address, client, target.done)
}

func TestVerificationDoesNotDependOnTheBuildContext(t *testing.T) {
	t.Parallel()
	host := testSigner(t, "rekey-host").PublicKey()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	writeTestFile(t, path, []byte(hostLine("target.test", host)))
	profile := hostProfile(path)
	for name, options := range map[string][]sshauth.Option{"files": nil, "pins": {sshauth.WithPinnedHostKeys(host)}} {
		ctx, cancel := context.WithCancel(t.Context())
		client, credentials, err := sshauth.Build(ctx, &profile, nil, options...)
		if err != nil {
			t.Fatal(err)
		}
		cancel()
		// A rekey verifies the host key again long after Build returned.
		if err = client.HostKeyCallback("target.test:22", testRemote(), host); err != nil {
			t.Fatalf("%s: canceled Build context failed a later key exchange: %v", name, err)
		}
		_ = credentials.Close()
	}
}

func TestPinnedKeyRevokedInKnownHostsIsRefused(t *testing.T) {
	t.Parallel()
	host := testSigner(t, "revoked-pin").PublicKey()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	writeTestFile(t, path, []byte("@revoked "+hostLine("*", host)))
	profile := hostProfile(path)
	client, credentials, err := sshauth.Build(t.Context(), &profile, nil, sshauth.WithPinnedHostKeys(host))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	err = client.HostKeyCallback("target.test:22", testRemote(), host)
	if _, revoked := errors.AsType[*knownhosts.RevokedError](err); !revoked {
		t.Fatalf("revoked pinned key: %v", err)
	}
	assertNoEnrollment(t, err)
}

func TestUnsafePermissionsNameThePathModeAndFix(t *testing.T) {
	t.Parallel()
	directory := privateTestDirectory(t)
	trust := filepath.Join(directory, "known_hosts")
	writeTestFile(t, trust, nil)
	shared := filepath.Join(directory, "shared")
	if err := os.Mkdir(shared, 0o700); err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(directory, "identity")
	writeEncryptedIdentity(t, identity, testPrivateKey("permission-identity"))
	cases := []struct {
		name, path, fix string
		mode            os.FileMode
	}{
		{name: "trust-file", path: trust, mode: 0o664, fix: "chmod go-w '" + trust + "'"},
		{name: "trust-directory", path: shared, mode: 0o775, fix: "chmod go-w '" + shared + "'"},
		{name: "identity", path: identity, mode: 0o640, fix: "chmod 600 '" + identity + "'"},
	}
	for _, test := range cases {
		if err := os.Chmod(test.path, test.mode); err != nil {
			t.Fatal(err)
		}
		profile := hostProfile(trust)
		switch test.name {
		case "trust-directory":
			profile.KnownHostsFiles = []string{filepath.Join(shared, "known_hosts")}
		case "identity":
			profile.IdentityFiles = []string{identity}
		}
		_, _, err := sshauth.Build(t.Context(), &profile, nil)
		permission, found := errors.AsType[*sshauth.PermissionError](err)
		if !found || permission.Path != test.path || permission.Mode.Perm() != test.mode || permission.Fix != test.fix {
			t.Fatalf("%s: %v", test.name, err)
		}
		if !strings.Contains(err.Error(), test.path) || !strings.Contains(err.Error(), test.fix) {
			t.Fatalf("%s message lacks path or fix: %v", test.name, err)
		}
		if err = os.Chmod(
			test.path,
			map[bool]os.FileMode{true: 0o700, false: 0o600}[test.name == "trust-directory"],
		); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRefusedPromptIsNotFollowedByAnotherMethod(t *testing.T) {
	t.Parallel()
	server := mfaSSHServer(false)
	server.PasswordCallback = func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
		return nil, errors.New("wrong password")
	}
	target := startTestSSH(t, server)
	var asked atomic.Int32
	client, credentials, err := sshauth.Build(t.Context(), &target.profile, promptFunc(
		func(context.Context, sshauth.Prompt) (string, error) {
			asked.Add(1)
			return "", errors.New("dismissed")
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	if err = testSSHHandshake(target.address, client); err == nil {
		t.Fatal("a refused prompt authenticated")
	}
	if asked.Load() != 1 {
		t.Fatalf("a refused prompt was followed by %d more", asked.Load()-1)
	}
}

func TestStaleEnrollmentLockNamesItsPath(t *testing.T) {
	t.Parallel()
	directory := privateTestDirectory(t)
	profile := hostProfile(filepath.Join(directory, "known_hosts"))
	unknown := expectUnknown(t, buildConfig(t, &profile).HostKeyCallback(
		"target.test:22", testRemote(), testSigner(t, "locked-host").PublicKey(),
	))
	// A crashed enrollment leaves its lock file behind.
	digest := sha256.Sum256([]byte("known_hosts"))
	lockPath := filepath.Join(directory, ".systems-console-trust-"+hex.EncodeToString(digest[:16])+".lock")
	writeTestFile(t, lockPath, nil)
	err := sshauth.TrustHost(t.Context(), unknown)
	if err == nil || !strings.Contains(err.Error(), lockPath) || !strings.Contains(err.Error(), "rm ") {
		t.Fatalf("stale lock error lacks its path: %v", err)
	}
}

func TestPinsWorkWithoutTrustFiles(t *testing.T) {
	t.Parallel()
	host := testSigner(t, "pin-without-files").PublicKey()
	for name, files := range map[string][]string{"empty": {}, "none": {"none"}} {
		profile := hostProfile("unused")
		profile.KnownHostsFiles = files
		client, credentials, err := sshauth.Build(t.Context(), &profile, nil, sshauth.WithPinnedHostKeys(host))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err = client.HostKeyCallback("target.test:22", testRemote(), host); err != nil {
			t.Fatalf("%s: pinned key rejected: %v", name, err)
		}
		_ = credentials.Close()
	}
	profile := hostProfile("unused")
	profile.KnownHostsFiles = []string{}
	if _, _, err := sshauth.Build(t.Context(), &profile, nil); err == nil {
		t.Fatal("no trust files and no pins were accepted")
	}
}

// Others may read known_hosts for a connection, but approving a key needs a
// private file. The refusal must name that file and how to repair it.
func TestApprovalNamesTheKnownHostsFileThatIsNotPrivate(t *testing.T) {
	t.Parallel()
	path := filepath.Join(privateTestDirectory(t), "known_hosts")
	writeTestFile(t, path, nil)
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	profile := hostProfile(path)
	client, credentials, err := sshauth.Build(t.Context(), &profile, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer credentials.Close()
	err = client.HostKeyCallback("target.test:22", testRemote(), testSigner(t, "unknown").PublicKey())
	unknown, found := errors.AsType[*sshauth.UnknownHostError](err)
	if !found {
		t.Fatalf("callback = %v, want an unknown host", err)
	}
	err = sshauth.TrustHost(t.Context(), unknown)
	permission, found := errors.AsType[*sshauth.PermissionError](err)
	if !found || permission.Path != path || permission.Fix == "" {
		t.Fatalf("TrustHost = %v, want the path and its repair", err)
	}
}
