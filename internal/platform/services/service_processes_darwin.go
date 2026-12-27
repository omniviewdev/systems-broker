//go:build darwin

package services

import (
	"context"
	"errors"
	"math"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ServiceProcesses verifies only the selected launchd job's main lifetime.
func ServiceProcesses(ctx context.Context, req *v1.ServiceProcessesRequest) (*v1.ServiceProcessesSnapshot, error) {
	if req.GetManager() != "launchd" {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "Darwin service processes require launchd")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	native, err := openDarwinLaunchd()
	if err != nil {
		return nil, nativeError(err, "open selected launchd observation API")
	}
	defer native.close()
	api := &native.api
	if api.CopyJob == nil {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "selected launchd job lookup is unavailable")
	}
	var domain uintptr
	for _, candidate := range api.domains {
		if candidate.scope == req.GetScope() {
			domain = candidate.value
			break
		}
	}
	if domain == 0 {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"launchd membership is available only in the system or caller's user domain",
		)
	}
	name := req.GetName()
	label := api.CreateString(0, name, launchdUTF8Encoding)
	if label == 0 {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "cannot allocate selected launchd job label")
	}
	defer api.release(label)
	var buffer [maxLaunchdLabelBytes + 1]byte
	readJob := func() (launchdMainPID, error) {
		return api.mainPID(ctx, domain, label, name, buffer[:])
	}
	before, err := readJob()
	if err != nil {
		return nil, err
	}
	out := &v1.ServiceProcessesSnapshot{
		Manager: req.GetManager(),
		Scope:   req.GetScope(),
		Name:    name,
		Source:  serviceprocesses.LaunchdMain,
	}
	confirm := func() error { return confirmLaunchdMain(before, readJob) }
	if before.pid == 0 {
		if out.SampledMonotonicNs, err = serviceprocesses.SampleClock(); err != nil {
			return nil, err
		}
		if err = confirm(); err != nil {
			return nil, err
		}
		if !before.known {
			out.Partial = true
			out.Limitations = []string{"Launchd did not report a main PID"}
		}
		return out, nil
	}
	member, sampled, err := portable.DarwinServiceMain(ctx, before.pid, confirm)
	if err != nil {
		return nil, err
	}
	out.Processes, out.SampledMonotonicNs = []*v1.ServiceProcessMember{member}, sampled
	if member.CpuTimeNs == nil || member.ResidentBytes == nil {
		out.Partial = true
		out.Limitations = []string{"Some verified main process counters were unavailable"}
	}
	return out, nil
}

type launchdMainPID struct {
	pid   uint32
	known bool
}

func confirmLaunchdMain(before launchdMainPID, readJob func() (launchdMainPID, error)) error {
	now, err := readJob()
	if err != nil {
		if native, ok := errors.AsType[*extension.Error](err); ok && native.Code == v1.Code_NOT_FOUND {
			return extension.Status(
				v1.Code_STALE_IDENTITY,
				"selected launchd job disappeared during membership observation",
			)
		}
		return err
	}
	if now != before {
		return extension.Status(
			v1.Code_STALE_IDENTITY,
			"selected launchd main PID changed during membership observation",
		)
	}
	return nil
}

func (api *launchdAPI) mainPID(
	ctx context.Context,
	domain, label uintptr,
	name string,
	buffer []byte,
) (launchdMainPID, error) {
	var out launchdMainPID
	if err := ctx.Err(); err != nil {
		return out, err
	}
	job := api.CopyJob(domain, label)
	if job == 0 {
		return out, extension.Status(v1.Code_NOT_FOUND, "selected launchd job is absent or not visible in this domain")
	}
	defer api.release(job)
	if err := ctx.Err(); err != nil {
		return out, err
	}
	if api.typeID(job) != api.dictionaryType {
		return out, extension.Status(v1.Code_DATA_GAP, "selected launchd job is not a native job dictionary")
	}
	actual, err := api.text(api.dictionaryValue(job, api.labelKey), buffer)
	if err != nil {
		return out, err
	}
	if actual != name {
		return out, extension.Status(v1.Code_STALE_IDENTITY, "selected launchd job label changed")
	}
	if reference := api.dictionaryValue(job, api.pidKey); reference != 0 {
		pid, valid := api.integer(reference)
		if !valid || pid < 0 || pid > math.MaxInt32 {
			return out, extension.Status(v1.Code_DATA_GAP, "invalid selected launchd main PID")
		}
		out.pid, out.known = uint32(pid), true
	}
	return out, nil
}
