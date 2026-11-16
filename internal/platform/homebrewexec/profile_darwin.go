//go:build darwin

package homebrewexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const profileDirectoryCount = 5

type profileDirectory struct {
	path  string
	file  *os.File
	stamp unix.Stat_t
}

type profileRepository struct {
	path               string
	file               *os.File
	stamp              unix.Stat_t
	bin                *os.File
	binStamp           unix.Stat_t
	invocationBinStamp unix.Stat_t
	invocationStamp    unix.Stat_t
	invocationLink     string
	brewStamp          unix.Stat_t
}

func nativeProfileAvailable() error {
	return nil
}

func inspectNativeIdentity(ctx context.Context, config *Config) (Identity, error) {
	uid, gid, err := profileProcessCredentials()
	if err != nil {
		return Identity{}, err
	}
	directories, err := openProfileDirectories(ctx, config)
	if err != nil {
		return Identity{}, err
	}
	defer closeProfileDirectories(&directories)
	repository, err := openProfileRepository(ctx, &directories[0])
	if err != nil {
		return Identity{}, err
	}
	defer repository.close()
	if err = checkDerivedPrefix(ctx, config, repository.path); err != nil {
		return Identity{}, err
	}
	code := newProfileManifest(ctx, config, repository.file, repository.path, true)
	if err = collectProfileCode(code, repository); err != nil {
		return Identity{}, err
	}
	configuration := newProfileManifest(ctx, config, nil, "", false)
	if err = collectProfileConfiguration(configuration, &directories, repository); err != nil {
		return Identity{}, err
	}
	if err = checkProfileDirectories(ctx, &directories, repository); err != nil {
		return Identity{}, err
	}
	reviewDigest, controlsReviewed := code.reviewedCoreProfile()
	return Identity{
		ProviderID:       packages.PackageProviderInstanceID("homebrew", packages.HomebrewProviderScope(config.Prefix)),
		Prefix:           config.Prefix,
		Repository:       repository.path,
		Executable:       nativeExecutable(config),
		UserConfigHome:   filepath.Join(config.Home, ".homebrew"),
		CodeDigest:       code.digest.sum(),
		ConfigDigest:     configuration.digest.sum(),
		ReviewDigest:     reviewDigest,
		CredentialsKnown: true,
		ControlsReviewed: controlsReviewed,
		UID:              uid,
		GID:              gid,
		PrefixObject:     profileObjectIdentity(&directories[0].stamp),
		RepositoryObject: profileObjectIdentity(
			&repository.stamp,
		),
		ExecutableObject:  profileObjectIdentity(&repository.brewStamp),
		ManifestEntries:   code.entries,
		ManifestBytes:     code.bytes,
		RequiresModernGit: code.requiresModernGit || configuration.requiresModernGit,
	}, nil
}

func (repository *profileRepository) close() {
	if repository.bin != nil {
		_ = repository.bin.Close()
	}
	if repository.file != nil {
		_ = repository.file.Close()
	}
}

func openProfileDirectories(ctx context.Context, config *Config) ([profileDirectoryCount]profileDirectory, error) {
	var directories [profileDirectoryCount]profileDirectory
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return directories, err
	}
	paths := [profileDirectoryCount]string{config.Prefix, config.Home, config.Cache, config.Logs, config.Temporary}
	for index, path := range paths {
		file, stamp, openErr := profileOpenAbsoluteDirectory(ctx, path)
		if openErr != nil {
			closeProfileDirectories(&directories)
			return directories, openErr
		}
		directories[index] = profileDirectory{path: path, file: file, stamp: stamp}
		switch {
		case index == 0:
			err = profileCodePermissions(&stamp, false)
		case stamp.Uid != uid || uint32(stamp.Mode)&0o7777 != profilePrivateMode:
			err = extension.Status(
				v1.Code_POLICY_DENIED,
				"Homebrew execution directories must be owned private 0700 directories",
			)
		default:
			err = profileAccess(file, ".", unix.R_OK|unix.W_OK|unix.X_OK)
		}
		if err != nil {
			closeProfileDirectories(&directories)
			return directories, err
		}
	}
	return directories, nil
}

func closeProfileDirectories(directories *[profileDirectoryCount]profileDirectory) {
	for index := range directories {
		if directories[index].file != nil {
			_ = directories[index].file.Close()
		}
	}
}

func openProfileRepository(ctx context.Context, prefix *profileDirectory) (*profileRepository, error) {
	bin, binStamp, err := profileOpenAt(ctx, prefix.file, "bin", true, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = bin.Close() }()
	invocation, err := profileStatAt(bin, "brew")
	if err != nil {
		return nil, err
	}
	repository := &profileRepository{path: prefix.path, invocationStamp: invocation, invocationBinStamp: binStamp}
	if err = repository.resolveInvocation(ctx, prefix.path, bin); err != nil {
		return nil, err
	}
	repository.file, repository.stamp, err = profileOpenAbsoluteDirectory(ctx, repository.path)
	if err == nil {
		repository.bin, repository.binStamp, err = profileOpenAt(ctx, repository.file, "bin", true, false)
	}
	if err == nil {
		var executable *os.File
		executable, repository.brewStamp, err = profileOpenAt(ctx, repository.bin, "brew", false, false)
		if executable != nil {
			_ = executable.Close()
		}
	}
	if err == nil && uint32(repository.brewStamp.Mode)&profileExecuteBits == 0 {
		err = unmodeledProfileObject()
	}
	if err == nil {
		err = profileAccess(repository.bin, "brew", unix.X_OK)
	}
	if err != nil {
		repository.close()
		return nil, err
	}
	return repository, nil
}

func (repository *profileRepository) resolveInvocation(ctx context.Context, prefix string, bin *os.File) error {
	kind := uint32(repository.invocationStamp.Mode) & unix.S_IFMT
	if kind == unix.S_IFREG {
		return nil
	}
	if kind != unix.S_IFLNK {
		return unmodeledProfileObject()
	}
	target, err := profileReadlinkAt(bin, "brew", &repository.invocationStamp)
	if err != nil {
		return err
	}
	resolved, err := profileLinkDirectory(ctx, filepath.Join(prefix, "bin"), target)
	if err != nil {
		return err
	}
	if filepath.Base(target) != "brew" || filepath.Base(resolved) != "bin" {
		return unmodeledProfileObject()
	}
	repository.path = filepath.Dir(resolved)
	if !profileAbsolutePath(repository.path) {
		return unmodeledProfileObject()
	}
	repository.invocationLink = target
	return nil
}

func collectProfileCode(manifest *profileManifest, repository *profileRepository) error {
	if err := manifest.regular(repository.bin, "brew", "bin/brew", profileOpaqueFile); err != nil {
		return err
	}
	if err := manifest.directory(repository.file, "Library", "Library", 0); err != nil {
		return err
	}
	stamp, err := profileStatAt(repository.file, profileGitDirectory)
	if errors.Is(err, os.ErrNotExist) {
		err = manifest.record(profileGitDirectory, "absent", nil)
	} else if err == nil {
		if uint32(stamp.Mode)&unix.S_IFMT != unix.S_IFDIR {
			return unmodeledGitConfig()
		}
		err = manifest.gitDirectory(repository.file, profileGitDirectory, profileGitDirectory, 0)
	}
	if err != nil {
		return err
	}
	if manifest.requiredSources != profileRequiredSourceSet {
		return extension.Status(v1.Code_UNSUPPORTED, "Homebrew native_v1 entry source paths are missing or unmodeled")
	}
	return nil
}

func collectProfileConfiguration(
	manifest *profileManifest,
	directories *[profileDirectoryCount]profileDirectory,
	repository *profileRepository,
) error {
	for index := range directories {
		manifest.digest.text(directories[index].path)
		manifest.digest.object(profileObjectIdentity(&directories[index].stamp))
	}
	manifest.digest.text(repository.path)
	manifest.digest.object(profileObjectIdentity(&repository.stamp))
	manifest.digest.object(profileObjectIdentity(&repository.binStamp))
	manifest.digest.object(profileObjectIdentity(&repository.invocationBinStamp))
	manifest.digest.object(profileObjectIdentity(&repository.invocationStamp))
	manifest.digest.text(repository.invocationLink)
	for _, value := range nativeEnvironment(manifest.config) {
		manifest.digest.text(value)
	}
	manifest.digest.text("git-trust-policy")
	manifest.digest.text(string(manifest.config.GitTrustPolicy))
	manifest.digest.text("query-grant")
	if manifest.config.AllowQueries {
		manifest.digest.number(1)
	} else {
		manifest.digest.number(0)
	}
	manifest.digest.text("formula-upgrade-grant")
	if manifest.config.AllowFormulaUpgrades {
		manifest.digest.number(1)
	} else {
		manifest.digest.number(0)
	}
	uid, gid, err := profileProcessCredentials()
	if err != nil {
		return err
	}
	manifest.digest.number(uint64(uid))
	manifest.digest.number(uint64(gid))
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("inspect Homebrew supplementary credentials: %w", err)
	}
	slices.Sort(groups)
	manifest.digest.number(uint64(len(groups)))
	for index := range groups {
		group, groupErr := profileNativeID(groups[index])
		if groupErr != nil {
			return groupErr
		}
		manifest.digest.number(uint64(group))
	}
	if err = collectNativeLocations(manifest, directories[0].file, repository); err != nil {
		return err
	}
	etc, err := profileSystemEtc(manifest)
	if err != nil {
		return err
	}
	return collectEffectiveFiles(manifest, etc)
}

func collectNativeLocations(manifest *profileManifest, prefix *os.File, repository *profileRepository) error {
	for _, name := range []string{"Cellar", "Caskroom"} {
		stamp, err := profileStatAt(prefix, name)
		if errors.Is(err, os.ErrNotExist) {
			if err = manifest.record("native-"+name, "absent", nil); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if uint32(stamp.Mode)&unix.S_IFMT != unix.S_IFDIR {
			return unmodeledProfileObject()
		}
		if err = profileCodePermissions(&stamp, false); err != nil {
			return err
		}
		if err = manifest.record("native-"+name, "directory", &stamp); err != nil {
			return err
		}
	}
	if repository.path != manifest.config.Prefix {
		_, err := profileStatAt(repository.file, "Cellar")
		if err == nil {
			return extension.Status(
				v1.Code_POLICY_DENIED,
				"Homebrew repository Cellar would redirect the enrolled prefix",
			)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return manifest.record("repository-Cellar", "absent", nil)
	}
	return nil
}

func profileSystemEtc(manifest *profileManifest) (string, error) {
	root, _, err := profileOpenAbsoluteDirectory(manifest.ctx, "/")
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	stamp, err := profileStatAt(root, "etc")
	if err != nil {
		return "", err
	}
	if err = manifest.record("system-etc", "native-path", &stamp); err != nil {
		return "", err
	}
	switch uint32(stamp.Mode) & unix.S_IFMT {
	case unix.S_IFDIR:
		return "/etc", nil
	case unix.S_IFLNK:
		target, readErr := profileReadlinkAt(root, "etc", &stamp)
		if readErr != nil {
			return "", readErr
		}
		if target != "private/etc" && target != "/private/etc" {
			return "", unmodeledProfileObject()
		}
		manifest.digest.text(target)
		return "/private/etc", nil
	default:
		return "", unmodeledProfileObject()
	}
}

func collectEffectiveFiles(manifest *profileManifest, etc string) error {
	config := manifest.config
	files := []struct {
		path string
		kind profileFileKind
	}{
		{filepath.Join(etc, "homebrew", "brew.env"), profileEnvironmentFile},
		{filepath.Join(config.Prefix, "etc", "homebrew", "brew.env"), profileEnvironmentFile},
	}
	for _, file := range files {
		if err := manifest.absolute(file.path, false, file.kind); err != nil {
			return err
		}
	}
	// bin/brew filters GIT_CONFIG_* variables. Absence or comment-only files, not an environment claim,
	// prevents unmodeled global includes, URL rewrites, helpers and per-account Git configuration.
	for _, path := range []string{
		filepath.Join(etc, "gitconfig"), filepath.Join(config.Prefix, "etc", "gitconfig"),
		filepath.Join(config.Home, ".gitconfig"), filepath.Join(config.Home, ".config", "git", "config"),
	} {
		if err := manifest.inertGitConfiguration(path); err != nil {
			return err
		}
	}
	for _, name := range []string{".bundle", ".gemrc"} {
		if err := manifest.absentAmbientConfiguration(filepath.Join(config.Home, name)); err != nil {
			return err
		}
	}
	return manifest.absolute(filepath.Join(config.Home, ".homebrew"), true, profileOpaqueFile)
}

func (manifest *profileManifest) absolute(path string, directory bool, kind profileFileKind) error {
	parent, name, err := manifest.configurationParent(path)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	_, err = profileStatAt(parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	if directory {
		manifest.digest.text(path)
		return manifest.directory(parent, name, "user-config", 0)
	}
	return manifest.regular(parent, name, path, kind)
}

func (manifest *profileManifest) absentAmbientConfiguration(path string) error {
	parent, name, err := manifest.configurationParent(path)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	_, err = profileStatAt(parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	return extension.Status(
		v1.Code_POLICY_DENIED,
		"Homebrew profile does not model per-home Ruby or Bundler configuration",
	)
}

func (manifest *profileManifest) configurationParent(path string) (*os.File, string, error) {
	parent, stamp, err := profileOpenAbsoluteDirectory(manifest.ctx, filepath.Dir(path))
	if err != nil {
		return nil, "", err
	}
	manifest.digest.text(filepath.Dir(path))
	manifest.digest.object(profileObjectIdentity(&stamp))
	return parent, filepath.Base(path), nil
}

func (manifest *profileManifest) inertGitConfiguration(path string) error {
	parent, name, err := manifest.configurationParent(path)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	stamp, err := profileStatAt(parent, name)
	if errors.Is(err, os.ErrNotExist) {
		return manifest.record(path, "absent", nil)
	}
	if err != nil {
		return err
	}
	if stamp.Size < 0 || stamp.Size > profileGitConfigBytes {
		return profileManifestLimit()
	}
	file, before, err := profileOpenAt(manifest.ctx, parent, name, false, false)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	content, err := manifest.hashFile(file, &before, profileGitConfigurationFile)
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(content), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
			return unmodeledGitConfig()
		}
	}
	if err = profileBindingUnchanged(parent, name, &before); err != nil {
		return err
	}
	if err = manifest.record(path, "inert-global-git-configuration", &before); err != nil {
		return err
	}
	manifest.digest.text(string(content))
	return nil
}

func checkProfileDirectories(
	ctx context.Context,
	directories *[profileDirectoryCount]profileDirectory,
	repository *profileRepository,
) error {
	for index := range directories {
		if err := checkProfileDirectory(ctx, directories[index].path, &directories[index].stamp); err != nil {
			return err
		}
	}
	if err := checkProfileDirectory(ctx, repository.path, &repository.stamp); err != nil {
		return err
	}
	bin, stamp, err := profileOpenAt(ctx, directories[0].file, "bin", true, false)
	if err != nil {
		return err
	}
	defer func() { _ = bin.Close() }()
	if profileObjectIdentity(&stamp) != profileObjectIdentity(&repository.invocationBinStamp) {
		return staleNativeIdentity()
	}
	if err = profileBindingUnchanged(bin, "brew", &repository.invocationStamp); err != nil {
		return err
	}
	return profileBindingUnchanged(repository.bin, "brew", &repository.brewStamp)
}

func checkProfileDirectory(ctx context.Context, path string, before *unix.Stat_t) error {
	file, after, err := profileOpenAbsoluteDirectory(ctx, path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	if profileObjectIdentity(before) != profileObjectIdentity(&after) {
		return staleNativeIdentity()
	}
	return nil
}

func checkDerivedPrefix(ctx context.Context, config *Config, repository string) error {
	if config.Prefix == "/usr/local" {
		return nil
	}
	parent, _, err := profileOpenAbsoluteDirectory(ctx, "/usr/local/bin")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = parent.Close() }()
	stamp, err := profileStatAt(parent, "brew")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if uint32(stamp.Mode)&unix.S_IFMT != unix.S_IFLNK {
		return nil
	}
	target, err := profileReadlinkAt(parent, "brew", &stamp)
	if err != nil {
		return err
	}
	resolved, err := profileLinkDirectory(ctx, "/usr/local/bin", target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve Homebrew global prefix derivation: %w", err)
	}
	file, _, err := profileOpenAbsoluteDirectory(ctx, resolved)
	if err != nil {
		return err
	}
	_ = file.Close()
	if filepath.Dir(resolved) == repository {
		return extension.Status(
			v1.Code_POLICY_DENIED,
			"Homebrew bootstrap derives a different prefix from /usr/local/bin/brew",
		)
	}
	return ctx.Err()
}

func profileLinkDirectory(ctx context.Context, parent, target string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if !filepath.IsAbs(target) {
		target = parent + "/" + target
	}
	// Resolve only the bootstrap's target directory, never provider file contents.
	// Preserve dot-dot until after symlink resolution, matching cd -P rather than lexical cleaning.
	separator := strings.LastIndexByte(target, '/')
	if separator < 0 {
		return "", unmodeledProfileObject()
	}
	directory := target[:separator]
	if directory == "" {
		directory = "/"
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return "", fmt.Errorf("resolve Homebrew repository directory: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return resolved, nil
}
