package homebrewexec

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	reviewedNativeProfile = "homebrew-native-v1/reviewed-1cd7b3e1341b257955f5d31106637d7696019129"
	unknownNativeProfile  = "homebrew-native-v1/unsupported-controls-unverified"
	profileDigestBytes    = 32
	profileDigestText     = profileDigestBytes * 2
	profilePathBytes      = 4096
)

// Open explicitly enrolls operator-provided paths without executing Homebrew or using the network.
// A reviewed command/control profile is required independently of any matching ExpectedCodeDigest.
// Enrollment establishes neither a signature, a release range, nor containment of native effects.
func Open(ctx context.Context, config *Config) (*Engine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if config == nil {
		return nil, missingNativeConfiguration()
	}
	engine := &Engine{config: *config}
	identity, err := inspectProfile(ctx, &engine.config)
	if err != nil {
		return nil, err
	}
	if !engine.config.AllowQueries && !engine.config.AllowFormulaUpgrades {
		return nil, extension.Status(v1.Code_POLICY_DENIED, "native Homebrew execution is not granted")
	}
	if engine.config.ExpectedCodeDigest != "" && engine.config.ExpectedCodeDigest != identity.CodeDigest {
		return nil, extension.Status(v1.Code_STALE_IDENTITY, "Homebrew code manifest does not match operator approval")
	}
	if !identity.ControlsReviewed {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"Homebrew command/control profile is unsupported; matching code identity does not establish native semantics",
		)
	}
	git, err := enrollProfileGit(ctx, &engine.config, identity.Repository)
	if err != nil {
		return nil, err
	}
	identity.Git = git
	engine.identity = identity
	engine.gate = make(chan struct{}, 1)
	return engine, nil
}

// Inspect fingerprints native code and effective configuration without enrolling or executing it.
// Unreviewed controls remain best-effort, even when an operator explicitly approves the digest.
// A code digest is local evidence, not an upstream signature or current release assertion.
// Inspect executes no helper, even with AllowQueries set; selected Git capability remains unknown.
func Inspect(ctx context.Context, config *Config) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if config == nil {
		return Identity{}, missingNativeConfiguration()
	}
	snapshot := *config
	return inspectProfile(ctx, &snapshot)
}

func inspectProfile(ctx context.Context, config *Config) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if err := validateNativeConfig(config); err != nil {
		return Identity{}, err
	}
	if err := nativeProfileAvailable(); err != nil {
		return Identity{}, err
	}
	identity, err := inspectNativeIdentity(ctx, config)
	if err != nil {
		return Identity{}, err
	}
	identity.Git.TrustPolicy = config.GitTrustPolicy
	if identity.ControlsReviewed {
		identity.Profile = reviewedNativeProfile
	} else {
		identity.Profile = unknownNativeProfile
	}
	return identity, nil
}

func missingNativeConfiguration() error {
	return extension.Status(v1.Code_INVALID_ARGUMENT, "Homebrew operator configuration is required")
}

// Identity returns immutable enrollment evidence without repeating the bounded filesystem scan.
// Call Revalidate before using enrollment to authorize a native operation.
func (engine *Engine) Identity() Identity {
	if engine == nil {
		return Identity{}
	}
	return engine.identity
}

// Revalidate checks the original enrollment and never replaces its immutable identity.
// The caller owns the native-operation gate; this method does not acquire it recursively.
// The check is not an atomic fence against external administrators or trusted native scripts.
func (engine *Engine) Revalidate(ctx context.Context) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	if engine == nil {
		return Identity{}, extension.Status(v1.Code_STALE_IDENTITY, "Homebrew enrollment is absent")
	}
	current, err := inspectProfile(ctx, &engine.config)
	if err != nil {
		if ctx.Err() != nil {
			return Identity{}, ctx.Err()
		}
		return Identity{}, fmt.Errorf("%w: %w", staleNativeIdentity(), err)
	}
	// Inspect has no selected-helper authority. Compare all read-only evidence before any enrolled probe.
	current.Git = engine.identity.Git
	if current != engine.identity {
		return Identity{}, staleNativeIdentity()
	}
	if engine.identity.Git.Known {
		current.Git, err = enrollProfileGit(ctx, &engine.config, current.Repository)
		if err != nil {
			if ctx.Err() != nil {
				return Identity{}, ctx.Err()
			}
			return Identity{}, fmt.Errorf("%w: %w", staleNativeIdentity(), err)
		}
		if current != engine.identity {
			return Identity{}, staleNativeIdentity()
		}
	}
	return current, nil
}

func staleNativeIdentity() error {
	return extension.Status(
		v1.Code_STALE_IDENTITY,
		"Homebrew code, configuration, credentials, or prefix identity changed",
	)
}

func validateNativeConfig(config *Config) error {
	policy, err := NormalizeGitTrustPolicy(config.GitTrustPolicy)
	if err != nil {
		return err
	}
	config.GitTrustPolicy = policy
	for _, path := range []string{config.Prefix, config.Home, config.Cache, config.Logs, config.Temporary} {
		if !profileAbsolutePath(path) {
			return extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"Homebrew operator paths must be absolute canonical paths",
			)
		}
	}
	if config.Prefix == "/usr" || strings.HasPrefix(config.Prefix, config.Temporary) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "Homebrew prefix is incompatible with the execution profile")
	}
	if config.ExpectedCodeDigest != "" && !validProfileDigest(config.ExpectedCodeDigest) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "expected Homebrew code digest must be lowercase SHA-256")
	}
	return nil
}

func validProfileDigest(digest string) bool {
	if len(digest) != profileDigestText {
		return false
	}
	for _, character := range digest {
		if character < '0' || character > '9' && character < 'a' || character > 'f' {
			return false
		}
	}
	return true
}

func profileAbsolutePath(path string) bool {
	if path == "" || path == "/" || len(path) > profilePathBytes || !utf8.ValidString(path) {
		return false
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	return !strings.ContainsAny(path, "\x00\r\n")
}
