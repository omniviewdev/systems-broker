//go:build darwin

package portable

import (
	"context"
	"errors"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const darwinRusageV2 = 2

// Darwin sys/resource.h rusage_info_v2 (160 bytes on amd64 and arm64).
// V2 is the first public flavor with disk I/O and uses the same layout on both ABIs.
type darwinRusageInfoV2 struct {
	_                           [16]byte  // executable UUID
	user, system                uint64
	_                           [4]uint64 // wakeups, pageins, wired size
	resident, physicalFootprint uint64
	_                           [8]uint64 // start/exit times and child accounting
	diskRead, diskWrite         uint64
}

// ProcessDetail reads only ref's verified lifetime through native Darwin calls.
// The caller must validate that ref is complete and that its PID fits a positive pid_t.
func ProcessDetail(ctx context.Context, ref *v1.ProcessRef) (*v1.ProcessDetail, error) {
	api, err := loadDarwin()
	if err != nil {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native Darwin process details unavailable")
	}
	identity, err := api.identity(ctx)
	if err != nil {
		return nil, darwinFailure("process detail host identity", err)
	}
	return api.readProcessDetail(ctx, identity, ref)
}

func (api *darwinAPI) readProcessDetail(
	ctx context.Context, identity nativeIdentity, ref *v1.ProcessRef,
) (*v1.ProcessDetail, error) {
	if ref.GetHostId() != identity.host || ref.GetBootId() != identity.boot || ref.GetNamespace() != identity.namespace {
		return nil, extension.Status(
			v1.Code_STALE_IDENTITY, "process reference does not match the collecting host, boot or namespace",
		)
	}
	pid, token := int32(ref.GetPid()), ref.GetStartToken()
	if err := api.verifyProcessDetailLifetime(ctx, pid, token); err != nil {
		return nil, err
	}

	detail := &v1.ProcessDetail{Ref: processRef(identity, ref.GetPid(), token)}
	path, err := api.processExecutable(pid)
	detail.ExecutableStatus = darwinProcessDetailStatus(err)
	if err == nil {
		if path == "" || !utf8.ValidString(path) {
			detail.ExecutableStatus = v1.Code_INTERNAL
		} else {
			detail.Executable = &path
		}
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	detail.VirtualBytes, detail.VirtualStatus = api.processDetailVirtual(pid)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	api.processDetailRusage(ctx, pid, detail)
	if err = api.verifyProcessDetailLifetime(ctx, pid, token); err != nil {
		return nil, err
	}
	return detail, nil
}

func (api *darwinAPI) verifyProcessDetailLifetime(ctx context.Context, pid int32, token uint64) error {
	info, err := api.processInfo(ctx, pid)
	if err != nil {
		return darwinFailure("process detail identity", err)
	}
	current, err := darwinToken(info)
	if err != nil {
		return darwinFailure("process detail identity", err)
	}
	if current != token {
		return extension.Status(v1.Code_STALE_IDENTITY, "process lifetime changed")
	}
	if info.Proc.P_stat == darwinProcessZombie {
		return extension.Status(v1.Code_RESOURCE_GONE, "process lifetime ended")
	}
	return nil
}

func (api *darwinAPI) processDetailVirtual(pid int32) (*uint64, v1.Code) {
	var metrics darwinTaskInfo
	size := int32(unsafe.Sizeof(metrics))
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDTaskInfo, 0, unsafe.Pointer(&metrics), size)
	})
	if err != nil {
		return nil, darwinProcessDetailStatus(err)
	}
	if read != size {
		return nil, v1.Code_INTERNAL
	}
	virtual := metrics.virtualSize
	return &virtual, v1.Code_OK
}

func (api *darwinAPI) processDetailRusage(ctx context.Context, pid int32, detail *v1.ProcessDetail) {
	if api.pidRusage == nil {
		detail.RusageStatus, detail.CpuStatus = v1.Code_UNSUPPORTED, v1.Code_UNSUPPORTED
		return
	}
	var usage darwinRusageInfoV2
	err := api.callStatus(func() int32 {
		return api.pidRusage(pid, darwinRusageV2, unsafe.Pointer(&usage))
	})
	if err != nil {
		code := darwinProcessDetailStatus(err)
		detail.RusageStatus, detail.CpuStatus = code, code
		return
	}
	detail.RssBytes, detail.PhysicalFootprintBytes = &usage.resident, &usage.physicalFootprint
	detail.DiskReadBytes, detail.DiskWriteBytes = &usage.diskRead, &usage.diskWrite

	// XNU copies raw task-power Mach ticks to rusage, not nanoseconds.
	// Use the native hardware timebase for the same units as process inventory.
	frequency, err := api.timeFrequency(ctx)
	if err != nil {
		detail.CpuStatus = darwinProcessDetailStatus(err)
		return
	}
	user, userOK := darwinNanoseconds(usage.user, frequency)
	system, systemOK := darwinNanoseconds(usage.system, frequency)
	if !userOK || !systemOK {
		detail.CpuStatus = v1.Code_INTERNAL
		return
	}
	usage.user, usage.system = user, system
	detail.CpuUserNs, detail.CpuSystemNs = &usage.user, &usage.system
}

func darwinProcessDetailStatus(err error) v1.Code {
	switch {
	case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES):
		return v1.Code_PERMISSION_DENIED
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.ENOTSUP):
		return v1.Code_UNSUPPORTED
	case err == nil:
		return v1.Code_OK
	}
	if status, ok := errors.AsType[*extension.Error](err); ok {
		switch status.Code {
		case v1.Code_PERMISSION_DENIED, v1.Code_UNSUPPORTED:
			return status.Code
		}
	}
	return v1.Code_INTERNAL
}
