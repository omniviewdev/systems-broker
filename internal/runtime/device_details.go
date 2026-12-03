package runtime

import (
	"context"
	"errors"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func deviceDetailsProbe(id string) bool {
	return id == devicedetails.DiskProbe || id == devicedetails.NetworkProbe
}

// Device details are unary and intentionally bypass polling, replay, and
// snapshot retention. Mount paths live only in this response.
func (r *Runtime) collectDeviceDetails(
	ctx context.Context, q *v1.Request, p extension.Probe, emit func(*v1.Batch) error,
) error {
	if q.GetOperation() != v1.Operation_LIST || hasTelemetrySelectors(q) || len(q.ProtoReflect().GetUnknown()) != 0 {
		return extension.Status(v1.Code_INVALID_ARGUMENT, "device details require an unfiltered unary list")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	start := time.Now()
	b, err := p.Collect(ctx, q)
	r.collections.Add(1)
	if elapsed := time.Since(start); elapsed > 0 {
		r.duration.Add(uint64(elapsed))
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		r.failures.Add(1)
		if status, ok := errors.AsType[*extension.Error](err); ok {
			return extension.Status(status.Code, "native device details unavailable")
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return extension.Status(v1.Code_INTERNAL, "native device details unavailable")
	}
	if b == nil || b.GetMetadata() == nil || len(b.GetRecords()) > devicedetails.MaxDevices {
		return extension.Status(v1.Code_INTERNAL, "invalid native device details response")
	}
	return emit(&v1.Batch{
		Kind: v1.EventKind_SNAPSHOT_START, InstanceId: r.instance, SyncState: b.GetSyncState(),
		Metadata: b.GetMetadata(), Records: b.GetRecords(),
		CollectionStartUnixNano: start.UnixNano(), CollectionEndUnixNano: time.Now().UnixNano(),
	})
}
