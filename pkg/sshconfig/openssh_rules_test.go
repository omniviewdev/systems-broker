package sshconfig_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/sshauth"
	"github.com/omniviewdev/systems-broker/pkg/sshconfig"
)

// TestTokensFollowOpenSSHQuotingAndComments checks that "#" starts a comment
// only at the start of a word and that single and double quotes and
// backslash escapes are removed as OpenSSH's argv_split removes them.
func TestTokensFollowOpenSSHQuotingAndComments(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	path := filepath.Join(directory, "config")
	writeConfig(t, path, "Host target\n"+
		" HostName target.example #comment\n"+
		" UserKnownHostsFile /trust/known#prod '/trust/a b' \"/trust/c\"'d' /trust/e\\ f\n"+
		" GlobalKnownHostsFile none\n")
	target, err := sshconfig.Resolve(t.Context(), path, "target")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"/trust/known#prod", "/trust/a b", "/trust/cd", "/trust/e f"}
	if runtime.GOOS == "windows" {
		for index := range want {
			want[index] = filepath.FromSlash(want[index])
		}
	}
	if target.Host != "target.example" || !slices.Equal(target.KnownHostsFiles, want) {
		t.Fatalf("lexed host %q and trust %q", target.Host, target.KnownHostsFiles)
	}
	writeConfig(t, path, "Host target\n HostName 'target.example\n")
	if _, err = sshconfig.Resolve(t.Context(), path, "target"); err == nil {
		t.Fatal("an unterminated single quote was accepted")
	}
}

func TestConfigurationWritableByOthersIsRefused(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	directory := t.TempDir()
	path := filepath.Join(directory, "config")
	included := filepath.Join(directory, "included.conf")
	writeConfig(t, path, "Include "+included+"\nHost target\n HostName target.example\n")
	writeConfig(t, included, "Host other\n Port 2200\n")
	for _, unsafe := range []string{path, included} {
		if err := os.Chmod(unsafe, 0o664); err != nil {
			t.Fatal(err)
		}
		_, err := sshconfig.Resolve(t.Context(), path, "target")
		permission, found := errors.AsType[*sshauth.PermissionError](err)
		if !found || permission.Path != unsafe || permission.Mode.Perm() != 0o664 ||
			!strings.Contains(err.Error(), "chmod go-w '"+unsafe+"'") {
			t.Fatalf("group-writable %s: %v", unsafe, err)
		}
		if err = os.Chmod(unsafe, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := sshconfig.Resolve(t.Context(), path, "target"); err != nil {
		t.Fatal(err)
	}
}

func TestHashKnownHostsIsImported(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "config")
	writeConfig(t, path, "Host target\n HashKnownHosts yes\n")
	target, err := sshconfig.Resolve(t.Context(), path, "target")
	if err != nil || !target.HashKnownHosts {
		t.Fatalf("HashKnownHosts = %v, %v", target.HashKnownHosts, err)
	}
}
