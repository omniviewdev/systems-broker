package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	capabilitiesProbeID = "capabilities"
	diagnosticsProbeID  = "diagnostics"
	processesProbeID    = "processes"
	processControlID    = "process.control"
	processDetailID     = "process-detail"
	filesystemProbeID   = "filesystem"
	filesystemObserveID = "filesystem.observe"
	serviceControlID    = "service.control"
	packageManagementID = "packages.management"
	pollingSource       = "polling"
	eventSourceMode     = "event"
)

const (
	defaultMaxGroups         = 16
	defaultMaxSubscriptions  = 32
	defaultMaxSnapshotBytes  = 32 << 20
	defaultMinInterval       = 250 * time.Millisecond
	defaultCollectionTimeout = 5 * time.Second
	defaultHistoryRecords    = 1024
	defaultHistoryBytes      = 512 << 10
	defaultHistoryAge        = time.Minute
	defaultPageRecords       = 256
	defaultWatchInterval     = time.Second
)

const (
	maxGroups            = 128
	maxSubscriptions     = 256
	minSnapshotBytes     = 1024
	minSamplingInterval  = 50 * time.Millisecond
	minCollectionTimeout = time.Millisecond
	collectionWorkers    = 4
	actionWorkers        = 4
	builtinProbeCount    = 2
	instanceNonceBytes   = 16
	schedulerInterval    = 25 * time.Millisecond
	idleGroupLifetime    = time.Minute
	pollingQueueDepth    = 1
	eventQueueDepth      = 8
)

const (
	maxBatchBytes            = 512 << 10
	maxNativeSnapshotBytes   = 8 << 20
	maxSnapshotRecords       = 65536
	maxChunkRecords          = 128
	maxPageRecords           = 4096
	maxReplayBatches         = 4096
	maxProbeIDBytes          = 128
	maxIdentityBytes         = 1024
	maxCursorBytes           = 2048
	maxInstanceIDBytes       = 128
	maxSourceGenerationBytes = 128
	maxEnrichmentFields      = 16
	maxEnrichmentBytes       = 64
	maxRequestIntervalMs     = 60000
	maxFilterPort            = 65535
	maxFilterAddressBytes    = 128
	maxFilterProtocolBytes   = 16
	maxFilterStateBytes      = 64
	maxNamespaceBytes        = 256
	decimalBase              = 10
	pidBits                  = 32
)

const (
	// Batch scalar fields use one-byte tags. A uint64 sequence needs at most ten value bytes.
	maxSequenceFieldBytes = 11
	maxKindFieldBytes     = 2
	maxCursorFieldBytes   = maxCursorBytes + 3
	maxRecordFrameReserve = maxSequenceFieldBytes + maxKindFieldBytes + maxCursorFieldBytes
)

func applyOptionDefaults(options *Options) {
	if options.MaxGroups == 0 {
		options.MaxGroups = defaultMaxGroups
	}
	if options.MaxSubscriptions == 0 {
		options.MaxSubscriptions = defaultMaxSubscriptions
	}
	if options.MaxSnapshotBytes == 0 {
		options.MaxSnapshotBytes = defaultMaxSnapshotBytes
	}
	if options.MinInterval == 0 {
		options.MinInterval = defaultMinInterval
	}
	if options.CollectionTimeout == 0 {
		options.CollectionTimeout = defaultCollectionTimeout
	}
	if options.History.MaxRecords == 0 {
		options.History.MaxRecords = defaultHistoryRecords
	}
	if options.History.MaxBytes == 0 {
		options.History.MaxBytes = defaultHistoryBytes
	}
	if options.History.MaxAge == 0 {
		options.History.MaxAge = defaultHistoryAge
	}
}

func validateOptions(options *Options) error {
	validCounts := options.MaxGroups >= 1 && options.MaxGroups <= maxGroups &&
		options.MaxSubscriptions >= 1 && options.MaxSubscriptions <= maxSubscriptions
	validBudgets := options.MaxSnapshotBytes >= minSnapshotBytes &&
		options.MinInterval >= minSamplingInterval && options.CollectionTimeout >= minCollectionTimeout
	if !validCounts || !validBudgets {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid runtime limits")
	}
	if err := validatePackageManagementPolicy(options); err != nil {
		return err
	}

	return nil
}

func validate(q *v1.Request) error {
	if q == nil {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "request is required")
	}
	if q.GetOperation() == v1.Operation_OPERATION_LOGS {
		return validateRequestDomain(q)
	}
	if q.GetProbe() == "" || !validRequestText(q) || !validRequestLimits(q) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "request exceeds limits")
	}
	if q.GetOperation() < v1.Operation_LIST || q.GetOperation() > v1.Operation_OPERATION_COLLECTION_POLICY {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "unknown operation")
	}
	if err := validateRequestDomain(q); err != nil {
		return err
	}
	return validateRequestSelectors(q)
}

// validateRequestSelectors checks the selector fields once the domain accepts the request.
func validateRequestSelectors(q *v1.Request) error {
	if q.GetCapabilityDeclaration() &&
		(q.GetProbe() != capabilitiesProbeID || q.GetOperation() != v1.Operation_GET || q.GetId() == "" ||
			q.GetLimit() != 0 || q.GetCursor() != "" || len(q.GetFields()) != 0 || q.GetFilter() != nil ||
			q.GetAction() != nil || q.GetIntervalMs() != 0) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "declarations require one unfiltered capability GET")
	}
	if q.GetRequireFresh() && (q.GetOperation() != v1.Operation_LIST && q.GetOperation() != v1.Operation_WATCH ||
		q.GetCursor() != "" || resumeRequest(q)) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "fresh polling requires a new LIST or WATCH")
	}
	for _, field := range q.GetFields() {
		if !validText(field, maxEnrichmentBytes) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid enrichment field")
		}
	}
	if !validFilter(q.GetFilter()) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid filter")
	}
	if q.GetFilter().GetResourceGroups() != nil && q.GetProbe() != linuxcgroup.Probe {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "resource group selection is only for %s", linuxcgroup.Probe)
	}
	if q.GetFilter().GetCgroupSubtree() != "" && q.GetProbe() != processesProbeID {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "cgroup subtree selection is only for %s", processesProbeID)
	}
	if !validProcessRef(q.GetAction().GetProcess()) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid process identity")
	}
	if q.GetOperation() != v1.Operation_HISTORY && q.GetOperation() != v1.Operation_WATCH &&
		resumeRequest(q) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "resume only applies to watch/history")
	}

	return nil
}

// requestDomain describes a payload that only its dedicated operation may carry.
type requestDomain struct {
	operation v1.Operation
	// validate checks a request that names the operation.
	validate func(*v1.Request) error
	// carried reports a payload or probe that belongs to the domain.
	carried func(*v1.Request) bool
	// misuse is the rejection for a payload outside the dedicated operation.
	misuse string
	// others optionally checks requests that neither name the operation nor carry the payload.
	others func(*v1.Request) error
}

// requestDomains are checked in order. A domain that claims the operation or
// finds its payload ends validation, so earlier domains hide later ones.
func requestDomains() [8]requestDomain {
	return [...]requestDomain{
		collectionPolicyDomain(),
		{
			v1.Operation_OPERATION_LOGS,
			func(q *v1.Request) error {
				if !nativelog.ValidRequest(q, proto.Size(q)) {
					return extension.Status(
						v1.Code_INVALID_ARGUMENT, "native logs require one dedicated bounded operation",
					)
				}
				return nil
			},
			nativelog.HasRequest,
			"native logs require their dedicated operation",
			nil,
		},
		{
			v1.Operation_OPERATION_SERVICE_PROCESSES,
			func(q *v1.Request) error {
				if !serviceprocesses.ValidRequest(q, proto.Size(q)) {
					return extension.Status(
						v1.Code_INVALID_ARGUMENT,
						"service processes require a dedicated request for one exact native service",
					)
				}
				return nil
			},
			func(q *v1.Request) bool {
				return q.GetServiceProcesses() != nil || q.GetProbe() == serviceprocesses.Probe ||
					opaqueDomainField(q.ProtoReflect().GetUnknown(), serviceprocesses.RequestField)
			},
			"service processes require their dedicated operation",
			nil,
		},
		{
			v1.Operation_OPERATION_PROCESS_ICONS,
			func(q *v1.Request) error {
				if !processicon.ValidRequest(q, proto.Size(q)) {
					return extension.Status(
						v1.Code_INVALID_ARGUMENT,
						"process icons require distinct opaque keys in a dedicated unary request",
					)
				}
				return nil
			},
			func(q *v1.Request) bool {
				return q.GetProcessIcons() != nil || q.GetProbe() == processicon.Probe ||
					opaqueDomainField(q.ProtoReflect().GetUnknown(), processicon.RequestField)
			},
			"process icons require their dedicated operation",
			func(q *v1.Request) error {
				if processicon.Requested(q) &&
					(q.GetProbe() != processesProbeID || q.GetOperation() != v1.Operation_WATCH || resumeRequest(q)) {
					return extension.Status(v1.Code_INVALID_ARGUMENT, "icon keys require a fresh process watch")
				}
				return nil
			},
		},
		{
			v1.Operation_OPERATION_PROCESS_INVENTORY,
			validateProcessInventoryDomain,
			func(q *v1.Request) bool {
				return q.GetProcessInventory() != nil || q.GetProbe() == processinventory.Probe ||
					opaqueDomainField(q.ProtoReflect().GetUnknown(), processInventoryRequestField)
			},
			"process inventory requires its dedicated operation",
			nil,
		},
		{
			v1.Operation_OPERATION_PROCESS_DETAIL,
			validateProcessDetailDomain,
			func(q *v1.Request) bool {
				return q.GetProcessDetail() != nil || q.GetProbe() == processDetailID ||
					opaqueDomainField(q.ProtoReflect().GetUnknown(), processDetailRequestField)
			},
			"process detail requires its dedicated operation",
			nil,
		},
		{
			v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
			validatePackageManagementDomain,
			func(q *v1.Request) bool {
				return q.GetPackageManagement() != nil || q.GetProbe() == packageManagementID ||
					opaqueDomainField(q.ProtoReflect().GetUnknown(), packageManagementRequestField)
			},
			"package management payload requires its dedicated operation",
			nil,
		},
		{
			v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
			validateFilesystemObservationDomain,
			func(q *v1.Request) bool {
				return q.GetFilesystemObserve() != nil || q.GetProbe() == filesystemObserveID
			},
			"filesystem observation payload requires observation operation",
			nil,
		},
	}
}

func validateRequestDomain(q *v1.Request) error {
	domains := requestDomains()
	for i := range domains {
		domain := &domains[i]
		if q.GetOperation() == domain.operation {
			return domain.validate(q)
		}
		if domain.carried(q) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "%s", domain.misuse)
		}
		if domain.others != nil {
			if err := domain.others(q); err != nil {
				return err
			}
		}
	}
	return validateManagementDomain(q)
}

// validateManagementDomain checks the filesystem and service control operations
// and rejects their payloads on any other operation.
func validateManagementDomain(q *v1.Request) error {
	if q.GetOperation() == v1.Operation_OPERATION_FILESYSTEM {
		if q.GetProbe() != filesystemProbeID || q.GetFilesystem() == nil ||
			q.GetServiceControl() != nil || hasTelemetrySelectors(q) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem request contains incompatible selectors")
		}
		return nil
	}
	if q.GetOperation() == v1.Operation_OPERATION_SERVICE_CONTROL {
		if q.GetProbe() != serviceControlID || q.GetServiceControl() == nil ||
			q.GetFilesystem() != nil || hasTelemetrySelectors(q) {
			return extension.Status(v1.Code_INVALID_ARGUMENT, "service control request contains incompatible selectors")
		}
		return nil
	}
	if q.GetFilesystem() != nil || q.GetProbe() == filesystemProbeID {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem payload requires filesystem operation")
	}
	if q.GetServiceControl() != nil || q.GetProbe() == serviceControlID {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "service control payload requires service control operation")
	}
	return nil
}

func validateFilesystemObservationDomain(q *v1.Request) error {
	if q.GetProbe() != filesystemObserveID || !validFilesystemObserveRequest(q.GetFilesystemObserve()) ||
		q.GetFilesystem() != nil || q.GetServiceControl() != nil || hasTelemetrySelectors(q) ||
		len(q.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem observation contains incompatible selectors or version",
		)
	}
	return nil
}

func validFilesystemObserveRequest(request *v1.FilesystemObserveRequest) bool {
	if request == nil || len(request.ProtoReflect().GetUnknown()) != 0 ||
		!validFilesystemObservationTarget(request.GetTarget()) {
		return false
	}
	options := request.GetReconciliation()
	switch request.GetContractVersion() {
	case filesystemObservationVersionInvalidation:
		return options == nil
	case filesystemObservationVersionReconciliation:
		return options != nil && len(options.ProtoReflect().GetUnknown()) == 0 &&
			options.GetProjection() ==
				v1.FilesystemReconciliationProjection_FILESYSTEM_RECONCILIATION_PROJECTION_NAMES_AND_TYPES
	default:
		return false
	}
}

func validFilesystemObservationTarget(target *v1.FilesystemTarget) bool {
	return target != nil && target.GetRoot() != nil && target.GetPath() != nil &&
		len(target.ProtoReflect().GetUnknown()) == 0 &&
		len(target.GetRoot().ProtoReflect().GetUnknown()) == 0 &&
		len(target.GetPath().ProtoReflect().GetUnknown()) == 0
}

func hasTelemetrySelectors(q *v1.Request) bool {
	return q.GetId() != "" || q.GetLimit() != 0 || q.GetCursor() != "" ||
		q.GetIntervalMs() != 0 || len(q.GetFields()) != 0 ||
		q.GetFilter() != nil || q.GetAction() != nil || resumeRequest(q)
}

func validRequestText(q *v1.Request) bool {
	return validText(q.GetProbe(), maxProbeIDBytes) && validText(q.GetId(), maxIdentityBytes) &&
		validText(q.GetCursor(), maxCursorBytes) && validText(q.GetInstanceId(), maxInstanceIDBytes) &&
		validText(q.GetSourceGeneration(), maxSourceGenerationBytes)
}

func validRequestLimits(q *v1.Request) bool {
	return len(q.GetFields()) <= maxEnrichmentFields && q.GetLimit() <= maxPageRecords &&
		q.GetTimeoutMs() <= protocol.MaxRequestTimeoutMs && q.GetIntervalMs() <= maxRequestIntervalMs
}

func validFilter(filter *v1.Filter) bool {
	return filter.GetPort() <= maxFilterPort && validText(filter.GetAddress(), maxFilterAddressBytes) &&
		validText(filter.GetProtocol(), maxFilterProtocolBytes) &&
		validText(filter.GetState(), maxFilterStateBytes) && validText(filter.GetNamespace(), maxNamespaceBytes) &&
		(filter.GetResourceGroups() == nil || linuxcgroup.ValidSelection(filter.GetResourceGroups())) &&
		(filter.GetCgroupSubtree() == "" || linuxcgroup.ValidSubtree(filter.GetCgroupSubtree()))
}

func validProcessRef(ref *v1.ProcessRef) bool {
	return validText(ref.GetHostId(), maxInstanceIDBytes) && validText(ref.GetBootId(), maxInstanceIDBytes) &&
		validText(ref.GetNamespace(), maxNamespaceBytes)
}

func validText(value string, maximum int) bool {
	return len(value) <= maximum && utf8.ValidString(value)
}

func requestInterval(q *v1.Request) time.Duration {
	return time.Duration(q.GetIntervalMs()) * time.Millisecond
}

func requestTimeout(q *v1.Request) time.Duration {
	return time.Duration(q.GetTimeoutMs()) * time.Millisecond
}

func defaultLimit(limit uint32) uint32 {
	if limit == 0 {
		return defaultPageRecords
	}

	return limit
}

// canonical keeps collection-affecting presence, filters, and enrichment fields.
// An empty key denotes a request that cannot be encoded as valid protobuf.
func canonical(q *v1.Request) (string, *v1.Request) {
	request := proto.CloneOf(q)
	request.Operation = v1.Operation_LIST
	request.Id = ""
	request.Limit = 0
	request.Cursor = ""
	request.IntervalMs = 0
	request.AfterSequence = 0
	request.InstanceId = ""
	request.SourceGeneration = ""
	request.Action = nil
	request.TimeoutMs = 0
	request.RequireFresh = false
	slices.Sort(request.GetFields())
	request.Fields = slices.Compact(request.GetFields())

	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(request)
	if err != nil {
		return "", request
	}
	hash := sha256.Sum256(raw)

	return hex.EncodeToString(hash[:]), request
}

func resumeRequest(q *v1.Request) bool {
	return q.GetOperation() == v1.Operation_HISTORY || q.GetAfterSequence() != 0 ||
		q.GetInstanceId() != "" || q.GetSourceGeneration() != ""
}

func canonicalSource(q *v1.Request, nativeEvents bool) (string, string, *v1.Request) {
	key, request := canonical(q)
	queryKey := key
	if nativeEvents && key != "" {
		request.Limit = q.GetLimit()
		request.IntervalMs = q.GetIntervalMs()
		key += ":" + strconv.FormatUint(uint64(q.GetLimit()), decimalBase) +
			":" + strconv.FormatUint(uint64(q.GetIntervalMs()), decimalBase)
	}

	return key, queryKey, request
}

func isEventSource(probe extension.Probe) bool {
	_, ok := probe.(extension.EventProbe)

	return ok && probe.Descriptor().GetMode() == eventSourceMode
}
