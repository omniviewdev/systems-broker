//go:build darwin

package homebrewexec

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProfileGitHeldProofRejectsAncestorACLDriftWithoutRejectingChildChurn(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	root := profileFixtureRoot(t)
	path := writeProfileFixture(t, root, "program", "read-only proof fixture; never executed\n")
	config := &Config{}
	proof, err := profileGitProgramProof(t.Context(), config, path, false)
	if err != nil {
		t.Fatal(err)
	}
	held, err := profileGitAcquireExpected(t.Context(), config, proof, false)
	if err != nil {
		t.Fatal(err)
	}
	defer held.close()
	writeProfileFixture(t, root, "unrelated", "child namespace churn\n")
	if err = held.unchanged(t.Context(), false); err != nil {
		t.Fatalf("unrelated ancestor child churn invalidated a held Git proof: %v", err)
	}
	native := profileACLFixtureNative(t)
	directory := profileACLFixtureOpen(t, root)
	native.set(t, directory, []profileACLFixtureEntry{{
		principal: native.principal(t, 20, profileACLGIDPrincipal),
		flags:     profileACLAllow, rights: profileACLReadAttributes,
	}})
	if err = held.unchanged(t.Context(), false); err == nil {
		t.Fatal("held Git proof accepted an ACL-only ancestor authority change")
	}
	if next, acquireErr := profileGitAcquireExpected(t.Context(), config, proof, false); acquireErr == nil {
		next.close()
		t.Fatal("old Git proof silently enrolled changed ancestor ACL authority")
	}
}

func TestProfileGitPlatformProofCannotCarryAuthorityIntoStrictConfiguration(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native Git proof requires nonroot credentials")
	}
	root := profileFixtureRoot(t)
	path := writeProfileFixture(t, root, "program", "read-only proof fixture; never executed\n")
	config := &Config{GitTrustPolicy: GitTrustDarwinAdmin}
	proof, err := profileGitPlatformProgramProof(t.Context(), config, path, false)
	if err != nil {
		t.Fatal(err)
	}
	if proof.trustPolicy != GitTrustDarwinAdmin || !validProfileDigest(proof.authorityDigest) {
		t.Fatal("platform proof did not bind explicit authority")
	}
	if filepath.Dir(proof.resolved) != root {
		t.Fatal("platform proof changed the selected native namespace")
	}
	config.GitTrustPolicy = GitTrustStrict
	if held, acquireErr := profileGitAcquireExpected(t.Context(), config, proof, false); acquireErr == nil {
		held.close()
		t.Fatal("strict configuration reused administrator-trusted proof")
	}
}
