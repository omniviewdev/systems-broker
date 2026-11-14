//go:build windows

package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	processMembershipInformation  = 109
	jobObjectSiloBasicInformation = 36
	windowsUnixEpochTicks         = 116444736000000000
	windowsTick                   = 100 * time.Nanosecond
	initialNativeBufferBytes      = 4096
	maxNativeBufferBytes          = 16 << 20
	nativeBufferGrowth            = 2
	minimumPagefileEntryBytes     = 16
	nativeVolumeNameChars         = 1024
	nativeFilesystemNameChars     = 256
	nativeMountPathChars          = 32768
)

//nolint:gochecknoglobals // Share immutable lazy bindings to fixed system APIs without per-snapshot allocation.
var kernel32 = windows.NewLazySystemDLL("kernel32.dll")

func nativeSource() string {
	return "windows:registry,NtQuerySystemInformation,GetTickCount64,volume APIs,PDH PhysicalDisk raw counters"
}

func collectIdentity(ctx context.Context, m *v1.Metadata) {
	if ctx.Err() != nil {
		return
	}
	key, err := registry.OpenKey(
		registry.LOCAL_MACHINE,
		`SOFTWARE\Microsoft\Cryptography`,
		registry.QUERY_VALUE|registry.WOW64_64KEY,
	)
	if err == nil {
		id, _, readErr := key.GetStringValue("MachineGuid")
		if closeErr := key.Close(); closeErr != nil {
			limitation(m, "native machine identity registry handle close failed: "+closeErr.Error())
		}
		if readErr == nil {
			m.HostId = strings.ToLower(strings.TrimSpace(id))
		}
	}
	if m.GetHostId() == "" {
		limitation(m, "stable native MachineGuid unavailable")
	}
	var environment struct {
		BootIdentifier windows.GUID
		FirmwareType   uint32
		BootFlags      uint64
	}
	var length uint32
	if bootErr := windows.NtQuerySystemInformation(
		windows.SystemBootEnvironmentInformation,
		unsafe.Pointer(&environment),
		uint32(unsafe.Sizeof(environment)),
		&length,
	); bootErr != nil ||
		environment.BootIdentifier == (windows.GUID{}) {
		limitation(m, "native boot UUID unavailable")
	} else {
		m.BootId = strings.ToLower(strings.Trim(environment.BootIdentifier.String(), "{}"))
	}
	silo, ok := nativeSilo()
	if !ok {
		limitation(m, "native server silo identity unavailable")
	} else {
		m.Namespace = "windows:silo:" + strconv.FormatUint(uint64(silo), 10)
	}
}

func nativeSilo() (uint32, bool) {
	var id, length uint32
	if windows.NtQueryInformationProcess(
		windows.CurrentProcess(), processMembershipInformation, unsafe.Pointer(&id), uint32(unsafe.Sizeof(id)), &length,
	) == nil {
		return id, true
	}
	var basic struct {
		SiloID, ParentID, Processes uint32
		IsServer                    byte
		Reserved                    [3]byte
	}
	// QueryInformationJobObject's uintptr wrapper may resolve its LazyProc
	// before entering the syscall, so keep its output off the moving Go stack.
	var pin runtime.Pinner
	pin.Pin(&basic)
	defer pin.Unpin()
	if windows.QueryInformationJobObject(
		0,
		jobObjectSiloBasicInformation,
		uintptr(unsafe.Pointer(&basic)),
		uint32(unsafe.Sizeof(basic)),
		&length,
	) == nil {
		return basic.SiloID, true
	}
	isProcessInJob := kernel32.NewProc("IsProcessInJob")
	if isProcessInJob.Find() != nil {
		return 0, false
	}
	var inJob int32
	result, _, _ := isProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&inJob)))
	if result != 0 && inJob == 0 {
		return 0, true
	}
	return 0, false
}

func collectPlatformMetrics(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	version := windows.RtlGetVersion()
	h.Kernel = fmt.Sprintf("%d.%d.%d", version.MajorVersion, version.MinorVersion, version.BuildNumber)
	collectWindowsBootTime(h, m)
	collectWindowsMonotonic(h, m)
	if ctx.Err() != nil {
		return
	}
	total, free, pagefileErr := nativePagefiles(ctx)
	if pagefileErr != nil {
		limitation(m, "native pagefile counters unavailable: "+pagefileErr.Error())
	} else {
		h.SwapTotalBytes, h.SwapFreeBytes = total, free
	}
	// Do not use gopsutil's Windows load estimator: Windows has no native
	// Unix load average and the estimator starts a background sampling loop.
	limitation(m, "Windows has no native load averages; optional load fields absent")
	limitation(m, "Windows CPU nice/iowait/steal unavailable; irq and softirq included in system time")
	limitation(
		m,
		"Windows CPU accounting follows native processor-group visibility; cross-group totals are not guaranteed",
	)
	limitation(m, logicalCPUTopologyLimitation)
}

func collectWindowsBootTime(h *v1.Host, m *v1.Metadata) {
	var timeOfDay struct {
		BootTime, CurrentTime, TimeZoneBias int64
		TimeZoneID, Reserved                uint32
		BootTimeBias, SleepTimeBias         uint64
	}
	var length uint32
	if err := windows.NtQuerySystemInformation(
		windows.SystemTimeOfDayInformation,
		unsafe.Pointer(&timeOfDay),
		uint32(unsafe.Sizeof(timeOfDay)),
		&length,
	); err != nil || timeOfDay.BootTime < windowsUnixEpochTicks {
		limitation(m, "native boot time unavailable")
		return
	}
	ticks := timeOfDay.BootTime - windowsUnixEpochTicks
	if ticks > math.MaxInt64/int64(windowsTick) {
		limitation(m, "native boot time overflow")
		return
	}
	h.BootUnixNano = ticks * int64(windowsTick)
}

func collectWindowsMonotonic(h *v1.Host, m *v1.Metadata) {
	tick := kernel32.NewProc("GetTickCount64")
	if err := tick.Find(); err != nil {
		limitation(m, "monotonic clock unavailable")
		return
	}
	value, _, _ := tick.Call()
	var valid bool
	h.MonotonicNs, valid = multiply(uint64(value), uint64(time.Millisecond))
	if !valid {
		limitation(m, "monotonic clock overflow")
	}
}

func nativePagefiles(ctx context.Context) (uint64, uint64, error) {
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return 0, 0, errors.New("invalid native page size")
	}
	for size := uint32(initialNativeBufferBytes); size <= maxNativeBufferBytes; size *= nativeBufferGrowth {
		if ctx.Err() != nil {
			return 0, 0, ctx.Err()
		}
		buf := make([]byte, size)
		var length uint32
		err := windows.NtQuerySystemInformation(
			windows.SystemPageFileInformation,
			unsafe.Pointer(&buf[0]),
			size,
			&length,
		)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) || errors.Is(err, windows.STATUS_BUFFER_TOO_SMALL) {
			continue
		}
		if err != nil {
			return 0, 0, err
		}
		if length == 0 {
			return 0, 0, nil
		}
		if length > size {
			return 0, 0, errors.New("native pagefile result exceeds buffer")
		}
		return parsePagefiles(buf[:length], uint64(pageSize))
	}
	return 0, 0, errors.New("pagefile scan reached 16MiB byte cap")
}

func parsePagefiles(buf []byte, pageSize uint64) (uint64, uint64, error) {
	var total, used uint64
	offset := 0
	for range maxRecords {
		if offset < 0 || len(buf)-offset < minimumPagefileEntryBytes {
			return 0, 0, errors.New("truncated native pagefile entry")
		}
		entry := buf[offset:]
		next := binary.LittleEndian.Uint32(entry[0:4])
		pages := uint64(binary.LittleEndian.Uint32(entry[4:8]))
		inUse := uint64(binary.LittleEndian.Uint32(entry[8:12]))
		if inUse > pages {
			return 0, 0, errors.New("native pagefile use exceeds size")
		}
		if total > math.MaxUint64-pages || used > math.MaxUint64-inUse {
			return 0, 0, errors.New("native pagefile page count overflow")
		}
		total += pages
		used += inUse
		if next == 0 {
			totalBytes, ok := multiply(total, pageSize)
			freeBytes, okFree := multiply(total-used, pageSize)
			if !ok || !okFree || pageSize == 0 {
				return 0, 0, errors.New("native pagefile byte count overflow")
			}
			return totalBytes, freeBytes, nil
		}
		if next < minimumPagefileEntryBytes || uint64(next) > uint64(len(buf)-offset) {
			return 0, 0, errors.New("invalid native pagefile offset")
		}
		offset += int(next)
	}
	return 0, 0, errors.New("pagefile scan reached 65536-entry cap")
}

func enumerateVolumes(ctx context.Context, b *v1.Batch, visit func(string) error) error {
	var name [nativeVolumeNameChars]uint16
	handle, err := windows.FindFirstVolume(&name[0], nativeVolumeNameChars)
	if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := windows.FindVolumeClose(handle); closeErr != nil {
			limitation(b.GetMetadata(), "native volume enumeration handle close failed: "+closeErr.Error())
		}
	}()
	for range maxRecords {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if visitErr := visit(windows.UTF16ToString(name[:])); visitErr != nil {
			return visitErr
		}
		nextErr := windows.FindNextVolume(handle, &name[0], nativeVolumeNameChars)
		if errors.Is(nextErr, windows.ERROR_NO_MORE_FILES) {
			return nil
		}
		if nextErr != nil {
			enumerationGap(b.GetMetadata(), "native volume enumeration incomplete")
			return nil
		}
	}
	enumerationGap(b.GetMetadata(), "volume scan reached 65536-entry cap")
	return nil
}

func collectFilesystems(ctx context.Context, b *v1.Batch) error {
	if err := enumerateVolumes(ctx, b, func(volume string) error {
		return collectVolume(ctx, b, volume)
	}); err != nil {
		return err
	}
	limitation(b.GetMetadata(), "Windows filesystem inode counters unavailable; mapped network drives are not queried")
	sortRecords(b)
	return nil
}

func collectVolume(ctx context.Context, b *v1.Batch, volume string) error {
	if len(b.GetRecords()) == maxRecords {
		enumerationGap(b.GetMetadata(), "mount scan reached 65536-record cap")
		return nil
	}
	ptr, err := windows.UTF16PtrFromString(volume)
	if err != nil {
		return err
	}
	driveType := windows.GetDriveType(ptr)
	if driveType != windows.DRIVE_FIXED && driveType != windows.DRIVE_RAMDISK {
		limitation(b.GetMetadata(), "remote, removable, or unknown volume usage not queried")
		return nil
	}
	var filesystemName [nativeFilesystemNameChars]uint16
	var flags uint32
	if infoErr := windows.GetVolumeInformation(
		ptr, nil, 0, nil, nil, &flags, &filesystemName[0], nativeFilesystemNameChars,
	); infoErr != nil {
		limitation(b.GetMetadata(), "native filesystem type unavailable: "+volume)
	}
	var available, total, free uint64
	if usageErr := windows.GetDiskFreeSpaceEx(ptr, &available, &total, &free); usageErr != nil {
		limitation(b.GetMetadata(), "native filesystem usage unavailable: "+volume)
	}
	for _, mount := range volumeMounts(ptr, volume, b.GetMetadata()) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(b.GetRecords()) == maxRecords {
			enumerationGap(b.GetMetadata(), "mount scan reached 65536-record cap")
			break
		}
		fs := &v1.Filesystem{
			Device:         volume,
			Mount:          mount,
			Type:           windows.UTF16ToString(filesystemName[:]),
			TotalBytes:     total,
			FreeBytes:      free,
			AvailableBytes: available,
			ReadOnly:       flags&windows.FILE_READ_ONLY_VOLUME != 0,
		}
		b.Records = append(
			b.GetRecords(),
			&v1.Record{Id: volume + "|" + mount, Value: &v1.Record_Filesystem{Filesystem: fs}},
		)
	}
	return nil
}

func volumeMounts(ptr *uint16, volume string, m *v1.Metadata) []string {
	// Keep a fixed, bounded MULTI_SZ buffer. No remote path is stat'ed.
	paths := make([]uint16, nativeMountPathChars)
	var required uint32
	if err := windows.GetVolumePathNamesForVolumeName(ptr, &paths[0], nativeMountPathChars, &required); err != nil {
		enumerationGap(m, "native volume mount paths unavailable: "+volume)
		return []string{volume}
	}
	mounts := splitUTF16(paths)
	if len(mounts) == 0 {
		return []string{volume}
	}
	return mounts
}

func splitUTF16(buf []uint16) []string {
	var values []string
	start := 0
	for at, value := range buf {
		if value != 0 {
			continue
		}
		if start == at {
			break
		}
		values = append(values, windows.UTF16ToString(buf[start:at]))
		start = at + 1
	}
	return values
}
