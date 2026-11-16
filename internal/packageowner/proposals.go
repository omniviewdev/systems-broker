package packageowner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type pendingProposal struct {
	proposal  *v1.PackageUpgradeProposal
	selection homebrewexec.Selection
	config    homebrewexec.Config
	expires   time.Time
}

func (s *service) proposeUpgrade(
	ctx context.Context,
	request *v1.PackageUpgradeProposeRequest,
	budget int,
) (*v1.PackageUpgradeProposal, error) {
	ref := request.GetSelection()
	provider, err := s.upgradeProvider(ref)
	if err != nil {
		return nil, err
	}
	snapshot, selection, err := s.proposalObservation(ref, provider)
	if err != nil {
		return nil, err
	}
	work, release, err := s.queryAdmission(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	// Revalidate disk identity only. Proposing never runs another native query.
	identity, err := provider.engine.Revalidate(work)
	if err != nil {
		return nil, err
	}
	if identity != selection.Identity {
		return nil, extension.Status(
			v1.Code_STALE_IDENTITY,
			"native execution identity changed after the update observation",
		)
	}
	pending, err := s.buildUpgradeProposal(ref, provider, &selection, &identity, budget)
	if err != nil {
		return nil, err
	}
	if err = s.retainUpgradeProposal(snapshot, pending); err != nil {
		return nil, err
	}
	return proto.CloneOf(pending.proposal), nil
}

func (s *service) upgradeProvider(ref *v1.PackageUpdateRef) (*nativeProvider, error) {
	provider := s.providers[ref.GetProviderInstanceId()]
	if provider == nil {
		return nil, extension.Status(v1.Code_NOT_FOUND, "exact enrolled Homebrew provider was not found")
	}
	if provider.unavailable != nil {
		return nil, provider.unavailable
	}
	if !provider.identity.ControlsReviewed {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"native upgrade proposals require a supported reviewed entry-control profile; unknown profiles are inspection only",
		)
	}
	if !provider.config.AllowQueries || !provider.config.AllowFormulaUpgrades {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED, "native Homebrew formula upgrades and queries require explicit independent grants",
		)
	}
	if ref.GetNativeKind() != v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"initial native upgrades support canonical formulae only; casks remain information only",
		)
	}
	return provider, nil
}

func (s *service) proposalObservation(
	ref *v1.PackageUpdateRef,
	provider *nativeProvider,
) (*updateObservation, homebrewexec.Selection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpired(time.Now())
	if len(s.proposals) >= ownerMaxProposals {
		return nil, homebrewexec.Selection{}, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED, "sixteen pending upgrade proposals already exist; no work was queued",
		)
	}
	snapshot := s.snapshots[ref.GetSnapshotId()]
	if snapshot == nil || snapshot.native.Identity != provider.identity || snapshot.lastError != "" {
		return nil, homebrewexec.Selection{}, extension.Status(
			v1.Code_STALE_IDENTITY,
			"exact native update observation is missing, stale, or belongs to another enrolled identity",
		)
	}
	selection, err := proposedFormula(snapshot, ref)
	return snapshot, selection, err
}

func proposedFormula(snapshot *updateObservation, ref *v1.PackageUpdateRef) (homebrewexec.Selection, error) {
	for index := range snapshot.native.Entries {
		entry := &snapshot.native.Entries[index]
		if entry.Kind != ownerNativeFormulaKind || entry.FullName != ref.GetCanonicalName() {
			continue
		}
		if !nativeFormulaEligible(entry) {
			return homebrewexec.Selection{}, extension.Status(
				v1.Code_UNSUPPORTED,
				"selected native formula is pinned, HEAD, renamed, unsupported, or not an eligible outdated candidate",
			)
		}
		return selectionFromEntry(&snapshot.native.Identity, entry), nil
	}
	return homebrewexec.Selection{}, extension.Status(
		v1.Code_NOT_FOUND, "exact canonical formula was not present in this owner-collected native snapshot",
	)
}

func (s *service) buildUpgradeProposal(
	ref *v1.PackageUpdateRef,
	provider *nativeProvider,
	selection *homebrewexec.Selection,
	identity *homebrewexec.Identity,
	budget int,
) (*pendingProposal, error) {
	id, err := ownerOpaqueID()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	expires := now.Add(ownerProposalLifetime)
	proposal := &v1.PackageUpgradeProposal{
		ProposalId:                id,
		Identity:                  ownerExecutionIdentity(s.identity(), identity, &provider.config),
		Selection:                 proto.CloneOf(ref),
		ObservedInstalledVersions: slices.Clone(selection.InstalledVersions),
		ObservedCurrentVersion:    selection.CurrentVersion,
		DefinitionDigest:          selection.DefinitionDigest,
		CreatedUnixNano:           now.UnixNano(), ExpiresUnixNano: expires.UnixNano(),
		EffectEnvelope:              nativeEffectEnvelope(&identity.Git),
		AttemptTokenExpiresUnixNano: expires.UnixNano(), AuthenticatedActor: s.actor,
	}
	proposal.IntentDigest, err = proposalIntentDigest(proposal)
	if err != nil {
		return nil, err
	}
	proposal.RequiredConfirmationPhrase = "UPGRADE " + selection.FullName + " " + proposal.GetIntentDigest()
	proposal.AttemptToken, err = s.store.issueAttempt(proposal.GetIntentDigest(), s.actor, identity.ProviderID, expires)
	if err != nil {
		return nil, err
	}
	size := proto.Size(proposal)
	retained := size + ownerProposalOverheadBytes + len(selection.InstalledVersions)*ownerSliceStringHeaderBytes
	if retained > ownerMaxProposalBytes || size+ownerResultWrapperBytes > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED, "complete upgrade proposal exceeds its bounded retained or response capacity",
		)
	}
	return &pendingProposal{proposal: proposal, selection: *selection, config: provider.config, expires: expires}, nil
}

func (s *service) retainUpgradeProposal(snapshot *updateObservation, pending *pendingProposal) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneExpired(now)
	ref := pending.proposal.GetSelection()
	if s.closed || s.snapshots[ref.GetSnapshotId()] != snapshot || !now.Before(snapshot.expires) {
		return extension.Status(
			v1.Code_STALE_IDENTITY, "native snapshot or listener continuity changed during proposal creation",
		)
	}
	if len(s.proposals) >= ownerMaxProposals {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED, "sixteen pending upgrade proposals already exist; no work was queued",
		)
	}
	s.proposals[pending.proposal.GetProposalId()] = pending
	return nil
}

// proposalIntentDigest binds the complete canonical typed intent and all effect
// disclosures. Only fields derived from that digest or its authenticated token are omitted.
func proposalIntentDigest(proposal *v1.PackageUpgradeProposal) (string, error) {
	if proposal == nil {
		return "", extension.Status(v1.Code_INVALID_ARGUMENT, "canonical upgrade intent is required")
	}
	canonical := proto.CloneOf(proposal)
	canonical.IntentDigest, canonical.RequiredConfirmationPhrase, canonical.AttemptToken = "", "", ""
	encoded, err := (proto.MarshalOptions{Deterministic: true}).Marshal(canonical)
	if err != nil {
		return "", ownerError(err, "encode canonical upgrade intent")
	}
	digest := sha256.New()
	_, _ = digest.Write([]byte("systems-packageowner-upgrade-intent-v1\x00"))
	_, _ = digest.Write(encoded)
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func nativeEffectEnvelope(git *homebrewexec.GitIdentity) *v1.PackageEffectEnvelope {
	const controlQualification = "The enrolled entry controls were reviewed for this supported profile."
	administratorDisclosure := ""
	if git.TrustPolicy == homebrewexec.GitTrustDarwinAdmin {
		administratorDisclosure = " This explicit opt-in also trusts built-in macOS administrators (GID 80) for eligible root-owned Git and fixed probe-helper ancestor directories only, never writable final executables or owned provider code. Administrators can influence executed code without becoming root. Do not opt in if macOS administrators are adversarial."
	}
	return &v1.PackageEffectEnvelope{
		Quality: v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		Code: &v1.PackageEffectBoundary{
			Control: v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_OWNER_ENFORCED,
			Disclosure: "Owner revalidates enrolled Homebrew code, configuration, prefix, exact canonical formula and definition/trust evidence. This authorizes the native current-policy effect envelope, NOT a frozen solver, dependency, or version changeset. Trusted native code runs with the same account's authority, not in a sandbox." +
				" Git trust policy: " + string(
				git.TrustPolicy,
			) +
				". Selected Git authority digest: " + git.AuthorityDigest +
				". Selection digest binding every candidate and helper's authority: " + git.SelectionDigest +
				". Native Git enrollment trusts root and the current UID; those principals can influence executed native code." +
				administratorDisclosure +
				" This policy grants no privilege and is neither a sandbox nor an atomic barrier against trusted writers.",
		},
		Network: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_PROVIDER_CONTROL,
			Disclosure: "NO_AUTO_UPDATE and NO_ANALYTICS are upstream controls, not network containment. Missing API data or Portable Ruby, bottles, source builds, dependencies and scripts can download or contact services. No installed-name confidentiality or network allowlist is claimed. " + controlQualification,
		},
		Cache: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED,
			Disclosure: "Native downloads, builds, logs and caches can change and consume disk in the explicitly configured user context. Trusted native code and scripts are not filesystem-contained. No rollback or exact storage bound is promised.",
		},
		Dependencies: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED,
			Disclosure: "Native current policy may resolve, install, upgrade, rebuild or repair dependencies and linked packages, including source builds. Dependency versions and solver effects are NOT frozen by this proposal. No force, overwrite, dependency bypass, arbitrary options or provider self-update is requested.",
		},
		Scripts: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED,
			Disclosure: "Formula and dependency build/install/post-install code can run arbitrary same-account effects and may start independent descendants. Command completion and fresh target verification do not prove application health or universal cessation of script effects.",
		},
		Cleanup: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_PROVIDER_CONTROL,
			Disclosure: "NO_INSTALL_CLEANUP requests upstream cleanup suppression. Owner never requests a cleanup operation, but native repair, linking, replacement and scripts can remove or change files. This is not a sandbox or exact changeset. " + controlQualification,
		},
		Elevation: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_OWNER_ENFORCED,
			Disclosure: "Owner rejects root, never invokes elevation, uses NO_SUDO, null stdin and no controlling TTY. Native scripts are trusted code and may independently attempt privilege or interaction; these controls do not contain that code or prove such requests impossible.",
		},
		ExternalRaces: &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED,
			Disclosure: "A durable prefix barrier prevents concurrent writes by this enrolled owner store. It does not fence external administrators, Homebrew invocations or independent scripts. Native observations are non-atomic. Revalidation narrows races but does not freeze external code or effects.",
		},
	}
}
