//go:build windows

package portable

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	windowsProcessMembershipInfo = 109
	windowsSiloBasicInfo         = 36
	windowsMembershipBytes       = 4
	windowsUTF16UnitBytes        = 2
	windowsMachineGUIDBytes      = 512
	windowsSystemBufferBytes     = 64 << 10
	windowsSystemReadAttempts    = 4
	windowsBufferGrowth          = 2
	windowsFiletimeHighShift     = 32
	windows100nsToNanos          = 100
	windowsUnixEpoch100ns        = 116444736000000000
)

type windowsAPI struct {
	tcpTable, udpTable, neighborTable, compartment, interfaceEntry, forwardTable, processInJob *windows.LazyProc
}

// Lazy system DLLs and symbols must retain their handles for the process lifetime.
//
//nolint:gochecknoglobals // Fixed native symbols, not telemetry; avoid per-snapshot handles and allocations.
var windowsNative = newWindowsAPI()

func newWindowsAPI() windowsAPI {
	ipHelper := windows.NewLazySystemDLL("iphlpapi.dll")
	return windowsAPI{
		tcpTable:       ipHelper.NewProc("GetExtendedTcpTable"),
		udpTable:       ipHelper.NewProc("GetExtendedUdpTable"),
		neighborTable:  ipHelper.NewProc("GetIpNetTable2"),
		compartment:    ipHelper.NewProc("GetCurrentThreadCompartmentId"),
		interfaceEntry: ipHelper.NewProc("GetIfEntry2"),
		forwardTable:   ipHelper.NewProc("GetIpForwardTable2"),
		processInJob:   windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob"),
	}
}

func windowsNamespace() (string, error) {
	var id, returned uint32
	err := windows.NtQueryInformationProcess(
		windows.CurrentProcess(),
		windowsProcessMembershipInfo,
		unsafe.Pointer(&id),
		windowsMembershipBytes,
		&returned,
	)
	if err == nil && returned == windowsMembershipBytes {
		return "windows:silo:" + strconv.FormatUint(uint64(id), 10), nil
	}
	var silo struct {
		id, parent, processes uint32
		server                byte
		reserved              [3]byte
	}
	err = windows.QueryInformationJobObject(
		0,
		windowsSiloBasicInfo,
		uintptr(unsafe.Pointer(&silo)),
		uint32(unsafe.Sizeof(silo)),
		&returned,
	)
	runtime.KeepAlive(&silo)
	if err == nil && returned >= windowsMembershipBytes && returned <= uint32(unsafe.Sizeof(silo)) {
		return "windows:silo:" + strconv.FormatUint(uint64(silo.id), 10), nil
	}
	if findErr := windowsNative.processInJob.Find(); findErr != nil {
		return "", findErr
	}
	var inJob int32
	ok, _, callErr := windowsNative.processInJob.Call(
		uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&inJob)),
	)
	runtime.KeepAlive(&inJob)
	if ok != 0 && inJob == 0 {
		return "windows:silo:0", nil
	}
	if ok == 0 {
		return "", callErr
	}
	return "", errors.New("native current silo identifier unavailable inside this job")
}

func windowsIdentity(ctx context.Context) (nativeIdentity, error) {
	if err := ctx.Err(); err != nil {
		return nativeIdentity{}, err
	}
	key, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY,
	)
	if err != nil {
		return nativeIdentity{}, windowsFailure("native MachineGuid", err)
	}
	var raw [windowsMachineGUIDBytes]byte
	size, kind, err := key.GetValue("MachineGuid", raw[:])
	closeErr := key.Close()
	if err != nil {
		return nativeIdentity{}, windowsFailure("native MachineGuid", err)
	}
	if closeErr != nil {
		return nativeIdentity{}, windowsFailure("close native MachineGuid", closeErr)
	}
	if kind != registry.SZ || size <= 0 || size > len(raw) || size%windowsUTF16UnitBytes != 0 {
		return nativeIdentity{}, extension.Status(v1.Code_INTERNAL, "invalid native MachineGuid value")
	}
	var words [windowsMachineGUIDBytes / windowsUTF16UnitBytes]uint16
	for i := range size / windowsUTF16UnitBytes {
		words[i] = binary.LittleEndian.Uint16(raw[i*windowsUTF16UnitBytes:])
	}
	host := strings.ToLower(strings.TrimRight(
		string(utf16.Decode(words[:size/windowsUTF16UnitBytes])), "\x00",
	))
	if host == "" {
		return nativeIdentity{}, extension.Status(v1.Code_INTERNAL, "empty native MachineGuid")
	}
	var boot struct {
		identifier windows.GUID
		firmware   uint32
		flags      uint64
	}
	var returned uint32
	err = windows.NtQuerySystemInformation(
		windows.SystemBootEnvironmentInformation,
		unsafe.Pointer(&boot),
		uint32(unsafe.Sizeof(boot)),
		&returned,
	)
	if err != nil {
		return nativeIdentity{}, windowsFailure("native boot identifier", err)
	}
	if returned < uint32(unsafe.Sizeof(boot.identifier)) || returned > uint32(unsafe.Sizeof(boot)) {
		return nativeIdentity{}, extension.Status(v1.Code_INTERNAL, "invalid native boot identifier length")
	}
	if boot.identifier == (windows.GUID{}) {
		return nativeIdentity{}, extension.Status(v1.Code_INTERNAL, "empty native boot identifier")
	}
	identity := nativeIdentity{host: host, boot: strings.ToLower(strings.Trim(boot.identifier.String(), "{}"))}
	identity.namespace, err = windowsNamespace()
	if err != nil {
		identity.limitations = append(
			identity.limitations,
			"native current silo identity unavailable; namespace is unknown",
		)
	}
	return identity, nil
}

func windowsFailure(operation string, err error) error {
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.STATUS_ACCESS_DENIED) {
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s: native access denied", operation)
	}
	if errors.Is(err, windows.ERROR_NOT_SUPPORTED) || errors.Is(err, windows.STATUS_INVALID_INFO_CLASS) ||
		errors.Is(err, windows.ERROR_PROC_NOT_FOUND) {
		return extension.Status(v1.Code_UNSUPPORTED, "%s: native facility unavailable", operation)
	}
	if _, typed := errors.AsType[*extension.Error](err); typed ||
		errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return extension.Status(v1.Code_INTERNAL, "%s: %v", operation, err)
}

func nativeFacilities(id string) []string {
	switch id {
	case processProbe:
		return []string{
			"NtQuerySystemInformation SystemProcessInformation",
			"OpenProcessToken",
			"QueryFullProcessImageNameW",
			"NtQueryInformationProcess ProcessCommandLineInformation",
		}
	case interfaceProbe:
		return []string{"net.Interfaces native IP Helper", "GetIfEntry2"}
	case socketProbe:
		return []string{"GetExtendedTcpTable", "GetExtendedUdpTable"}
	case routeProbe:
		return []string{"GetIpForwardTable2"}
	case neighborProbe:
		return []string{"GetIpNetTable2"}
	default:
		return nil
	}
}

func nativeCapability(ctx context.Context, id string) (v1.CapabilityStatus, string) {
	identity, err := windowsIdentity(ctx)
	if err != nil {
		return capabilityErrorStatus(err), err.Error()
	}
	switch id {
	case socketProbe:
		if findErr := windowsNative.tcpTable.Find(); findErr != nil {
			return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "native TCP table API unavailable"
		}
		if findErr := windowsNative.udpTable.Find(); findErr != nil {
			return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "native UDP table API unavailable"
		}
		return v1.CapabilityStatus_DEGRADED,
			"IP Helper reports one owning PID per row, not all duplicate/shared handles; ownership_complete is false"
	case routeProbe:
		if findErr := windowsNative.forwardTable.Find(); findErr != nil {
			return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "native route table API unavailable"
		}
	case interfaceProbe:
		if findErr := windowsNative.interfaceEntry.Find(); findErr != nil {
			return v1.CapabilityStatus_DEGRADED, "native interface counters unavailable"
		}
	case neighborProbe:
		if findErr := windowsNative.neighborTable.Find(); findErr != nil {
			return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "native neighbor table API unavailable"
		}
	}
	if len(identity.limitations) > 0 {
		return v1.CapabilityStatus_DEGRADED, identity.limitations[0]
	}
	return v1.CapabilityStatus_AVAILABLE,
		"native read-only snapshot; protected-process restrictions are reported per collection"
}

func nativeCollect(
	ctx context.Context,
	id string,
	request *v1.Request,
	sampling *processSampling,
) (nativeIdentity, []*v1.Record, limitations, error) {
	var notes limitations
	// A Windows network compartment belongs to the native thread. Keep collection
	// and compartment identity on the same thread, including standard net APIs.
	network := strings.HasPrefix(id, "network.")
	if network {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
	}
	identity, err := windowsIdentity(ctx)
	if err != nil {
		return identity, nil, notes, err
	}
	if network {
		if findErr := windowsNative.compartment.Find(); findErr != nil {
			identity.namespace = ""
			notes.add("native current network compartment identity unavailable; namespace is unknown")
		} else {
			compartment, _, _ := windowsNative.compartment.Call()
			identity.namespace += "/compartment:" + strconv.FormatUint(uint64(compartment), 10)
		}
	}
	var records []*v1.Record
	switch id {
	case processProbe:
		records, err = windowsProcesses(ctx, identity, request, &notes, sampling)
	case interfaceProbe:
		var counters map[uint32]interfaceCounters
		counters, err = windowsInterfaceCounters(ctx)
		if err != nil && ctx.Err() == nil {
			notes.add("native interface counters unavailable: " + err.Error())
			err = nil
		}
		if err == nil {
			records, err = collectInterfaces(ctx, identity, counters, &notes, true)
		}
	case socketProbe:
		records, err = windowsSockets(ctx, identity, &notes)
	case routeProbe:
		records, err = windowsRoutes(ctx, identity)
	case neighborProbe:
		records, err = windowsNeighbors(ctx, identity)
	default:
		err = extension.Status(v1.Code_UNSUPPORTED, "unknown portable probe")
	}
	return identity, records, notes, err
}

func windowsQuerySystem(ctx context.Context, class int32) ([]byte, error) {
	size := uint32(windowsSystemBufferBytes)
	for range windowsSystemReadAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buffer := make([]byte, size)
		var returned uint32
		err := windows.NtQuerySystemInformation(class, unsafe.Pointer(&buffer[0]), size, &returned)
		if err == nil {
			if returned > size {
				return nil, extension.Status(v1.Code_INTERNAL, "invalid native system table length")
			}
			return buffer[:returned], nil
		}
		if !errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && !errors.Is(err, windows.STATUS_BUFFER_TOO_SMALL) {
			return nil, windowsFailure("native system table", err)
		}
		// The next buffer has a reserve above the size that the system said: a
		// process or a thread may start before the next read.
		needed := uint64(returned)
		if returned <= size {
			needed = uint64(size) * windowsBufferGrowth
		}
		next, ok := nativeBufferSize(needed, maxNativeBytes)
		if !ok {
			return nil, extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"native system table exceeds %d bytes",
				maxNativeBytes,
			)
		}
		size = next
	}
	return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native system table changed during four bounded reads")
}

func windowsNativeString(buffer []byte, value windows.NTUnicodeString) (string, error) {
	if value.Length == 0 {
		return "", nil
	}
	if value.Length%windowsUTF16UnitBytes != 0 || value.Length > value.MaximumLength ||
		len(buffer) == 0 || value.Buffer == nil {
		return "", errors.New("invalid native UTF-16 string")
	}
	base, pointer := uintptr(unsafe.Pointer(&buffer[0])), uintptr(unsafe.Pointer(value.Buffer))
	if pointer < base || pointer-base > uintptr(len(buffer)) ||
		uintptr(value.Length) > uintptr(len(buffer))-(pointer-base) {
		return "", errors.New("native UTF-16 string points outside bounded buffer")
	}
	result := string(utf16.Decode(unsafe.Slice(value.Buffer, int(value.Length)/windowsUTF16UnitBytes)))
	runtime.KeepAlive(buffer)
	return result, nil
}

func windowsFiletime(filetime windows.Filetime) uint64 {
	return uint64(filetime.HighDateTime)<<windowsFiletimeHighShift | uint64(filetime.LowDateTime)
}

func windows100ns(value int64) (uint64, bool) {
	if value < 0 || uint64(value) > math.MaxUint64/windows100nsToNanos {
		return 0, false
	}
	return uint64(value) * windows100nsToNanos, true
}

func windowsStartUnixNano(token uint64) (int64, bool) {
	if token < windowsUnixEpoch100ns {
		return 0, false
	}
	elapsed := token - windowsUnixEpoch100ns
	if elapsed > math.MaxInt64/windows100nsToNanos {
		return 0, false
	}
	return int64(elapsed) * windows100nsToNanos, true
}

func windowsEndpointAddress(raw *windows.RawSockaddrInet) (string, string, error) {
	switch raw.Family {
	case windows.AF_INET:
		address := (*windows.RawSockaddrInet4)(unsafe.Pointer(raw))
		return net.IP(address.Addr[:]).String(), ipv4Family, nil
	case windows.AF_INET6:
		address := (*windows.RawSockaddrInet6)(unsafe.Pointer(raw))
		value := ipv6Address(address.Addr[:], address.Scope_id)
		return value, ipv6Family, nil
	default:
		return "", "", errors.New("unsupported native address family")
	}
}
