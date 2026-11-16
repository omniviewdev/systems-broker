//go:build darwin

package homebrewexec

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestInspectReportsGeneratedFalseWithoutProbingAnyGit(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Skip("native identity inspection requires a nonroot caller")
	}
	config := nativeEnrollmentFixture(t)
	writeProfileFixture(t, config.Prefix, ".git/config", "[core]\n\tfsmonitor = false\n")
	git := filepath.Join(config.Prefix, "opt", "git", "bin", "git")
	if err := os.MkdirAll(filepath.Dir(git), profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	// This non-executable object must never be acquired as a native helper during inspection.
	if err := unix.Mkfifo(git, 0o600); err != nil {
		t.Fatal(err)
	}
	identity, err := Inspect(t.Context(), &config)
	if err != nil {
		t.Fatal(err)
	}
	if !identity.RequiresModernGit || identity.Git != (GitIdentity{TrustPolicy: GitTrustStrict}) || identity.Git.Known {
		t.Fatal("execution-free inspection invented selected-Git compatibility")
	}
	config.AllowQueries = false
	again, err := Inspect(t.Context(), &config)
	if err != nil || !again.RequiresModernGit || again.Git != (GitIdentity{TrustPolicy: GitTrustStrict}) {
		t.Fatalf("query grant changed the execution-free inspection boundary: %v", err)
	}
	config.GitTrustPolicy = GitTrustDarwinAdmin
	optedIn, err := Inspect(t.Context(), &config)
	if err != nil || optedIn.Git != (GitIdentity{TrustPolicy: GitTrustDarwinAdmin}) ||
		optedIn.ConfigDigest == again.ConfigDigest {
		t.Fatalf("execution-free inspection erased configured Git authority: %v", err)
	}
	engine := &Engine{config: config, identity: again}
	_, err = engine.Revalidate(t.Context())
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatalf("policy flip preserved prior enrollment: %v", err)
	}
	config.AllowQueries = true
	queriedPolicy, err := Inspect(t.Context(), &config)
	if err != nil || queriedPolicy.Git != (GitIdentity{TrustPolicy: GitTrustDarwinAdmin}) {
		t.Fatalf("opted-in query grant caused inspection to acquire a helper: %v", err)
	}
}

func TestGitCacheReaderDoesNotCreateOrModifyNativeCache(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	config := Config{Cache: filepath.Join(root, "cache")}
	if err := os.Mkdir(config.Cache, profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	_, present, err := readProfileGitSelectionCache(t.Context(), &config)
	if err != nil || present {
		t.Fatalf("cold native cache was not absent: %v", err)
	}
	cacheDirectory := filepath.Join(config.Cache, "tool-selection")
	if _, err = os.Stat(cacheDirectory); !os.IsNotExist(err) {
		t.Fatalf("read-only validation warmed native cache: %v", err)
	}
	encoded := strings.Join([]string{"key", "/active/developer/usr/bin/git", "2.50.1", "1", ""}, "\x00")
	path := writeProfileFixture(t, config.Cache, "tool-selection/git", encoded)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	cache, present, err := readProfileGitSelectionCache(t.Context(), &config)
	if err != nil || !present || cache.version.text != "2.50.1" {
		t.Fatalf("valid native cache was not read as bounded data: %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != encoded || before.ModTime() != after.ModTime() || before.Size() != after.Size() {
		t.Fatal("selected Git validation modified native selection data")
	}
}

func TestGitValidationRequiresQueryGrantBeforeAnyNativeProbe(t *testing.T) {
	t.Parallel()
	_, err := enrollProfileGit(t.Context(), &Config{}, "/not-an-execution-grant")
	if err == nil {
		t.Fatal("missing query grant reached native capability validation")
	}
}

func TestUnknownGitTrustPolicyCannotReachDeveloperProbe(t *testing.T) {
	t.Parallel()
	_, err := prepareProfileGitSelection(
		t.Context(), &Config{AllowQueries: true, GitTrustPolicy: "unknown"}, "/not-a-repository",
	)
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_INVALID_ARGUMENT {
		t.Fatalf("unknown trust policy reached a native helper: %v", err)
	}
}
