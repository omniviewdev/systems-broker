package packageowner

import (
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type admittedUpgrade struct {
	record   *jobRecord
	provider *nativeProvider
	existing bool
}

func (s *service) admitUpgrade(request *v1.PackageUpgradeSubmitRequest, budget int) (admittedUpgrade, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The durable key is authoritative before proposal expiry, restart, or policy lookup.
	existing, err := s.store.findAttempt(attemptDigest(request.GetAttemptToken()))
	if err == nil {
		return admittedUpgrade{record: existing, existing: true}, nil
	}
	if !ownerMissing(err) {
		return admittedUpgrade{}, err
	}
	now := time.Now()
	pending, provider, err := s.authorizePendingSubmission(request, now)
	if err != nil {
		return admittedUpgrade{}, err
	}
	if err = s.submissionCapacity(&pending.selection); err != nil {
		return admittedUpgrade{}, err
	}
	record, err := s.newAdmittedRecord(pending, now, budget)
	if err != nil {
		return admittedUpgrade{}, err
	}
	// This fsynced intent reserves registry, actor/key, disk, and admitted-attempt capacity.
	if err = s.store.createJob(record); err != nil {
		return admittedUpgrade{}, err
	}
	s.preparing[record.Receipt.GetRef().GetJobId()] = struct{}{}
	delete(s.proposals, request.GetProposalId())
	return admittedUpgrade{record: record, provider: provider}, nil
}

// authorizePendingSubmission runs with service.mu held and never performs native work.
func (s *service) authorizePendingSubmission(
	request *v1.PackageUpgradeSubmitRequest,
	now time.Time,
) (*pendingProposal, *nativeProvider, error) {
	pending := s.proposals[request.GetProposalId()]
	if pending == nil {
		return nil, nil, extension.Status(
			v1.Code_RESOURCE_GONE,
			"unadmitted proposal is absent or invalidated by listener restart; missing admission never authorizes replay",
		)
	}
	proposal := pending.proposal
	if proposal.GetIntentDigest() != request.GetIntentDigest() ||
		proposal.GetAttemptToken() != request.GetAttemptToken() ||
		proposal.GetRequiredConfirmationPhrase() != request.GetApprovalPhrase() ||
		proposal.GetAuthenticatedActor() != s.actor {
		return nil, nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"approval phrase, intent digest, owner-issued attempt token, or authenticated actor does not match the exact proposal",
		)
	}
	if !now.Before(pending.expires) {
		delete(s.proposals, request.GetProposalId())
		return nil, nil, extension.Status(
			v1.Code_RESOURCE_GONE, "unadmitted proposal expired; absence or expiry never proves safe replay",
		)
	}
	provider, err := s.submissionProvider(pending)
	if err != nil {
		return nil, nil, err
	}
	digest, err := proposalIntentDigest(proposal)
	if err != nil {
		return nil, nil, err
	}
	if digest != proposal.GetIntentDigest() {
		return nil, nil, extension.Status(v1.Code_STALE_IDENTITY, "canonical native proposal binding changed")
	}
	if err = s.store.verifyAttempt(request.GetAttemptToken(), request.GetIntentDigest(), s.actor,
		provider.identity.ProviderID, now); err != nil {
		return nil, nil, err
	}
	return pending, provider, nil
}

func (s *service) submissionProvider(pending *pendingProposal) (*nativeProvider, error) {
	provider := s.providers[pending.selection.Identity.ProviderID]
	if provider != nil && provider.unavailable != nil {
		return nil, provider.unavailable
	}
	if provider != nil && !provider.identity.ControlsReviewed {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"native submission requires a supported reviewed entry-control profile; code digest approval grants no execution authority",
		)
	}
	if provider == nil || !provider.config.AllowQueries || !provider.config.AllowFormulaUpgrades ||
		provider.identity != pending.selection.Identity || provider.config != pending.config ||
		pending.proposal.GetIdentity().GetOwner().GetPolicyRevision() != s.policyRevision {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED,
			"current native owner policy does not authorize this exact proposal",
		)
	}
	return provider, nil
}

func (s *service) submissionCapacity(selection *homebrewexec.Selection) error {
	records, err := s.store.listJobs()
	if err != nil {
		return err
	}
	admitted, workers := 0, 0
	for _, record := range records {
		if ownerJobUnresolved(record) {
			admitted++
			if record.Selection.Identity.Prefix == selection.Identity.Prefix ||
				record.Receipt.GetIdentity().GetProviderInstanceId() == selection.Identity.ProviderID {
				return extension.Status(
					v1.Code_RESOURCE_EXHAUSTED,
					"native prefix has an active or unresolved durable intent; no work was queued",
				)
			}
		}
		if record.Receipt.GetActiveBarrier() ||
			record.Receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE {
			workers++
		}
	}
	if admitted >= ownerMaxAdmitted || workers >= ownerMaxNativeWorkers {
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"durable native operation admission is full; unresolved workers retain their slots and no work was queued",
		)
	}
	return nil
}

func (s *service) newAdmittedRecord(pending *pendingProposal, now time.Time, budget int) (*jobRecord, error) {
	jobID, err := ownerOpaqueID()
	if err != nil {
		return nil, err
	}
	var nonce [ownerWorkerNonceBytes]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, ownerError(err, "create private worker bootstrap")
	}
	workerID, err := ownerOpaqueID()
	if err != nil {
		return nil, err
	}
	owner := s.identity()
	proposal := pending.proposal
	receipt := &v1.PackageJobReceipt{
		Ref: &v1.PackageJobRef{
			OwnerId:    owner.GetOwnerId(),
			StoreEpoch: owner.GetStoreEpoch(),
			JobId:      jobID,
		},
		IntentDigest:       proposal.GetIntentDigest(),
		AttemptTokenDigest: attemptDigest(proposal.GetAttemptToken()),
		Identity:           proto.CloneOf(proposal.GetIdentity()),
		Selection:          proto.CloneOf(proposal.GetSelection()),
		Sequence:           1,
		CreatedUnixNano:    now.UnixNano(),
		Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED,
		Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED,
		},
		Verification: &v1.PackageTargetVerification{
			Status:                  v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN,
			BeforeInstalledVersions: slices.Clone(pending.selection.InstalledVersions),
			ExpectedCurrentVersion:  pending.selection.CurrentVersion,
		},
		Output:                      &v1.PackageJobOutput{},
		Cancellation:                v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED,
		EffectEnvelopeQuality:       v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		AttemptTokenExpiresUnixNano: proposal.GetAttemptTokenExpiresUnixNano(),
		AuthenticatedActor:          s.actor,
	}
	// Reserve all bounded receipt growth before creating intent or claiming a prefix.
	if proto.Size(receipt)+ownerMaxProposalBytes+ownerSubmitRecoveryReserveBytes+ownerResultWrapperBytes > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"durable native submission receipt capacity was not reserved",
		)
	}
	return &jobRecord{Receipt: receipt, Proposal: proto.CloneOf(proposal), Selection: pending.selection,
		Config: pending.config, WorkerNonce: hex.EncodeToString(nonce[:]),
		WorkerSocket: filepath.Join(s.socketDirectory, "w-"+workerID[:ownerWorkerSocketEntropyChars]+".sock")}, nil
}
