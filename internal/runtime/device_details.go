package runtime

import (
	"context"
	"errors"
	goruntime "runtime"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func deviceDetailsProbe(id string) bool {
	return id == devicedetails.DiskProbe || id == devicedetails.NetworkProbe || id == devicedetails.DriveTopologyProbe
}

// Disabled detail probes are never registered, but their declaration still
// distinguishes deployment policy from an unsupported platform.
func unavailableDeviceDetails(id string, err error) (*v1.Capability, error) {
	if !deviceDetailsProbe(id) {
		return nil, err
	}
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_NOT_FOUND {
		return nil, err
	}
	d := devicedetails.Descriptor(id)
	const policyReason = "native device details disabled by server policy"
	// Device details may be granted; drive topology needs its own grant.
	const topologyReason = "native drive topology disabled by server policy (--allow-drive-topology)"
	if slices.Contains(d.GetPlatforms(), goruntime.GOOS) {
		reason := policyReason
		if id == devicedetails.DriveTopologyProbe {
			reason = topologyReason
		}
		return &v1.Capability{Descriptor_: d, Status: v1.CapabilityStatus_CAP_POLICY_DENIED, Reason: reason},
			extension.Status(v1.Code_POLICY_DENIED, "%s", reason)
	}
	const osReason = "native device details unavailable on this platform"
	return &v1.Capability{Descriptor_: d, Status: v1.CapabilityStatus_UNSUPPORTED_OS, Reason: osReason},
		extension.Status(v1.Code_UNSUPPORTED, osReason)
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
			if status.Code == v1.Code_RESOURCE_EXHAUSTED {
				return status // A concurrent request keeps the "busy" explanation.
			}
			return extension.Status(status.Code, "native device details unavailable")
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return extension.Status(v1.Code_INTERNAL, "native device details unavailable")
	}
	if b == nil || b.GetMetadata() == nil || len(b.GetRecords()) > devicedetails.MaxRecords(q.GetProbe()) {
		return extension.Status(v1.Code_INTERNAL, "invalid native device details response")
	}
	reply := &v1.Batch{
		Kind: v1.EventKind_SNAPSHOT_START, InstanceId: r.instance, SyncState: b.GetSyncState(),
		Metadata: b.GetMetadata(), Records: b.GetRecords(),
	}
	r.stampCapture(reply, start, time.Now())
	return emit(reply)
}
