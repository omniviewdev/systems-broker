package packageowner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func ownerContextDigest(identity *homebrewexec.Identity, config *homebrewexec.Config) string {
	// Preserve the original canonical field names and order across this pointer cutover.
	encoded, _ := json.Marshal(struct {
		Identity *homebrewexec.Identity `json:"Identity"`
		Config   *homebrewexec.Config   `json:"Config"`
	}{Identity: identity, Config: config})
	digest := sha256.New()
	_, _ = digest.Write([]byte("systems-packageowner-context-v1\x00"))
	_, _ = digest.Write(encoded)
	return hex.EncodeToString(digest.Sum(nil))
}

func ownerExecutionIdentity(
	owner *v1.PackageOwnerIdentity,
	identity *homebrewexec.Identity,
	config *homebrewexec.Config,
) *v1.PackageExecutionIdentity {
	result := &v1.PackageExecutionIdentity{
		Owner: proto.CloneOf(owner), ProviderInstanceId: identity.ProviderID,
		EngineKind: "homebrew", ExecutionProfileId: identity.Profile,
		CodeDigest: identity.CodeDigest, ConfigDigest: identity.ConfigDigest,
		ContextDigest: ownerContextDigest(identity, config),
	}
	// Receipt/tap metadata never establishes the current engine release. The native
	// profile leaves Release empty until it can establish a structured release source.
	if identity.Release != "" {
		result.EngineVersion = new(identity.Release)
		result.EngineVersionEvidence = v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_REVIEWED_PROFILE
	}
	return result
}

func nativeWireKind(kind string) v1.PackageNativeKind {
	switch kind {
	case ownerNativeFormulaKind:
		return v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA
	case ownerNativeCaskKind:
		return v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
	default:
		return v1.PackageNativeKind_PACKAGE_NATIVE_KIND_UNSPECIFIED
	}
}

func nativeFormulaEligible(entry *homebrewexec.Entry) bool {
	return entry.Kind == ownerNativeFormulaKind && entry.Outdated && entry.UpgradeEligible &&
		entry.PinnedKnown && !entry.Pinned && entry.HeadKnown && !entry.Head &&
		entry.IneligibleReason == "" && entry.CurrentVersion != "" && validOwnerDigest(entry.DefinitionDigest) &&
		len(entry.InstalledVersions) != 0 && entry.Name != "" && entry.FullName != ""
}

func updateEntry(providerID, snapshotID string, entry *homebrewexec.Entry) *v1.PackageUpdateEntry {
	result := &v1.PackageUpdateEntry{
		Ref: &v1.PackageUpdateRef{ProviderInstanceId: providerID, SnapshotId: snapshotID,
			NativeKind: nativeWireKind(entry.Kind), CanonicalName: entry.FullName},
		FullName: entry.FullName, InstalledVersions: slices.Clone(entry.InstalledVersions),
		CurrentVersion: entry.CurrentVersion, DefinitionDigest: entry.DefinitionDigest,
		Eligibility:       v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INELIGIBLE,
		UnsupportedReason: entry.IneligibleReason,
	}
	if entry.PinnedKnown {
		result.Pinned = new(entry.Pinned)
	}
	if entry.HeadKnown {
		result.Head = new(entry.Head)
	}
	switch {
	case entry.Kind == ownerNativeCaskKind:
		result.Eligibility = v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INFORMATION_ONLY
		result.UnsupportedReason = "Cask outdated evidence is information only; installer, privilege, auto_updates/latest and greedy policies are unsupported"
	case nativeFormulaEligible(entry):
		result.Eligibility = v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_FORMULA_CANDIDATE
		result.UnsupportedReason = ""
	case result.GetUnsupportedReason() == "":
		result.UnsupportedReason = "Native evidence did not establish an eligible unpinned non-HEAD canonical formula"
	}
	return result
}

func selectionFromEntry(identity *homebrewexec.Identity, entry *homebrewexec.Entry) homebrewexec.Selection {
	return homebrewexec.Selection{Identity: *identity, Name: entry.Name, FullName: entry.FullName,
		Kind: entry.Kind, CurrentVersion: entry.CurrentVersion, DefinitionDigest: entry.DefinitionDigest,
		InstalledVersions: slices.Clone(entry.InstalledVersions)}
}
