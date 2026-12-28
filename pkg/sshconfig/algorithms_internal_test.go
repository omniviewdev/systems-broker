package sshconfig

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/omniviewdev/systems-broker/internal/sshalgorithms"
	"github.com/omniviewdev/systems-broker/pkg/sshtarget"
)

// macOSSystemConfig is /etc/ssh/ssh_config of macOS 15.8 (OpenSSH_9.9p2), as
// the hosted macos-15-intel runner has it, with its Include pointed at the
// test directory.
const macOSSystemConfig = `#	$OpenBSD: ssh_config,v 1.36 2023/08/02 23:04:38 djm Exp $

# This is the ssh client system-wide configuration file.  See
# ssh_config(5) for more information.  This file provides defaults for
# users, and the values can be changed in per-user configuration files
# or on the command line.

# Configuration data is parsed as follows:
#  1. command line options
#  2. user-specific file
#  3. system-wide file
# Any configuration value is only changed the first time it is set.
# Thus, host-specific definitions should be at the beginning of the
# configuration file, and defaults at the end.

# NOTE: The following Include directive is not part of the default
# sshd_config shipped with OpenSSH. Options set in the included
# configuration files generally override those that follow. The defaults
# only apply to options that have not been explicitly set. Options that
# appear multiple times keep the first value set, unless they are a
# multivalue option such as HostKey or IdentityFile.
Include %[1]s/ssh_config.d/*

# Site-wide defaults for some commonly used options.  For a comprehensive
# list of available options, their meanings and defaults, please see the
# ssh_config(5) man page.

# Host *
#   ForwardAgent no
#   ForwardX11 no
#   PasswordAuthentication yes
#   HostbasedAuthentication no
#   GSSAPIAuthentication no
#   GSSAPIDelegateCredentials no
#   BatchMode no
#   CheckHostIP no
#   AddressFamily any
#   ConnectTimeout 0
#   StrictHostKeyChecking ask
#   IdentityFile ~/.ssh/id_rsa
#   IdentityFile ~/.ssh/id_dsa
#   IdentityFile ~/.ssh/id_ecdsa
#   IdentityFile ~/.ssh/id_ed25519
#   Port 22
#   Ciphers aes128-ctr,aes192-ctr,aes256-ctr,aes128-cbc,3des-cbc
#   MACs hmac-md5,hmac-sha1,umac-64@openssh.com
#   EscapeChar ~
#   Tunnel no
#   TunnelDevice any:any
#   PermitLocalCommand no
#   VisualHostKey no
#   ProxyCommand ssh -q -W %%h:%%p gateway.example.com
#   RekeyLimit 1G 1h
#   UserKnownHostsFile ~/.ssh/known_hosts.d/%%k
`

// macOSConfigD is /etc/ssh/ssh_config.d/100-macos.conf of macOS 15.8.
const macOSConfigD = `Host *
  SendEnv LANG LC_*
  Include %[1]s/crypto.conf
`

// macOSAppleCrypto is /etc/ssh/crypto/apple.conf of macOS 15.8, which
// /etc/ssh/crypto.conf links to by default.
const macOSAppleCrypto = `# Default algorithms favoring higher-performance FIPS algorithms
# in most cases.
#
# To configure these SSH algorithms, run the following command:
#
# sudo ln -fs crypto/apple.conf /etc/ssh/crypto.conf
#
Ciphers ^aes128-gcm@openssh.com,aes256-gcm@openssh.com
KexAlgorithms ^ecdh-sha2-nistp256
MACs ^hmac-sha2-256-etm@openssh.com,hmac-sha2-256
`

// macOSFIPSCrypto is /etc/ssh/crypto/fips.conf of macOS 15.8, the other
// policy that /etc/ssh/crypto.conf can link to. Its lists are complete.
const macOSFIPSCrypto = `# FIPS algorithms only.
#
# To configure these SSH algorithms, run the following command:
#
# sudo ln -fs crypto/fips.conf /etc/ssh/crypto.conf
#
Ciphers aes128-gcm@openssh.com
HostbasedAcceptedAlgorithms ecdsa-sha2-nistp256,ecdsa-sha2-nistp256-cert-v01@openssh.com
HostKeyAlgorithms ecdsa-sha2-nistp256-cert-v01@openssh.com,sk-ecdsa-sha2-nistp256-cert-v01@openssh.com,ecdsa-sha2-nistp256,sk-ecdsa-sha2-nistp256@openssh.com
KexAlgorithms ecdh-sha2-nistp256
MACs hmac-sha2-256-etm@openssh.com,hmac-sha2-256
PubkeyAcceptedAlgorithms ecdsa-sha2-nistp256,ecdsa-sha2-nistp256-cert-v01@openssh.com,sk-ecdsa-sha2-nistp256-cert-v01@openssh.com
CASignatureAlgorithms ecdsa-sha2-nistp256,sk-ecdsa-sha2-nistp256@openssh.com
`

// rhel9CryptoPolicy is the DEFAULT policy's OpenSSH client back end of RHEL 9
// crypto-policies (tests/outputs/DEFAULT-openssh.txt on its rhel9 branch),
// which /etc/crypto-policies/back-ends/openssh.config holds.
const rhel9CryptoPolicy = `Ciphers aes256-gcm@openssh.com,chacha20-poly1305@openssh.com,aes256-ctr,aes128-gcm@openssh.com,aes128-ctr
MACs hmac-sha2-256-etm@openssh.com,hmac-sha1-etm@openssh.com,umac-128-etm@openssh.com,hmac-sha2-512-etm@openssh.com,hmac-sha2-256,hmac-sha1,umac-128@openssh.com,hmac-sha2-512
GSSAPIKexAlgorithms gss-curve25519-sha256-,gss-nistp256-sha256-,gss-group14-sha256-,gss-group16-sha512-
KexAlgorithms curve25519-sha256,curve25519-sha256@libssh.org,ecdh-sha2-nistp256,ecdh-sha2-nistp384,ecdh-sha2-nistp521,diffie-hellman-group-exchange-sha256,diffie-hellman-group14-sha256,diffie-hellman-group16-sha512,diffie-hellman-group18-sha512
PubkeyAcceptedAlgorithms ecdsa-sha2-nistp256,ecdsa-sha2-nistp256-cert-v01@openssh.com,sk-ecdsa-sha2-nistp256@openssh.com,sk-ecdsa-sha2-nistp256-cert-v01@openssh.com,ecdsa-sha2-nistp384,ecdsa-sha2-nistp384-cert-v01@openssh.com,ecdsa-sha2-nistp521,ecdsa-sha2-nistp521-cert-v01@openssh.com,ssh-ed25519,ssh-ed25519-cert-v01@openssh.com,sk-ssh-ed25519@openssh.com,sk-ssh-ed25519-cert-v01@openssh.com,rsa-sha2-256,rsa-sha2-256-cert-v01@openssh.com,rsa-sha2-512,rsa-sha2-512-cert-v01@openssh.com
CASignatureAlgorithms ecdsa-sha2-nistp256,sk-ecdsa-sha2-nistp256@openssh.com,ecdsa-sha2-nistp384,ecdsa-sha2-nistp521,ssh-ed25519,sk-ssh-ed25519@openssh.com,rsa-sha2-256,rsa-sha2-512
RequiredRSASize 2048
`

// writeFiles writes the files of a system configuration below directory; a
// content with a verb is a format whose argument is directory. Each link
// becomes a symlink to its target.
func writeFiles(t *testing.T, directory string, files map[string]string, links map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(directory, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(content, "%") {
			content = fmt.Sprintf(content, directory)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(directory, name)); err != nil {
			t.Fatal(err)
		}
	}
}

// TestSystemCryptoPoliciesResolveAgainstThisClient resolves the shipped system
// configurations of macOS, with either of its policies, RHEL 9 and Debian. macOS edits the defaults with
// ^ lists; they apply to this client's own set (sshalgorithms), so the named
// algorithms come first and the rest keep this client's order, as "ssh -G"
// shows for OpenSSH's own defaults on the runner. RHEL's complete lists stay
// as written, and Debian sets none.
func TestSystemCryptoPoliciesResolveAgainstThisClient(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		files map[string]string
		links map[string]string
		want  sshtarget.Target
	}{
		{
			name: "macOS 15",
			files: map[string]string{
				"ssh_config": macOSSystemConfig, "ssh_config.d/100-macos.conf": macOSConfigD,
				"crypto/apple.conf": macOSAppleCrypto,
			},
			links: map[string]string{"crypto.conf": "crypto/apple.conf"},
			want: sshtarget.Target{
				Ciphers: []string{
					ssh.CipherAES128GCM, ssh.CipherAES256GCM, ssh.CipherChaCha20Poly1305,
					ssh.CipherAES128CTR, ssh.CipherAES192CTR, ssh.CipherAES256CTR,
				},
				KeyExchanges: []string{
					ssh.KeyExchangeECDHP256, ssh.KeyExchangeMLKEM768X25519, ssh.KeyExchangeCurve25519,
					ssh.KeyExchangeECDHP384, ssh.KeyExchangeECDHP521, ssh.KeyExchangeDH14SHA256,
					ssh.KeyExchangeDH16SHA512, ssh.KeyExchangeDHGEXSHA256,
				},
				MACs: []string{ssh.HMACSHA256ETM, ssh.HMACSHA256, ssh.HMACSHA512ETM, ssh.HMACSHA512, ssh.HMACSHA1},
			},
		},
		{
			name: "macOS 15 FIPS",
			files: map[string]string{
				"ssh_config": macOSSystemConfig, "ssh_config.d/100-macos.conf": macOSConfigD,
				"crypto/apple.conf": macOSAppleCrypto, "crypto/fips.conf": macOSFIPSCrypto,
			},
			links: map[string]string{"crypto.conf": "crypto/fips.conf"},
			want: sshtarget.Target{
				Ciphers:      []string{"aes128-gcm@openssh.com"},
				KeyExchanges: []string{"ecdh-sha2-nistp256"},
				MACs:         []string{"hmac-sha2-256-etm@openssh.com", "hmac-sha2-256"},
				HostKeyAlgorithms: []string{
					"ecdsa-sha2-nistp256-cert-v01@openssh.com", "sk-ecdsa-sha2-nistp256-cert-v01@openssh.com",
					"ecdsa-sha2-nistp256", "sk-ecdsa-sha2-nistp256@openssh.com",
				},
				PublicKeyAlgorithms: []string{
					"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp256-cert-v01@openssh.com",
					"sk-ecdsa-sha2-nistp256-cert-v01@openssh.com",
				},
				CASignatureAlgorithms: []string{"ecdsa-sha2-nistp256", "sk-ecdsa-sha2-nistp256@openssh.com"},
			},
		},
		{
			name: "RHEL 9",
			files: map[string]string{
				"ssh_config":                  "Include %[1]s/ssh_config.d/*.conf\n",
				"ssh_config.d/50-redhat.conf": fedoraRedHat,
				"crypto-policy.config":        rhel9CryptoPolicy,
			},
			want: sshtarget.Target{
				Ciphers: []string{
					"aes256-gcm@openssh.com", "chacha20-poly1305@openssh.com", "aes256-ctr",
					"aes128-gcm@openssh.com", "aes128-ctr",
				},
				MACs: []string{
					"hmac-sha2-256-etm@openssh.com", "hmac-sha1-etm@openssh.com", "umac-128-etm@openssh.com",
					"hmac-sha2-512-etm@openssh.com", "hmac-sha2-256", "hmac-sha1", "umac-128@openssh.com",
					"hmac-sha2-512",
				},
				KeyExchanges: []string{
					"curve25519-sha256", "curve25519-sha256@libssh.org", "ecdh-sha2-nistp256",
					"ecdh-sha2-nistp384", "ecdh-sha2-nistp521", "diffie-hellman-group-exchange-sha256",
					"diffie-hellman-group14-sha256", "diffie-hellman-group16-sha512",
					"diffie-hellman-group18-sha512",
				},
				PublicKeyAlgorithms: []string{
					"ecdsa-sha2-nistp256", "ecdsa-sha2-nistp256-cert-v01@openssh.com",
					"sk-ecdsa-sha2-nistp256@openssh.com", "sk-ecdsa-sha2-nistp256-cert-v01@openssh.com",
					"ecdsa-sha2-nistp384", "ecdsa-sha2-nistp384-cert-v01@openssh.com", "ecdsa-sha2-nistp521",
					"ecdsa-sha2-nistp521-cert-v01@openssh.com", "ssh-ed25519", "ssh-ed25519-cert-v01@openssh.com",
					"sk-ssh-ed25519@openssh.com", "sk-ssh-ed25519-cert-v01@openssh.com", "rsa-sha2-256",
					"rsa-sha2-256-cert-v01@openssh.com", "rsa-sha2-512", "rsa-sha2-512-cert-v01@openssh.com",
				},
				CASignatureAlgorithms: []string{
					"ecdsa-sha2-nistp256", "sk-ecdsa-sha2-nistp256@openssh.com", "ecdsa-sha2-nistp384",
					"ecdsa-sha2-nistp521", "ssh-ed25519", "sk-ssh-ed25519@openssh.com", "rsa-sha2-256",
					"rsa-sha2-512",
				},
				RequiredRSASize: 2048,
			},
		},
		{
			name:  "Debian 12",
			files: map[string]string{"ssh_config": debianSystemConfig},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			files := map[string]string{"config": "Host node\n HostName node.example\n"}
			maps.Copy(files, test.files)
			writeFiles(t, directory, files, test.links)
			target, err := resolveAlias(t.Context(), []configSource{
				{path: filepath.Join(directory, "config")},
				{path: filepath.Join(directory, "ssh_config"), system: true, includeDir: directory},
			}, "node")
			if err != nil {
				t.Fatal(err)
			}
			for _, list := range []struct {
				name      string
				got, want []string
			}{
				{"Ciphers", target.Ciphers, test.want.Ciphers},
				{"MACs", target.MACs, test.want.MACs},
				{"KexAlgorithms", target.KeyExchanges, test.want.KeyExchanges},
				{"HostKeyAlgorithms", target.HostKeyAlgorithms, test.want.HostKeyAlgorithms},
				{"PubkeyAcceptedAlgorithms", target.PublicKeyAlgorithms, test.want.PublicKeyAlgorithms},
				{"CASignatureAlgorithms", target.CASignatureAlgorithms, test.want.CASignatureAlgorithms},
			} {
				if !slices.Equal(list.got, list.want) {
					t.Errorf("%s = %q, want %q", list.name, list.got, list.want)
				}
			}
			if target.RequiredRSASize != test.want.RequiredRSASize {
				t.Errorf("RequiredRSASize = %d, want %d", target.RequiredRSASize, test.want.RequiredRSASize)
			}
		})
	}
}

// TestAlgorithmListModifiersEditThisClientsSet pins each decision about the
// +, - and ^ forms. The base is what this client offers with no list set.
func TestAlgorithmListModifiersEditThisClientsSet(t *testing.T) {
	t.Parallel()
	ciphers, hostKeys, publicKeys := sshalgorithms.Ciphers(), sshalgorithms.HostKeys(), sshalgorithms.PublicKeys()
	without := func(list []string, drop func(string) bool) []string {
		return slices.DeleteFunc(slices.Clone(list), drop)
	}
	front := func(list []string, first ...string) []string {
		return append(slices.Clone(first), without(list, func(a string) bool { return slices.Contains(first, a) })...)
	}
	for _, test := range []struct {
		line string
		want []string
		get  func(*sshtarget.Target) []string
	}{
		// + never enables an algorithm this client leaves off, insecure or unknown;
		// a complete list cannot either.
		{"Ciphers +3des-cbc,aes128-cbc", ciphers, cipherList},
		{"HostKeyAlgorithms +ssh-rsa", hostKeys, hostKeyList},
		{"PubkeyAcceptedAlgorithms +ssh-rsa,ssh-dss", publicKeys, publicKeyList},
		{"KexAlgorithms +diffie-hellman-group1-sha1,sntrup761x25519-sha512", sshalgorithms.KeyExchanges(), kexList},
		// - removes exact names and wildcard matches; unknown names match nothing.
		{"Ciphers -aes128-ctr", without(ciphers, func(a string) bool { return a == ssh.CipherAES128CTR }), cipherList},
		{"Ciphers -*-ctr,unknown-cipher", []string{
			ssh.CipherAES128GCM, ssh.CipherAES256GCM, ssh.CipherChaCha20Poly1305,
		}, cipherList},
		{"Ciphers -aes???-gcm@openssh.com", without(ciphers, func(a string) bool {
			return a == ssh.CipherAES128GCM || a == ssh.CipherAES256GCM
		}), cipherList},
		{"Ciphers -umac-64@openssh.com", ciphers, cipherList},
		// The exchange counts under the one name this client knows.
		{"KexAlgorithms -curve25519-sha256@libssh.org", sshalgorithms.KeyExchanges(), kexList},
		{"KexAlgorithms -curve25519-sha256", without(sshalgorithms.KeyExchanges(), func(a string) bool {
			return a == ssh.KeyExchangeCurve25519
		}), kexList},
		{"PubkeyAcceptedKeyTypes -rsa-sha2-*,ecdsa-sha2-*", without(publicKeys, func(a string) bool {
			return matchPattern("rsa-sha2-*", a, false) || matchPattern("ecdsa-sha2-*", a, false)
		}), publicKeyList},
		{"HostKeyAlgorithms -*-cert-v01@openssh.com", without(hostKeys, func(a string) bool {
			return matchPattern("*-cert-v01@openssh.com", a, false)
		}), hostKeyList},
		// ^ moves the matches to the front in the order of the patterns.
		{"Ciphers ^aes256-ctr,unknown-cipher,chacha20-poly1305@openssh.com", front(
			ciphers, ssh.CipherAES256CTR, ssh.CipherChaCha20Poly1305,
		), cipherList},
		{"Ciphers ^*-ctr", front(ciphers, ssh.CipherAES128CTR, ssh.CipherAES192CTR, ssh.CipherAES256CTR), cipherList},
		{"CASignatureAlgorithms ^ssh-ed25519", front(sshalgorithms.Signatures(), ssh.KeyAlgoED25519), caList},
	} {
		t.Run(test.line, func(t *testing.T) {
			t.Parallel()
			sources := writeSystemTree(t, "Host node\n "+test.line+"\n", "")
			target, err := resolveAlias(t.Context(), sources, "node")
			if err != nil {
				t.Fatal(err)
			}
			if got := test.get(&target); !slices.Equal(got, test.want) {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
	for _, line := range []string{
		"Ciphers -*",                          // nothing is left
		"Ciphers -aes*,chacha20-poly1305@*",   // nothing is left
		"Ciphers +",                           // no name
		"Ciphers ^aes128-ctr,,aes256-ctr",     // an empty name
		"Ciphers -!aes128-ctr",                // no form means "all but"
		"Ciphers -aes128-ctr,-aes192-ctr",     // only the whole list takes a prefix
		"Ciphers ^aes128-ctr,+aes256-ctr",     // only the whole list takes a prefix
		"Ciphers aes128-ctr,^aes256-ctr",      // only the whole list takes a prefix
		"Ciphers aes128-ctr,aes*",             // a complete list stays literal, as before
		"MACs ^" + manyNames(maxAlgorithms+1), // bounded like a complete list
	} {
		sources := writeSystemTree(t, "Host node\n "+line+"\n", "")
		_, err := resolveAlias(t.Context(), sources, "node")
		if _, found := errors.AsType[*IncompatibilityError](err); !found {
			t.Errorf("%s: %v", line, err)
		}
	}
	// The first value wins, as in OpenSSH: a user's complete list is kept
	// although the system file edits the defaults.
	sources := writeSystemTree(t, "Host node\n Ciphers aes256-ctr\n", "Host *\n Ciphers ^aes128-gcm@openssh.com\n")
	target, err := resolveAlias(t.Context(), sources, "node")
	if err != nil || !slices.Equal(target.Ciphers, []string{ssh.CipherAES256CTR}) {
		t.Fatalf("first value: %q %v", target.Ciphers, err)
	}
}

func cipherList(target *sshtarget.Target) []string    { return target.Ciphers }
func kexList(target *sshtarget.Target) []string       { return target.KeyExchanges }
func hostKeyList(target *sshtarget.Target) []string   { return target.HostKeyAlgorithms }
func publicKeyList(target *sshtarget.Target) []string { return target.PublicKeyAlgorithms }
func caList(target *sshtarget.Target) []string        { return target.CASignatureAlgorithms }

func manyNames(count int) string {
	names := make([]string, count)
	for i := range names {
		names[i] = fmt.Sprintf("mac-%d", i)
	}
	return strings.Join(names, ",")
}
