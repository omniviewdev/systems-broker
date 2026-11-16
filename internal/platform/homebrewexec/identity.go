package homebrewexec

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"math"
	"slices"
	"strings"
	"unicode/utf8"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Each entry bound independently caps manifest records and enumerated child names.
// Code permits 131072 entries, 512 MiB total, 128 MiB/file, 16 MiB path text and depth 64.
// Configuration permits 2048 entries, 4 MiB total, 1 MiB/file, 1 MiB path text and depth 16.
// brew.env is additionally limited to 16 KiB; Git configuration is limited to 64 KiB.
// Enumeration is sorted and bounded before processing. File hashing uses one 64 KiB buffer.
// Symlink resolution permits at most 16 links per path, 8192 link records and 1048576 total
// resolution steps. It never follows a link through open(2) and rejects targets outside Library.
// Reviewed-core compatibility retains at most 3364 content records; extra core files remain Inspect-only.
// At most 80 descriptors are held at once.
const (
	profileCodeEntries       = 131072
	profileCodeBytes         = 512 << 20
	profileCodeFileBytes     = 128 << 20
	profileCodePathBytes     = 16 << 20
	profileCodeDepth         = 64
	profileConfigEntries     = 2048
	profileConfigBytes       = 4 << 20
	profileConfigFileBytes   = 1 << 20
	profileConfigPathBytes   = 1 << 20
	profileConfigDepth       = 16
	profileEnvironmentBytes  = 16 << 10
	profileGitConfigBytes    = 64 << 10
	profileHashBufferBytes   = 64 << 10
	profileSymlinkLimit      = 16
	profileSymlinkEntries    = 8192
	profileResolutionSteps   = 1 << 20
	profileRequiredSourceSet = profileSourceLauncher | profileSourceEnvironment | profileSourceRuby |
		profileSourceGit | profileSourceInfo | profileSourceOutdated | profileSourceUpgrade
)

const (
	profileGitDirectory          = ".git"
	profileGitURLSection         = "url"
	profileGitCoreSection        = "core"
	profileGitFSMonitorKey       = "fsmonitor"
	profileSignedIdentitySignBit = uint64(1) << 63
)

const (
	profileSourceLauncher uint8 = 1 << iota
	profileSourceEnvironment
	profileSourceRuby
	profileSourceGit
	profileSourceInfo
	profileSourceOutdated
	profileSourceUpgrade
)

type profileDigest struct {
	hash hash.Hash
	word [8]byte
}

func newProfileDigest() profileDigest {
	return profileDigest{hash: sha256.New()}
}

func (digest *profileDigest) text(value string) {
	digest.number(uint64(len(value)))
	_, _ = digest.hash.Write([]byte(value))
}

func (digest *profileDigest) number(value uint64) {
	binary.LittleEndian.PutUint64(digest.word[:], value)
	_, _ = digest.hash.Write(digest.word[:])
}

func (digest *profileDigest) signed(value int64) {
	low := value & math.MaxInt64
	bits := uint64(low)
	if value < 0 {
		bits |= profileSignedIdentitySignBit
	}
	digest.number(bits)
}

func (digest *profileDigest) object(identity FileIdentity) {
	if !identity.Known {
		digest.number(0)
		return
	}
	digest.number(1)
	digest.number(identity.Device)
	digest.number(identity.Inode)
	digest.number(uint64(identity.Generation))
	digest.number(uint64(identity.UID))
	digest.number(uint64(identity.GID))
	digest.number(uint64(identity.Mode))
	digest.number(uint64(identity.Flags))
	digest.signed(identity.BirthSeconds)
	digest.signed(identity.BirthNanos)
}

func (digest *profileDigest) sum() string {
	var output [sha256.Size]byte
	return hex.EncodeToString(digest.hash.Sum(output[:0]))
}

// requiredSource recognizes native_v1 entry paths without claiming their contents are supported.
// Only the complete reviewed core fingerprint establishes command/control compatibility.
func requiredSource(path string) uint8 {
	switch path {
	case "bin/brew":
		return profileSourceLauncher
	case "Library/Homebrew/brew.sh":
		return profileSourceEnvironment
	case "Library/Homebrew/utils/ruby.sh":
		return profileSourceRuby
	case "Library/Homebrew/utils/git.sh":
		return profileSourceGit
	case "Library/Homebrew/cmd/info.rb":
		return profileSourceInfo
	case "Library/Homebrew/cmd/outdated.rb":
		return profileSourceOutdated
	case "Library/Homebrew/cmd/upgrade.rb":
		return profileSourceUpgrade
	default:
		return 0
	}
}

// This content-only projection covers every source file/link in bin/brew and Library at the
// reviewed revision, not merely the launcher or a Git HEAD. Taps and downloaded Portable Ruby
// are separately enrolled in the full descriptor manifest, never treated as upstream signatures.
const (
	reviewedCoreSourceDigest  = "2943bbb20fc80c80fdc3162465438618b6e0abe7cb26fbc83f8a6c2c831fe590"
	reviewedCoreSourceEntries = 3364
	profileCoreRegularKind    = 1
	profileCoreExecutableKind = 2
	profileCoreSymlinkKind    = 3
)

type profileCoreRecord struct {
	path   string
	kind   uint64
	digest [sha256.Size]byte
}

func profileCorePath(path string) bool {
	if path == "bin/brew" {
		return true
	}
	return strings.HasPrefix(path, "Library/") && !strings.HasPrefix(path, "Library/Taps/") &&
		!strings.HasPrefix(path, "Library/Homebrew/vendor/portable-ruby/")
}

func profileCoreFingerprint(records []profileCoreRecord) string {
	slices.SortFunc(records, func(left, right profileCoreRecord) int { return strings.Compare(left.path, right.path) })
	digest := newProfileDigest()
	digest.text("homebrew-reviewed-core-v1")
	digest.number(uint64(len(records)))
	for index := range records {
		record := &records[index]
		digest.text(record.path)
		digest.number(record.kind)
		_, _ = digest.hash.Write(record.digest[:])
	}
	return digest.sum()
}

// validateBrewEnvironment intentionally accepts only assignments with reviewed, identical values.
// The bootstrap uses read -r and export, not shell evaluation. No quoting or alternate precedence is modeled.
// In particular, XDG redirection, proxy/askpass settings and system-last precedence are rejected.
func validateBrewEnvironment(config *Config, data []byte) error {
	if len(data) > profileEnvironmentBytes || !utf8.Valid(data) || bytes.ContainsAny(data, "\x00\r") {
		return invalidBrewEnvironment()
	}
	if len(data) != 0 && data[len(data)-1] != '\n' {
		return invalidBrewEnvironment()
	}
	seen := make(map[string]struct{})
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		expected, modeled := reviewedEnvironmentValue(config, key)
		if !ok || !modeled || trimmed != line || value != expected {
			return invalidBrewEnvironment()
		}
		if _, duplicate := seen[key]; duplicate {
			return invalidBrewEnvironment()
		}
		seen[key] = struct{}{}
	}
	return nil
}

func invalidBrewEnvironment() error {
	return extension.Status(
		v1.Code_POLICY_DENIED,
		"Homebrew brew.env has conflicting, oversized, or unmodeled settings or precedence",
	)
}

// validateProfileGitConfig rejects external code/configuration and reports a deferred Git requirement.
// A single canonical core.fsmonitor=false is not considered inert until the selected Git is verified.
func validateProfileGitConfig(data []byte) (bool, error) {
	text := string(data)
	if len(data) > profileGitConfigBytes || !utf8.Valid(data) || strings.ContainsAny(text, "\x00\r") ||
		strings.Contains(text, "\\\n") {
		return false, unmodeledGitConfig()
	}
	var parser profileGitConfigParser
	for line := range strings.SplitSeq(text, "\n") {
		if err := parser.line(line); err != nil {
			return false, err
		}
	}
	return parser.requiresModernGit, nil
}

type profileGitConfigParser struct {
	section           string
	requiresModernGit bool
}

func (parser *profileGitConfigParser) line(line string) error {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
		return nil
	}
	if strings.HasPrefix(line, "[") {
		section, err := profileGitSection(line)
		parser.section = section
		return err
	}
	rawKey, value, assigned := strings.Cut(line, "=")
	key, _, _ := strings.Cut(rawKey, "#")
	key, _, _ = strings.Cut(key, ";")
	key = strings.ToLower(strings.TrimSpace(key))
	if parser.section == profileGitCoreSection && key == profileGitFSMonitorKey {
		if !assigned || strings.ContainsAny(rawKey, "#;") || strings.TrimSpace(value) != "false" ||
			parser.requiresModernGit {
			return unmodeledGitConfig()
		}
		parser.requiresModernGit = true
		return nil
	}
	if unmodeledGitKey(parser.section, key) {
		return unmodeledGitConfig()
	}
	return nil
}

func profileGitSection(line string) (string, error) {
	end := strings.IndexByte(line, ']')
	if end < 0 {
		return "", unmodeledGitConfig()
	}
	trailing := strings.TrimSpace(line[end+1:])
	if trailing != "" && !strings.HasPrefix(trailing, "#") && !strings.HasPrefix(trailing, ";") {
		return "", unmodeledGitConfig()
	}
	section := strings.ToLower(strings.TrimSpace(line[1:end]))
	if unmodeledGitSection(section) {
		return "", unmodeledGitConfig()
	}
	return section, nil
}

func unmodeledGitSection(section string) bool {
	for _, prefix := range []string{"include", "filter", "diff", "merge", "credential", profileGitURLSection} {
		if strings.HasPrefix(section, prefix) {
			return true
		}
	}
	return false
}

func unmodeledGitKey(section, key string) bool {
	if section == "extensions" && key == "worktreeconfig" {
		return true
	}
	if section == profileGitCoreSection {
		switch key {
		case "hookspath", profileGitFSMonitorKey, "sshcommand", "gitproxy", "worktree":
			return true
		}
	}
	switch key {
	case "uploadpack", "receivepack", "vcs", "proxy":
		return true
	default:
		return false
	}
}

func unmodeledGitConfig() error {
	return extension.Status(v1.Code_POLICY_DENIED, "Homebrew Git configuration loads unmodeled code or configuration")
}
