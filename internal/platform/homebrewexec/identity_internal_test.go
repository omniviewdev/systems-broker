package homebrewexec

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func identityTestConfig() Config {
	root := filepath.Join(os.TempDir(), "homebrewexec-identity-unit")
	return Config{
		Prefix: filepath.Join(root, "prefix"), Home: filepath.Join(root, "home"), Cache: filepath.Join(root, "cache"),
		Logs: filepath.Join(root, "logs"), Temporary: filepath.Join(root, "temporary"), AllowQueries: true,
	}
}

func TestNativeConfigRequiresCanonicalOperatorPathsAndExactDigest(t *testing.T) {
	t.Parallel()
	config := identityTestConfig()
	if err := validateNativeConfig(&config); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "/", "relative", "/owned/../prefix", "/owned/prefix/", "/bad\npath"} {
		t.Run("path="+path, func(t *testing.T) {
			t.Parallel()
			changed := config
			changed.Prefix = path
			if err := validateNativeConfig(&changed); err == nil {
				t.Fatal("accepted noncanonical operator path")
			}
		})
	}
	for _, digest := range []string{
		strings.Repeat("a", profileDigestText-1), strings.Repeat("A", profileDigestText),
		strings.Repeat("g", profileDigestText), "sha256:" + strings.Repeat("a", profileDigestText),
	} {
		t.Run("digest="+digest, func(t *testing.T) {
			t.Parallel()
			changed := config
			changed.ExpectedCodeDigest = digest
			if err := validateNativeConfig(&changed); err == nil {
				t.Fatal("accepted invalid expected code digest")
			}
		})
	}
	approved := config
	approved.ExpectedCodeDigest = strings.Repeat("a", profileDigestText)
	if err := validateNativeConfig(&approved); err != nil {
		t.Fatal(err)
	}
	incompatible := config
	incompatible.Temporary = filepath.Dir(config.Prefix)
	if err := validateNativeConfig(&incompatible); err == nil {
		t.Fatal("accepted prefix inside the native temporary path")
	}
}

func TestBrewEnvironmentOnlyAcceptsIdenticalReviewedControls(t *testing.T) {
	t.Parallel()
	config := identityTestConfig()
	for _, content := range []string{
		"", "# explicit operator comment\n\n",
		"HOMEBREW_NO_AUTO_UPDATE=1\nHOMEBREW_NO_INSTALL_CLEANUP=1\nHOMEBREW_NO_ANALYTICS=1\nHOMEBREW_NO_SUDO=1\n",
		"HOMEBREW_CACHE=" + config.Cache + "\nHOMEBREW_LOGS=" + config.Logs + "\nHOMEBREW_TEMP=" + config.Temporary + "\n",
	} {
		if err := validateBrewEnvironment(&config, []byte(content)); err != nil {
			t.Fatalf("rejected modeled configuration: %v", err)
		}
	}
	for name, content := range map[string]string{
		"disabled-control": "HOMEBREW_NO_SUDO=0\n",
		"empty-control":    "HOMEBREW_NO_SUDO=\n",
		"quoted-control":   "HOMEBREW_NO_SUDO=\"1\"\n",
		"duplicate":        "HOMEBREW_NO_SUDO=1\nHOMEBREW_NO_SUDO=1\n",
		"system-last":      "HOMEBREW_SYSTEM_ENV_TAKES_PRIORITY=0\n",
		"xdg-precedence":   "HOMEBREW_XDG_CONFIG_HOME=/other\n",
		"proxy":            "https_proxy=https://example.invalid\n",
		"askpass":          "SUDO_ASKPASS=/other\n",
		"ignored-unknown":  "IGNORED_BY_UPSTREAM=value\n",
		"export":           "export HOMEBREW_NO_SUDO=1\n",
		"whitespace":       " HOMEBREW_NO_SUDO=1\n",
		"unterminated":     "HOMEBREW_NO_SUDO=1",
		"crlf":             "HOMEBREW_NO_SUDO=1\r\n",
		"nul":              "HOMEBREW_NO_SUDO=1\x00\n",
		"oversized":        strings.Repeat("#", profileEnvironmentBytes) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := validateBrewEnvironment(&config, []byte(content)); err == nil {
				t.Fatal("accepted unmodeled brew.env semantics")
			}
		})
	}
}

func TestNativeEnvironmentDoesNotInheritAuthorityOrSecrets(t *testing.T) {
	t.Setenv("HOMEBREW_NO_SUDO", "0")
	t.Setenv("HOMEBREW_PREFIX", "/not-the-prefix")
	t.Setenv("HOMEBREW_SYSTEM_ENV_TAKES_PRIORITY", "1")
	t.Setenv("XDG_CONFIG_HOME", "/not-the-home")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "must-not-inherit")
	t.Setenv("HTTPS_PROXY", "https://example.invalid")
	config := identityTestConfig()
	environment := make(map[string]string)
	for _, setting := range nativeEnvironment(&config) {
		key, value, ok := strings.Cut(setting, "=")
		if !ok {
			t.Fatal("native environment contains a non-assignment")
		}
		if _, duplicate := environment[key]; duplicate {
			t.Fatal("native environment duplicates a setting")
		}
		environment[key] = value
	}
	for _, key := range []string{
		"HOMEBREW_PREFIX", "HOMEBREW_SYSTEM_ENV_TAKES_PRIORITY", "XDG_CONFIG_HOME",
		"AWS_SECRET_ACCESS_KEY", "HTTPS_PROXY", "BASH_ENV", "ENV", "SSH_AUTH_SOCK", "SUDO_ASKPASS",
	} {
		if _, inherited := environment[key]; inherited {
			t.Fatalf("inherited ambient setting %s", key)
		}
	}
	for _, key := range []string{
		"HOMEBREW_NO_AUTO_UPDATE", "HOMEBREW_NO_INSTALL_CLEANUP", "HOMEBREW_NO_ANALYTICS", "HOMEBREW_NO_SUDO",
	} {
		if environment[key] != "1" {
			t.Fatalf("missing native control %s", key)
		}
	}
	if environment["HOME"] != config.Home ||
		environment["HOMEBREW_USER_CONFIG_HOME"] != filepath.Join(config.Home, ".homebrew") ||
		nativeExecutable(&config) != filepath.Join(config.Prefix, "bin", "brew") {
		t.Fatal("native paths are not derived exclusively from operator configuration")
	}
	if os.Getenv("AWS_SECRET_ACCESS_KEY") != "must-not-inherit" {
		t.Fatal("environment construction changed process environment")
	}
}

func TestGitConfigurationRejectsExternalCodeAndIncludes(t *testing.T) {
	t.Parallel()
	if required, err := validateProfileGitConfig(
		[]byte("[core]\n\tbare = false\n[remote \"origin\"]\n\turl = https://github.com/Homebrew/brew\n"),
	); err != nil || required {
		t.Fatal(err)
	}
	for _, content := range []string{
		"[include]\npath = /other\n", "[includeIf \"gitdir:/owned\"]\npath = /other\n",
		"[ include ] # comment\npath = /other\n", "[core] # comment\nhooksPath = /other\n",
		"[core]\nfsmonitor = /other\n", "[core]\nsshCommand = /other\n",
		"[extensions]\nworktreeConfig = true\n", "[url \"ext::other\"]\ninsteadOf = https://github.com/\n",
		"[filter \"custom\"]\nprocess = /other\n", "[credential]\nhelper = /other\n",
		"[core]\nhooksPath = /one\\\n/other\n",
	} {
		if _, err := validateProfileGitConfig([]byte(content)); err == nil {
			t.Fatal("accepted unmanifested Git code/configuration")
		}
	}
}

func TestIdentityDigestSeparatesUnknownFromNativeZeroEvidence(t *testing.T) {
	t.Parallel()
	unknown, known := newProfileDigest(), newProfileDigest()
	unknown.object(FileIdentity{})
	known.object(FileIdentity{Known: true})
	if unknown.sum() == known.sum() {
		t.Fatal("unknown native object became an invented zero identity")
	}
}

func TestRevalidateHonorsCancellationAndAbsentEnrollment(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var engine *Engine
	if _, err := engine.Revalidate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation = %v", err)
	}
	_, err := engine.Revalidate(t.Context())
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatalf("absent enrollment = %v", err)
	}
	if engine.Identity() != (Identity{}) {
		t.Fatal("absent engine invented enrollment evidence")
	}
}

func TestReviewedCoreFingerprintCoversNonEntrypointCode(t *testing.T) {
	t.Parallel()
	records := []profileCoreRecord{
		{path: "bin/brew", kind: profileCoreExecutableKind, digest: sha256.Sum256([]byte("bootstrap"))},
		{path: "Library/Homebrew/cleanup.rb", kind: profileCoreRegularKind, digest: sha256.Sum256([]byte("cleanup"))},
	}
	first := profileCoreFingerprint(records)
	records[0], records[1] = records[1], records[0]
	if profileCoreFingerprint(records) != first {
		t.Fatal("core fingerprint depends on enumeration order")
	}
	for index := range records {
		if records[index].path == "Library/Homebrew/cleanup.rb" {
			records[index].digest = sha256.Sum256([]byte("changed cleanup"))
		}
	}
	if profileCoreFingerprint(records) == first {
		t.Fatal("unchanged launcher concealed modified provider semantics")
	}
	for _, path := range []string{
		"Library/Homebrew/cmd/upgrade.rb", "Library/Homebrew/cleanup.rb",
		"Library/Homebrew/vendor/portable-ruby-version", "Library/Homebrew/vendor/gems/a/lib/a.rb",
	} {
		if !profileCorePath(path) {
			t.Fatal("reviewed source projection omitted provider core")
		}
	}
	for _, path := range []string{
		".git/HEAD", "Library/Taps/operator/homebrew-fixture/Formula/sample.rb",
		"Library/Homebrew/vendor/portable-ruby/current/bin/ruby",
	} {
		if profileCorePath(path) {
			t.Fatal("dynamic enrolled code was mislabeled upstream-reviewed source")
		}
	}
}

func TestProfileEntryPointsRequireConfiguration(t *testing.T) {
	t.Parallel()
	engine, err := Open(t.Context(), nil)
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_INVALID_ARGUMENT || engine != nil {
		t.Fatalf("missing enrollment configuration = %v", err)
	}
	identity, err := Inspect(t.Context(), nil)
	status, ok = errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_INVALID_ARGUMENT || identity != (Identity{}) {
		t.Fatalf("missing inspection configuration = %v", err)
	}
}

func TestSignedNativeIdentityEncodingPreservesEveryBit(t *testing.T) {
	t.Parallel()
	cases := []struct {
		signed int64
		bits   uint64
	}{
		{signed: 0, bits: 0},
		{signed: -1, bits: ^uint64(0)},
		{signed: -1 << 63, bits: uint64(1) << 63},
		{signed: 1<<63 - 1, bits: uint64(1)<<63 - 1},
	}
	for index := range cases {
		signed, bits := newProfileDigest(), newProfileDigest()
		signed.signed(cases[index].signed)
		bits.number(cases[index].bits)
		if signed.sum() != bits.sum() {
			t.Fatal("native signed identity changed its established two's-complement encoding")
		}
	}
}

func TestGitTrustPolicyDefaultsStrictAndRejectsUnknownBeforeInspection(t *testing.T) {
	t.Parallel()
	for _, policy := range []GitTrustPolicy{"", GitTrustStrict, GitTrustDarwinAdmin} {
		config := identityTestConfig()
		config.GitTrustPolicy = policy
		if err := validateNativeConfig(&config); err != nil {
			t.Fatal(err)
		}
		want := policy
		if want == "" {
			want = GitTrustStrict
		}
		if config.GitTrustPolicy != want {
			t.Fatalf("Git policy %q normalized to %q, want %q", policy, config.GitTrustPolicy, want)
		}
	}
	for _, policy := range []GitTrustPolicy{"strict", "strict-v2", "darwin-admin", "DARWIN-ADMIN-GIT-V1", " darwin-admin-git-v1", "darwin-admin-git-v1\n"} {
		config := identityTestConfig()
		config.GitTrustPolicy = policy
		engine, err := Open(t.Context(), &config)
		status, ok := errors.AsType[*extension.Error](err)
		if !ok || status.Code != v1.Code_INVALID_ARGUMENT || engine != nil {
			t.Fatalf("unknown Git policy reached enrollment: %q, %v", policy, err)
		}
		identity, err := Inspect(t.Context(), &config)
		status, ok = errors.AsType[*extension.Error](err)
		if !ok || status.Code != v1.Code_INVALID_ARGUMENT || identity != (Identity{}) {
			t.Fatalf("unknown Git policy reached filesystem inspection: %q, %v", policy, err)
		}
	}
}
