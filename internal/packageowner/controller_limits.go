package packageowner

const (
	ownerNativeFormulaKind          = "formula"
	ownerNativeCaskKind             = "cask"
	ownerMaxReferenceBytes          = 256
	ownerMaxPathBytes               = 4096
	ownerMaxCanonicalBytes          = 512
	ownerMaxNativeTokenBytes        = 256
	ownerMaxNativeVersionBytes      = 1024
	ownerMaxNativeReasonBytes       = 2048
	ownerMaxAttemptTokenBytes       = 2048
	ownerMaxApprovalPhraseBytes     = 2048
	ownerMaxCursorBytes             = 2048
	ownerMaxQueryBytes              = 256
	ownerMaxQueryTerms              = 8
	ownerMaxNativeEntries           = 65536
	ownerMaxNativeInstalledVersions = 64
	ownerMaxNativeOutputBytes       = 64 << 20
	ownerPolicyErrorBytes           = 768
	ownerProjectionBaseBytes        = 4096
	ownerProjectionEntryBytes       = 256
	ownerProjectionVersionBytes     = 32
	ownerSnapshotMetadataBytes      = 512
	ownerProposalOverheadBytes      = 2048
	ownerSliceStringHeaderBytes     = 16
	ownerResultWrapperBytes         = 16
	ownerPageCursorReserveBytes     = 96
	ownerPageEntryFieldNumber       = 2
	ownerSubmitRecoveryReserveBytes = 8192
	ownerWorkerNonceBytes           = 32
	ownerMinWorkerNonceBytes        = 32
	ownerMaxWorkerNonceBytes        = 256
	ownerPageSecretBytes            = 32
	ownerWorkerSocketEntropyChars   = 24
	ownerOpaqueEntropyBytes         = 16
	ownerCursorVersion              = 2
	ownerCursorGenerationStart      = 1
	ownerCursorGenerationEnd        = 9
	ownerCursorPayloadBytes         = 13
	ownerCursorLengthBytes          = 8
	ownerCursorPageSizeBytes        = 4
)
