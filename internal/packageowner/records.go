package packageowner

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

const (
	storeFormatVersion       = 1
	storeRecordBytes         = 64 * 1024
	storeMaxJobs             = 128
	storeJobSlots      uint8 = 2
	storeFixedFiles          = 6
	storeMaxFiles            = storeMaxJobs*(int(storeJobSlots)+1) + storeFixedFiles
	storeMetadataName        = "owner.json"
	storeRegistryLock        = "registry.lock"
	storeListenerLock        = "listener.lock"
	storeTransaction         = "transaction.pending"
)

// workerIdentity requires native creation evidence; a PID alone is never continuity proof.
type workerIdentity struct {
	BootID     string `json:"boot_id"`
	PID        int    `json:"pid"`
	StartToken uint64 `json:"start_token"`
}

// jobRecord is private durable state, never the public response or a command description.
type jobRecord struct {
	Receipt             *v1.PackageJobReceipt
	Proposal            *v1.PackageUpgradeProposal
	Selection           homebrewexec.Selection
	Config              homebrewexec.Config
	Worker              workerIdentity
	WorkerNonce         string
	WorkerSocket        string
	FenceGeneration     uint64
	Native              workerIdentity
	NativeWaitComplete  bool
	NativeDrainComplete bool
	StorageQuarantined  bool
	ownerStore          *store
}

type storeJobDisk struct {
	Receipt             []byte                 `json:"receipt"`
	Proposal            []byte                 `json:"proposal"`
	Selection           homebrewexec.Selection `json:"selection"`
	Config              homebrewexec.Config    `json:"config"`
	Worker              workerIdentity         `json:"worker"`
	WorkerNonce         string                 `json:"worker_nonce"`
	WorkerSocket        string                 `json:"worker_socket"`
	FenceGeneration     uint64                 `json:"fence_generation"`
	Native              workerIdentity         `json:"native"`
	NativeWaitComplete  bool                   `json:"native_wait_complete"`
	NativeDrainComplete bool                   `json:"native_drain_complete"`
	StorageQuarantined  bool                   `json:"storage_quarantined"`
}

type storeObject struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	UID    uint32 `json:"uid"`
}

type storeJobIndex struct {
	ID              string `json:"id"`
	AttemptDigest   string `json:"key"`
	IntentDigest    string `json:"intent"`
	Actor           string `json:"actor"`
	Provider        string `json:"provider"`
	Expires         int64  `json:"expires"`
	Sequence        uint64 `json:"seq"`
	Slot            uint8  `json:"slot"`
	FenceGeneration uint64 `json:"generation"`
	ActiveBarrier   bool   `json:"barrier"`
	Quarantined     bool   `json:"quarantine"`
}

const storeMaxPrefixes = 32

type storePrefixIndex struct {
	Prefix   string                    `json:"prefix"`
	Provider string                    `json:"provider"`
	Native   homebrewexec.FileIdentity `json:"native"`
	Anchor   storeObject               `json:"anchor"`
}

type storeMetadata struct {
	Version          uint32             `json:"version"`
	OwnerID          string             `json:"owner_id"`
	Epoch            string             `json:"epoch"`
	Secret           string             `json:"secret"`
	Path             string             `json:"path"`
	Root             storeObject        `json:"root"`
	RegistryLock     storeObject        `json:"registry_lock"`
	ListenerLock     storeObject        `json:"listener_lock"`
	Sequence         uint64             `json:"sequence"`
	Jobs             []storeJobIndex    `json:"jobs"`
	Prefixes         []storePrefixIndex `json:"prefixes"`
	ExpiryFloor      int64              `json:"expiry_floor"`
	AdmissionBlocked bool               `json:"admission_blocked"`
}

type storeEnvelope struct {
	Payload json.RawMessage `json:"payload"`
	Digest  string          `json:"digest"`
}

// MarshalJSON is the private on-disk codec, never an RPC or telemetry projection.
// The key is intentionally persisted only through descriptor-confined 0600 store writes.
func (metadata *storeMetadata) MarshalJSON() ([]byte, error) {
	if !storeValidDigest(metadata.Secret) {
		return nil, errors.New("package owner metadata requires a canonical private authentication key")
	}

	type durableMetadata storeMetadata
	return json.Marshal((*durableMetadata)(metadata))
}

func storeEncodeMetadata(metadata *storeMetadata) ([]byte, error) {
	payload, err := json.Marshal(metadata)
	if err != nil {
		return nil, fmt.Errorf("encode package owner metadata: %w", err)
	}

	digest := sha256.Sum256(append([]byte("package-owner metadata v1\n"), payload...))
	return storeEncodeEnvelope(payload, hex.EncodeToString(digest[:]))
}

func storeDecodeMetadata(content []byte) (*storeMetadata, error) {
	var envelope storeEnvelope
	if err := storeDecodeCanonical(content, &envelope); err != nil {
		return nil, err
	}

	digest := sha256.Sum256(append([]byte("package-owner metadata v1\n"), envelope.Payload...))
	if !hmac.Equal([]byte(envelope.Digest), []byte(hex.EncodeToString(digest[:]))) {
		return nil, errors.New("package owner metadata checksum is invalid")
	}

	var metadata storeMetadata
	if err := storeDecodeCanonical(envelope.Payload, &metadata); err != nil {
		return nil, err
	}

	return &metadata, nil
}

func (s *store) seal(kind string, value any) ([]byte, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode package owner record: %w", err)
	}

	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = io.WriteString(mac, "package-owner v1\n"+s.metadata.Epoch+"\n"+kind+"\n")
	_, _ = mac.Write(payload)

	return storeEncodeEnvelope(payload, hex.EncodeToString(mac.Sum(nil)))
}

func (s *store) unseal(kind string, content []byte, value any) error {
	var envelope storeEnvelope
	if err := storeDecodeCanonical(content, &envelope); err != nil {
		return err
	}

	mac := hmac.New(sha256.New, s.secret[:])
	_, _ = io.WriteString(mac, "package-owner v1\n"+s.metadata.Epoch+"\n"+kind+"\n")
	_, _ = mac.Write(envelope.Payload)
	if !hmac.Equal([]byte(envelope.Digest), []byte(hex.EncodeToString(mac.Sum(nil)))) {
		return errors.New("package owner record authentication is invalid")
	}

	return storeDecodeCanonical(envelope.Payload, value)
}

func storeEncodeEnvelope(payload []byte, digest string) ([]byte, error) {
	content, err := json.Marshal(storeEnvelope{Payload: payload, Digest: digest})
	if err != nil {
		return nil, fmt.Errorf("encode package owner envelope: %w", err)
	}

	if len(content) > storeRecordBytes {
		return nil, errors.New("package owner record exceeds 64 KiB")
	}

	return content, nil
}

func storeDecodeCanonical(content []byte, value any) error {
	if len(content) == 0 || len(content) > storeRecordBytes {
		return errors.New("package owner record size is invalid")
	}

	trimmed := bytes.TrimSpace(content)
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return fmt.Errorf("decode package owner record: %w", err)
	}

	canonical, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("check package owner record: %w", err)
	}

	if !bytes.Equal(trimmed, canonical) {
		return errors.New("package owner record is not canonical")
	}

	return nil
}

func storeJobFilename(id string, slot uint8) string {
	if slot == 0 {
		return "job-" + id + ".a"
	}

	return "job-" + id + ".b"
}

func storeJobLockname(id string) string {
	return "job-" + id + ".lock"
}

func storeValidID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}

	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '_' {
			return false
		}
	}

	return true
}

func storeValidDigest(value string) bool {
	if len(value) != sha256.Size*2 || value != strings.ToLower(value) {
		return false
	}

	_, err := hex.DecodeString(value)
	return err == nil
}

func (s *store) encodeJob(record *jobRecord) ([]byte, error) {
	receipt, err := proto.MarshalOptions{Deterministic: true}.Marshal(record.Receipt)
	if err != nil {
		return nil, fmt.Errorf("encode package job receipt: %w", err)
	}

	proposal, err := proto.MarshalOptions{Deterministic: true}.Marshal(record.Proposal)
	if err != nil {
		return nil, fmt.Errorf("encode package job proposal: %w", err)
	}

	return s.seal("job/"+record.Receipt.GetRef().GetJobId(), &storeJobDisk{
		Receipt: receipt, Proposal: proposal, Selection: record.Selection, Config: record.Config,
		Worker: record.Worker, WorkerNonce: record.WorkerNonce, WorkerSocket: record.WorkerSocket,
		FenceGeneration: record.FenceGeneration, Native: record.Native,
		NativeWaitComplete: record.NativeWaitComplete, NativeDrainComplete: record.NativeDrainComplete,
		StorageQuarantined: record.StorageQuarantined,
	})
}

func (s *store) decodeJob(id string, content []byte) (*jobRecord, error) {
	var disk storeJobDisk
	if err := s.unseal("job/"+id, content, &disk); err != nil {
		return nil, err
	}

	receipt := &v1.PackageJobReceipt{}
	if err := proto.Unmarshal(disk.Receipt, receipt); err != nil {
		return nil, fmt.Errorf("decode package job receipt: %w", err)
	}

	var proposal *v1.PackageUpgradeProposal
	if len(disk.Proposal) != 0 {
		proposal = &v1.PackageUpgradeProposal{}
		if err := proto.Unmarshal(disk.Proposal, proposal); err != nil {
			return nil, fmt.Errorf("decode package job proposal: %w", err)
		}
	}

	record := &jobRecord{
		Receipt: receipt, Proposal: proposal, Selection: disk.Selection, Config: disk.Config,
		Worker: disk.Worker, WorkerNonce: disk.WorkerNonce, WorkerSocket: disk.WorkerSocket,
		FenceGeneration: disk.FenceGeneration, Native: disk.Native,
		NativeWaitComplete: disk.NativeWaitComplete, NativeDrainComplete: disk.NativeDrainComplete,
		StorageQuarantined: disk.StorageQuarantined,
		ownerStore:         s,
	}
	if err := s.validateJob(record); err != nil {
		return nil, err
	}

	return record, nil
}

func (s *store) validateJob(record *jobRecord) error {
	if record == nil || record.Receipt == nil {
		return errors.New("package job lacks a sealed receipt")
	}

	if record.StorageQuarantined != record.Receipt.GetStorageQuarantined() {
		return errors.New("package job private and public storage quarantine facets differ")
	}

	if err := s.validateJobIdentity(record.Receipt); err != nil {
		return err
	}

	if record.StorageQuarantined {
		return storeValidateQuarantinedJob(record)
	}

	if record.Proposal == nil {
		return errors.New("package job lacks a sealed proposal")
	}

	if !storeProposalBound(record) {
		return errors.New("package job proposal and admission binding differ")
	}

	return storeValidateNativeProfile(record)
}

func (s *store) validateJobIdentity(receipt *v1.PackageJobReceipt) error {
	ref := receipt.GetRef()
	identity := receipt.GetIdentity()
	if ref.GetOwnerId() != s.metadata.OwnerID || ref.GetStoreEpoch() != s.metadata.Epoch ||
		!storeValidID(ref.GetJobId()) || !storeValidDigest(receipt.GetAttemptTokenDigest()) {
		return errors.New("package job owner, job ID, or attempt binding is invalid")
	}

	owner := identity.GetOwner()
	if owner.GetOwnerId() != s.metadata.OwnerID || owner.GetStoreEpoch() != s.metadata.Epoch ||
		!storeAttemptBindingValid(
			receipt.GetIntentDigest(),
			receipt.GetAuthenticatedActor(),
			identity.GetProviderInstanceId(),
		) {
		return errors.New("package job execution identity is invalid")
	}

	return nil
}

func storeValidateQuarantinedJob(record *jobRecord) error {
	receipt := record.Receipt
	if record.WorkerNonce != "" || record.NativeWaitComplete || record.NativeDrainComplete ||
		receipt.GetPhase() != v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE ||
		receipt.GetSubmission() != v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED ||
		receipt.GetNativeResult().GetOutcome() != v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE ||
		receipt.GetVerification().
			GetStatus() !=
			v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE ||
		!receipt.GetActiveBarrier() || !receipt.GetContinuingEffectsUnknown() ||
		receipt.GetCancellation() != v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED ||
		receipt.GetAmbiguityReason() == "" || receipt.GetRecoveryReason() == "" {
		return errors.New("quarantined package job cannot acquire native execution or settlement authority")
	}

	if record.Proposal != nil && !storeProposalBound(record) {
		return errors.New("quarantined package proposal lost its exact authenticated admission binding")
	}

	return nil
}

func storeValidateNativeProfile(record *jobRecord) error {
	if record.Config.Prefix != record.Selection.Identity.Prefix ||
		record.Selection.Identity.ProviderID != record.Receipt.GetIdentity().GetProviderInstanceId() ||
		record.Config.ExpectedCodeDigest == "" ||
		record.Config.ExpectedCodeDigest != record.Selection.Identity.CodeDigest ||
		len(record.WorkerNonce) < 32 || len(record.WorkerNonce) > 256 || len(record.WorkerSocket) > 4096 {
		return errors.New("package job native profile or private bootstrap binding is invalid")
	}

	return nil
}

func storeIndexFor(record *jobRecord, slot uint8) storeJobIndex {
	receipt := record.Receipt
	return storeJobIndex{
		ID: receipt.GetRef().GetJobId(), AttemptDigest: receipt.GetAttemptTokenDigest(),
		IntentDigest: receipt.GetIntentDigest(), Actor: receipt.GetAuthenticatedActor(),
		Provider: receipt.GetIdentity().GetProviderInstanceId(), Expires: receipt.GetAttemptTokenExpiresUnixNano(),
		Sequence: receipt.GetSequence(), Slot: slot,
		FenceGeneration: record.FenceGeneration, ActiveBarrier: receipt.GetActiveBarrier(),
		Quarantined: record.StorageQuarantined,
	}
}

func storeIndexMatches(index *storeJobIndex, record *jobRecord) bool {
	return storeRecordBinding(index, record) && index.Sequence == record.Receipt.GetSequence() &&
		index.FenceGeneration == record.FenceGeneration && index.ActiveBarrier == record.Receipt.GetActiveBarrier() &&
		index.Quarantined == record.StorageQuarantined
}

func storeRecordBinding(index *storeJobIndex, record *jobRecord) bool {
	receipt := record.Receipt
	return index.ID == receipt.GetRef().GetJobId() && index.AttemptDigest == receipt.GetAttemptTokenDigest() &&
		index.IntentDigest == receipt.GetIntentDigest() && index.Actor == receipt.GetAuthenticatedActor() &&
		index.Provider == receipt.GetIdentity().GetProviderInstanceId() &&
		index.Expires == receipt.GetAttemptTokenExpiresUnixNano()
}

func storeSettled(record *jobRecord) bool {
	return storeNativeSettled(record) && record.Receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED
}

func storeNativeSettled(record *jobRecord) bool {
	if record == nil || record.StorageQuarantined || !record.NativeWaitComplete || !record.NativeDrainComplete ||
		!record.Receipt.GetOutput().GetComplete() {
		return false
	}

	native := record.Receipt.GetNativeResult()
	if !native.GetStarted() {
		return !native.GetExited() &&
			native.GetOutcome() == v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED &&
			record.Receipt.GetSubmission() == v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED
	}

	outcome := native.GetOutcome()
	return native.GetExited() &&
		record.Receipt.GetSubmission() == v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED &&
		(outcome == v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED ||
			outcome == v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED)
}

func storeProposalBound(record *jobRecord) bool {
	receipt := record.Receipt
	proposal := record.Proposal
	return proposal.GetIntentDigest() == receipt.GetIntentDigest() &&
		attemptDigest(proposal.GetAttemptToken()) == receipt.GetAttemptTokenDigest() &&
		proposal.GetAuthenticatedActor() == receipt.GetAuthenticatedActor() &&
		proposal.GetAttemptTokenExpiresUnixNano() == receipt.GetAttemptTokenExpiresUnixNano() &&
		proposal.GetIdentity().GetProviderInstanceId() == receipt.GetIdentity().GetProviderInstanceId()
}
