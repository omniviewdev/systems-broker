// Package nativelog defines bounds shared by native log dispatch and the wire.
package nativelog

import (
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

const (
	Probe                 = "native.logs"
	MaxRequestBytes       = 1024
	MaxSources            = 256
	MaxDiscoveryBytes     = 256 << 10
	MaxSubscriptions      = 4
	MaxBatchBytes         = 64 << 10
	MaxBatchEntries       = 32
	MaxHistoryEntries     = 200
	DefaultHistoryEntries = 100
	MaxHistoryWindow      = 15 * time.Minute
	MaxHistoryBytes       = MaxBatchBytes
	MaxInitialTailEntries = 100
	MaxMessageBytes       = 8 << 10
	MaxSourceIDBytes      = 512
	MinResponseBytes      = MaxSourceIDBytes + 128
	MaxFieldBytes         = 512
	DefaultLease          = 5 * time.Minute
	MaxLease              = 15 * time.Minute
	MaxEntriesPerSecond   = 1000
	MaxBytesPerSecond     = 1 << 20

	requestField = 25
	// Envelope fields of Request and Batch that a log message may carry besides its payload.
	requestProbeField     = 1
	requestOperationField = 2
	requestTimeoutField   = 12
	batchInstanceField    = 6
	BatchSourcesField     = 25
	BatchLogField         = 26
	BatchHistoryField     = 27

	JournalID  = "journal"
	UnifiedID  = "unified"
	UnitPrefix = "unit:"
)

// Limits reports the log limits. The batch size is broker policy, so an oversize value is capped.
func Limits(batchBytes int) *v1.LogLimits {
	batchBytes = min(max(batchBytes, 0), math.MaxUint32)
	return &v1.LogLimits{
		MaxSources: MaxSources, MaxSubscriptions: MaxSubscriptions,
		MaxBatchBytes: uint32(batchBytes), MaxBatchEntries: MaxBatchEntries, MaxMessageBytes: MaxMessageBytes,
		DefaultLeaseMs: uint32(DefaultLease / time.Millisecond), MaxLeaseMs: uint32(MaxLease / time.Millisecond),
		MaxEntriesPerSecond: MaxEntriesPerSecond, MaxBytesPerSecond: MaxBytesPerSecond,
	}
}

func Lease(request *v1.LogSubscribeRequest) time.Duration {
	if request.GetLeaseMs() == 0 {
		return DefaultLease
	}
	return time.Duration(request.GetLeaseMs()) * time.Millisecond
}

func ValidRequest(request *v1.Request, size int) bool {
	if request.GetProbe() != Probe || request.GetOperation() != v1.Operation_OPERATION_LOGS ||
		size > MaxRequestBytes || !knownEnvelope(request.ProtoReflect(), requestField, requestProbeField, requestOperationField, requestTimeoutField) {
		return false
	}
	logs := request.GetLogs()
	if logs == nil || len(logs.ProtoReflect().GetUnknown()) != 0 {
		return false
	}
	switch operation := logs.GetOperation().(type) {
	case *v1.LogRequest_Sources:
		return operation != nil && operation.Sources != nil && len(operation.Sources.ProtoReflect().GetUnknown()) == 0
	case *v1.LogRequest_Subscribe:
		return operation != nil && ValidSubscribe(operation.Subscribe)
	case *v1.LogRequest_History:
		return operation != nil && ValidHistoryRequest(operation.History)
	default:
		return false
	}
}

func ValidSubscribe(request *v1.LogSubscribeRequest) bool {
	return request != nil && len(request.ProtoReflect().GetUnknown()) == 0 &&
		validSourceID(request.GetSourceId()) && Lease(request) <= MaxLease &&
		request.GetStartMode() >= v1.LogStartMode_LOG_START_MODE_UNSPECIFIED &&
		request.GetStartMode() <= v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW
}

func HistoryEntries(request *v1.LogHistoryRequest) int {
	if request.GetMaxEntries() == 0 {
		return DefaultHistoryEntries
	}
	return int(request.GetMaxEntries())
}

func ValidHistoryRequest(request *v1.LogHistoryRequest) bool {
	start, end := request.GetStartUnixNano(), request.GetEndUnixNano()
	unit := request.GetSystemdUnit()
	return request != nil && len(request.ProtoReflect().GetUnknown()) == 0 &&
		start > 0 && end > start && end-start <= int64(MaxHistoryWindow) &&
		request.GetMaxEntries() <= MaxHistoryEntries && (unit == "" || servicecontrol.IsExactServiceUnit(unit))
}

func HasRequest(request *v1.Request) bool {
	return request != nil && (request.GetLogs() != nil || request.GetProbe() == Probe ||
		hasOpaqueField(request.ProtoReflect().GetUnknown(), requestField, requestField))
}

func HasBatch(batch *v1.Batch) bool {
	return batch != nil && (batch.GetLogs() != nil || batch.GetLogSources() != nil ||
		batch.GetLogHistory() != nil || hasOpaqueField(batch.ProtoReflect().GetUnknown(), BatchSourcesField, BatchHistoryField))
}

func hasOpaqueField(raw []byte, first, last protowire.Number) bool {
	for len(raw) != 0 {
		field, _, n := protowire.ConsumeField(raw)
		if n < 0 || field >= first && field <= last {
			return true
		}
		raw = raw[n:]
	}
	return false
}

func knownEnvelope(
	message protoreflect.Message,
	payload protoreflect.FieldNumber,
	fields ...protoreflect.FieldNumber,
) bool {
	if len(message.GetUnknown()) != 0 {
		return false
	}
	valid := true
	message.Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		if field.Number() == payload {
			return true
		}
		for _, allowed := range fields {
			if field.Number() == allowed {
				return true
			}
		}
		valid = false
		return false
	})
	return valid
}

// validLabel accepts bounded text without control characters.
func validLabel(s string) bool {
	return validText(s, MaxFieldBytes) && strings.IndexFunc(s, unicode.IsControl) == -1
}

// validSourceID accepts a bounded source ID without control characters.
func validSourceID(s string) bool {
	return validLabel(s) && len(s) <= MaxSourceIDBytes
}

func validText(s string, maxBytes int) bool { return len(s) <= maxBytes && utf8.ValidString(s) }

func ValidSources(result *v1.LogSourcesResult) bool {
	if result == nil || len(result.ProtoReflect().GetUnknown()) != 0 || len(result.GetSources()) > MaxSources {
		return false
	}
	seen := make(map[string]struct{}, len(result.GetSources()))
	for _, source := range result.GetSources() {
		if !validSource(source) {
			return false
		}
		if _, duplicate := seen[source.GetId()]; duplicate {
			return false
		}
		seen[source.GetId()] = struct{}{}
	}
	return true
}

func validSource(source *v1.LogSource) bool {
	if source == nil || len(source.ProtoReflect().GetUnknown()) != 0 ||
		source.GetId() == "" || !validSourceID(source.GetId()) ||
		source.GetLabel() == "" || !validLabel(source.GetLabel()) ||
		!validLabel(source.GetNativeName()) ||
		!validLabel(source.GetReason()) || !validLabel(source.GetRemediation()) ||
		source.GetStatus() < v1.CapabilityStatus_AVAILABLE || source.GetStatus() > v1.CapabilityStatus_CAP_API_MISSING {
		return false
	}
	tail := source.GetInitialTailEntries()
	if tail != 0 && (tail != MaxInitialTailEntries || source.GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL ||
		source.GetStatus() != v1.CapabilityStatus_AVAILABLE && source.GetStatus() != v1.CapabilityStatus_DEGRADED) {
		return false
	}
	switch source.GetKind() {
	case v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL, v1.LogSourceKind_LOG_SOURCE_KIND_KERNEL,
		v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED:
		return true
	case v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT, v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED_SUBSYSTEM:
		return source.GetNativeName() != ""
	case v1.LogSourceKind_LOG_SOURCE_KIND_UNSPECIFIED:
	}
	return false
}

func ValidDiscoveryResponse(batch *v1.Batch, size int) bool {
	result := batch.GetLogSources()
	return size <= MaxDiscoveryBytes && knownEnvelope(batch.ProtoReflect(), BatchSourcesField, batchInstanceField) &&
		validLimits(result.GetLimits()) && len(result.GetSources()) <= int(result.GetLimits().GetMaxSources()) &&
		ValidSources(result)
}

func validLimits(limits *v1.LogLimits) bool {
	return limits != nil && len(limits.ProtoReflect().GetUnknown()) == 0 &&
		limits.GetMaxSources() > 0 && limits.GetMaxSources() <= MaxSources &&
		limits.GetMaxSubscriptions() > 0 && limits.GetMaxSubscriptions() <= MaxSubscriptions &&
		limits.GetMaxBatchBytes() > 0 && limits.GetMaxBatchBytes() <= MaxBatchBytes &&
		limits.GetMaxBatchEntries() > 0 && limits.GetMaxBatchEntries() <= MaxBatchEntries &&
		limits.GetMaxMessageBytes() > 0 && limits.GetMaxMessageBytes() <= MaxMessageBytes &&
		limits.GetDefaultLeaseMs() > 0 && limits.GetDefaultLeaseMs() <= limits.GetMaxLeaseMs() &&
		limits.GetMaxLeaseMs() <= uint32(MaxLease/time.Millisecond) &&
		limits.GetMaxEntriesPerSecond() > 0 && limits.GetMaxEntriesPerSecond() <= MaxEntriesPerSecond &&
		limits.GetMaxBytesPerSecond() > 0 && limits.GetMaxBytesPerSecond() <= MaxBytesPerSecond &&
		(limits.GetMaxHistoryEntries() == 0) == (limits.GetMaxHistoryWindowMs() == 0) &&
		limits.GetMaxHistoryEntries() <= MaxHistoryEntries && limits.GetMaxHistoryWindowMs() <= uint32(MaxHistoryWindow/time.Millisecond)
}

func ValidHistoryResponse(batch *v1.Batch, size int, request *v1.LogHistoryRequest) bool {
	if size > MaxHistoryBytes || !knownEnvelope(batch.ProtoReflect(), BatchHistoryField, batchInstanceField) {
		return false
	}
	result := batch.GetLogHistory()
	if result == nil || len(result.ProtoReflect().GetUnknown()) != 0 ||
		result.GetStartUnixNano() != request.GetStartUnixNano() || result.GetEndUnixNano() != request.GetEndUnixNano() ||
		len(result.GetEntries()) > HistoryEntries(request) {
		return false
	}
	source, unit := result.GetSource(), request.GetSystemdUnit()
	if !validSource(source) || source.GetStatus() != v1.CapabilityStatus_AVAILABLE || source.GetNativeName() != unit {
		return false
	}
	if unit == "" {
		if (source.GetId() != JournalID || source.GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_JOURNAL) &&
			(source.GetId() != UnifiedID || source.GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_UNIFIED) {
			return false
		}
	} else if source.GetId() != UnitPrefix+unit || source.GetKind() != v1.LogSourceKind_LOG_SOURCE_KIND_SYSTEMD_UNIT {
		return false
	}
	for _, entry := range result.GetEntries() {
		stamp := entry.GetTimestampUnixNano()
		if !validEntry(entry) || stamp < result.GetStartUnixNano() || stamp > result.GetEndUnixNano() ||
			unit != "" && entry.GetUnit() != unit {
			return false
		}
	}
	return true
}

// Stream verifies that the initial start and every batch refer to one exact source.
// The owner serializes access. The empty requested source is resolved only by Started.
type Stream struct {
	SourceID  string
	StartMode v1.LogStartMode
	started   bool
}

func (s *Stream) Accept(batch *v1.LogBatch) bool {
	if batch == nil || len(batch.ProtoReflect().GetUnknown()) != 0 ||
		batch.GetSourceId() == "" || !validSourceID(batch.GetSourceId()) ||
		s.SourceID != "" && batch.GetSourceId() != s.SourceID || batch.GetStarted() == s.started {
		return false
	}
	entries := batch.GetEntries()
	if !s.started {
		tail := batch.GetInitialTailEntries()
		if len(entries) != 0 || tail != 0 && tail != MaxInitialTailEntries ||
			s.StartMode == v1.LogStartMode_LOG_START_MODE_LIVE && tail != 0 ||
			s.StartMode == v1.LogStartMode_LOG_START_MODE_RECENT_THEN_FOLLOW && tail == 0 {
			return false
		}
		s.SourceID = batch.GetSourceId()
		s.started = true
		return true
	}
	if len(entries) == 0 || len(entries) > MaxBatchEntries || batch.GetInitialTailEntries() != 0 {
		return false
	}
	for _, entry := range entries {
		if !validEntry(entry) {
			return false
		}
	}
	return true
}

func (s *Stream) AcceptResponse(batch *v1.Batch, size int) bool {
	return size <= MaxBatchBytes && knownEnvelope(batch.ProtoReflect(), BatchLogField, batchInstanceField) &&
		s.Accept(batch.GetLogs())
}

func validEntry(entry *v1.LogEntry) bool {
	return entry != nil && len(entry.ProtoReflect().GetUnknown()) == 0 &&
		entry.GetSeverity() >= v1.LogSeverity_LOG_SEVERITY_UNSPECIFIED &&
		entry.GetSeverity() <= v1.LogSeverity_LOG_SEVERITY_EMERGENCY &&
		validText(entry.GetMessage(), MaxMessageBytes) &&
		(!entry.GetMessageOmitted() || entry.GetMessage() == "") &&
		validText(entry.GetRawLevel(), MaxFieldBytes) && validText(entry.GetIdentifier(), MaxFieldBytes) &&
		validText(entry.GetUnit(), MaxFieldBytes) && validText(entry.GetSubsystem(), MaxFieldBytes)
}
