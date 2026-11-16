//go:build darwin || linux

package packageowner

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func controllerTestStore(t *testing.T) *store {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("native owner deliberately rejects root")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, err := openStore(filepath.Join(parent, "state"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	return state
}

func controllerStoredRecord(t *testing.T, state *store, suffix string) *jobRecord {
	t.Helper()
	actor := "native-uid:" + strconv.Itoa(os.Getuid())
	owner := state.ownerIdentity()
	owner.PolicyRevision = "policy"
	owner.Authentication = v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID
	identity := homebrewexec.Identity{
		ProviderID:       "provider/" + suffix,
		Prefix:           filepath.Join(state.rootPath(), "native", "prefix-"+suffix),
		Profile:          "unit-typed-record",
		CodeDigest:       strings.Repeat("a", 64),
		ConfigDigest:     strings.Repeat("b", 64),
		UID:              uint32(os.Getuid()),
		GID:              uint32(os.Getgid()),
		CredentialsKnown: true,
		ControlsReviewed: true,
		Git:              homebrewexec.GitIdentity{TrustPolicy: homebrewexec.GitTrustStrict},
	}
	config := homebrewexec.Config{
		Prefix:               identity.Prefix,
		Home:                 filepath.Join(state.rootPath(), "native", "home-"+suffix),
		ExpectedCodeDigest:   identity.CodeDigest,
		AllowQueries:         true,
		AllowFormulaUpgrades: true,
		GitTrustPolicy:       homebrewexec.GitTrustStrict,
	}
	entry := controllerEntry()
	selection := selectionFromEntry(&identity, &entry)
	now := time.Now()
	expires := now.Add(ownerProposalLifetime)
	id, err := ownerOpaqueID()
	if err != nil {
		t.Fatal(err)
	}
	proposal := &v1.PackageUpgradeProposal{
		ProposalId: "proposal-" + suffix,
		Identity:   ownerExecutionIdentity(owner, &identity, &config),
		Selection: &v1.PackageUpdateRef{
			ProviderInstanceId: identity.ProviderID,
			SnapshotId:         "snapshot",
			NativeKind:         v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
			CanonicalName:      entry.FullName,
		},
		ObservedInstalledVersions: append(
			[]string(nil),
			entry.InstalledVersions...),
		ObservedCurrentVersion:      entry.CurrentVersion,
		DefinitionDigest:            entry.DefinitionDigest,
		CreatedUnixNano:             now.UnixNano(),
		ExpiresUnixNano:             expires.UnixNano(),
		EffectEnvelope:              nativeEffectEnvelope(&identity.Git),
		AttemptTokenExpiresUnixNano: expires.UnixNano(),
		AuthenticatedActor:          actor,
	}
	proposal.IntentDigest, err = proposalIntentDigest(proposal)
	if err != nil {
		t.Fatal(err)
	}
	proposal.RequiredConfirmationPhrase = "UPGRADE " + entry.FullName + " " + proposal.GetIntentDigest()
	proposal.AttemptToken, err = state.issueAttempt(proposal.GetIntentDigest(), actor, identity.ProviderID, expires)
	if err != nil {
		t.Fatal(err)
	}
	receipt := &v1.PackageJobReceipt{
		Ref: &v1.PackageJobRef{
			OwnerId:    owner.GetOwnerId(),
			StoreEpoch: owner.GetStoreEpoch(),
			JobId:      id,
		},
		IntentDigest:       proposal.GetIntentDigest(),
		AttemptTokenDigest: attemptDigest(proposal.GetAttemptToken()),
		Identity:           proto.CloneOf(proposal.GetIdentity()),
		Selection:          proto.CloneOf(proposal.GetSelection()),
		CreatedUnixNano:    now.UnixNano(),
		Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED,
		Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
		},
		Verification: &v1.PackageTargetVerification{
			Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN,
			BeforeInstalledVersions: append(
				[]string(nil),
				entry.InstalledVersions...),
			ExpectedCurrentVersion: entry.CurrentVersion,
		},
		Output:                      &v1.PackageJobOutput{},
		Cancellation:                v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED,
		EffectEnvelopeQuality:       v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		AttemptTokenExpiresUnixNano: expires.UnixNano(),
		AuthenticatedActor:          actor,
	}
	return &jobRecord{
		Receipt:   receipt,
		Proposal:  proposal,
		Selection: selection,
		Config:    config,
		WorkerNonce: strings.Repeat(
			"f",
			64,
		),
		WorkerSocket: filepath.Join(filepath.Dir(state.rootPath()), "w-"+id[:24]+".sock"),
	}
}

func controllerServiceForStore(state *store, actor string) *service {
	return &service{
		store:          state,
		actor:          actor,
		policyRevision: "policy",
		providers:      make(map[string]*nativeProvider),
		proposals: make(
			map[string]*pendingProposal,
		),
		snapshots:       make(map[string]*updateObservation),
		preparing:       make(map[string]struct{}),
		handleSlots:     make(chan struct{}, ownerMaxHandlers),
		socketDirectory: filepath.Dir(state.rootPath()),
	}
}

func TestControllerExistingAdmissionPrecedesExpiredProposalAndChangedPolicy(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "existing")
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
	record.Receipt.GetOutput().Complete = true
	record.NativeWaitComplete, record.NativeDrainComplete = true, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	s.policyRevision = "a different current policy"
	s.proposals[record.Proposal.GetProposalId()] = &pendingProposal{
		proposal: record.Proposal,
		expires:  time.Now().Add(-time.Minute),
	}
	request := &v1.PackageUpgradeSubmitRequest{
		ProposalId:     record.Proposal.GetProposalId(),
		IntentDigest:   record.Receipt.GetIntentDigest(),
		AttemptToken:   record.Proposal.GetAttemptToken(),
		ApprovalPhrase: record.Proposal.GetRequiredConfirmationPhrase(),
	}
	receipt, err := s.submitUpgrade(request, ownerMaxPageBytes)
	if err != nil || receipt.GetRef().GetJobId() != record.Receipt.GetRef().GetJobId() {
		t.Fatalf("existing admission = %v, %v", receipt, err)
	}
	request.IntentDigest = strings.Repeat("e", 64)
	_, err = s.submitUpgrade(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_INVALID_ARGUMENT)
	request.IntentDigest, request.ApprovalPhrase = record.Receipt.GetIntentDigest(), "wrong phrase"
	_, err = s.submitUpgrade(request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_INVALID_ARGUMENT)
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openStore(state.rootPath(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	s = controllerServiceForStore(reopened, record.Receipt.GetAuthenticatedActor())
	got, err := s.getJob(&v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Key{Key: &v1.PackageJobKey{
		AttemptToken: record.Proposal.GetAttemptToken(), IntentDigest: record.Receipt.GetIntentDigest()}}})
	if err != nil || got.GetRef().GetJobId() != record.Receipt.GetRef().GetJobId() {
		t.Fatalf("read-only reconnect lookup = %v, %v", got, err)
	}
}

func TestControllerSubmissionReservesResponseBeforeDurableAdmission(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "budget")
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	s.providers[record.Selection.Identity.ProviderID] = &nativeProvider{
		identity: record.Selection.Identity,
		config:   record.Config,
	}
	s.proposals[record.Proposal.GetProposalId()] = &pendingProposal{
		proposal:  record.Proposal,
		selection: record.Selection,
		config:    record.Config,
		expires:   time.Now().Add(time.Minute),
	}
	_, err := s.submitUpgrade(
		&v1.PackageUpgradeSubmitRequest{
			ProposalId:     record.Proposal.GetProposalId(),
			IntentDigest:   record.Receipt.GetIntentDigest(),
			AttemptToken:   record.Proposal.GetAttemptToken(),
			ApprovalPhrase: record.Proposal.GetRequiredConfirmationPhrase(),
		},
		128,
	)
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	jobs, err := state.listJobs()
	if err != nil || len(jobs) != 0 || len(s.proposals) != 1 {
		t.Fatalf("budget rejection changed admission state: %d, %v", len(jobs), err)
	}
}

func TestControllerFourAdmittedAttemptsNeverQueue(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	for index := range ownerMaxAdmitted {
		record := controllerStoredRecord(t, state, strconv.Itoa(index))
		if err := state.createJob(record); err != nil {
			t.Fatal(err)
		}
	}
	pending := controllerStoredRecord(t, state, "overflow")
	s := controllerServiceForStore(state, pending.Receipt.GetAuthenticatedActor())
	s.providers[pending.Selection.Identity.ProviderID] = &nativeProvider{
		identity: pending.Selection.Identity,
		config:   pending.Config,
	}
	s.proposals[pending.Proposal.GetProposalId()] = &pendingProposal{
		proposal:  pending.Proposal,
		selection: pending.Selection,
		config:    pending.Config,
		expires:   time.Now().Add(time.Minute),
	}
	_, err := s.submitUpgrade(
		&v1.PackageUpgradeSubmitRequest{
			ProposalId:     pending.Proposal.GetProposalId(),
			IntentDigest:   pending.Proposal.GetIntentDigest(),
			AttemptToken:   pending.Proposal.GetAttemptToken(),
			ApprovalPhrase: pending.Proposal.GetRequiredConfirmationPhrase(),
		},
		ownerMaxPageBytes,
	)
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	jobs, err := state.listJobs()
	if err != nil || len(jobs) != ownerMaxAdmitted {
		t.Fatalf("admission overflow changed durable jobs: %d, %v", len(jobs), err)
	}
}

func TestControllerLostContinuityPreservesBarrierAndIndependentFacets(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "continuity")
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_APPLYING
	record.Receipt.ActiveBarrier = true
	record.FenceGeneration = 1
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	current, err := s.reconcileJob(record)
	if err != nil {
		t.Fatal(err)
	}
	if current.Receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE ||
		current.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED ||
		!current.Receipt.GetActiveBarrier() || !current.Receipt.GetContinuingEffectsUnknown() ||
		current.Receipt.GetVerification().
			GetStatus() !=
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE ||
		current.NativeWaitComplete || current.NativeDrainComplete {
		t.Fatalf("lost continuity invented settlement: %v", current.Receipt)
	}
	sequence := current.Receipt.GetSequence()
	current, err = s.reconcileJob(current)
	if err != nil || current.Receipt.GetSequence() != sequence {
		t.Fatalf("unchanged ambiguity advanced durable sequence: %v, %v", current.Receipt, err)
	}
}

func TestControllerPreparingAdmissionRetainsListenerContinuity(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "preparing")
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	s.preparing[record.Receipt.GetRef().GetJobId()] = struct{}{}
	current, err := s.reconcileJob(record)
	if err != nil || current.Receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED ||
		current.Receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED {
		t.Fatalf("live listener preflight became unknown worker: %v, %v", current, err)
	}
}

func TestControllerDiscoveryAndCloseNeverExecuteHomebrew(t *testing.T) {
	t.Parallel()
	if os.Getuid() == 0 {
		t.Skip("native owner deliberately rejects root")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := newService(
		t.Context(),
		Options{StateDirectory: filepath.Join(parent, "state"), SocketPath: filepath.Join(parent, "owner.sock")},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	result, err := s.Handle(context.Background(), &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_Discover{
			Discover: &v1.PackageManagementDiscoverRequest{},
		},
	}, ownerMaxPageBytes)
	if err != nil || len(result.GetDiscover().GetProviders()) != 0 ||
		result.GetDiscover().GetOwner().GetOwnerId() == "" {
		t.Fatalf("default discovery = %v, %v", result, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = s.Handle(context.Background(), &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_Discover{
			Discover: &v1.PackageManagementDiscoverRequest{},
		},
	}, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_RESOURCE_GONE)
}

func TestControllerVerificationLossSettlesOnlyDurableNativeProof(t *testing.T) {
	t.Parallel()
	for _, started := range []bool{false, true} {
		t.Run(strconv.FormatBool(started), func(t *testing.T) {
			t.Parallel()
			state := controllerTestStore(t)
			record := controllerStoredRecord(t, state, "verification")
			record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_VERIFYING
			record.Receipt.GetOutput().Complete = true
			record.NativeWaitComplete, record.NativeDrainComplete = true, true
			if started {
				record.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
				record.Receipt.NativeResult = &v1.PackageNativeResult{Started: true, Exited: true,
					Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED, ExitCode: new(int32(0))}
			}
			if err := state.createJob(record); err != nil {
				t.Fatal(err)
			}
			s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
			current, err := s.reconcileJob(record)
			if err != nil {
				t.Fatal(err)
			}
			if current.Receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED ||
				current.Receipt.GetSubmission() != record.Receipt.GetSubmission() ||
				current.Receipt.GetNativeResult().GetOutcome() != record.Receipt.GetNativeResult().GetOutcome() ||
				current.Receipt.GetVerification().
					GetStatus() !=
					v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE ||
				!current.NativeWaitComplete || !current.NativeDrainComplete {
				t.Fatalf("verification-only loss changed native evidence: %v", current.Receipt)
			}
		})
	}
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "missing-drain")
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_VERIFYING
	record.Receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED
	record.Receipt.NativeResult = &v1.PackageNativeResult{Started: true, Exited: true,
		Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED, ExitCode: new(int32(0))}
	record.Receipt.ActiveBarrier, record.FenceGeneration, record.NativeWaitComplete = true, 1, true
	if err := state.createJob(record); err != nil {
		t.Fatal(err)
	}
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	current, err := s.reconcileJob(record)
	if err != nil {
		t.Fatal(err)
	}
	if current.Receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE ||
		!current.Receipt.GetActiveBarrier() || current.NativeDrainComplete ||
		current.Receipt.GetNativeResult().GetOutcome() != v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED {
		t.Fatalf("missing drain proof released ownership or erased native exit evidence: %v", current.Receipt)
	}
}

func TestControllerUnknownControlProfilesRemainInspectionOnly(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "unknown-profile")
	s := controllerServiceForStore(state, record.Receipt.GetAuthenticatedActor())
	unknown := record.Selection.Identity
	unknown.ControlsReviewed = false
	s.providers[unknown.ProviderID] = &nativeProvider{identity: unknown, config: record.Config}
	s.providerOrder = []string{unknown.ProviderID}
	provider := s.discover().GetProviders()[0]
	if len(provider.GetRoles()) != 0 ||
		provider.GetQueryPolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED ||
		provider.GetFormulaUpgradePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNSUPPORTED {
		t.Fatalf("unknown code profile gained execution roles: %v", provider)
	}
	_, err := s.refreshUpdates(context.Background(), unknown.ProviderID)
	controllerRequireCode(t, err, v1.Code_UNSUPPORTED)
	_, err = s.proposeUpgrade(
		context.Background(),
		&v1.PackageUpgradeProposeRequest{Selection: record.Proposal.GetSelection()},
		ownerMaxPageBytes,
	)
	controllerRequireCode(t, err, v1.Code_UNSUPPORTED)
	s.proposals[record.Proposal.GetProposalId()] = &pendingProposal{
		proposal:  record.Proposal,
		selection: record.Selection,
		config:    record.Config,
		expires:   time.Now().Add(time.Minute),
	}
	_, err = s.submitUpgrade(
		&v1.PackageUpgradeSubmitRequest{
			ProposalId:     record.Proposal.GetProposalId(),
			IntentDigest:   record.Proposal.GetIntentDigest(),
			AttemptToken:   record.Proposal.GetAttemptToken(),
			ApprovalPhrase: record.Proposal.GetRequiredConfirmationPhrase(),
		},
		ownerMaxPageBytes,
	)
	controllerRequireCode(t, err, v1.Code_UNSUPPORTED)
	jobs, err := state.listJobs()
	if err != nil || len(jobs) != 0 {
		t.Fatalf("unsupported controls created a durable operation: %d, %v", len(jobs), err)
	}
}

func TestControllerProfileDriftRetainsJobs(t *testing.T) {
	t.Setenv("GOTMPDIR", transportTestTempBase(t))
	parent := transportTestDirectory(t)
	state, err := openStore(filepath.Join(parent, "state"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = state.Close() })
	record := controllerStoredRecord(t, state, "retained")
	record.Receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
	record.Receipt.GetOutput().Complete = true
	record.NativeWaitComplete, record.NativeDrainComplete = true, true
	if err = state.createJob(record); err != nil {
		t.Fatal(err)
	}
	root := state.rootPath()
	if err = state.Close(); err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(filepath.Dir(root), "empty-owned-prefix")
	if err = os.Mkdir(prefix, 0o700); err != nil {
		t.Fatal(err)
	}
	options, err := prepareOwnerOptions(
		Options{
			StateDirectory: root,
			SocketPath:     filepath.Join(filepath.Dir(root), "owner.sock"),
			Prefixes: []homebrewexec.Config{
				{
					Prefix:               prefix,
					ExpectedCodeDigest:   strings.Repeat("e", 64),
					AllowQueries:         true,
					AllowFormulaUpgrades: true,
				},
			},
		},
		false,
	)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newService(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	discovery, err := s.Handle(t.Context(), &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_Discover{
			Discover: &v1.PackageManagementDiscoverRequest{},
		},
	}, ownerMaxPageBytes)
	if err != nil {
		t.Fatal(err)
	}
	providers := discovery.GetDiscover().GetProviders()
	if len(providers) != 1 || len(providers[0].GetRoles()) != 0 ||
		providers[0].GetQueryPolicy().GetStatus() == v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED ||
		providers[0].GetFormulaUpgradePolicy().GetStatus() == v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED {
		t.Fatalf("unavailable prefix advertised authority: %v", discovery)
	}
	job, err := s.Handle(t.Context(), &v1.PackageManagementRequest{
		ContractVersion: 1,
		Action: &v1.PackageManagementRequest_GetJob{
			GetJob: &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Key{Key: &v1.PackageJobKey{
				AttemptToken: record.Proposal.GetAttemptToken(),
				IntentDigest: record.Proposal.GetIntentDigest(),
			}}},
		},
	}, ownerMaxPageBytes)
	if err != nil || job.GetGetJob().GetRef().GetJobId() != record.Receipt.GetRef().GetJobId() {
		t.Fatalf("profile drift hid durable receipt: %v, %v", job, err)
	}
	page, err := s.Handle(t.Context(), &v1.PackageManagementRequest{ContractVersion: 1,
		Action: &v1.PackageManagementRequest_ListJobs{ListJobs: &v1.PackageJobsListRequest{
			OwnerId: record.Receipt.GetRef().
				GetOwnerId(),
			StoreEpoch: record.Receipt.GetRef().GetStoreEpoch(),
		}}}, ownerMaxPageBytes)
	if err != nil || len(page.GetListJobs().GetJobs()) != 1 {
		t.Fatalf("profile drift hid retained jobs: %v, %v", page, err)
	}
}

func TestControllerHandlerAdmissionOutlivesConnectionAccounting(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	s := controllerServiceForStore(state, "native-uid:"+strconv.Itoa(os.Getuid()))
	for range ownerMaxHandlers {
		s.handleSlots <- struct{}{}
	}
	request := &v1.PackageManagementRequest{ContractVersion: 1,
		Action: &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}}}
	_, err := s.Handle(t.Context(), request, ownerMaxPageBytes)
	controllerRequireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	<-s.handleSlots
	result, err := s.Handle(t.Context(), request, ownerMaxPageBytes)
	if err != nil || result.GetDiscover() == nil || len(s.handleSlots) != ownerMaxHandlers-1 {
		t.Fatalf("handler slot was queued, leaked, or released through another lifetime: %v, %v", result, err)
	}
}

func TestControllerDurableWorkerBootstrapPreservesExactGitAuthority(t *testing.T) {
	t.Parallel()
	state := controllerTestStore(t)
	record := controllerStoredRecord(t, state, "git-authority")
	record.Config.GitTrustPolicy = homebrewexec.GitTrustDarwinAdmin
	record.Selection.Identity.Git = homebrewexec.GitIdentity{
		Known: true, TrustPolicy: homebrewexec.GitTrustDarwinAdmin,
		AuthorityDigest: strings.Repeat("d", 64), SelectionDigest: strings.Repeat("e", 64),
	}
	record.Proposal.Identity = ownerExecutionIdentity(
		record.Proposal.GetIdentity().GetOwner(), &record.Selection.Identity, &record.Config,
	)
	record.Proposal.EffectEnvelope = nativeEffectEnvelope(&record.Selection.Identity.Git)
	digest, err := proposalIntentDigest(record.Proposal)
	if err != nil {
		t.Fatal(err)
	}
	record.Proposal.IntentDigest, record.Receipt.IntentDigest = digest, digest
	record.Proposal.RequiredConfirmationPhrase = "UPGRADE " + record.Selection.FullName + " " + digest
	record.Proposal.AttemptToken, err = state.issueAttempt(
		digest, record.Receipt.GetAuthenticatedActor(), record.Selection.Identity.ProviderID,
		time.Unix(0, record.Proposal.GetAttemptTokenExpiresUnixNano()),
	)
	if err != nil {
		t.Fatal(err)
	}
	record.Receipt.Identity = proto.CloneOf(record.Proposal.GetIdentity())
	record.Receipt.AttemptTokenDigest = attemptDigest(record.Proposal.GetAttemptToken())
	if err = state.createJob(record); err != nil {
		t.Fatal(err)
	}
	stored, err := state.readJob(record.Receipt.GetRef().GetJobId())
	if err != nil {
		t.Fatal(err)
	}
	if stored.Config != record.Config || stored.Selection.Identity != record.Selection.Identity ||
		!proto.Equal(stored.Proposal, record.Proposal) ||
		!strings.Contains(
			stored.Proposal.GetEffectEnvelope().GetCode().GetDisclosure(),
			string(homebrewexec.GitTrustDarwinAdmin),
		) {
		t.Fatal("durable worker bootstrap lost exact operator Git policy, authority or approval disclosure")
	}
	record.Config.GitTrustPolicy = homebrewexec.GitTrustStrict
	if stored.Config.GitTrustPolicy != homebrewexec.GitTrustDarwinAdmin || sameWorkerBinding(stored, record) {
		t.Fatal("worker accepted later policy mutation instead of immutable admitted authority")
	}
}
