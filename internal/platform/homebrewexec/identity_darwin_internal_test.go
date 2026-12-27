//go:build darwin

package homebrewexec

import (
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Identity fixtures are synthetic files that are never executed. They are not native acceptance proof.
func profileFixtureRoot(t *testing.T) string {
	t.Helper()
	// The product rejects any group- or world-writable ancestor that root does not own. A hosted
	// runner's temporary directory (RUNNER_TEMP or $TMPDIR) can be group writable, so build the
	// fixture below the user's cache directory, whose ancestors macOS keeps private.
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(base, profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	directory := filepath.Join(base, "systems-broker-homebrew-"+rand.Text())
	if err = os.Mkdir(directory, profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	root, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func writeProfileFixture(t *testing.T, root, path, content string) string {
	t.Helper()
	absolute := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(absolute), profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(absolute, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return absolute
}

func profileFixtureManifest(t *testing.T, root string, adjust func(*profileManifest)) (string, error) {
	t.Helper()
	directory, _, err := profileOpenAbsoluteDirectory(t.Context(), root)
	if err != nil {
		return "", err
	}
	defer func() { _ = directory.Close() }()
	manifest := newProfileManifest(t.Context(), &Config{}, directory, root, true)
	if adjust != nil {
		adjust(manifest)
	}
	if err = manifest.directory(directory, "Library", "Library", 0); err != nil {
		return "", err
	}
	return manifest.digest.sum(), nil
}

func TestManifestBindsLoadedLibraryVendorRubyAndTapBytes(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"Library/Homebrew/global.rb", "Library/Homebrew/vendor/portable-ruby/4.0.0/bin/ruby",
		"Library/Taps/operator/homebrew-fixture/Formula/sample.rb",
		"Library/Taps/operator/homebrew-fixture/.git/config",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			file := writeProfileFixture(t, root, path, "# initial identity-only content\n")
			before, err := os.Stat(file)
			if err != nil {
				t.Fatal(err)
			}
			first, err := profileFixtureManifest(t, root, nil)
			if err != nil {
				t.Fatal(err)
			}
			writeProfileFixture(t, root, path, "# changed identity-only content\n")
			if err = os.Chtimes(file, before.ModTime(), before.ModTime()); err != nil {
				t.Fatal(err)
			}
			second, err := profileFixtureManifest(t, root, nil)
			if err != nil {
				t.Fatal(err)
			}
			if first == second {
				t.Fatal("manifest missed loaded-code change with restored mtime")
			}
		})
	}
}

func TestManifestAcceptsBoundInternalPortableRubyLink(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	writeProfileFixture(t, root, "Library/Homebrew/vendor/portable-ruby/4.0.0/bin/ruby", "identity-only Ruby bytes\n")
	link := filepath.Join(root, "Library/Homebrew/vendor/portable-ruby/current")
	if err := os.Symlink("4.0.0", link); err != nil {
		t.Fatal(err)
	}
	if _, err := profileFixtureManifest(t, root, nil); err != nil {
		t.Fatal(err)
	}
}

func TestManifestRejectsLinkEscapesIncludingDotDotAfterLink(t *testing.T) {
	t.Parallel()
	for name, target := range map[string]string{
		"absolute":        "/etc/passwd",
		"relative-escape": "../../outside/secret.rb",
		"git-objects":     "../.git/objects/secret.rb",
		"posix-dotdot":    "a/up/../../outside/secret.rb",
		"cycle":           "bad",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			writeProfileFixture(t, root, "Library/outside/secret.rb", "not the actual target\n")
			writeProfileFixture(t, root, "outside/secret.rb", "outside code\n")
			writeProfileFixture(t, root, ".git/objects/secret.rb", "excluded object\n")
			if err := os.MkdirAll(filepath.Join(root, "Library/a"), profilePrivateMode); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(root, "Library/shallow"), profilePrivateMode); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../shallow", filepath.Join(root, "Library/a/up")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(root, "Library/bad")); err != nil {
				t.Fatal(err)
			}
			if _, err := profileFixtureManifest(t, root, nil); err == nil {
				t.Fatal("accepted code link outside the manifested load tree")
			}
		})
	}
}

func TestManifestRejectsSpecialObjectsAndWritableCode(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"fifo", "writable-file", "writable-directory", "symlinked-library"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			file := writeProfileFixture(t, root, "Library/code.rb", "identity-only content\n")
			makeProfileObjectUnsafe(t, kind, root, file)
			if _, err := profileFixtureManifest(t, root, nil); err == nil {
				t.Fatal("accepted unsafe code object")
			}
		})
	}
}

func makeProfileObjectUnsafe(t *testing.T, kind, root, file string) {
	t.Helper()
	switch kind {
	case "fifo":
		if err := unix.Mkfifo(filepath.Join(root, "Library/pipe"), 0o600); err != nil {
			t.Fatal(err)
		}
	case "writable-file":
		if err := os.Chmod(file, 0o666); err != nil {
			t.Fatal(err)
		}
	case "writable-directory":
		if err := os.Chmod(filepath.Dir(file), 0o777); err != nil {
			t.Fatal(err)
		}
	case "symlinked-library":
		if err := os.Rename(filepath.Join(root, "Library"), filepath.Join(root, "Elsewhere")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("Elsewhere", filepath.Join(root, "Library")); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown unsafe profile object fixture %q", kind)
	}
}

func TestManifestLimitsRejectWholeIdentity(t *testing.T) {
	t.Parallel()
	for _, limit := range []string{"entries", "enumeration", "file", "bytes", "path", "depth", "links", "steps"} {
		t.Run(limit, func(t *testing.T) {
			t.Parallel()
			root := profileFixtureRoot(t)
			writeProfileFixture(t, root, "Library/nested/code.rb", "identity-only content\n")
			if err := os.Symlink("nested/code.rb", filepath.Join(root, "Library/code-link")); err != nil {
				t.Fatal(err)
			}
			_, err := profileFixtureManifest(t, root, func(manifest *profileManifest) {
				switch limit {
				case "entries":
					manifest.limits.entries = 1
				case "enumeration":
					manifest.listedEntries = manifest.limits.entries
				case "file":
					manifest.limits.fileBytes = 1
				case "bytes":
					manifest.limits.bytes = 1
				case "path":
					manifest.limits.pathBytes = 1
				case "depth":
					manifest.limits.depth = 0
				case "links":
					manifest.linkEntries = profileSymlinkEntries
				case "steps":
					manifest.resolutionSteps = profileResolutionSteps
				}
			})
			status, ok := errors.AsType[*extension.Error](err)
			if !ok || status.Code != v1.Code_RESOURCE_EXHAUSTED {
				t.Fatalf("limit did not reject identity: %v", err)
			}
		})
	}
}

// globalBrewDirectoryRefusal reports why the strict code-path check refuses
// this host's /usr/local/bin, or nil. Inspect reads that directory for every
// prefix other than /usr/local, because Homebrew's bootstrap derives the prefix
// from /usr/local/bin/brew. Homebrew leaves it owned by the installing user and
// writable by the admin group on Intel Macs, as on the hosted macos-15-intel
// runner; Inspect then refuses every other prefix by design.
func globalBrewDirectoryRefusal(t *testing.T) error {
	t.Helper()
	directory, _, err := profileOpenAbsoluteDirectory(t.Context(), "/usr/local/bin")
	if err == nil {
		_ = directory.Close()
		return nil
	}
	if status, ok := errors.AsType[*extension.Error](err); ok && status.Code == v1.Code_POLICY_DENIED {
		return err
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return nil
}

// TestInspectRefusesAWritableGlobalBrewDirectory proves the refusal that makes
// the fixtures below skip on such a host: it is intended and stays strict.
func TestInspectRefusesAWritableGlobalBrewDirectory(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Skip("native identity inspection requires a nonroot caller")
	}
	if globalBrewDirectoryRefusal(t) == nil {
		t.Skip("this host's /usr/local/bin passes the strict code-path check; nothing to refuse")
	}
	config := enrollmentFixture(t)
	_, err := Inspect(t.Context(), &config)
	if status, ok := errors.AsType[*extension.Error](err); !ok || status.Code != v1.Code_POLICY_DENIED {
		t.Fatalf("Inspect accepted a prefix while /usr/local/bin is writable by others: %v", err)
	}
}

// nativeEnrollmentFixture returns an inspectable fixture, or skips where this
// host's /usr/local/bin makes Inspect refuse every fixture prefix.
func nativeEnrollmentFixture(t *testing.T) Config {
	t.Helper()
	if err := globalBrewDirectoryRefusal(t); err != nil {
		t.Skipf("Inspect refuses every prefix other than /usr/local on this host by design: /usr/local/bin: %v", err)
	}
	return enrollmentFixture(t)
}

func enrollmentFixture(t *testing.T) Config {
	t.Helper()
	root := profileFixtureRoot(t)
	config := Config{
		Prefix: filepath.Join(root, "prefix"), Home: filepath.Join(root, "home"),
		Cache: filepath.Join(root, "cache"), Logs: filepath.Join(root, "logs"),
		Temporary: filepath.Join(root, "temporary"), AllowQueries: true,
	}
	for _, path := range []string{config.Prefix, config.Home, config.Cache, config.Logs, config.Temporary} {
		if err := os.Mkdir(path, profilePrivateMode); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{
		"bin/brew", "Library/Homebrew/brew.sh", "Library/Homebrew/utils/ruby.sh", "Library/Homebrew/utils/git.sh",
		"Library/Homebrew/cmd/info.rb", "Library/Homebrew/cmd/outdated.rb", "Library/Homebrew/cmd/upgrade.rb",
	} {
		writeProfileFixture(t, config.Prefix, path, "# identity-only fixture; never executed\n")
	}
	if err := os.Chmod(filepath.Join(config.Prefix, "bin/brew"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeProfileFixture(t, config.Prefix, ".git/config", "[core]\n\tbare = false\n")
	writeProfileFixture(
		t,
		config.Prefix,
		"Cellar/sample/1.0/INSTALL_RECEIPT.json",
		"{\"homebrew_version\":\"9999.0.0\"}\n",
	)
	writeProfileFixture(t, config.Home, ".homebrew/trust.json", "{}\n")
	return config
}

func TestUnknownProfilesStayInspectOnlyAndIdentityNeverSilentlyRefreshes(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Skip("native identity inspection requires a nonroot caller")
	}
	config := nativeEnrollmentFixture(t)
	sentinel := filepath.Join(config.Home, "must-not-execute")
	writeProfileFixture(t, config.Prefix, "bin/brew", "#!/bin/bash\ntouch '"+sentinel+"'\n")
	inspected, err := Inspect(t.Context(), &config)
	if err != nil {
		t.Fatal(err)
	}
	if inspected.ControlsReviewed || inspected.Release != "" || !inspected.CredentialsKnown {
		t.Fatal("inspection invented reviewed controls, current release, or unknown credentials")
	}
	for _, expected := range []string{"", inspected.CodeDigest} {
		config.ExpectedCodeDigest = expected
		engine, openErr := Open(t.Context(), &config)
		status, ok := errors.AsType[*extension.Error](openErr)
		if !ok || status.Code != v1.Code_UNSUPPORTED || engine != nil {
			t.Fatalf("unknown semantics became executable through a matching digest: %v", openErr)
		}
	}
	sealed, err := Inspect(t.Context(), &config)
	if err != nil {
		t.Fatal(err)
	}
	if sealed != inspected {
		t.Fatal("sealing enrollment assertion changed effective native identity")
	}
	// This read-only comparison fixture cannot authorize native work: ControlsReviewed remains false.
	engine := &Engine{config: config, identity: sealed, gate: make(chan struct{}, 1)}
	identity := engine.Identity()
	expectedProviderID := packages.PackageProviderInstanceID(
		"homebrew",
		packages.HomebrewProviderScope(config.Prefix),
	)
	knownObjects := identity.PrefixObject.Known &&
		identity.RepositoryObject.Known &&
		identity.ExecutableObject.Known
	if identity.ProviderID != expectedProviderID || !knownObjects {
		t.Fatal("enrollment lost native kernel or shared provider identity")
	}
	if _, err = os.Stat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("enrollment executed provider code: %v", err)
	}
	writeProfileFixture(t, config.Home, ".homebrew/trust.json.lock", "")
	if current, checkErr := engine.Revalidate(t.Context()); checkErr != nil || current != identity {
		t.Fatalf("native lock metadata incorrectly became authority: %v", checkErr)
	}
	writeProfileFixture(t, config.Prefix, "Library/Homebrew/newly-loaded.rb", "# changed enrolled code\n")
	_, err = engine.Revalidate(t.Context())
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_STALE_IDENTITY || engine.Identity() != identity {
		t.Fatalf("changed code silently replaced enrollment: %v", err)
	}
}

func TestRevalidateBindsConfigurationPresenceAndPrivateDirectoryIdentity(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 || os.Geteuid() == 0 {
		t.Skip("native identity inspection requires a nonroot caller")
	}
	for _, change := range []string{"brew-env-presence", "trust-content", "private-directory"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			config := nativeEnrollmentFixture(t)
			inspected, err := Inspect(t.Context(), &config)
			if err != nil {
				t.Fatal(err)
			}
			config.ExpectedCodeDigest = inspected.CodeDigest
			// Exercise identity rechecking only; Open correctly refuses this synthetic unsupported source tree.
			engine := &Engine{config: config, identity: inspected, gate: make(chan struct{}, 1)}
			changeProfileConfiguration(t, &config, change)
			_, err = engine.Revalidate(t.Context())
			status, ok := errors.AsType[*extension.Error](err)
			if !ok || status.Code != v1.Code_STALE_IDENTITY {
				t.Fatalf("configuration or directory replacement stayed enrolled: %v", err)
			}
		})
	}
}

func changeProfileConfiguration(t *testing.T, config *Config, change string) {
	t.Helper()
	switch change {
	case "brew-env-presence":
		writeProfileFixture(t, config.Home, ".homebrew/brew.env", "HOMEBREW_NO_SUDO=1\n")
	case "trust-content":
		writeProfileFixture(t, config.Home, ".homebrew/trust.json", "{\"changed\":true}\n")
	case "private-directory":
		if err := os.Rename(config.Cache, config.Cache+"-old"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(config.Cache, profilePrivateMode); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown profile configuration change %q", change)
	}
}

func TestRepositoryIdentityUsesActualBootstrapLinkDirectory(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	prefix, repositoryPath := filepath.Join(root, "prefix"), filepath.Join(root, "repository")
	if err := os.MkdirAll(filepath.Join(prefix, "bin"), profilePrivateMode); err != nil {
		t.Fatal(err)
	}
	brew := writeProfileFixture(t, repositoryPath, "bin/brew", "# identity-only code; never executed\n")
	if err := os.Chmod(brew, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../repository/bin/brew", filepath.Join(prefix, "bin/brew")); err != nil {
		t.Fatal(err)
	}
	directory, stamp, err := profileOpenAbsoluteDirectory(t.Context(), prefix)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	repository, err := openProfileRepository(
		t.Context(),
		&profileDirectory{path: prefix, file: directory, stamp: stamp},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer repository.close()
	if repository.path != repositoryPath || repository.invocationLink != "../../repository/bin/brew" {
		t.Fatal("repository identity followed a configured prefix assertion instead of the actual bootstrap link")
	}
}

func TestConfigurationManifestRejectsBrewEnvironmentSymlinks(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	target := writeProfileFixture(t, root, "actual.env", "HOMEBREW_NO_SUDO=1\n")
	path := filepath.Join(root, "brew.env")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	manifest := newProfileManifest(t.Context(), &Config{}, nil, "", false)
	if err := manifest.absolute(path, false, profileEnvironmentFile); err == nil {
		t.Fatal("configuration manifest followed brew.env symlink")
	}
}

func TestCoreCompatibilityProjectionRemainsBounded(t *testing.T) {
	t.Parallel()
	manifest := newProfileManifest(t.Context(), &Config{}, nil, "", true)
	for range reviewedCoreSourceEntries {
		manifest.coreRecord("Library/core.rb", profileCoreRegularKind, [32]byte{})
	}
	manifest.coreRecord("Library/extra.rb", profileCoreRegularKind, [32]byte{})
	digest, reviewed := manifest.reviewedCoreProfile()
	if len(manifest.coreRecords) != reviewedCoreSourceEntries || !manifest.coreOverflow || reviewed || digest != "" {
		t.Fatal("oversized core projection escaped its bound or became reviewed authority")
	}
}

func TestAmbientRubyConfigurationCannotLoadUnmanifestedCode(t *testing.T) {
	t.Parallel()
	root := profileFixtureRoot(t)
	path := writeProfileFixture(t, root, ".bundle/config", "unmodeled Ruby load paths\n")
	manifest := newProfileManifest(t.Context(), &Config{}, nil, "", false)
	if err := manifest.absentAmbientConfiguration(filepath.Dir(path)); err == nil {
		t.Fatal("unmodeled Bundler configuration became an approved native context")
	}
}

func TestAncestorAcquisitionIgnoresOnlyUnrelatedChildSetMetadata(t *testing.T) {
	t.Parallel()
	before := unix.Stat_t{
		Mode: unix.S_IFDIR | profilePrivateMode, Dev: 7, Ino: 11, Gen: 13, Uid: 501, Gid: 20,
		Size: 64, Nlink: 2, Btim: unix.Timespec{Sec: 1}, Mtim: unix.Timespec{Sec: 2}, Ctim: unix.Timespec{Sec: 3},
	}
	churn := before
	churn.Size++
	churn.Nlink++
	churn.Mtim.Sec++
	churn.Ctim.Sec++
	if !profileAcquiredStampMatches(&before, &churn, true) {
		t.Fatal("unrelated ancestor child churn became a replaced path identity")
	}
	if profileAcquiredStampMatches(&before, &churn, false) || profileSameStamp(&before, &churn) {
		t.Fatal("scanned code/configuration directory lost strict enumeration stability")
	}
	for name, change := range map[string]func(*unix.Stat_t){
		"device":      func(stamp *unix.Stat_t) { stamp.Dev++ },
		"inode":       func(stamp *unix.Stat_t) { stamp.Ino++ },
		"generation":  func(stamp *unix.Stat_t) { stamp.Gen++ },
		"owner":       func(stamp *unix.Stat_t) { stamp.Uid++ },
		"group":       func(stamp *unix.Stat_t) { stamp.Gid++ },
		"permissions": func(stamp *unix.Stat_t) { stamp.Mode ^= 0o100 },
		"flags":       func(stamp *unix.Stat_t) { stamp.Flags ^= 1 },
		"birth":       func(stamp *unix.Stat_t) { stamp.Btim.Nsec++ },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := churn
			change(&changed)
			if profileAcquiredStampMatches(&before, &changed, true) {
				t.Fatal("ancestor object or authority change escaped native identity binding")
			}
		})
	}
	regularBefore := before
	regularBefore.Mode = unix.S_IFREG | 0o600
	regularAfter := regularBefore
	regularAfter.Mtim.Sec++
	if profileAcquiredStampMatches(&regularBefore, &regularAfter, true) {
		t.Fatal("ancestor acquisition exception weakened regular-file content stability")
	}
}
