//go:build darwin

package host

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/shirou/gopsutil/v4/load"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	cfStringEncodingUTF8 = 0x08000100
	cfNumberSInt64Type   = 4
)

func nativeSource() string {
	return "darwin:sysctl,Mach,gethostuuid,getfsstat(MNT_NOWAIT),IOKit,clock_gettime"
}

func bindNative(handle uintptr, symbol string, target any) error {
	address, err := purego.Dlsym(handle, symbol)
	if err != nil {
		return err
	}
	purego.RegisterFunc(target, address)
	return nil
}

func collectIdentity(ctx context.Context, m *v1.Metadata) {
	if ctx.Err() != nil {
		return
	}
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err == nil {
		var gethostuuid func(*[16]byte, *unix.Timespec) int32
		if bindNative(lib, "gethostuuid", &gethostuuid) == nil {
			var id [16]byte
			wait := unix.Timespec{Sec: 1}
			if gethostuuid(&id, &wait) == 0 && id != [16]byte{} {
				m.HostId = fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
			}
		}
		if closeErr := purego.Dlclose(lib); closeErr != nil {
			limitation(m, "native identity library close failed: "+closeErr.Error())
		}
	}
	if m.GetHostId() == "" {
		limitation(m, "stable native gethostuuid machine ID unavailable")
	}
	boot, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil || strings.TrimSpace(boot) == "" {
		limitation(m, "native boot session UUID unavailable")
	} else {
		m.BootId = strings.ToLower(strings.TrimSpace(boot))
	}
	m.Namespace = hostDomain
}

func collectPlatformMetrics(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	var err error
	h.Kernel, err = unix.Sysctl("kern.osrelease")
	if err != nil {
		limitation(m, "kernel version unavailable")
	}
	boot, bootErr := darwinBootUnixNano()
	if bootErr != nil {
		limitation(m, "native boot time unavailable: "+bootErr.Error())
	} else {
		h.BootUnixNano = boot
	}
	var clock unix.Timespec
	if clockErr := unix.ClockGettime(unix.CLOCK_MONOTONIC, &clock); clockErr != nil {
		limitation(m, "monotonic clock unavailable")
	} else {
		var valid bool
		h.MonotonicNs, valid = clockTimesToNS(clock.Sec, clock.Nsec)
		if !valid {
			limitation(m, "invalid or overflowing monotonic clock")
		}
	}
	if ctx.Err() != nil {
		return
	}
	avg, err := load.AvgWithContext(ctx)
	if err != nil {
		limitation(m, "load averages unavailable")
	} else {
		h.Load1, h.Load5, h.Load15 = &avg.Load1, &avg.Load5, &avg.Load15
	}
	limitation(m, "macOS CPU iowait/irq/softirq/steal fields unavailable; native Mach tick counters may wrap")
	limitation(m, logicalCPUTopologyLimitation)
}

func darwinBootUnixNano() (int64, error) {
	boot, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return 0, err
	}
	ns, valid := clockTimesToNS(boot.Sec, int64(boot.Usec)*int64(time.Microsecond))
	if !valid || ns > math.MaxInt64 {
		return 0, errors.New("invalid or overflowing native boot time")
	}
	return int64(ns), nil
}

func collectFilesystems(ctx context.Context, b *v1.Batch) error {
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		return err
	}
	if count > maxRecords {
		count = maxRecords
		enumerationGap(b.GetMetadata(), "mount scan reached 65536-record cap")
	}
	const maxMountBytes = 16 << 20
	byteCap := maxMountBytes / int(unsafe.Sizeof(unix.Statfs_t{}))
	if count > byteCap {
		count = byteCap
		enumerationGap(b.GetMetadata(), "mount scan reached 16MiB native buffer cap")
	}
	if count == 0 {
		return nil
	}
	stats := make([]unix.Statfs_t, count)
	n, err := unix.Getfsstat(stats, unix.MNT_NOWAIT)
	if err != nil {
		return err
	}
	if n > len(stats) {
		n = len(stats)
		enumerationGap(b.GetMetadata(), "mount list grew during collection; scan incomplete")
	}
	// MNT_NOWAIT returns the kernel's cached statistics, including remote
	// mounts, and never refreshes a stalled network filesystem.
	limitation(b.GetMetadata(), "filesystem capacity uses cached MNT_NOWAIT statistics; freshness varies by mount")
	for i := range n {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s := &stats[i]
		fs := &v1.Filesystem{
			Device:      unix.ByteSliceToString(s.Mntfromname[:]),
			Mount:       unix.ByteSliceToString(s.Mntonname[:]),
			Type:        unix.ByteSliceToString(s.Fstypename[:]),
			ReadOnly:    s.Flags&unix.MNT_RDONLY != 0,
			TotalInodes: s.Files,
			FreeInodes:  s.Ffree,
		}
		var a, c, d bool
		fs.TotalBytes, a = multiply(s.Blocks, uint64(s.Bsize))
		fs.FreeBytes, c = multiply(s.Bfree, uint64(s.Bsize))
		fs.AvailableBytes, d = multiply(s.Bavail, uint64(s.Bsize))
		if !a || !c || !d || s.Bsize == 0 {
			fs.TotalBytes, fs.FreeBytes, fs.AvailableBytes = 0, 0, 0
			limitation(b.GetMetadata(), "invalid or overflowing filesystem block counters: "+fs.GetMount())
		}
		b.Records = append(b.GetRecords(), &v1.Record{Id: fs.GetMount(), Value: &v1.Record_Filesystem{Filesystem: fs}})
	}
	sortRecords(b)
	return nil
}

type ioKit struct {
	io, cf     uintptr
	matching   func(string) uintptr
	services   func(uint32, uintptr, *uint32) int32
	next       func(uint32) uint32
	release    func(uint32) int32
	parent     func(uint32, string, *uint32) int32
	conforms   func(uint32, string) bool
	property   func(uint32, uintptr, uintptr, uint32) uintptr
	stringNew  func(uintptr, string, uint32) uintptr
	stringCopy func(uintptr, *byte, int64, uint32) bool
	cfRelease  func(uintptr)
	boolean    func(uintptr) bool
	dictionary func(uintptr, uintptr) uintptr
	number     func(uintptr, int64, *int64) bool
}

func openIOKit() (*ioKit, error) {
	i := &ioKit{}
	var err error
	i.io, err = purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	i.cf, err = purego.Dlopen(
		"/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation",
		purego.RTLD_NOW|purego.RTLD_LOCAL,
	)
	if err != nil {
		return nil, errors.Join(err, purego.Dlclose(i.io))
	}
	bindings := []struct {
		handle uintptr
		name   string
		target any
	}{
		{
			i.io,
			"IOServiceMatching",
			&i.matching,
		},
		{i.io, "IOServiceGetMatchingServices", &i.services},
		{i.io, "IOIteratorNext", &i.next},
		{i.io, "IOObjectRelease", &i.release},
		{i.io, "IORegistryEntryGetParentEntry", &i.parent},
		{i.io, "IOObjectConformsTo", &i.conforms},
		{i.io, "IORegistryEntryCreateCFProperty", &i.property},
		{
			i.cf,
			"CFStringCreateWithCString",
			&i.stringNew,
		},
		{i.cf, "CFStringGetCString", &i.stringCopy},
		{i.cf, "CFRelease", &i.cfRelease},
		{i.cf, "CFBooleanGetValue", &i.boolean},
		{i.cf, "CFDictionaryGetValue", &i.dictionary},
		{i.cf, "CFNumberGetValue", &i.number},
	}
	for _, b := range bindings {
		if bindErr := bindNative(b.handle, b.name, b.target); bindErr != nil {
			return nil, errors.Join(bindErr, i.close())
		}
	}
	return i, nil
}

func (i *ioKit) close() error { return errors.Join(purego.Dlclose(i.cf), purego.Dlclose(i.io)) }

func (i *ioKit) key(s string) uintptr { return i.stringNew(0, s, cfStringEncodingUTF8) }

func (i *ioKit) getProperty(object uint32, name string) uintptr {
	key := i.key(name)
	if key == 0 {
		return 0
	}
	defer i.cfRelease(key)
	return i.property(object, key, 0, 0)
}

func (i *ioKit) readDisk(media uint32) (*v1.Disk, bool, error) {
	whole := i.getProperty(media, "Whole")
	if whole == 0 {
		return nil, false, nil
	}
	isWhole := i.boolean(whole)
	i.cfRelease(whole)
	if !isWhole {
		return nil, false, nil
	}
	var parent uint32
	if i.parent(media, "IOService", &parent) != 0 {
		return nil, false, errors.New("IOKit disk parent unavailable")
	}
	defer i.release(parent)
	if !i.conforms(parent, "IOBlockStorageDriver") {
		return nil, false, nil
	}
	name := i.getProperty(media, "BSD Name")
	if name == 0 {
		return nil, false, errors.New("IOKit disk name unavailable")
	}
	var buf [256]byte
	ok := i.stringCopy(name, &buf[0], int64(len(buf)), cfStringEncodingUTF8)
	i.cfRelease(name)
	if !ok {
		return nil, false, errors.New("IOKit disk name exceeds buffer")
	}
	stats := i.getProperty(parent, "Statistics")
	if stats == 0 {
		return nil, false, errors.New("IOKit disk statistics unavailable")
	}
	defer i.cfRelease(stats)
	var counters [6]uint64
	for n, label := range [...]string{"Bytes (Read)", "Bytes (Write)", "Operations (Read)", "Operations (Write)", "Total Time (Read)", "Total Time (Write)"} {
		key := i.key(label)
		if key == 0 {
			return nil, false, errors.New("IOKit property allocation failed")
		}
		value := i.dictionary(stats, key)
		i.cfRelease(key)
		var counter int64
		if value == 0 || !i.number(value, cfNumberSInt64Type, &counter) || counter < 0 {
			return nil, false, errors.New("IOKit disk counter unavailable or invalid")
		}
		counters[n] = uint64(counter)
	}
	if counters[4] > math.MaxUint64-counters[5] {
		return nil, false, errors.New("IOKit disk time overflow")
	}
	return &v1.Disk{
		Name:         unix.ByteSliceToString(buf[:]),
		ReadBytes:    counters[0],
		WriteBytes:   counters[1],
		Reads:        counters[2],
		Writes:       counters[3],
		IoTimeMs:     (counters[4] + counters[5]) / uint64(time.Millisecond),
		TimingSource: v1.DiskTimingSource_DISK_TIMING_SOURCE_DARWIN_IOKIT,
		ReadTimeNs:   &counters[4],
		WriteTimeNs:  &counters[5],
	}, true, nil
}

func collectDisks(ctx context.Context, b *v1.Batch) error {
	i, err := openIOKit()
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := i.close(); closeErr != nil {
			limitation(b.GetMetadata(), "native disk libraries close failed: "+closeErr.Error())
		}
	}()
	match := i.matching("IOMedia")
	if match == 0 {
		return errors.New("IOKit media matching unavailable")
	}
	var iterator uint32
	// IOServiceGetMatchingServices consumes the matching dictionary.
	if status := i.services(0, match, &iterator); status != 0 {
		return fmt.Errorf("IOKit media iterator status %d", status)
	}
	defer i.release(iterator)
	for n := range maxRecords + 1 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		media := i.next(iterator)
		if media == 0 {
			break
		}
		if n == maxRecords {
			i.release(media)
			enumerationGap(b.GetMetadata(), "IOKit scan reached 65536-entry cap")
			break
		}
		disk, included, readErr := i.readDisk(media)
		i.release(media)
		if readErr != nil {
			enumerationGap(b.GetMetadata(), readErr.Error())
			continue
		}
		if included {
			b.Records = append(b.GetRecords(), &v1.Record{Id: disk.GetName(), Value: &v1.Record_Disk{Disk: disk}})
		}
	}
	limitation(b.GetMetadata(), "disk io_time_ms sums read and write service time; not Linux device busy time")
	sortRecords(b)
	return nil
}
