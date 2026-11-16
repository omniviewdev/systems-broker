package homebrewexec

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	profileGitCandidateCount           = 2
	profileGitBrewedCandidate          = 0
	profileGitSystemCandidate          = 1
	profileGitAuxiliaryCount           = 3
	profileGitMinimum                  = "2.30.0"
	profileGitMinimumNumber            = 23000000
	profileGitBooleanMajor             = 2
	profileGitBooleanMinor             = 36
	profileGitVersionMinimumComponents = 2
	profileGitVersionRadix             = 10
	profileGitVersionNumberBits        = 64
	profileGitVersionComponents        = 3
	profileGitVersionComponentBits     = 16
	profileGitVersionComponentMax      = 9999
	profileGitVersionTextBytes         = 128
	profileGitCacheFields              = 4
	profileGitCacheBytes               = 64 << 10
	profileGitExecutableBytes          = 64 << 20
	profileGitProbeOutputBytes         = 4096
	profileGitXcodeSelect              = "/usr/bin/xcode-select"
	profileGitStat                     = "/usr/bin/stat"
	profileGitStatFormat               = "%d:%i:%Fm:%Fc"
	profileGitVersionPrefix            = "git version "
	profileGitApplePrefix              = "(Apple Git-"
)

type profileGitVersion struct {
	text   string
	number uint64
	major  uint64
	minor  uint64
}

type profileGitProgram struct {
	path            string
	resolved        string
	codeDigest      string
	stampDigest     string
	trustPolicy     GitTrustPolicy
	authorityDigest string
	object          FileIdentity
	version         profileGitVersion
}

type profileGitCache struct {
	key          string
	path         string
	version      profileGitVersion
	systemUsable bool
}

type profileGitSelection struct {
	candidates   [profileGitCandidateCount]*profileGitProgram
	auxiliary    [profileGitAuxiliaryCount]*profileGitProgram
	trustPolicy  GitTrustPolicy
	key          string
	selected     int
	systemUsable bool
}

// NormalizeGitTrustPolicy supplies the strict default without inferring trust from the host.
// Unknown policy names are rejected before any native helper can execute.
func NormalizeGitTrustPolicy(policy GitTrustPolicy) (GitTrustPolicy, error) {
	switch policy {
	case "", GitTrustStrict:
		return GitTrustStrict, nil
	case GitTrustDarwinAdmin:
		return GitTrustDarwinAdmin, nil
	default:
		return "", extension.Status(v1.Code_INVALID_ARGUMENT, "unknown Homebrew Git trust policy")
	}
}

// Git documents the pre-2.36 hook-path interpretation of Boolean fsmonitor values:
// https://git-scm.com/docs/git-config#Documentation/git-config.txt-corefsmonitor.
// The native helper's version protocol, executable bytes and selection are bound together.
func parseProfileGitVersion(data []byte) (profileGitVersion, error) {
	if len(data) > profileGitVersionTextBytes || !bytes.HasSuffix(data, []byte{'\n'}) {
		return profileGitVersion{}, unsupportedProfileGit("Git version output is not recognized")
	}
	line := strings.TrimSuffix(string(data), "\n")
	if strings.ContainsAny(line, "\x00\r\n") {
		return profileGitVersion{}, unsupportedProfileGit("Git version output is not recognized")
	}
	rest, ok := strings.CutPrefix(line, profileGitVersionPrefix)
	if !ok {
		return profileGitVersion{}, unsupportedProfileGit("Git version output is not recognized")
	}
	version, suffix, decorated := strings.Cut(rest, " ")
	if decorated && !profileGitAppleBuild(suffix) {
		return profileGitVersion{}, unsupportedProfileGit("Git version decoration is not recognized")
	}
	return parseProfileGitVersionNumber(version)
}

func profileGitAppleBuild(value string) bool {
	build, ok := strings.CutPrefix(value, profileGitApplePrefix)
	if !ok || !strings.HasSuffix(build, ")") {
		return false
	}
	build = strings.TrimSuffix(build, ")")
	if build == "" || strings.HasPrefix(build, ".") || strings.HasSuffix(build, ".") {
		return false
	}
	for _, character := range build {
		if character != '.' && (character < '0' || character > '9') {
			return false
		}
	}
	return !strings.Contains(build, "..")
}

func parseProfileGitVersionNumber(text string) (profileGitVersion, error) {
	if len(text) > profileGitVersionTextBytes {
		return profileGitVersion{}, unsupportedProfileGit("Git version text exceeds its limit")
	}
	parts := strings.SplitN(text, ".", profileGitVersionComponents+1)
	if len(parts) < profileGitVersionMinimumComponents || len(parts) > profileGitVersionComponents {
		return profileGitVersion{}, unsupportedProfileGit("Git version components are not recognized")
	}
	var values [profileGitVersionComponents]uint64
	for index, part := range parts {
		if !profileGitDecimal(part) || len(part) > 1 && part[0] == '0' {
			return profileGitVersion{}, unsupportedProfileGit("Git version components are not canonical")
		}
		value, err := strconv.ParseUint(part, profileGitVersionRadix, profileGitVersionComponentBits)
		if err != nil || value > profileGitVersionComponentMax {
			return profileGitVersion{}, unsupportedProfileGit("Git version components exceed their limits")
		}
		values[index] = value
	}
	// Match pinned utils.sh numeric(), including its minimum-width decimal fields.
	numeric := fmt.Sprintf("%d%02d%02d000", values[0], values[1], values[2])
	number, err := strconv.ParseUint(numeric, profileGitVersionRadix, profileGitVersionNumberBits)
	if err != nil {
		return profileGitVersion{}, unsupportedProfileGit("Git native version number exceeds its limits")
	}
	return profileGitVersion{text: text, number: number, major: values[0], minor: values[1]}, nil
}

func profileGitDecimal(text string) bool {
	if text == "" {
		return false
	}
	for _, character := range text {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}

func parseProfileGitCache(data []byte) (*profileGitCache, error) {
	if len(data) > profileGitCacheBytes || len(data) == 0 || data[len(data)-1] != 0 {
		return nil, unsupportedProfileGit("Git selection cache is incomplete or oversized")
	}
	fields := bytes.SplitN(data[:len(data)-1], []byte{0}, profileGitCacheFields+1)
	if len(fields) != profileGitCacheFields {
		return nil, unsupportedProfileGit("Git selection cache is ambiguous")
	}
	version, err := parseProfileGitVersionNumber(string(fields[2]))
	if err != nil {
		return nil, err
	}
	usable := string(fields[3])
	if usable != "0" && usable != "1" {
		return nil, unsupportedProfileGit("Git selection cache has unknown system suitability")
	}
	return &profileGitCache{
		key: string(fields[0]), path: string(fields[1]), version: version, systemUsable: usable == "1",
	}, nil
}

func (selection *profileGitSelection) cached(cache *profileGitCache) (bool, error) {
	if cache == nil || cache.key != selection.key {
		return false, nil
	}
	if cache.version.number < profileGitMinimumNumber {
		return false, unsupportedProfileGit("matching Git cache reports an unsupported version")
	}
	for index := range selection.candidates {
		candidate := selection.candidates[index]
		if candidate != nil && candidate.path == cache.path {
			selection.selected = index
			selection.systemUsable = cache.systemUsable
			return true, nil
		}
	}
	return false, unsupportedProfileGit("matching Git cache selects an unmodeled executable")
}

func (selection *profileGitSelection) fresh() error {
	selection.selected = -1
	selection.systemUsable = false
	var best uint64
	for index := range selection.candidates {
		candidate := selection.candidates[index]
		if candidate == nil || candidate.version.number < profileGitMinimumNumber {
			continue
		}
		if index == profileGitSystemCandidate {
			selection.systemUsable = true
		}
		if candidate.version.number > best {
			selection.selected, best = index, candidate.version.number
		}
	}
	if selection.selected < 0 {
		return unsupportedProfileGit("no native Git meets the reviewed bootstrap minimum")
	}
	return nil
}

func (selection *profileGitSelection) evidence(cache *profileGitCache) (GitIdentity, error) {
	if selection.selected < 0 || selection.selected >= len(selection.candidates) {
		return GitIdentity{}, unsupportedProfileGit("Git selection is absent")
	}
	selected := selection.candidates[selection.selected]
	if selected == nil || !selected.object.Known {
		return GitIdentity{}, unsupportedProfileGit("selected Git identity is unknown")
	}
	if cache != nil && cache.key == selection.key && selected.version.text != cache.version.text {
		return GitIdentity{}, unsupportedProfileGit("cached and actual selected Git versions disagree")
	}
	if selected.version.major != profileGitBooleanMajor || selected.version.minor < profileGitBooleanMinor {
		return GitIdentity{}, unsupportedProfileGit(
			"selected Git requires verified Boolean fsmonitor semantics from Git 2.36+",
		)
	}
	return GitIdentity{
		Known:              true,
		Executable:         selected.path,
		ResolvedExecutable: selected.resolved,
		Version:            selected.version.text,
		CodeDigest:         selected.codeDigest,
		Object:             selected.object,
		SelectionDigest:    selection.digest(),
		TrustPolicy:        selection.trustPolicy,
		AuthorityDigest:    selected.authorityDigest,
	}, nil
}

func (selection *profileGitSelection) digest() string {
	digest := newProfileDigest()
	digest.text("homebrew-selected-git-v1")
	digest.text(string(selection.trustPolicy))
	digest.text(selection.key)
	for index := range selection.auxiliary {
		profileGitProgramDigest(&digest, selection.auxiliary[index])
	}
	for index := range selection.candidates {
		profileGitProgramDigest(&digest, selection.candidates[index])
	}
	selected := selection.candidates[selection.selected]
	digest.text(selected.path)
	digest.text(selected.version.text)
	if selection.systemUsable {
		digest.number(1)
	} else {
		digest.number(0)
	}
	return digest.sum()
}

func profileGitProgramDigest(digest *profileDigest, program *profileGitProgram) {
	if program == nil {
		digest.number(0)
		return
	}
	digest.number(1)
	digest.text(program.path)
	digest.text(program.resolved)
	digest.text(program.codeDigest)
	digest.text(program.stampDigest)
	digest.text(string(program.trustPolicy))
	digest.text(program.authorityDigest)
	digest.object(program.object)
}

func unsupportedProfileGit(reason string) error {
	return extension.Status(v1.Code_UNSUPPORTED, "Homebrew selected Git capability is unsupported: %s", reason)
}
