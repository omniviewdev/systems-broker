package homebrewexec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

// These tests supply protocol records, not fake executables. Native acceptance uses real selected Git.
func profileGitTestVersion(t *testing.T, version string) profileGitVersion {
	t.Helper()
	parsed, err := parseProfileGitVersion([]byte(profileGitVersionPrefix + version + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func profileGitTestProgram(t *testing.T, path, version string) *profileGitProgram {
	t.Helper()
	digest := sha256.Sum256([]byte(path))
	encoded := hex.EncodeToString(digest[:])
	return &profileGitProgram{
		path: path, resolved: path, codeDigest: encoded, stampDigest: "stable-metadata",
		trustPolicy: GitTrustStrict, authorityDigest: encoded,
		object: FileIdentity{Known: true}, version: profileGitTestVersion(t, version),
	}
}

func profileGitTestSelection(t *testing.T, brewed, system string) *profileGitSelection {
	t.Helper()
	selection := &profileGitSelection{key: "current-native-metadata-key", selected: -1, trustPolicy: GitTrustStrict}
	if brewed != "" {
		selection.candidates[profileGitBrewedCandidate] = profileGitTestProgram(
			t,
			"/owned/prefix/opt/git/bin/git",
			brewed,
		)
	}
	if system != "" {
		selection.candidates[profileGitSystemCandidate] = profileGitTestProgram(
			t,
			"/active/developer/usr/bin/git",
			system,
		)
	}
	return selection
}

func TestGeneratedFSMonitorFalseDefersUntilSelectedGitSupportsIt(t *testing.T) {
	t.Parallel()
	required, err := validateProfileGitConfig([]byte("[core]\n\tfsmonitor = false\n"))
	if err != nil || !required {
		t.Fatalf("generated false configuration was not preserved as a version-dependent requirement: %v", err)
	}
	current := profileGitTestSelection(t, "", "2.50.1 (Apple Git-155)")
	if err = current.fresh(); err != nil {
		t.Fatal(err)
	}
	evidence, err := current.evidence(nil)
	if err != nil || !evidence.Known || evidence.Version != "2.50.1" {
		t.Fatalf("current selected Git did not establish Boolean semantics: %v", err)
	}
	old := profileGitTestSelection(t, "", "2.35.1")
	if err = old.fresh(); err != nil {
		t.Fatal(err)
	}
	if _, err = old.evidence(nil); err == nil {
		t.Fatal("old Git's false hook path became inactive Boolean authority")
	}
}

func TestFSMonitorActivePathAndAmbiguousConfigurationStayDenied(t *testing.T) {
	t.Parallel()
	for name, config := range map[string]string{
		"active":             "[core]\nfsmonitor = true\n",
		"path":               "[core]\nfsmonitor = /usr/bin/false\n",
		"relative-path":      "[core]\nfsmonitor = ./false\n",
		"bare":               "[core]\nfsmonitor\n",
		"quoted":             "[core]\nfsmonitor = \"false\"\n",
		"duplicate":          "[core]\nfsmonitor = false\n[core]\nfsmonitor = false\n",
		"conflicting":        "[core]\nfsmonitor = false\nfsmonitor = true\n",
		"comment-assignment": "[core]\nfsmonitor # ignored = false\n",
		"continuation":       "[core]\nfsmonitor = fal\\\nse\n",
		"inline-comment":     "[core]\nfsmonitor = false # unmodeled\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := validateProfileGitConfig([]byte(config)); err == nil {
				t.Fatal("active or ambiguous fsmonitor configuration became an execution context")
			}
		})
	}
}

func TestMatchingGitCacheCannotBeReplacedBySaferFallback(t *testing.T) {
	t.Parallel()
	selection := profileGitTestSelection(t, "2.50.1", "2.35.1")
	cache := &profileGitCache{
		key: selection.key, path: selection.candidates[profileGitSystemCandidate].path,
		version: profileGitTestVersion(t, "2.35.1"), systemUsable: true,
	}
	used, err := selection.cached(cache)
	if err != nil || !used || selection.selected != profileGitSystemCandidate {
		t.Fatalf("native cached selection was not honored: %v", err)
	}
	if _, err = selection.evidence(cache); err == nil || selection.selected != profileGitSystemCandidate {
		t.Fatal("unsupported cached Git was replaced by the newer nonselected executable")
	}
	cache.version = profileGitTestVersion(t, "2.50.1")
	if _, err = selection.evidence(cache); err == nil {
		t.Fatal("forged cache version overrode the actual selected executable's version")
	}
}

func TestColdGitCacheToEquivalentWarmCachePreservesIdentity(t *testing.T) {
	t.Parallel()
	cold := profileGitTestSelection(t, "2.56.0", "2.50.1")
	if err := cold.fresh(); err != nil {
		t.Fatal(err)
	}
	before, err := cold.evidence(nil)
	if err != nil {
		t.Fatal(err)
	}
	encoded := strings.Join([]string{cold.key, before.Executable, before.Version, "1", ""}, "\x00")
	cache, err := parseProfileGitCache([]byte(encoded))
	if err != nil {
		t.Fatal(err)
	}
	warm := profileGitTestSelection(t, "2.56.0", "2.50.1")
	// A valid native cache only requires probing the selected executable. Other version fields are not authority.
	warm.candidates[profileGitSystemCandidate].version = profileGitVersion{}
	used, err := warm.cached(cache)
	if err != nil || !used {
		t.Fatalf("native warm cache was not selected: %v", err)
	}
	after, err := warm.evidence(cache)
	if err != nil || after != before {
		t.Fatalf("native cache creation falsely changed equivalent execution identity: %v", err)
	}
	cache.path = warm.candidates[profileGitSystemCandidate].path
	cache.version = profileGitTestVersion(t, "2.50.1")
	warm.candidates[profileGitSystemCandidate].version = cache.version
	if _, err = warm.cached(cache); err != nil {
		t.Fatal(err)
	}
	drift, err := warm.evidence(cache)
	if err != nil || drift == before || drift.SelectionDigest == before.SelectionDigest {
		t.Fatalf("actual selected-helper drift did not change execution identity: %v", err)
	}
}

func TestGitNativeVersionAndCacheProtocolsAreBounded(t *testing.T) {
	t.Parallel()
	for _, output := range []string{
		"git version 2.50.1", "git version 2.50.1\nextra\n", "git version +2.50.1\n",
		"git version 02.50.1\n", "git version 2.50.1.custom\n", "git version 2.50.1 (unknown vendor)\n",
		"git version 2.50.1 (Apple Git-)\n", "git version 2.50.1\x00\n",
	} {
		if _, err := parseProfileGitVersion([]byte(output)); err == nil {
			t.Fatal("unrecognized version output became native Git compatibility evidence")
		}
	}
	for _, cache := range []string{
		"", "key\x00/path\x002.50.1\x001", "key\x00/path\x002.50.1\x002\x00",
		"key\x00/path\x002.50.1\x001\x00extra\x00", strings.Repeat("x", profileGitCacheBytes+1),
	} {
		if _, err := parseProfileGitCache([]byte(cache)); err == nil {
			t.Fatal("incomplete or ambiguous native cache became selection authority")
		}
	}
}

func TestGitSelectionBindsConfiguredPolicyEvenWhenBrewedGitWins(t *testing.T) {
	t.Parallel()
	selection := profileGitTestSelection(t, "2.56.0", "2.50.1")
	if err := selection.fresh(); err != nil {
		t.Fatal(err)
	}
	strict, err := selection.evidence(nil)
	if err != nil {
		t.Fatal(err)
	}
	selection.trustPolicy = GitTrustDarwinAdmin
	optedIn, err := selection.evidence(nil)
	if err != nil {
		t.Fatal(err)
	}
	if strict.TrustPolicy != GitTrustStrict || optedIn.TrustPolicy != GitTrustDarwinAdmin ||
		strict == optedIn || strict.SelectionDigest == optedIn.SelectionDigest ||
		strict.Executable != optedIn.Executable || strict.CodeDigest != optedIn.CodeDigest ||
		selection.selected != profileGitBrewedCandidate ||
		selection.candidates[profileGitBrewedCandidate].trustPolicy != GitTrustStrict {
		t.Fatal("brewed Git selection erased configured platform-helper policy or weakened brewed Git")
	}
	encoded, err := json.Marshal(&optedIn)
	if err != nil || !strings.Contains(string(encoded), `"TrustPolicy":"darwin-admin-git-v1"`) ||
		!strings.Contains(string(encoded), `"AuthorityDigest":"`+optedIn.AuthorityDigest+`"`) {
		t.Fatalf("comparable Git authority evidence lost its JSON contract: %s, %v", encoded, err)
	}
}

func TestGitSelectionBindsEveryProgramAuthorityAndProofPolicy(t *testing.T) {
	t.Parallel()
	selection := profileGitTestSelection(t, "2.56.0", "2.50.1")
	for index, path := range []string{profileGitXcodeSelect, profileGitStat, "/owned/repository/Library/Homebrew/utils/tool.sh"} {
		selection.auxiliary[index] = profileGitTestProgram(t, path, "2.50.1")
	}
	if err := selection.fresh(); err != nil {
		t.Fatal(err)
	}
	before := selection.digest()
	programs := []*profileGitProgram{
		selection.candidates[0], selection.candidates[1],
		selection.auxiliary[0], selection.auxiliary[1], selection.auxiliary[2],
	}
	for index, program := range programs {
		authority := program.authorityDigest
		program.authorityDigest = strings.Repeat("f", profileDigestText)
		if selection.digest() == before {
			t.Fatalf("program %d authority change did not invalidate selection", index)
		}
		program.authorityDigest = authority
		program.trustPolicy = GitTrustDarwinAdmin
		if selection.digest() == before {
			t.Fatalf("program %d proof-policy change did not invalidate selection", index)
		}
		program.trustPolicy = GitTrustStrict
	}
}
