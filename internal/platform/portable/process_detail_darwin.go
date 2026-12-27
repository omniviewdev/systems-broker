//go:build darwin

package portable

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	darwinRusageV2          = 2
	darwinPIDThreadID64Info = 15 // PROC_PIDTHREADID64INFO from sys/proc_info.h.
	darwinPIDListThreadIDs  = 28 // XNU's PROC_PIDLISTTHREADIDS; the public flavor 6 returns addresses, not IDs.
	darwinThreadNameSize    = 64
)

// Darwin sys/resource.h rusage_info_v2 (160 bytes on amd64 and arm64).
// V2 is the first public flavor with disk I/O and uses the same layout on both ABIs.
type darwinRusageInfoV2 struct {
	_                                      [16]byte // executable UUID
	user, system                           uint64
	idleWakeups, interruptWakeups, pageIns uint64
	_                                      uint64 // wired size
	resident, physicalFootprint            uint64
	_                                      [8]uint64 // start/exit times and child accounting
	diskRead, diskWrite                    uint64
}

// proc_threadinfo from sys/proc_info.h (112 bytes on amd64 and arm64).
type darwinThreadInfo struct {
	user, system                  uint64
	_                             [2]int32 // scaled CPU usage and scheduling policy
	state                         int32
	_                             [2]int32 // flags and sleep time
	currentPriority, basePriority int32
	_                             int32 // maximum priority
	name                          [darwinThreadNameSize]byte
}

// Store the optional wire values with their row rather than allocating each field.
type darwinThreadObservation struct {
	row                           v1.ProcessThread
	user, system                  uint64
	currentPriority, basePriority int32
	name, state                   string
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
	if err := api.verifyProcessDetailTarget(ctx, identity, ref); err != nil {
		return nil, err
	}
	pid, token := darwinPID(ref.GetPid()), ref.GetStartToken()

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
	api.processDetailTask(pid, detail)
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	api.processDetailRusage(ctx, pid, detail)
	if err = api.verifyProcessDetailLifetime(ctx, pid, token); err != nil {
		return nil, err
	}
	return detail, nil
}

func (api *darwinAPI) verifyProcessDetailTarget(
	ctx context.Context,
	identity nativeIdentity,
	ref *v1.ProcessRef,
) error {
	if ref.GetHostId() != identity.host || ref.GetBootId() != identity.boot ||
		ref.GetNamespace() != identity.namespace {
		return extension.Status(
			v1.Code_STALE_IDENTITY, "process reference does not match the collecting host, boot or namespace",
		)
	}
	return api.verifyProcessDetailLifetime(ctx, darwinPID(ref.GetPid()), ref.GetStartToken())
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

func (api *darwinAPI) processDetailTask(pid int32, detail *v1.ProcessDetail) {
	var metrics darwinTaskInfo
	size := int32(unsafe.Sizeof(metrics))
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDTaskInfo, 0, unsafe.Pointer(&metrics), size)
	})
	if err != nil {
		detail.VirtualStatus = darwinProcessDetailStatus(err)
		return
	}
	if read != size {
		detail.VirtualStatus = v1.Code_INTERNAL
		return
	}
	values := struct{ virtual, faults uint64 }{virtual: metrics.virtualSize}
	detail.VirtualBytes = &values.virtual
	if metrics.faults >= 0 {
		values.faults = uint64(metrics.faults)
		detail.PageFaults = &values.faults
	}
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
	detail.IdleWakeups, detail.InterruptWakeups, detail.PageIns = &usage.idleWakeups, &usage.interruptWakeups, &usage.pageIns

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
		if status.Code == v1.Code_PERMISSION_DENIED || status.Code == v1.Code_UNSUPPORTED {
			return status.Code
		}
	}
	return v1.Code_INTERNAL
}

// processThreads is called between the two selected process lifetime checks.
func (api *darwinAPI) processThreads(
	ctx context.Context, pid int32, limit int,
) ([]*v1.ProcessThread, bool, uint32, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, 0, err
	}
	ids, err := api.processThreadIDs(pid, limit)
	if err != nil || len(ids) == 0 {
		return nil, false, 0, err
	}
	slices.Sort(ids)
	truncated := len(ids) > limit
	ids = ids[:min(len(ids), limit)]
	observations := make([]darwinThreadObservation, len(ids))
	rows := make([]*v1.ProcessThread, 0, len(ids))
	var skipped uint32
	var info darwinThreadInfo
	size := int32(unsafe.Sizeof(info))
	for _, id := range ids {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, 0, ctxErr
		}
		read, readErr := api.callBytes(func() int32 {
			return api.pidinfo(pid, darwinPIDThreadID64Info, id, unsafe.Pointer(&info), size)
		})
		if readErr != nil || read != size {
			// A thread may exit or become unavailable after the list read.
			skipped++
			continue
		}
		rows = append(rows, observations[len(rows)].set(id, &info))
	}
	return rows, truncated, skipped, nil
}

func (api *darwinAPI) processThreadIDs(pid int32, limit int) ([]uint64, error) {
	// One extra ID distinguishes an exact fit from a truncated list without
	// sizing, retrying, or sampling the extra thread.
	ids := make([]uint64, limit+1)
	const idBytes = int32(unsafe.Sizeof(uint64(0)))
	size := darwinBufferBytes(len(ids)) * idBytes
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDListThreadIDs, 0, unsafe.Pointer(&ids[0]), size)
	})
	if err != nil {
		if errors.Is(err, unix.EINVAL) || darwinProcessDetailStatus(err) == v1.Code_UNSUPPORTED {
			return nil, extension.Status(v1.Code_UNSUPPORTED, "native Darwin thread IDs unavailable")
		}
		return nil, darwinFailure("list selected process threads", err)
	}
	if read > size || read%idBytes != 0 {
		return nil, extension.Status(v1.Code_INTERNAL, "invalid native thread ID list size")
	}
	return ids[:read/idBytes], nil
}

func (sample *darwinThreadObservation) set(id uint64, info *darwinThreadInfo) *v1.ProcessThread {
	row := &sample.row
	row.ThreadId = id
	// XNU reports per-thread CPU time in nanoseconds, unlike process rusage ticks.
	sample.user, sample.system = info.user, info.system
	row.CpuUserNs, row.CpuSystemNs = &sample.user, &sample.system
	sample.currentPriority, sample.basePriority = info.currentPriority, info.basePriority
	row.CurrentPriority, row.BasePriority = &sample.currentPriority, &sample.basePriority
	if end := bytes.IndexByte(info.name[:], 0); end > 0 && utf8.Valid(info.name[:end]) {
		sample.name = string(info.name[:end])
		row.Name = &sample.name
	}
	if sample.state = darwinThreadState(info.state); sample.state != "" {
		row.State = &sample.state
	}
	return row
}

// Thread states, TH_STATE_* from sys/proc_info.h.
const (
	darwinThreadRunning         = 1
	darwinThreadStopped         = 2
	darwinThreadWaiting         = 3
	darwinThreadUninterruptible = 4
	darwinThreadHalted          = 5
)

func darwinThreadState(state int32) string {
	switch state { // TH_STATE_* from sys/proc_info.h.
	case darwinThreadRunning:
		return "running"
	case darwinThreadStopped:
		return "stopped"
	case darwinThreadWaiting:
		return "waiting"
	case darwinThreadUninterruptible:
		return "uninterruptible"
	case darwinThreadHalted:
		return "halted"
	default:
		return ""
	}
}
