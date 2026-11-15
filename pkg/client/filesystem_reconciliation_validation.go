package client

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	filesystemReconciliationVersion        = 2
	filesystemReconciliationMaxEntries     = 2048
	filesystemReconciliationMaxStateBytes  = 512 << 10
	filesystemReconciliationMaxRecords     = 8192
	filesystemReconciliationMaxInspections = 4096
	filesystemReconciliationMaxNativeCalls = 16384
	filesystemReconciliationMaxElapsedMS   = 2000
	filesystemReconciliationMaxPasses      = 2
	filesystemReconciliationMaxPageEntries = 512
)

func filesystemReconciliationRequestLimits(
	request *v1.FilesystemObserveRequest,
) (*v1.FilesystemReconciliationLimits, error) {
	if request == nil || request.GetContractVersion() != filesystemReconciliationVersion ||
		request.GetReconciliation() == nil || len(request.ProtoReflect().GetUnknown()) != 0 ||
		!validFilesystemObservationTarget(request.GetTarget()) || proto.Size(request) > filesystemMaxResultBytes {
		return nil, invalidFilesystemRequest("invalid filesystem reconciliation request")
	}
	options := request.GetReconciliation()
	if options.GetProjection() != v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES ||
		len(options.ProtoReflect().GetUnknown()) != 0 ||
		options.GetMaxEntries() > filesystemReconciliationMaxEntries ||
		options.GetMaxStateBytes() > filesystemReconciliationMaxStateBytes ||
		options.GetMaxRecords() > filesystemReconciliationMaxRecords ||
		options.GetMaxInspections() > filesystemReconciliationMaxInspections ||
		options.GetMaxNativeCalls() > filesystemReconciliationMaxNativeCalls ||
		options.GetMaxElapsedMs() > filesystemReconciliationMaxElapsedMS ||
		options.GetMaxPasses() > filesystemReconciliationMaxPasses {
		return nil, invalidFilesystemRequest("invalid filesystem reconciliation projection or limits")
	}
	return &v1.FilesystemReconciliationLimits{
		MaxEntries: filesystemReconciliationDefault(options.GetMaxEntries(), filesystemReconciliationMaxEntries),
		MaxStateBytes: filesystemReconciliationDefault(
			options.GetMaxStateBytes(),
			filesystemReconciliationMaxStateBytes,
		),
		MaxRecords: filesystemReconciliationDefault(options.GetMaxRecords(), filesystemReconciliationMaxRecords),
		MaxInspections: filesystemReconciliationDefault(
			options.GetMaxInspections(),
			filesystemReconciliationMaxInspections,
		),
		MaxNativeCalls: filesystemReconciliationDefault(
			options.GetMaxNativeCalls(),
			filesystemReconciliationMaxNativeCalls,
		),
		MaxElapsedMs: filesystemReconciliationDefault(
			options.GetMaxElapsedMs(),
			filesystemReconciliationMaxElapsedMS,
		),
		MaxPasses: filesystemReconciliationDefault(options.GetMaxPasses(), filesystemReconciliationMaxPasses),
	}, nil
}

func filesystemReconciliationDefault(value, fallback uint32) uint32 {
	if value == 0 {
		return fallback
	}
	return value
}

func validFilesystemReconciliationLimits(limits, requested *v1.FilesystemReconciliationLimits) bool {
	return limits != nil && requested != nil && len(limits.ProtoReflect().GetUnknown()) == 0 &&
		limits.GetMaxEntries() > 0 && limits.GetMaxEntries() <= requested.GetMaxEntries() &&
		limits.GetMaxStateBytes() > 0 && limits.GetMaxStateBytes() <= requested.GetMaxStateBytes() &&
		limits.GetMaxRecords() > 0 && limits.GetMaxRecords() <= requested.GetMaxRecords() &&
		limits.GetMaxInspections() > 0 && limits.GetMaxInspections() <= requested.GetMaxInspections() &&
		limits.GetMaxNativeCalls() > 0 && limits.GetMaxNativeCalls() <= requested.GetMaxNativeCalls() &&
		limits.GetMaxElapsedMs() > 0 && limits.GetMaxElapsedMs() <= requested.GetMaxElapsedMs() &&
		limits.GetMaxPasses() > 0 && limits.GetMaxPasses() <= requested.GetMaxPasses()
}

func validFilesystemReconciliationEntry(entry *v1.FilesystemEntry, encoding v1.FilesystemNameEncoding) bool {
	return validFilesystemEntry(entry, encoding, false, false) &&
		validFilesystemComponent(encoding, entry.GetName()) &&
		len(entry.ProtoReflect().GetUnknown()) == 0
}

func validFilesystemReconciliationUpdate(observation *v1.FilesystemObservation) bool {
	switch update := observation.GetUpdate().(type) {
	case *v1.FilesystemObservation_Ready:
		return update != nil && update.Ready != nil && len(update.Ready.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_DirectoryDirty:
		return update != nil && update.DirectoryDirty != nil &&
			len(update.DirectoryDirty.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_ReconciliationStart:
		return update != nil && update.ReconciliationStart != nil &&
			len(update.ReconciliationStart.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_ReconciliationEntries:
		return update != nil && update.ReconciliationEntries != nil &&
			len(update.ReconciliationEntries.ProtoReflect().GetUnknown()) == 0
	case *v1.FilesystemObservation_ReconciliationEnd:
		return update != nil && update.ReconciliationEnd != nil &&
			len(update.ReconciliationEnd.ProtoReflect().GetUnknown()) == 0
	default:
		return false
	}
}

func filesystemReconciliationLimit() error {
	return &Error{
		Code:    v1.Code_RESOURCE_EXHAUSTED,
		Message: "filesystem reconciliation state exceeds negotiated bounds",
	}
}
