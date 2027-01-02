//go:build darwin

package portable

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	darwinSysctlReadAttempts = 3
	darwinKernProc           = 14
	darwinKernProcAll        = 0
	darwinKernProcPID        = 1
	darwinKernProcArgs       = 49
	darwinArgumentHeaderSize = 4
	darwinMicrosPerSecond    = 1000000
	darwinNanosPerMicro      = 1000
	darwinBootIDBytes        = 128
)

// These signatures use the public libSystem/libproc ABI, without cgo or commands.
// The single library handle intentionally lives for the process lifetime.
type darwinAPI struct {
	sysctl       func(*int32, uint32, unsafe.Pointer, *uintptr, unsafe.Pointer, uintptr) int32
	sysctlbyname func(string, unsafe.Pointer, *uintptr, unsafe.Pointer, uintptr) int32
	gethostuuid  func(*[16]byte, *unix.Timespec) int32
	pidinfo      func(int32, int32, uint64, unsafe.Pointer, int32) int32
	pidfdinfo    func(int32, int32, int32, unsafe.Pointer, int32) int32
	pidpath      func(int32, unsafe.Pointer, uint32) int32
	pidRusage    func(int32, int32, unsafe.Pointer) int32
	errno        func() *int32
	executables  darwinExecutableCache
}

// A single cached loader retains native function pointers and their library for
// the process lifetime; reopening per snapshot leaks references or invalidates FFI.
//
//nolint:gochecknoglobals // Process-lifetime native symbols, never collected telemetry.
var darwinNative = sync.OnceValues(newDarwinAPI)

func loadDarwin() (*darwinAPI, error) {
	return darwinNative()
}

func newDarwinAPI() (*darwinAPI, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	api := &darwinAPI{}
	bindings := [...]struct {
		name   string
		target any
	}{
		{"sysctl", &api.sysctl}, {"sysctlbyname", &api.sysctlbyname},
		{"gethostuuid", &api.gethostuuid}, {"proc_pidinfo", &api.pidinfo},
		{"proc_pidfdinfo", &api.pidfdinfo}, {"proc_pidpath", &api.pidpath},
		{"__error", &api.errno},
	}
	for _, binding := range bindings {
		address, symbolErr := purego.Dlsym(handle, binding.name)
		if symbolErr != nil {
			return nil, errors.Join(fmt.Errorf("native symbol %s: %w", binding.name, symbolErr), purego.Dlclose(handle))
		}
		purego.RegisterFunc(binding.target, address)
	}
	// Process detail is optional; a missing symbol must not disable inventory.
	if address, symbolErr := purego.Dlsym(handle, "proc_pid_rusage"); symbolErr == nil {
		purego.RegisterFunc(&api.pidRusage, address)
	}
	return api, nil
}

// callNative captures thread-local errno without assigning a return convention.
func (api *darwinAPI) callNative(fn func() int32) (int32, int32) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	errno := api.errno()
	*errno = 0
	result := fn()
	return result, *errno
}

// callStatus handles sysctl/gethostuuid: errno is meaningful only after failure.
func (api *darwinAPI) callStatus(fn func() int32) error {
	result, nativeErrno := api.callNative(fn)
	if result >= 0 {
		return nil
	}
	if nativeErrno <= 0 {
		return unix.EIO
	}
	return unix.Errno(uint32(nativeErrno))
}

// callBytes handles libproc: zero can mean an empty result or an errno failure.
// Positive byte counts succeed even when errno remains set.
func (api *darwinAPI) callBytes(fn func() int32) (int32, error) {
	result, nativeErrno := api.callNative(fn)
	if result < 0 || result == 0 && nativeErrno != 0 {
		if nativeErrno <= 0 {
			return result, unix.EIO
		}
		return result, unix.Errno(uint32(nativeErrno))
	}
	return result, nil
}

func (api *darwinAPI) readSysctl(ctx context.Context, mib []int32, limit int) ([]byte, error) {
	mibSize := uint64(len(mib))
	if mibSize == 0 || mibSize > math.MaxUint32 || limit <= 0 {
		return nil, errors.New("invalid native sysctl bounds")
	}
	mibLength := uint32(mibSize)
	for range darwinSysctlReadAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var size uintptr
		err := api.callStatus(func() int32 { return api.sysctl(&mib[0], mibLength, nil, &size, nil, 0) })
		if err != nil {
			return nil, err
		}
		if size == 0 {
			return nil, nil
		}
		if size > uintptr(limit) {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native sysctl exceeds %d bytes", limit)
		}
		// A process may start before the second call: the buffer has a reserve
		// above the size that the first call said, within the limit.
		bufferSize, _ := nativeBufferSize(uint64(size), uint32(min(limit, math.MaxUint32)))
		buffer := make([]byte, int(bufferSize))
		size = uintptr(len(buffer))
		err = api.callStatus(
			func() int32 { return api.sysctl(&mib[0], mibLength, unsafe.Pointer(&buffer[0]), &size, nil, 0) },
		)
		if errors.Is(err, unix.ENOMEM) {
			clear(buffer)
			continue
		}
		if err != nil {
			clear(buffer)
			return nil, err
		}
		if size > uintptr(len(buffer)) {
			clear(buffer)
			return nil, unix.EIO
		}
		return buffer[:size], nil
	}
	return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native sysctl changed during three bounded reads")
}

func (api *darwinAPI) identity(ctx context.Context) (nativeIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nativeIdentity{}, err
	}
	var uuid [16]byte
	wait := time.Second
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		wait = time.Until(deadline)
	}
	if wait <= 0 {
		return nativeIdentity{}, context.DeadlineExceeded
	}
	timeout := unix.NsecToTimespec(wait.Nanoseconds())
	err := api.callStatus(func() int32 { return api.gethostuuid(&uuid, &timeout) })
	if err != nil {
		return nativeIdentity{}, darwinFailure("gethostuuid", err)
	}
	if uuid == [16]byte{} {
		return nativeIdentity{}, extension.Status(
			v1.Code_INTERNAL,
			"gethostuuid returned an empty native host identity",
		)
	}
	var boot [darwinBootIDBytes]byte
	size := uintptr(len(boot))
	err = api.callStatus(
		func() int32 { return api.sysctlbyname("kern.bootsessionuuid", unsafe.Pointer(&boot[0]), &size, nil, 0) },
	)
	if err != nil {
		return nativeIdentity{}, darwinFailure("kern.bootsessionuuid", err)
	}
	if size == 0 || size > uintptr(len(boot)) {
		return nativeIdentity{}, unix.EIO
	}
	bootID := strings.ToLower(strings.TrimRight(string(boot[:size]), "\x00"))
	if bootID == "" {
		return nativeIdentity{}, extension.Status(v1.Code_INTERNAL, "empty native boot identity")
	}
	u := hex.EncodeToString(uuid[:])
	return nativeIdentity{
		host:      u[:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:],
		boot:      bootID,
		namespace: "host",
	}, nil
}

func nativeFacilities(id string) []string {
	switch id {
	case processProbe:
		return []string{"sysctl kern.proc", "libproc proc_pidinfo", "libproc proc_pidpath", "sysctl kern.procargs2"}
	case interfaceProbe:
		return []string{"net.Interfaces native getifaddrs", "routing sysctl NET_RT_IFLIST2", "SIOCGIFMEDIA"}
	case socketProbe:
		return []string{"libproc PROC_PIDLISTFDS", "libproc PROC_PIDFDSOCKETINFO"}
	case routeProbe, neighborProbe:
		return []string{"routing sysctl NET_RT_DUMP"}
	default:
		return nil
	}
}

func nativeCapability(ctx context.Context, id string) (v1.CapabilityStatus, string) {
	api, err := loadDarwin()
	if err != nil {
		return v1.CapabilityStatus_UNSUPPORTED_OS, "native libSystem/libproc API unavailable: " + err.Error()
	}
	if _, err = api.identity(ctx); err != nil {
		return capabilityErrorStatus(err), err.Error()
	}
	if id == socketProbe {
		return v1.CapabilityStatus_DEGRADED,
			"native accessible-process TCP/UDP file descriptors only; all-owner and unreferenced-socket coverage cannot be guaranteed"
	}
	return v1.CapabilityStatus_AVAILABLE,
		"native read-only snapshot; process permissions and snapshot races are reported per collection"
}

func nativeCollect(
	ctx context.Context,
	id string,
	request *v1.Request,
	sampling *processSampling,
) (nativeIdentity, []*v1.Record, limitations, error) {
	var notes limitations
	api, err := loadDarwin()
	if err != nil {
		return nativeIdentity{}, nil, notes, extension.Status(
			v1.Code_UNSUPPORTED,
			"native libproc unavailable: %v",
			err,
		)
	}
	identity, err := api.identity(ctx)
	if err != nil {
		return identity, nil, notes, err
	}
	var records []*v1.Record
	switch id {
	case processProbe:
		records, err = api.processes(ctx, identity, request, &notes, sampling)
	case interfaceProbe:
		wide := !slices.Contains(request.GetFields(), devicedetails.NetworkCountersField)
		if !wide && request.GetFilter().GetAddress() != "" {
			return identity, nil, notes, extension.Status(
				v1.Code_INVALID_ARGUMENT,
				"interface counter-only reads do not support address filters",
			)
		}
		var counters map[uint32]interfaceCounters
		counters, err = api.interfaceCounters(ctx, wide)
		if err != nil && ctx.Err() == nil {
			notes.add("native interface counters unavailable: " + err.Error())
			err = nil
		}
		if err == nil {
			records, err = collectInterfaces(ctx, identity, counters, &notes, wide)
		}
	case socketProbe:
		records, err = api.sockets(ctx, identity, request, &notes)
	case routeProbe:
		records, err = api.routes(ctx, identity, false, &notes)
	case neighborProbe:
		records, err = api.routes(ctx, identity, true, &notes)
	default:
		err = extension.Status(v1.Code_UNSUPPORTED, "unknown portable probe")
	}
	return identity, records, notes, err
}

// darwinPID converts a process reference PID to the native signed PID. A PID
// beyond the signed range cannot name a Darwin process and becomes -1, which
// every native lookup rejects like any other negative PID.
func darwinPID(pid uint32) int32 {
	if pid > math.MaxInt32 {
		return -1
	}
	return int32(pid)
}

// darwinUnsigned converts a native identifier that the kernel reports as
// non-negative, such as a PID or a descriptor number.
func darwinUnsigned(id int32) uint32 {
	if id < 0 {
		return 0
	}
	return uint32(id)
}

// darwinBufferBytes returns the byte size of a native buffer, never more than
// the largest size the native calls accept.
func darwinBufferBytes(n int) int32 {
	if n > math.MaxInt32 {
		n = math.MaxInt32
	}
	return int32(n)
}

func darwinFailure(operation string, err error) error {
	if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s: native access denied", operation)
	}
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ESRCH) {
		return extension.Status(v1.Code_RESOURCE_GONE, "%s: native resource disappeared", operation)
	}
	if _, typed := errors.AsType[*extension.Error](err); typed ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return extension.Status(v1.Code_INTERNAL, "%s: %v", operation, err)
}

// processTable reads Darwin's native KERN_PROC_ALL records.
func (api *darwinAPI) processTable(ctx context.Context) ([]unix.KinfoProc, error) {
	buffer, err := api.readSysctl(ctx, []int32{unix.CTL_KERN, darwinKernProc, darwinKernProcAll}, maxNativeBytes)
	if err != nil {
		return nil, darwinFailure("kern.proc.all", err)
	}
	size := int(unsafe.Sizeof(unix.KinfoProc{}))
	if len(buffer)%size != 0 {
		return nil, extension.Status(v1.Code_INTERNAL, "native process table has an incomplete record")
	}
	count := len(buffer) / size
	if count > maxProcesses {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native process count exceeds %d", maxProcesses)
	}
	if count == 0 {
		return nil, nil
	}
	// The view retains the bounded native buffer and never escapes a collection.
	return unsafe.Slice((*unix.KinfoProc)(unsafe.Pointer(&buffer[0])), count), nil
}

func (api *darwinAPI) processInfo(ctx context.Context, pid int32) (*unix.KinfoProc, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	mib := [...]int32{unix.CTL_KERN, darwinKernProc, darwinKernProcPID, pid}
	var info unix.KinfoProc
	size := unsafe.Sizeof(info)
	err := api.callStatus(
		func() int32 { return api.sysctl(&mib[0], uint32(len(mib)), unsafe.Pointer(&info), &size, nil, 0) },
	)
	if err != nil {
		return nil, err
	}
	if size == 0 {
		return nil, unix.ESRCH
	}
	if size != unsafe.Sizeof(info) || info.Proc.P_pid != pid {
		return nil, unix.EIO
	}
	return &info, nil
}

func darwinToken(info *unix.KinfoProc) (uint64, error) {
	seconds := info.Proc.P_starttime.Sec
	micros := int64(info.Proc.P_starttime.Usec)
	if seconds <= 0 || micros < 0 || micros >= darwinMicrosPerSecond ||
		seconds > (math.MaxInt64-micros*darwinNanosPerMicro)/int64(time.Second) {
		return 0, errors.New("invalid native process creation timestamp")
	}
	return uint64(seconds)*darwinMicrosPerSecond + uint64(micros), nil
}

func parseDarwinArguments(buffer []byte) ([]string, error) {
	if len(buffer) < darwinArgumentHeaderSize {
		return nil, errors.New("short native argument header")
	}
	count := binary.LittleEndian.Uint32(buffer[:darwinArgumentHeaderSize])
	if count > maxArguments {
		return nil, errors.New("native argument count exceeds bound")
	}
	pathEnd := bytes.IndexByte(buffer[darwinArgumentHeaderSize:], 0)
	if pathEnd < 0 {
		return nil, errors.New("unterminated native executable path")
	}
	offset := darwinArgumentHeaderSize + pathEnd
	for offset < len(buffer) && buffer[offset] == 0 {
		offset++
	}
	args := make([]string, 0, int(count))
	for range count {
		length := bytes.IndexByte(buffer[offset:], 0)
		if length < 0 {
			return nil, errors.New("truncated native arguments")
		}
		args = append(args, string(buffer[offset:offset+length]))
		offset += length
		offset++
	}
	return args, nil
}

func (l *limitations) addCount(count int, message string) {
	if count > 0 {
		l.add(strconv.Itoa(count) + message)
	}
}
