package runtime

import (
	"context"
	goruntime "runtime"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/nativelog"
	platformlogs "github.com/omniviewdev/systems-broker/internal/platform/logs"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxLogDiscoveries    = 4
	maxLogHistoryReaders = 2
	logDiscoveryTimeout  = 2 * time.Second
	logHistoryTimeout    = 3 * time.Second
)

func (r *Runtime) handleLogs(ctx context.Context, request *v1.LogRequest, emit func(*v1.Batch) error) error {
	if !r.opts.AllowLogs {
		return extension.Status(v1.Code_POLICY_DENIED, "native logs disabled by server policy")
	}

	subscribe := request.GetSubscribe()
	history := request.GetHistory()
	workers, timeout := r.logDiscoveries, min(r.opts.CollectionTimeout, logDiscoveryTimeout)
	budget := logResponseBudget(ctx, nativelog.MaxDiscoveryBytes)
	if subscribe != nil {
		workers, timeout = r.logSubscriptions, nativelog.Lease(subscribe)
		budget = min(budget, nativelog.MaxBatchBytes)
	} else if history != nil {
		workers, timeout = r.logHistoryReaders, min(r.opts.CollectionTimeout, logHistoryTimeout)
		budget = min(budget, nativelog.MaxHistoryBytes)
	}
	if budget < nativelog.MinResponseBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "connection response budget is too small for native logs")
	}
	if err := r.acquireNativeWork(workers, "native log reader concurrency limit"); err != nil {
		return err
	}
	defer func() {
		<-workers
		r.wg.Done()
	}()

	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stopClosing := context.AfterFunc(r.ctx, cancel)
	defer stopClosing()
	// The transport owns its send context. A lease must also unblock emit at zero credit.
	stopAbort := context.AfterFunc(readCtx, func() { extension.AbortResponse(ctx, readCtx.Err()) })
	defer stopAbort()

	if history != nil {
		// Reserve the instance ID and the fixed history field's tag and length.
		batch := &v1.Batch{InstanceId: r.instance}
		payloadBudget := budget - proto.Size(batch) - protowire.SizeTag(nativelog.BatchHistoryField) -
			protowire.SizeVarint(uint64(budget))
		result, err := platformlogs.History(readCtx, history, payloadBudget)
		if cancelled := readCtx.Err(); cancelled != nil {
			return cancelled
		}
		if err != nil {
			return err
		}
		batch.LogHistory = result
		if size := proto.Size(batch); size > budget || !nativelog.ValidHistoryResponse(batch, size, history) {
			return extension.Status(
				v1.Code_INTERNAL,
				"native log history returned an invalid scope, time window, or batch",
			)
		}
		return emit(batch)
	}

	if subscribe == nil {
		sources, err := platformlogs.Discover(readCtx)
		if err != nil {
			return err
		}
		if errErr := readCtx.Err(); errErr != nil {
			return errErr
		}
		return emitLogSources(r.instance, sources, budget, emit)
	}

	publisher := logPublisher{
		ctx: readCtx, instance: r.instance, budget: budget, emit: emit,
		stream: nativelog.Stream{SourceID: subscribe.GetSourceId(), StartMode: subscribe.GetStartMode()},
	}
	defer publisher.close()
	err := platformlogs.Subscribe(readCtx, subscribe, publisher.publish)
	if cancelled := readCtx.Err(); cancelled != nil {
		return cancelled
	}
	if err == nil {
		return extension.Status(v1.Code_DATA_GAP, "native log source ended; reopen to follow new entries")
	}
	return err
}

func logResponseBudget(ctx context.Context, maxBytes int) int {
	if negotiated := extension.ResponseBudget(ctx); negotiated > 0 {
		return min(negotiated, maxBytes)
	}
	return maxBytes
}

func emitLogSources(instance string, sources *v1.LogSourcesResult, budget int, emit func(*v1.Batch) error) error {
	if !nativelog.ValidSources(sources) {
		return extension.Status(v1.Code_INTERNAL, "native log discovery returned an invalid source list")
	}
	sources.Limits = nativelog.Limits(min(budget, nativelog.MaxBatchBytes))
	batch := &v1.Batch{InstanceId: instance, LogSources: sources}
	if proto.Size(batch) <= budget {
		return emit(batch)
	}

	// Keep provider order and mark the result incomplete when connection limits truncate it.
	all := sources.GetSources()
	sources.Sources, sources.Incomplete = nil, true
	payload := proto.Size(sources)
	outer := proto.Size(batch) - protowire.SizeBytes(payload)
	count := 0
	for _, source := range all {
		payload += logItemWireSize(source)
		if outer+protowire.SizeBytes(payload) > budget {
			break
		}
		count++
	}
	if count == 0 {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native log source discovery exceeds response budget")
	}
	sources.Sources = all[:count:count]
	return emit(batch)
}

// LogSourcesResult.sources and LogBatch.entries both use a one-byte field tag.
func logItemWireSize(message proto.Message) int { return 1 + protowire.SizeBytes(proto.Size(message)) }

// logPublisher holds at most the provider's current native batch. Each send
// blocks until transport credit is available, then paces the next send.
type logPublisher struct {
	ctx      context.Context
	instance string
	budget   int
	emit     func(*v1.Batch) error
	stream   nativelog.Stream
	next     time.Time
	timer    *time.Timer
}

func (p *logPublisher) publish(logs *v1.LogBatch) error {
	if !p.stream.Accept(logs) {
		return extension.Status(v1.Code_INTERNAL, "native log reader returned an invalid batch or changed source")
	}
	batch := &v1.Batch{InstanceId: p.instance, Logs: logs}
	size := proto.Size(batch)
	if size > nativelog.MaxBatchBytes {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native log reader exceeded batch byte limit")
	}
	if size <= p.budget {
		return p.deliver(batch, size)
	}

	// Split in native order for smaller negotiated windows, without copying entries.
	entries := logs.GetEntries()
	header := proto.Size(&v1.LogBatch{SourceId: logs.GetSourceId()})
	outer := size - protowire.SizeBytes(proto.Size(logs))
	for len(entries) > 0 {
		payload := header
		count := 0
		for _, entry := range entries {
			n := logItemWireSize(entry)
			if outer+protowire.SizeBytes(payload+n) > p.budget {
				break
			}
			payload += n
			count++
		}
		if count == 0 {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native log entry exceeds negotiated response budget")
		}
		part := &v1.Batch{InstanceId: p.instance, Logs: &v1.LogBatch{
			SourceId: logs.GetSourceId(), Entries: entries[:count:count],
		}}
		if err := p.deliver(part, outer+protowire.SizeBytes(payload)); err != nil {
			return err
		}
		entries = entries[count:]
	}
	return nil
}

func (p *logPublisher) deliver(batch *v1.Batch, size int) error {
	if delay := time.Until(p.next); delay > 0 {
		if p.timer == nil {
			p.timer = time.NewTimer(delay)
		} else {
			p.timer.Reset(delay)
		}
		select {
		case <-p.ctx.Done():
			return p.ctx.Err()
		case <-p.timer.C:
		}
	}
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if err := p.emit(batch); err != nil {
		return err
	}
	entries := len(batch.GetLogs().GetEntries())
	if entries != 0 {
		spacing := max(time.Duration(entries)*time.Second/nativelog.MaxEntriesPerSecond,
			time.Duration(size)*time.Second/nativelog.MaxBytesPerSecond)
		p.next = time.Now().Add(spacing)
	}
	return nil
}

func (p *logPublisher) close() {
	if p.timer != nil {
		p.timer.Stop()
	}
}

func logCapability(allowed bool, batchBytes int) *v1.Capability {
	capability := &v1.Capability{Descriptor_: &v1.Descriptor{
		Id:          nativelog.Probe,
		Version:     builtinProbeVersion,
		Domain:      "logs",
		Description: "Discover native log sources, read a bounded history window, or follow a source live",
		Mode:        "live",
		Operations:  []v1.Operation{v1.Operation_OPERATION_LOGS},
		Platforms:   []string{osDarwin, osLinux},
		Sensitivity: "Untrusted native log messages may contain secrets",
	}}
	if !allowed {
		capability.Status = v1.CapabilityStatus_CAP_POLICY_DENIED
		capability.Reason = "Native logs disabled by server policy"
		capability.Remediation = "Start broker with --allow-logs after authorizing log content"
		return capability
	}
	switch goruntime.GOOS {
	case osLinux:
		capability.Source = "journald"
	case osDarwin:
		capability.Source = "unified-log"
	default:
		capability.Status = v1.CapabilityStatus_UNSUPPORTED_OS
		capability.Reason = "Native logs require Linux or macOS"
		return capability
	}
	if batchBytes < nativelog.MinResponseBytes {
		capability.Status = v1.CapabilityStatus_RESOURCE_LIMIT
		capability.Reason = "Connection response budget is too small for native logs"
		return capability
	}
	capability.Status = v1.CapabilityStatus_CAP_NOT_ASSESSED
	capability.Reason = "Native visibility is checked on demand; history does not continue into live streams"
	capability.Requirements = []string{"Native log access for the current OS identity"}
	capability.LogLimits = nativelog.Limits(batchBytes)
	capability.LogLimits.MaxHistoryEntries = nativelog.MaxHistoryEntries
	capability.LogLimits.MaxHistoryWindowMs = uint32(nativelog.MaxHistoryWindow / time.Millisecond)
	return capability
}
