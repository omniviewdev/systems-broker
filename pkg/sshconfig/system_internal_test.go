package sshconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// debianSystemConfig is Debian 12's /etc/ssh/ssh_config without comments,
// with its Include pointed at the test directory.
const debianSystemConfig = `Include %s/ssh_config.d/*.conf

Host *
    SendEnv LANG LC_*
    HashKnownHosts yes
    GSSAPIAuthentication yes
`

func writeSystemTree(t *testing.T, user, system string) []configSource {
	t.Helper()
	directory := t.TempDir()
	if err := os.Mkdir(filepath.Join(directory, "ssh_config.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	userPath, systemPath := filepath.Join(directory, "config"), filepath.Join(directory, "ssh_config")
	for path, content := range map[string]string{userPath: user, systemPath: system} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []configSource{{path: userPath}, {path: systemPath, system: true, includeDir: directory}}
}

func TestDebianSystemConfigurationWorks(t *testing.T) {
	t.Parallel()
	sources := writeSystemTree(t, "Host debian-node\n HostName node.example\n", "")
	if err := os.WriteFile(sources[1].path, []byte(sprintfInclude(sources[1].path)), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := resolveAlias(t.Context(), sources, "debian-node")
	if err != nil {
		t.Fatal(err)
	}
	if target.Host != "node.example" || !target.HashKnownHosts {
		t.Fatalf("Debian defaults: %+v", target)
	}
}

func sprintfInclude(systemPath string) string {
	return fmt.Sprintf(debianSystemConfig, filepath.Dir(systemPath))
}

func TestSystemOptionsThatApplyAreRefusedByName(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"ProxyCommand nc %h %p", "RevokedHostKeys /etc/ssh/revoked", "HostKeyAlgorithms +ssh-rsa"} {
		sources := writeSystemTree(t, "Host node\n HostName node.example\n", "Host *\n "+option+"\n")
		_, err := resolveAlias(t.Context(), sources, "node")
		incompatible, found := errors.AsType[*IncompatibilityError](err)
		if !found || incompatible.Source != sources[1].path {
			t.Fatalf("system %s: %v", option, err)
		}
	}
	// An option for another host does not apply.
	sources := writeSystemTree(t, "Host node\n HostName node.example\n", "Host other\n ProxyCommand nc %h %p\n")
	if _, err := resolveAlias(t.Context(), sources, "node"); err != nil {
		t.Fatal(err)
	}
	// The user file wins: its first value is used, as in OpenSSH.
	sources = writeSystemTree(t, "Host node\n Port 2200\n", "Host *\n Port 2222\n User system\n")
	target, err := resolveAlias(t.Context(), sources, "node")
	if err != nil || target.Port != 2200 || target.User != "system" {
		t.Fatalf("precedence: %+v %v", target, err)
	}
}

// fedoraSystemConfig is Fedora's /etc/ssh/ssh_config.d/50-redhat.conf with
// the crypto-policies back end it includes, abbreviated to one entry per list.
const fedoraRedHat = `Match final all
	Include %s/crypto-policy.config
	GSSAPIAuthentication yes
	ForwardX11Trusted yes
	SendEnv LANG LC_CTYPE LC_NUMERIC
	SendEnv XMODIFIERS
`

const fedoraCryptoPolicy = `Ciphers aes256-gcm@openssh.com,chacha20-poly1305@openssh.com,aes128-ctr
MACs hmac-sha2-256-etm@openssh.com,hmac-sha2-512
GSSAPIKexAlgorithms gss-curve25519-sha256-,gss-nistp256-sha256-
KexAlgorithms curve25519-sha256,ecdh-sha2-nistp256
PubkeyAcceptedAlgorithms ssh-ed25519,rsa-sha2-256,rsa-sha2-512
HostbasedAcceptedAlgorithms ssh-ed25519
HostKeyAlgorithms ssh-ed25519,rsa-sha2-512
CASignatureAlgorithms ssh-ed25519,rsa-sha2-512
RequiredRSASize 3072
`

func TestFedoraSystemConfigurationImportsItsCryptoPolicy(t *testing.T) {
	t.Parallel()
	sources := writeSystemTree(t, "Host fedora-node\n HostName node.example\n", "Include ssh_config.d/*.conf\n")
	directory := filepath.Dir(sources[1].path)
	files := map[string]string{
		filepath.Join(directory, "ssh_config.d", "50-redhat.conf"): fmt.Sprintf(fedoraRedHat, directory),
		filepath.Join(directory, "crypto-policy.config"):           fedoraCryptoPolicy,
	}
	for path, content := range files {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	target, err := resolveAlias(t.Context(), sources, "fedora-node")
	if err != nil {
		t.Fatal(err)
	}
	ciphers := []string{"aes256-gcm@openssh.com", "chacha20-poly1305@openssh.com", "aes128-ctr"}
	if !slices.Equal(target.Ciphers, ciphers) ||
		!slices.Equal(target.KeyExchanges, []string{"curve25519-sha256", "ecdh-sha2-nistp256"}) ||
		!slices.Equal(target.HostKeyAlgorithms, []string{"ssh-ed25519", "rsa-sha2-512"}) ||
		len(target.MACs) != 2 || len(target.PublicKeyAlgorithms) != 3 ||
		len(target.CASignatureAlgorithms) != 2 ||
		target.RequiredRSASize != 3072 {
		t.Fatalf("crypto policy not imported: %+v", target)
	}
}

func TestMatchFinalAppliesInTheFinalPass(t *testing.T) {
	t.Parallel()
	sources := writeSystemTree(t,
		"Host node\n HostName node.example\nMatch !final\n Port 2200\n",
		"Match final host node.example\n User final-user\n Port 2222\nMatch canonical all\n IdentitiesOnly yes\n")
	target, err := resolveAlias(t.Context(), sources, "node")
	if err != nil {
		t.Fatal(err)
	}
	// The first pass sets Port; the final pass adds only what is still unset.
	if target.Port != 2200 || target.User != "final-user" || !target.IdentitiesOnly {
		t.Fatalf("final pass: %+v", target)
	}
}

func TestAlgorithmListModifiersAreRefused(t *testing.T) {
	t.Parallel()
	for _, list := range []string{"+ssh-rsa", "-aes128-ctr", "^aes256-ctr"} {
		sources := writeSystemTree(t, "Host node\n Ciphers "+list+"\n", "")
		_, err := resolveAlias(t.Context(), sources, "node")
		incompatible, found := errors.AsType[*IncompatibilityError](err)
		if !found || incompatible.Directive != "ciphers" {
			t.Fatalf("Ciphers %s: %v", list, err)
		}
	}
}

// systemdSSHProxy is systemd's 20-systemd-ssh-proxy.conf as Fedora, Debian,
// and Arch ship it.
const systemdSSHProxy = `# SPDX-License-Identifier: LGPL-2.1-or-later
#
# Allow connecting to the local host directly via ".host"
Host .host machine/.host
        ProxyCommand /usr/lib/systemd/systemd-ssh-proxy unix/run/ssh-unix-local/socket %p
        ProxyUseFdpass yes
        CheckHostIP no

# Make sure unix/* and vsock/* can be used to connect to AF_UNIX and AF_VSOCK paths.
# Make sure machine/* can be used to connect to local machines registered in machined.
#
Host unix/* vsock/* machine/*
        ProxyCommand /usr/lib/systemd/systemd-ssh-proxy %h %p
        ProxyUseFdpass yes
        CheckHostIP no

        # Disable all kinds of host identity checks, since these addresses are generally ephemeral.
        StrictHostKeyChecking no
        UserKnownHostsFile /dev/null
`

func TestSystemdProxyPatternsOnlyRefuseTheirOwnHosts(t *testing.T) {
	t.Parallel()
	sources := writeSystemTree(t, "Host node\n HostName node.example\nMatch host machine/*,vsock/*\n Port 2200\n",
		"Include ssh_config.d/*.conf\n")
	path := filepath.Join(filepath.Dir(sources[1].path), "ssh_config.d", "20-systemd-ssh-proxy.conf")
	if err := os.WriteFile(path, []byte(systemdSSHProxy), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := resolveAlias(t.Context(), sources, "node")
	if err != nil {
		t.Fatal(err)
	}
	if target.Host != "node.example" || target.Port != 22 {
		t.Fatalf("systemd patterns changed an unrelated host: %+v", target)
	}
	_, err = resolveAlias(t.Context(), sources, ".host")
	incompatible, ok := errors.AsType[*IncompatibilityError](err)
	if !ok || incompatible.Directive != "proxycommand" {
		t.Fatalf(".host was not refused by its ProxyCommand: %v", err)
	}
}

// An unreadable system file is an error, not a missing one, even when the
// user file is missing too: defaults would silently drop its settings.
func TestUnreadableSystemConfigIsNotMissing(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a path through a file (ENOTDIR); Windows reports it as a missing path")
	}
	directory := t.TempDir()
	blocker := filepath.Join(directory, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	roots := []configSource{
		{path: filepath.Join(directory, "missing")},
		{path: filepath.Join(blocker, "ssh_config"), system: true, includeDir: directory},
	}
	local, err := selectedLocalIdentity()
	if err != nil {
		t.Fatal(err)
	}
	tree, err := loadSources(t.Context(), roots, local)
	if tree != nil || err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreadable system configuration passed as missing: %v, %v", tree, err)
	}
	roots[1].path = filepath.Join(directory, "also-missing")
	if _, err = loadSources(t.Context(), roots, local); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("two missing files are not missing: %v", err)
	}
}
