package packageowner

import (
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func controllerRequireCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != code {
		t.Fatalf("error = %v, want code %v", err, code)
	}
}

func controllerEntry() homebrewexec.Entry {
	return homebrewexec.Entry{Name: "alpha", FullName: "owner/tap/alpha", Kind: "formula",
		CurrentVersion: "2026.11_2-rc1", DefinitionDigest: strings.Repeat("d", 64),
		InstalledVersions: []string{"vendor-2025.9_7", "1.0+native"},
		PinnedKnown:       true, HeadKnown: true, Outdated: true, UpgradeEligible: true}
}

func controllerProposal() *v1.PackageUpgradeProposal {
	return &v1.PackageUpgradeProposal{
		ProposalId:   "proposal",
		IntentDigest: "derived",
		Identity: &v1.PackageExecutionIdentity{
			Owner: &v1.PackageOwnerIdentity{OwnerId: "owner", StoreEpoch: "epoch", PolicyRevision: "policy",
				Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID},
			ProviderInstanceId: "provider",
			EngineKind:         "homebrew",
			ExecutionProfileId: "reviewed-profile",
			CodeDigest: strings.Repeat(
				"a",
				64,
			),
			ConfigDigest:  strings.Repeat("b", 64),
			ContextDigest: strings.Repeat("c", 64),
		},
		Selection: &v1.PackageUpdateRef{ProviderInstanceId: "provider", SnapshotId: "snapshot",
			NativeKind: v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA, CanonicalName: "owner/tap/alpha"},
		ObservedInstalledVersions:   []string{"raw-native-1"},
		ObservedCurrentVersion:      "raw-native-2",
		DefinitionDigest:            strings.Repeat("d", 64),
		CreatedUnixNano:             100,
		ExpiresUnixNano:             200,
		AttemptTokenExpiresUnixNano: 200,
		AuthenticatedActor:          "native-uid:501",
		EffectEnvelope: nativeEffectEnvelope(
			&homebrewexec.GitIdentity{TrustPolicy: homebrewexec.GitTrustStrict},
		),
		RequiredConfirmationPhrase: "derived phrase",
		AttemptToken:               "derived token",
	}
}

func TestControllerRejectsMalformedManagementRequests(t *testing.T) {
	t.Parallel()
	valid := func() *v1.PackageManagementRequest {
		return &v1.PackageManagementRequest{
			ContractVersion: 1,
			Action:          &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
		}
	}
	if err := validateOwnerRequest(valid()); err != nil {
		t.Fatal(err)
	}
	unknown := valid()
	unknown.GetDiscover().ProtoReflect().SetUnknown([]byte{0xf8, 0x07, 0x01})
	tests := []struct {
		name    string
		request *v1.PackageManagementRequest
	}{
		{"nil", nil},
		{
			"version",
			&v1.PackageManagementRequest{
				Action: &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
			},
		},
		{"missing action", &v1.PackageManagementRequest{ContractVersion: 1}},
		{
			"typed nil action",
			&v1.PackageManagementRequest{ContractVersion: 1, Action: (*v1.PackageManagementRequest_Discover)(nil)},
		},
		{
			"nil action payload",
			&v1.PackageManagementRequest{ContractVersion: 1, Action: &v1.PackageManagementRequest_Discover{}},
		},
		{
			"missing lookup",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_GetJob{GetJob: &v1.PackageJobGetRequest{}},
			},
		},
		{
			"typed nil lookup",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_GetJob{
					GetJob: &v1.PackageJobGetRequest{Lookup: (*v1.PackageJobGetRequest_Key)(nil)},
				},
			},
		},
		{
			"unknown kind",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_ProposeUpgrade{
					ProposeUpgrade: &v1.PackageUpgradeProposeRequest{Selection: &v1.PackageUpdateRef{
						ProviderInstanceId: "provider",
						SnapshotId:         "snapshot",
						CanonicalName:      "alpha",
						NativeKind:         99,
					}},
				},
			},
		},
		{
			"query over limit",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_PageUpdates{PageUpdates: &v1.PackageUpdatesPageRequest{
					ProviderInstanceId: "provider", SnapshotId: "snapshot", Query: strings.Repeat("x", 257)}},
			},
		},
		{
			"too many terms",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_PageUpdates{PageUpdates: &v1.PackageUpdatesPageRequest{
					ProviderInstanceId: "provider", SnapshotId: "snapshot", Query: "a b c d e f g h i"}},
			},
		},
		{
			"control character",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_RefreshUpdates{
					RefreshUpdates: &v1.PackageUpdatesRefreshRequest{ProviderInstanceId: "provider\n"},
				},
			},
		},
		{
			"page over limit",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_PageUpdates{PageUpdates: &v1.PackageUpdatesPageRequest{
					ProviderInstanceId: "provider", SnapshotId: "snapshot", PageSize: 129}},
			},
		},
		{
			"noncanonical digest",
			&v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: &v1.PackageUpgradeSubmitRequest{
					ProposalId:     "proposal",
					IntentDigest:   strings.Repeat("A", 64),
					AttemptToken:   "token",
					ApprovalPhrase: "phrase",
				}},
			},
		},
		{"nested unknown field", unknown},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			controllerRequireCode(t, validateOwnerRequest(test.request), v1.Code_INVALID_ARGUMENT)
		})
	}
}

func TestControllerFormulaEligibilityUsesOnlyNativeEvidence(t *testing.T) {
	t.Parallel()
	entry := controllerEntry()
	if !nativeFormulaEligible(&entry) {
		t.Fatal("exact native formula candidate was rejected")
	}
	tests := []struct {
		name   string
		mutate func(*homebrewexec.Entry)
	}{
		{"pinned", func(e *homebrewexec.Entry) { e.Pinned = true }},
		{"unknown pin", func(e *homebrewexec.Entry) { e.PinnedKnown = false }},
		{"HEAD", func(e *homebrewexec.Entry) { e.Head = true }},
		{"unknown HEAD", func(e *homebrewexec.Entry) { e.HeadKnown = false }},
		{"cask", func(e *homebrewexec.Entry) { e.Kind = "cask" }},
		{"not outdated", func(e *homebrewexec.Entry) { e.Outdated = false }},
		{"native denied", func(e *homebrewexec.Entry) { e.UpgradeEligible = false }},
		{"renamed", func(e *homebrewexec.Entry) { e.IneligibleReason = "native formula has old names" }},
		{"missing definition", func(e *homebrewexec.Entry) { e.DefinitionDigest = "" }},
		{"missing current", func(e *homebrewexec.Entry) { e.CurrentVersion = "" }},
		{"not installed", func(e *homebrewexec.Entry) { e.InstalledVersions = nil }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			changed := entry
			test.mutate(&changed)
			if nativeFormulaEligible(&changed) {
				t.Fatal("unsupported native candidate was admitted")
			}
		})
	}
	wire := updateEntry("provider", "snapshot", &entry)
	if wire.GetRef().GetCanonicalName() != entry.FullName || wire.GetCurrentVersion() != entry.CurrentVersion ||
		!proto.Equal(
			&v1.PackageTargetVerification{BeforeInstalledVersions: wire.GetInstalledVersions()},
			&v1.PackageTargetVerification{BeforeInstalledVersions: entry.InstalledVersions},
		) {
		t.Fatal("raw native identity/version evidence changed")
	}
	cask := entry
	cask.Kind = "cask"
	wire = updateEntry("provider", "snapshot", &cask)
	if wire.GetEligibility() != v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INFORMATION_ONLY ||
		wire.GetUnsupportedReason() == "" {
		t.Fatal("cask became write authority")
	}
}

func TestControllerCanonicalIntentBindsAllApprovalEvidence(t *testing.T) {
	t.Parallel()
	proposal := controllerProposal()
	digest, err := proposalIntentDigest(proposal)
	if err != nil || !validOwnerDigest(digest) {
		t.Fatalf("digest = %q, error = %v", digest, err)
	}
	derived := proto.CloneOf(proposal)
	derived.IntentDigest, derived.RequiredConfirmationPhrase, derived.AttemptToken = "other digest", "other phrase", "other token"
	if derivedDigest, derivedErr := proposalIntentDigest(derived); derivedErr != nil || derivedDigest != digest {
		t.Fatalf("derived fields changed canonical intent: %q, %v", derivedDigest, derivedErr)
	}
	tests := []struct {
		name   string
		mutate func(*v1.PackageUpgradeProposal)
	}{
		{"actor", func(p *v1.PackageUpgradeProposal) { p.AuthenticatedActor = "native-uid:502" }},
		{"owner epoch", func(p *v1.PackageUpgradeProposal) { p.GetIdentity().GetOwner().StoreEpoch = "other epoch" }},
		{"policy", func(p *v1.PackageUpgradeProposal) { p.GetIdentity().GetOwner().PolicyRevision = "other policy" }},
		{"code", func(p *v1.PackageUpgradeProposal) { p.GetIdentity().CodeDigest = strings.Repeat("e", 64) }},
		{
			"configuration",
			func(p *v1.PackageUpgradeProposal) { p.GetIdentity().ConfigDigest = strings.Repeat("e", 64) },
		},
		{"context", func(p *v1.PackageUpgradeProposal) { p.GetIdentity().ContextDigest = strings.Repeat("e", 64) }},
		{"selection", func(p *v1.PackageUpgradeProposal) { p.GetSelection().CanonicalName = "another/tap/alpha" }},
		{"snapshot", func(p *v1.PackageUpgradeProposal) { p.GetSelection().SnapshotId = "other snapshot" }},
		{"definition", func(p *v1.PackageUpgradeProposal) { p.DefinitionDigest = strings.Repeat("e", 64) }},
		{"installed", func(p *v1.PackageUpgradeProposal) { p.GetObservedInstalledVersions()[0] = "other raw version" }},
		{"current", func(p *v1.PackageUpgradeProposal) { p.ObservedCurrentVersion = "other raw version" }},
		{"expiry", func(p *v1.PackageUpgradeProposal) { p.ExpiresUnixNano++ }},
		{"token expiry", func(p *v1.PackageUpgradeProposal) { p.AttemptTokenExpiresUnixNano++ }},
		{
			"code disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetCode().Disclosure += " changed" },
		},
		{"network control", func(p *v1.PackageUpgradeProposal) {
			p.GetEffectEnvelope().GetNetwork().Control = v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED
		}},
		{
			"cache disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetCache().Disclosure += " changed" },
		},
		{
			"dependency disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetDependencies().Disclosure += " changed" },
		},
		{
			"script disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetScripts().Disclosure += " changed" },
		},
		{
			"cleanup disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetCleanup().Disclosure += " changed" },
		},
		{
			"elevation disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetElevation().Disclosure += " changed" },
		},
		{
			"race disclosure",
			func(p *v1.PackageUpgradeProposal) { p.GetEffectEnvelope().GetExternalRaces().Disclosure += " changed" },
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			changed := proto.CloneOf(proposal)
			test.mutate(changed)
			changedDigest, changedErr := proposalIntentDigest(changed)
			if changedErr != nil || changedDigest == digest {
				t.Fatalf("intent failed binding: %q, %v", changedDigest, changedErr)
			}
		})
	}
}

func TestControllerEffectEnvelopeDisclosesNativeCurrentPolicyLimits(t *testing.T) {
	t.Parallel()
	envelope := nativeEffectEnvelope(&homebrewexec.GitIdentity{TrustPolicy: homebrewexec.GitTrustStrict})
	if envelope.GetQuality() != v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY {
		t.Fatal("proposal claims another quality")
	}
	for _, boundary := range []*v1.PackageEffectBoundary{
		envelope.GetCode(), envelope.GetNetwork(), envelope.GetCache(), envelope.GetDependencies(),
		envelope.GetScripts(), envelope.GetCleanup(), envelope.GetElevation(), envelope.GetExternalRaces(),
	} {
		if boundary == nil || boundary.GetControl() == v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_UNSPECIFIED ||
			!ownerText(boundary.GetDisclosure(), 2048, false) {
			t.Fatal("missing or over-budget effect disclosure")
		}
	}
	if !strings.Contains(envelope.GetNetwork().GetDisclosure(), "supported profile") ||
		!strings.Contains(envelope.GetCleanup().GetDisclosure(), "not a sandbox") ||
		!strings.Contains(envelope.GetCode().GetDisclosure(), "NOT a frozen") ||
		!strings.Contains(envelope.GetElevation().GetDisclosure(), "may independently") {
		t.Fatal("weaker effect-envelope limitations were hidden")
	}
}

func controllerPageService() *service {
	first := controllerEntry()
	second := controllerEntry()
	second.Name, second.FullName = "alpha-extra", "owner/tap/alpha-extra"
	installed := controllerEntry()
	installed.Name, installed.FullName, installed.Outdated = "installed-only", "owner/tap/installed-only", false
	return &service{snapshots: map[string]*updateObservation{"snapshot": {
		native: &homebrewexec.Snapshot{
			Identity: homebrewexec.Identity{ProviderID: "provider"},
			Entries:  []homebrewexec.Entry{first, second, installed},
		},
		metadata:   &v1.PackageUpdateSnapshot{SnapshotId: "snapshot", Complete: true, EntryCount: new(uint32(2))},
		generation: 7,
		expires:    time.Now().Add(time.Minute),
		bytes:      1024,
	}}, snapshotBytes: 1024, proposals: make(map[string]*pendingProposal)}
}

func TestControllerNativePagesStayCacheOnlyAndBindCursors(t *testing.T) {
	t.Parallel()
	s := controllerPageService() // Deliberately no engine: any native query would fail this test.
	request := &v1.PackageUpdatesPageRequest{
		ProviderInstanceId: "provider",
		SnapshotId:         "snapshot",
		Query:              "ALPHA",
		PageSize:           1,
	}
	first, err := s.pageUpdates(request, ownerMaxPageBytes)
	if err != nil || len(first.GetEntries()) != 1 || first.GetNextCursor() == "" {
		t.Fatalf("first page = %v, %v", first, err)
	}
	request.Cursor = first.GetNextCursor()
	second, err := s.pageUpdates(request, ownerMaxPageBytes)
	if err != nil || len(second.GetEntries()) != 1 ||
		second.GetEntries()[0].GetRef().GetCanonicalName() == first.GetEntries()[0].GetRef().GetCanonicalName() ||
		second.GetNextCursor() != "" {
		t.Fatalf("second page = %v, %v", second, err)
	}
	request.Query = "different"
	_, err = s.pageUpdates(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_STALE_IDENTITY)
	request.Query, request.PageSize = "alpha", 2
	_, err = s.pageUpdates(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_STALE_IDENTITY)
	request.PageSize = 1
	s.snapshots["snapshot"].generation++
	_, err = s.pageUpdates(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_STALE_IDENTITY)
	request.Cursor, request.ProviderInstanceId = "", "another-provider"
	_, err = s.pageUpdates(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_RESOURCE_GONE)
}

func TestControllerSnapshotExpiryAndOutputBudgetFailClosed(t *testing.T) {
	t.Parallel()
	s := controllerPageService()
	request := &v1.PackageUpdatesPageRequest{ProviderInstanceId: "provider", SnapshotId: "snapshot"}
	_, err := s.pageUpdates(request, 128)
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	s.snapshots["snapshot"].expires = time.Now().Add(-time.Second)
	_, err = s.pageUpdates(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_RESOURCE_GONE)
	if len(s.snapshots) != 0 || s.snapshotBytes != 0 {
		t.Fatal("expired projection retained its cache charge")
	}
}

func TestControllerNativeProjectionRejectsAmbiguityAndExcess(t *testing.T) {
	t.Parallel()
	entry := controllerEntry()
	_, count, err := nativeObservationSize(&homebrewexec.Snapshot{Entries: []homebrewexec.Entry{entry}})
	if err != nil || count != 1 {
		t.Fatalf("native count = %d, %v", count, err)
	}
	_, _, err = nativeObservationSize(&homebrewexec.Snapshot{Entries: []homebrewexec.Entry{entry, entry}})
	controllerRequireCode(t, err, v1.Code_DATA_GAP)
	entries := make([]homebrewexec.Entry, 0, 32769)
	_, _, err = nativeObservationSize(&homebrewexec.Snapshot{Entries: entries})
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
}

func TestControllerContextBindsNativePolicyAndCredentialEvidence(t *testing.T) {
	t.Parallel()
	identity := homebrewexec.Identity{
		ProviderID:       "provider",
		Prefix:           "/owned/prefix",
		UID:              501,
		GID:              20,
		CredentialsKnown: true,
		CodeDigest:       strings.Repeat("a", 64),
	}
	config := homebrewexec.Config{
		Prefix:             identity.Prefix,
		Home:               "/owned/home",
		ExpectedCodeDigest: identity.CodeDigest,
		AllowQueries:       true,
	}
	base := ownerContextDigest(&identity, &config)
	changed := config
	changed.AllowFormulaUpgrades = true
	if ownerContextDigest(&identity, &changed) == base {
		t.Fatal("upgrade grant not bound")
	}
	changed = config
	changed.Home = "/other/home"
	if ownerContextDigest(&identity, &changed) == base {
		t.Fatal("native user context not bound")
	}
	identity.UID++
	if ownerContextDigest(&identity, &config) == base {
		t.Fatal("native credential identity not bound")
	}
}

func TestControllerPendingProposalCapacityRejectsBeforeNativeWork(t *testing.T) {
	t.Parallel()
	s := controllerPageService()
	identity := s.snapshots["snapshot"].native.Identity
	identity.ControlsReviewed = true
	s.snapshots["snapshot"].native.Identity = identity
	s.providers = map[string]*nativeProvider{"provider": {identity: identity,
		config: homebrewexec.Config{AllowQueries: true, AllowFormulaUpgrades: true}}}
	for index := range ownerMaxProposals {
		s.proposals[string(rune('a'+index))] = &pendingProposal{expires: time.Now().Add(time.Minute)}
	}
	_, err := s.proposeUpgrade(t.Context(), &v1.PackageUpgradeProposeRequest{Selection: &v1.PackageUpdateRef{
		ProviderInstanceId: "provider",
		SnapshotId:         "snapshot",
		NativeKind:         v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
		CanonicalName:      "owner/tap/alpha",
	}}, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if !strings.Contains(err.Error(), "sixteen pending") || len(s.proposals) != ownerMaxProposals {
		t.Fatal("proposal admission exceeded its bound or queued native preflight")
	}
}

func TestControllerQuarantineNeverProbesOrInventsApprovalEvidence(t *testing.T) {
	t.Parallel()
	proposal := controllerProposal()
	proposal.IntentDigest = strings.Repeat("a", 64)
	record := &jobRecord{StorageQuarantined: true, Proposal: proposal, Receipt: &v1.PackageJobReceipt{
		IntentDigest:             proposal.GetIntentDigest(),
		AttemptTokenDigest:       attemptDigest(proposal.GetAttemptToken()),
		AuthenticatedActor:       proposal.GetAuthenticatedActor(),
		Phase:                    v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE,
		StorageQuarantined:       true,
		ActiveBarrier:            true,
		ContinuingEffectsUnknown: true,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
		},
		Verification: &v1.PackageTargetVerification{
			Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE,
		},
		Output:          &v1.PackageJobOutput{},
		AmbiguityReason: "Private operation evidence is unavailable",
		RecoveryReason:  "Retained binding forbids native replay",
		Submission:      v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED,
	}}
	s := &service{actor: proposal.GetAuthenticatedActor()} // No store or worker endpoint may be touched.
	current, err := s.reconcileJob(record)
	if err != nil || current != record || !current.Receipt.GetStorageQuarantined() {
		t.Fatalf("quarantine attempted live reconciliation or hid its wire state: %v, %v", current, err)
	}
	request := &v1.PackageUpgradeSubmitRequest{
		ProposalId:     proposal.GetProposalId(),
		IntentDigest:   proposal.GetIntentDigest(),
		AttemptToken:   proposal.GetAttemptToken(),
		ApprovalPhrase: proposal.GetRequiredConfirmationPhrase(),
	}
	if err = s.matchAdmission(record, request); err != nil {
		t.Fatal(err)
	}
	request.ApprovalPhrase = "wrong exact phrase"
	controllerRequireCode(t, s.matchAdmission(record, request), v1.Code_INVALID_ARGUMENT)
	request.ApprovalPhrase = proposal.GetRequiredConfirmationPhrase()
	record.Proposal = nil
	controllerRequireCode(t, s.matchAdmission(record, request), v1.Code_DATA_GAP)
	request.IntentDigest = strings.Repeat("e", 64)
	controllerRequireCode(t, s.matchAdmission(record, request), v1.Code_INVALID_ARGUMENT)
}

func TestControllerRecoveryPIDWordKeepsEncoding(t *testing.T) {
	t.Parallel()
	if word := workerPIDWord(0x010203); word != [workerRecoveryWordBytes]byte{5: 1, 6: 2, 7: 3} {
		t.Fatalf("native PID encoding changed: %x", word)
	}
	negative := [workerRecoveryWordBytes]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
	if word := workerPIDWord(-1); word != negative {
		t.Fatalf("signed PID bit representation changed: %x", word)
	}
}

func TestControllerGitTrustPolicyAndAuthorityBindPolicyContextAndProposal(t *testing.T) {
	t.Parallel()
	identity := homebrewexec.Identity{
		ProviderID: "provider", Prefix: "/owned/prefix",
		Git: homebrewexec.GitIdentity{
			Known: true, TrustPolicy: homebrewexec.GitTrustStrict,
			AuthorityDigest: strings.Repeat("a", 64), SelectionDigest: strings.Repeat("b", 64),
		},
	}
	config := homebrewexec.Config{Prefix: identity.Prefix, GitTrustPolicy: homebrewexec.GitTrustStrict}
	provider := &nativeProvider{config: config, identity: identity}
	s := &service{
		providers: map[string]*nativeProvider{
			identity.ProviderID: provider,
		},
		providerOrder: []string{identity.ProviderID},
	}
	if err := s.setPolicyRevision(); err != nil {
		t.Fatal(err)
	}
	revision, contextDigest := s.policyRevision, ownerContextDigest(&identity, &config)
	proposal := controllerProposal()
	proposal.Identity = ownerExecutionIdentity(proposal.GetIdentity().GetOwner(), &identity, &config)
	proposal.EffectEnvelope = nativeEffectEnvelope(&identity.Git)
	intent, err := proposalIntentDigest(proposal)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		mutate func(*homebrewexec.Config, *homebrewexec.Identity)
	}{
		{"configured policy", func(config *homebrewexec.Config, _ *homebrewexec.Identity) {
			config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin
		}},
		{"Git policy", func(_ *homebrewexec.Config, identity *homebrewexec.Identity) {
			identity.Git.TrustPolicy = homebrewexec.GitTrustDarwinAdmin
		}},
		{"authority", func(_ *homebrewexec.Config, identity *homebrewexec.Identity) {
			identity.Git.AuthorityDigest = strings.Repeat("c", 64)
		}},
		{"complete selection authority", func(_ *homebrewexec.Config, identity *homebrewexec.Identity) {
			identity.Git.SelectionDigest = strings.Repeat("c", 64)
		}},
	}
	for _, test := range cases {
		changedConfig, changedIdentity := config, identity
		test.mutate(&changedConfig, &changedIdentity)
		provider.config, provider.identity = changedConfig, changedIdentity
		if err = s.setPolicyRevision(); err != nil {
			t.Fatal(err)
		}
		if s.policyRevision == revision || ownerContextDigest(&changedIdentity, &changedConfig) == contextDigest {
			t.Fatalf("%s change preserved owner policy or context", test.name)
		}
		changed := proto.CloneOf(proposal)
		changed.Identity = ownerExecutionIdentity(proposal.GetIdentity().GetOwner(), &changedIdentity, &changedConfig)
		changed.EffectEnvelope = nativeEffectEnvelope(&changedIdentity.Git)
		digest, digestErr := proposalIntentDigest(changed)
		if digestErr != nil || digest == intent {
			t.Fatalf("%s change preserved approved intent: %v", test.name, digestErr)
		}
	}
}

func TestControllerGitTrustDisclosureNamesAuthorityAndAdministratorRisk(t *testing.T) {
	t.Parallel()
	git := homebrewexec.GitIdentity{
		TrustPolicy:     homebrewexec.GitTrustDarwinAdmin,
		AuthorityDigest: strings.Repeat("a", 64), SelectionDigest: strings.Repeat("b", 64),
	}
	disclosure := nativeEffectEnvelope(&git).GetCode().GetDisclosure()
	for _, text := range []string{
		string(git.TrustPolicy), git.AuthorityDigest, git.SelectionDigest, "root and the current UID",
		"macOS administrators (GID 80)", "ancestor directories only", "never writable final executables",
		"without becoming root", "Do not opt in if macOS administrators are adversarial",
		"grants no privilege", "neither a sandbox nor an atomic barrier",
	} {
		if !strings.Contains(disclosure, text) {
			t.Fatalf("proposal hides native Git authority fact %q", text)
		}
	}
	if !ownerText(disclosure, ownerMaxNativeReasonBytes, false) {
		t.Fatal("complete native Git authority disclosure exceeds its public bound")
	}
	git.TrustPolicy = homebrewexec.GitTrustStrict
	strict := nativeEffectEnvelope(&git).GetCode().GetDisclosure()
	if !strings.Contains(strict, string(homebrewexec.GitTrustStrict)) ||
		strings.Contains(strict, "also trusts built-in macOS administrators") || strict == disclosure {
		t.Fatal("default strict disclosure silently acquired administrator trust")
	}
}

func TestControllerGitPolicyFlipRejectsPriorProposalBeforeNativeAdmission(t *testing.T) {
	t.Parallel()
	for _, policy := range []homebrewexec.GitTrustPolicy{homebrewexec.GitTrustStrict, homebrewexec.GitTrustDarwinAdmin} {
		identity := homebrewexec.Identity{
			ProviderID: "provider", ControlsReviewed: true, Git: homebrewexec.GitIdentity{TrustPolicy: policy},
		}
		config := homebrewexec.Config{
			AllowQueries: true, AllowFormulaUpgrades: true, GitTrustPolicy: policy,
		}
		proposal := controllerProposal()
		provider := &nativeProvider{identity: identity, config: config}
		pending := &pendingProposal{
			proposal: proposal, selection: homebrewexec.Selection{Identity: identity}, config: config,
		}
		s := &service{
			providers: map[string]*nativeProvider{identity.ProviderID: provider}, policyRevision: "policy",
		}
		if _, err := s.submissionProvider(pending); err != nil {
			t.Fatal(err)
		}
		next := homebrewexec.GitTrustDarwinAdmin
		if policy == next {
			next = homebrewexec.GitTrustStrict
		}
		provider.config.GitTrustPolicy, provider.identity.Git.TrustPolicy = next, next
		_, err := s.submissionProvider(pending)
		controllerRequireCode(t, err, v1.Code_POLICY_DENIED)
		if pending.config.GitTrustPolicy != policy || pending.selection.Identity.Git.TrustPolicy != policy {
			t.Fatal("current operator policy mutated the prior proposal's sealed authority")
		}
	}
}

func TestControllerRejectsUnknownGitPolicyBeforeEnrollingAnyPrefix(t *testing.T) {
	t.Parallel()
	configs := []homebrewexec.Config{
		{Prefix: "/opt/first", AllowQueries: true},
		{Prefix: "/opt/second", AllowQueries: true, GitTrustPolicy: "unknown"},
	}
	s := &service{providers: make(map[string]*nativeProvider)}
	err := s.enrollProviders(t.Context(), configs)
	controllerRequireCode(t, err, v1.Code_INVALID_ARGUMENT)
	if len(s.providers) != 0 || len(s.providerOrder) != 0 || configs[0].GitTrustPolicy != "" {
		t.Fatal("unknown policy allowed partial enrollment or mutated caller-owned options")
	}
}
