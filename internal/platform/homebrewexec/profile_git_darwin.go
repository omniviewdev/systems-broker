//go:build darwin

package homebrewexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	profileGitValidationTimeout = 15 * time.Second
	profileGitDeveloperProof    = 0
	profileGitMetadataProof     = 1
	profileGitSourceProof       = 2
)

// enrollProfileGit is only reached by explicit operator Open or enrolled Revalidate.
// Inspect never reaches this function. No helper or Homebrew selection cache is written here.
func enrollProfileGit(ctx context.Context, config *Config, repository string) (GitIdentity, error) {
	if config == nil || !config.AllowQueries {
		return GitIdentity{}, extension.Status(
			v1.Code_POLICY_DENIED,
			"selected Git validation requires the native query grant",
		)
	}
	if _, _, err := profileProcessCredentials(); err != nil {
		return GitIdentity{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, profileGitValidationTimeout)
	defer cancel()
	selection, err := prepareProfileGitSelection(ctx, config, repository)
	if err != nil {
		return GitIdentity{}, err
	}
	cache, present, err := readProfileGitSelectionCache(ctx, config)
	if err != nil {
		return GitIdentity{}, err
	}
	var cached *profileGitCache
	if present {
		cached = &cache
	}
	usedCache, err := selection.cached(cached)
	if err != nil {
		return GitIdentity{}, err
	}
	if usedCache {
		err = profileGitCandidateVersion(ctx, config, selection.candidates[selection.selected])
	} else {
		err = probeFreshProfileGitSelection(ctx, config, selection)
	}
	if err != nil {
		return GitIdentity{}, err
	}
	return selection.evidence(cached)
}

func prepareProfileGitSelection(ctx context.Context, config *Config, repository string) (*profileGitSelection, error) {
	if config == nil {
		return nil, missingNativeConfiguration()
	}
	policy, err := NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return nil, err
	}
	developer, developerProof, err := profileProbeDeveloperDirectory(ctx, config)
	if err != nil {
		return nil, err
	}
	selection := &profileGitSelection{selected: -1, trustPolicy: policy}
	selection.auxiliary[profileGitDeveloperProof] = developerProof
	brewed, err := profileGitProgramProof(ctx, config, filepath.Join(config.Prefix, "opt", "git", "bin", "git"), true)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	selection.candidates[profileGitBrewedCandidate] = brewed
	system, err := profileGitPlatformProgramProof(ctx, config, filepath.Join(developer, "usr", "bin", "git"), true)
	if err != nil {
		return nil, unsupportedProfileGit("active developer Git could not be identified")
	}
	selection.candidates[profileGitSystemCandidate] = system
	tool, err := profileGitProgramProof(
		ctx,
		config,
		filepath.Join(repository, "Library", "Homebrew", "utils", "tool.sh"),
		false,
	)
	if err != nil {
		return nil, err
	}
	selection.auxiliary[profileGitSourceProof] = tool
	key, metadataProof, err := profileProbeGitSelectionKey(ctx, config, &selection.candidates, tool)
	if err != nil {
		return nil, err
	}
	selection.key = key
	selection.auxiliary[profileGitMetadataProof] = metadataProof
	return selection, nil
}

func profileGitCandidateVersion(ctx context.Context, config *Config, candidate *profileGitProgram) error {
	if candidate == nil {
		return unsupportedProfileGit("selected Git candidate is absent")
	}
	version, err := profileProbeGitVersion(ctx, config, candidate)
	if err != nil {
		return err
	}
	candidate.version = version
	return nil
}

func probeFreshProfileGitSelection(ctx context.Context, config *Config, selection *profileGitSelection) error {
	for index := range selection.candidates {
		candidate := selection.candidates[index]
		if candidate == nil {
			continue
		}
		if err := profileGitCandidateVersion(ctx, config, candidate); err != nil {
			return err
		}
	}
	return selection.fresh()
}

func readProfileGitSelectionCache(ctx context.Context, config *Config) (profileGitCache, bool, error) {
	directory, _, err := profileOpenAbsoluteDirectory(ctx, filepath.Join(config.Cache, "tool-selection"))
	if errors.Is(err, os.ErrNotExist) {
		return profileGitCache{}, false, nil
	}
	if err != nil {
		return profileGitCache{}, false, err
	}
	defer func() { _ = directory.Close() }()
	file, before, err := profileOpenAt(ctx, directory, "git", false, false)
	if errors.Is(err, os.ErrNotExist) {
		return profileGitCache{}, false, nil
	}
	if err != nil {
		return profileGitCache{}, false, err
	}
	defer func() { _ = file.Close() }()
	uid, err := profileNativeID(os.Getuid())
	if err != nil {
		return profileGitCache{}, false, err
	}
	if before.Uid != uid || before.Size < 0 || before.Size > profileGitCacheBytes {
		return profileGitCache{}, false, unsupportedProfileGit("Git cache ownership or size is unmodeled")
	}
	manifest := newProfileManifest(ctx, config, nil, "", false)
	manifest.limits.bytes, manifest.limits.fileBytes = profileGitCacheBytes, profileGitCacheBytes
	// hashFile collects bounded bytes; this binary cache is parsed as data, not Git configuration or shell.
	data, err := manifest.hashFile(file, &before, profileGitConfigurationFile)
	if err != nil {
		return profileGitCache{}, false, err
	}
	if err = profileBindingUnchanged(directory, "git", &before); err != nil {
		return profileGitCache{}, false, err
	}
	cache, err := parseProfileGitCache(data)
	if err != nil {
		return profileGitCache{}, false, err
	}
	return *cache, true, nil
}
