//go:build darwin

package portable

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	darwinProcessIdle     = 1
	darwinProcessRunning  = 2
	darwinProcessSleeping = 3
	darwinProcessStopped  = 4
	darwinProcessZombie   = 5
	darwinPIDTaskInfo     = 4
	darwinProcessPathSize = 4096
)

// proc_taskinfo from Darwin's public sys/proc_info.h (96 bytes on amd64/arm64).
type darwinTaskInfo struct {
	virtualSize, residentSize, totalUser, totalSystem, threadsUser, threadsSystem    uint64
	policy, faults, pageins, cowFaults, messagesSent, messagesReceived               int32
	syscallsMach, syscallsUnix, contextSwitches, threadCount, runningCount, priority int32
}

func darwinState(state int8) string {
	switch state {
	case darwinProcessIdle:
		return "idle"
	case darwinProcessRunning:
		return "running"
	case darwinProcessSleeping:
		return "sleeping"
	case darwinProcessStopped:
		return "stopped"
	case darwinProcessZombie:
		return "zombie"
	default:
		return ""
	}
}

func darwinNanoseconds(ticks, frequency uint64) (uint64, bool) {
	if frequency == 0 {
		return 0, false
	}
	high, low := bits.Mul64(ticks, uint64(time.Second))
	if high >= frequency {
		return 0, false
	}
	value, _ := bits.Div64(high, low, frequency)
	return value, true
}

func (api *darwinAPI) timeFrequency(ctx context.Context) (uint64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var frequency uint64
	size := unsafe.Sizeof(frequency)
	err := api.callStatus(func() int32 {
		return api.sysctlbyname("hw.tbfrequency", unsafe.Pointer(&frequency), &size, nil, 0)
	})
	if err != nil {
		return 0, darwinFailure("hw.tbfrequency", err)
	}
	if size != unsafe.Sizeof(frequency) || frequency == 0 || frequency > math.MaxInt64 {
		return 0, extension.Status(v1.Code_INTERNAL, "native hardware timebase frequency unavailable")
	}
	return frequency, nil
}

// scheduleDarwinIcons schedules icon lookups for the caller's own processes.
func scheduleDarwinIcons(scan *processicon.Scan, table []unix.KinfoProc, iconUID uint32) {
	if scan == nil {
		return
	}
	for i := range table {
		info := &table[i]
		if info.Proc.P_pid > 0 && darwinIconOwner(info, iconUID) {
			scan.ScheduleSpare(uint32(info.Proc.P_pid))
		}
	}
}

// darwinProcessToken returns the creation identity of a process table entry.
// It reports false, after recording why, for entries that have none.
func darwinProcessToken(info *unix.KinfoProc, notes *limitations, gaps *darwinProcessGaps) (uint64, bool) {
	if info.Proc.P_pid < 0 {
		gaps.noIdentity++
		return 0, false
	}
	if info.Proc.P_pid == 0 {
		notes.add("Darwin kernel PID 0 has no user-process creation identity and is not exposed")
		return 0, false
	}
	token, tokenErr := darwinToken(info)
	if tokenErr != nil {
		gaps.noIdentity++
		return 0, false
	}
	return token, true
}

func (api *darwinAPI) processes(
	ctx context.Context,
	identity nativeIdentity,
	request *v1.Request,
	notes *limitations,
	sampling *processSampling,
) ([]*v1.Record, error) {
	table, err := api.processTable(ctx)
	if err != nil {
		return nil, err
	}
	api.executables.trim(table)
	wantExecutable, wantArguments := wants(request, "executable"), wants(request, "arguments")
	// XNU fill_taskprocinfo exports raw Mach timebase counters. The public
	// 64-bit hw.tbfrequency is the kernel hardware scale, including when this
	// collector runs translated. Do not truncate a numer/denom ratio first.
	frequency, frequencyErr := api.timeFrequency(ctx)
	if frequencyErr != nil {
		notes.add("Darwin native CPU timebase frequency unavailable; CPU counters and rates are unknown")
	}
	records := make([]*v1.Record, 0, len(table))
	var gaps darwinProcessGaps
	enrichmentBytes := 0
	scan, iconUID := darwinIconScope(ctx)
	scheduleDarwinIcons(scan, table, iconUID)
	for i := range table {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		info := &table[i]
		token, ok := darwinProcessToken(info, notes, &gaps)
		if !ok {
			continue
		}
		entry := mapDarwinProcess(&identity, info, darwinUnsigned(info.Proc.P_pid), token)
		if !api.processMetrics(info.Proc.P_pid, entry, frequency, notes) {
			gaps.noMetrics++
		}
		sampledAt := sampling.now()
		executable := api.enrichDarwinProcess(ctx, info.Proc.P_pid, entry, wantExecutable, wantArguments, &gaps)
		current := api.revalidateDarwinProcess(ctx, info.Proc.P_pid, token, &gaps)
		if current == nil {
			continue
		}
		if scan != nil && darwinIconOwner(info, iconUID) && darwinIconOwner(current, iconUID) {
			api.observeDarwinAppIcon(ctx, scan, iconUID, entry, executable)
		}
		sampling.capture(entry, sampledAt)
		enrichmentBytes += processEnrichmentBytes(entry)
		if enrichmentBytes > maxNativeBytes {
			return nil, extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"native process enrichment exceeds aggregate byte limit",
			)
		}
		records = append(records, processRecord(entry))
	}
	if scan != nil {
		scan.Finish()
	}
	gaps.report(notes)
	complete := len(records) > 0 && gaps.enumerationComplete()
	notes.enumerationComplete = &complete
	notes.add("Darwin per-process read/write byte counters are not exposed by this native snapshot")
	attachParents(records)
	return records, nil
}

type darwinProcessGaps struct {
	inaccessible, raced, noIdentity, noMetrics, noFullName, noExecutable, noArguments int
}

func (g *darwinProcessGaps) report(notes *limitations) {
	notes.addCount(g.noIdentity, " native processes omitted because creation identity was unavailable")
	notes.addCount(g.inaccessible, " native processes omitted because identity could not be revalidated")
	notes.addCount(g.raced, " native processes exited or reused a PID during collection")
	notes.addCount(g.noMetrics, " processes have unavailable native task metrics; numeric metric fields are unknown")
	notes.addCount(g.noFullName, " process names may be truncated because native executable names were unavailable")
	notes.addCount(g.noExecutable, " processes have unavailable native executable paths")
	notes.addCount(g.noArguments, " processes have unavailable native arguments")
}

func (g *darwinProcessGaps) enumerationComplete() bool {
	return g.noIdentity == 0 && g.inaccessible == 0 && g.raced == 0
}

func mapDarwinProcess(identity *nativeIdentity, info *unix.KinfoProc, pid uint32, token uint64) *v1.Process {
	return &v1.Process{
		Ref:       processRef(*identity, pid, token),
		ParentPid: uint32(max(info.Eproc.Ppid, 0)),
		Name:      unix.ByteSliceToString(info.Proc.P_comm[:]),
		State:     darwinState(info.Proc.P_stat),
		UserId:    strconv.FormatUint(uint64(info.Eproc.Ucred.Uid), 10),
		GroupId:   strconv.FormatUint(uint64(info.Eproc.Ucred.Groups[0]), 10),
		StartUnixNano: info.Proc.P_starttime.Sec*int64(time.Second) +
			int64(info.Proc.P_starttime.Usec)*darwinNanosPerMicro,
	}
}

func (api *darwinAPI) processMetrics(pid int32, entry *v1.Process, frequency uint64, notes *limitations) bool {
	var metrics darwinTaskInfo
	size := int32(unsafe.Sizeof(metrics))
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDTaskInfo, 0, unsafe.Pointer(&metrics), size)
	})
	if err != nil || read != size {
		return false
	}
	// Keep optional metric values in one owned allocation per process.
	values := struct {
		user, system, resident, virtual uint64
		threads                         uint32
	}{resident: metrics.residentSize, virtual: metrics.virtualSize}
	var userOK, systemOK bool
	values.user, userOK = darwinNanoseconds(metrics.totalUser, frequency)
	values.system, systemOK = darwinNanoseconds(metrics.totalSystem, frequency)
	if userOK {
		entry.CpuUserNs = &values.user
	}
	if systemOK {
		entry.CpuSystemNs = &values.system
	}
	if !userOK || !systemOK {
		notes.add("native CPU timebase or counter conversion unavailable; affected CPU counters are unknown")
	}
	entry.RssBytes, entry.VirtualBytes = &values.resident, &values.virtual
	if metrics.threadCount >= 0 {
		values.threads = uint32(metrics.threadCount)
		entry.Threads = &values.threads
	} else {
		notes.add("native thread count is negative; thread count fields are unknown")
	}
	return true
}

func (api *darwinAPI) enrichDarwinProcess(
	ctx context.Context,
	pid int32,
	entry *v1.Process,
	wantExecutable, wantArguments bool,
	gaps *darwinProcessGaps,
) darwinExecutable {
	if wantArguments {
		args, err := api.processArguments(ctx, pid)
		if err != nil {
			gaps.noArguments++
		} else {
			entry.Arguments = args
		}
	}
	// Check the raw byte length before repairing a possible split UTF-8 rune.
	needsName := len(entry.GetName()) >= darwinCommLimit
	var executable darwinExecutable
	switch {
	case wantExecutable:
		executable = api.enrichDarwinPath(pid, entry, gaps, needsName)
	case needsName:
		executable = api.resolveDarwinExecutable(pid, api.darwinProcessImage(pid))
	}
	if needsName {
		if executable.name != "" {
			entry.Name = executable.name
		} else {
			gaps.noFullName++
		}
	}
	entry.Name = strings.ToValidUTF8(entry.GetName(), "\uFFFD")
	return executable
}

func (api *darwinAPI) enrichDarwinPath(
	pid int32, entry *v1.Process, gaps *darwinProcessGaps, needsName bool,
) darwinExecutable {
	// Explicit paths remain fresh. Reuse that read for name recovery when needed.
	var image darwinProcessImage
	if needsName {
		image = api.darwinProcessImage(pid)
	}
	path, err := api.processExecutable(pid)
	if err != nil {
		gaps.noExecutable++
		return darwinExecutable{}
	}
	entry.Executable = &path
	if image == (darwinProcessImage{}) || api.darwinProcessImage(pid) != image {
		return darwinExecutable{}
	}
	return darwinExecutableFromPath(path, image)
}

func (api *darwinAPI) processExecutable(pid int32) (string, error) {
	var path [darwinProcessPathSize]byte
	read, err := api.callBytes(func() int32 {
		return api.pidpath(pid, unsafe.Pointer(&path[0]), uint32(len(path)))
	})
	if err != nil {
		return "", err
	}
	if read <= 0 || read > int32(len(path)) {
		return "", unix.EIO
	}
	return strings.TrimRight(string(path[:read]), "\x00"), nil
}

func (api *darwinAPI) processArguments(ctx context.Context, pid int32) ([]string, error) {
	// kern.procargs2 includes a trailing environment area. Decode only argc
	// arguments, then erase the entire temporary native buffer immediately.
	buffer, err := api.readSysctl(ctx, []int32{unix.CTL_KERN, darwinKernProcArgs, pid}, maxArgumentBytes)
	if err != nil {
		return nil, err
	}
	defer clear(buffer)
	return parseDarwinArguments(buffer)
}

func (api *darwinAPI) processToken(ctx context.Context, pid int32) (uint64, error) {
	current, err := api.processInfo(ctx, pid)
	if err != nil {
		return 0, err
	}
	return darwinToken(current)
}

func (api *darwinAPI) revalidateDarwinProcess(
	ctx context.Context,
	pid int32,
	token uint64,
	gaps *darwinProcessGaps,
) *unix.KinfoProc {
	current, err := api.processInfo(ctx, pid)
	var currentToken uint64
	if err == nil {
		currentToken, err = darwinToken(current)
	}
	if err != nil && !errors.Is(err, unix.ESRCH) && !errors.Is(err, unix.ENOENT) {
		gaps.inaccessible++
		return nil
	}
	if err != nil || currentToken != token {
		gaps.raced++
		return nil
	}
	return current
}
