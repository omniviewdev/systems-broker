//go:build linux

package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const nanosecondsPerMillisecond = 1_000_000

const (
	maxNativeBytes         = 16 << 20
	maxSmallBytes          = 4096
	nativeScanBufferBytes  = 4096
	maxMountTokenBytes     = 1 << 20
	mountMinimumFields     = 10
	mountOptionalStart     = 6
	mountPostFields        = 3
	mountEscapeDigits      = 3
	diskStatsMinimumFields = 14
	diskSectorBytes        = 512
	diskStatsPath          = "/proc/diskstats"
)

func nativeSource() string { return "linux:procfs,sysfs,uname,clock_gettime,statfs" }

func readSmall(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	b, readErr := io.ReadAll(io.LimitReader(f, maxSmallBytes+1))
	if readErr = errors.Join(readErr, f.Close()); readErr != nil {
		return "", readErr
	}
	if len(b) > maxSmallBytes {
		return "", errors.New("native identity exceeds 4096 bytes")
	}
	return strings.TrimSpace(string(b)), nil
}

func closeNativeFile(f *os.File, m *v1.Metadata) {
	if err := f.Close(); err != nil {
		limitation(m, "native input close failed: "+f.Name())
	}
}

func collectIdentity(ctx context.Context, m *v1.Metadata) {
	if ctx.Err() != nil {
		return
	}
	for _, path := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if id, err := readSmall(path); err == nil && id != "" {
			m.HostId = strings.ToLower(id)
			break
		}
	}
	if m.GetHostId() == "" {
		limitation(m, "stable native machine ID unavailable")
	}
	boot, bootErr := readSmall("/proc/sys/kernel/random/boot_id")
	if bootErr != nil || boot == "" {
		limitation(m, "native boot ID unavailable")
	} else {
		m.BootId = boot
	}
	namespace, namespaceErr := os.Readlink("/proc/self/ns/mnt")
	if namespaceErr != nil || namespace == "" {
		limitation(m, "mount namespace identity unavailable")
	} else {
		m.Namespace = namespace
	}
}

func collectPlatformMetrics(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	var uname unix.Utsname
	if err := unix.Uname(&uname); err != nil {
		limitation(m, "kernel version unavailable")
	} else {
		h.Kernel = unix.ByteSliceToString(uname.Release[:])
	}
	if ctx.Err() != nil {
		return
	}
	h.CpuPressure = readPressure("/proc/pressure/cpu", false)
	h.Clock = readClock() // Absent when the call is refused, for example by a seccomp filter.
	raw, err := readSmall("/proc/loadavg")
	fields := strings.Fields(raw)
	if err != nil || len(fields) < 3 {
		limitation(m, "load averages unavailable")
		return
	}
	avg := new([3]float64)
	for i := range avg {
		value, parseErr := strconv.ParseFloat(fields[i], 64)
		if parseErr != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			limitation(m, "native load averages invalid")
			return
		}
		avg[i] = value
	}
	h.Load1, h.Load5, h.Load15 = &avg[0], &avg[1], &avg[2]
}

// mountInfo contains only the native mount identity and options needed here.
type mountInfo struct {
	id, parent, device, mount, fs string
	mountID, deviceID             uint64
	readOnly                      bool
}

func parseMountInfo(line string) (mountInfo, error) {
	if strings.IndexByte(line, 0) >= 0 {
		return mountInfo{}, errors.New("NUL in mountinfo record")
	}
	// The kernel escapes ASCII whitespace, not Unicode spaces in pathnames.
	f := strings.FieldsFunc(line, func(r rune) bool { return r == ' ' })
	if len(f) < mountMinimumFields {
		return mountInfo{}, errors.New("short mountinfo record")
	}
	separator := slices.Index(f[mountOptionalStart:], "-")
	if separator < 0 {
		return mountInfo{}, errors.New("invalid mountinfo separator")
	}
	separator += mountOptionalStart
	if separator+mountPostFields >= len(f) {
		return mountInfo{}, errors.New("invalid mountinfo separator")
	}
	mountID, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return mountInfo{}, errors.New("invalid native mount ID")
	}
	if _, parentErr := strconv.ParseUint(f[1], 10, 64); parentErr != nil {
		return mountInfo{}, errors.New("invalid native parent mount ID")
	}
	deviceID, err := parseDeviceID(f[2])
	if err != nil {
		return mountInfo{}, err
	}
	mount, err := unescapeMount(f[4])
	if err != nil {
		return mountInfo{}, err
	}
	device, err := unescapeMount(f[separator+2])
	if err != nil {
		return mountInfo{}, err
	}
	return mountInfo{
		id:       f[0],
		parent:   f[1],
		device:   device,
		mount:    mount,
		fs:       f[separator+1],
		mountID:  mountID,
		deviceID: deviceID,
		readOnly: hasOption(f[5], "ro") || hasOption(f[separator+3], "ro"),
	}, nil
}

func parseDeviceID(raw string) (uint64, error) {
	major, minor, _ := strings.Cut(raw, ":")
	a, majorErr := strconv.ParseUint(major, 10, 32)
	b, minorErr := strconv.ParseUint(minor, 10, 32)
	if majorErr != nil || minorErr != nil {
		return 0, errors.New("invalid native block device number")
	}
	return unix.Mkdev(uint32(a), uint32(b)), nil
}

func unescapeMount(s string) (string, error) {
	if !strings.Contains(s, "\\") {
		return s, nil
	}
	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			out.WriteByte(s[i])
			continue
		}
		if i+mountEscapeDigits >= len(s) {
			return "", errors.New("truncated mountinfo escape")
		}
		switch s[i+1 : i+mountEscapeDigits+1] {
		case "040":
			out.WriteByte(' ')
		case "011":
			out.WriteByte('\t')
		case "012":
			out.WriteByte('\n')
		case "134":
			out.WriteByte('\\')
		default:
			return "", errors.New("invalid mountinfo escape")
		}
		i += mountEscapeDigits
	}
	return out.String(), nil
}

func hasOption(options, option string) bool {
	for value := range strings.SplitSeq(options, ",") {
		if value == option {
			return true
		}
	}
	return false
}

// Restrict statfs to known local kernel filesystems. Unknown filesystems,
// FUSE, automounts, and network filesystems may block indefinitely in kernel.
func safeLocalFilesystem(fs string) bool {
	switch fs {
	case "ext2",
		"ext3",
		"ext4",
		"xfs",
		"btrfs",
		"tmpfs",
		"ramfs",
		"devtmpfs",
		"proc",
		"sysfs",
		"cgroup",
		"cgroup2",
		"devpts",
		"mqueue",
		"hugetlbfs",
		"securityfs",
		"debugfs",
		"tracefs",
		"pstore",
		"configfs",
		"efivarfs",
		"bpf",
		"nsfs",
		"squashfs",
		"iso9660",
		"vfat",
		"exfat",
		"f2fs",
		"jfs",
		"reiserfs",
		"zfs":
		return true
	default:
		return false
	}
}

func collectFilesystems(ctx context.Context, b *v1.Batch) error {
	mounts, readErr := readMountInfo(ctx, b.GetMetadata())
	if readErr != nil {
		return readErr
	}
	tree, indexErr := indexMountTree(ctx, mounts)
	if indexErr != nil {
		return indexErr
	}
	for at := range mounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		mi := &mounts[at]
		fs := &v1.Filesystem{
			Device: strings.ToValidUTF8(mi.device, "\uFFFD"),
			Mount:  strings.ToValidUTF8(mi.mount, "\uFFFD"),
			Type:   mi.fs, ReadOnly: mi.readOnly,
		}
		switch {
		case !b.GetMetadata().GetEnumerationComplete():
			limitation(b.GetMetadata(), "filesystem usage not queried because mount enumeration is incomplete")
		case !tree.queryable(at, mounts):
			limitation(b.GetMetadata(), "filesystem usage not queried for covered, ambiguous, or nonlocal mount path: "+
				fs.GetMount()+" ("+mi.fs+")")
		default:
			collectFilesystemUsage(mi, fs, b.GetMetadata())
		}
		b.Records = append(b.GetRecords(), &v1.Record{Id: mi.id, Value: &v1.Record_Filesystem{Filesystem: fs}})
	}
	sortRecords(b)
	return nil
}

func readMountInfo(ctx context.Context, m *v1.Metadata) ([]mountInfo, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer closeNativeFile(f, m)
	r := &io.LimitedReader{R: f, N: maxNativeBytes + 1}
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, nativeScanBufferBytes), maxMountTokenBytes)
	var mounts []mountInfo
	for s.Scan() {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		if len(mounts) == maxRecords {
			enumerationGap(m, "mount scan reached 65536-record cap")
			break
		}
		mi, parseErr := parseMountInfo(s.Text())
		if parseErr != nil {
			enumerationGap(m, "malformed native mountinfo record omitted")
			continue
		}
		mounts = append(mounts, mi)
	}
	if scanErr := s.Err(); scanErr != nil {
		enumerationGap(m, "mount scan incomplete: "+scanErr.Error())
	}
	if r.N <= 0 {
		enumerationGap(m, "mount scan reached 16MiB byte cap")
	}
	return mounts, nil
}

// Pin the observed local mount before asking it for usage. Replacing or
// covering the path after mountinfo was read must not redirect Fstatfs.
func statLinuxMount(mi *mountInfo) (unix.Statfs_t, error) {
	var stat unix.Statfs_t
	fd, err := unix.Openat2(unix.AT_FDCWD, mi.mount, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return stat, err
	}
	defer unix.Close(fd)
	var current unix.Statx_t
	if err = unix.Statx(fd, "", unix.AT_EMPTY_PATH|unix.AT_NO_AUTOMOUNT|unix.AT_STATX_DONT_SYNC,
		unix.STATX_MNT_ID, &current); err != nil {
		return stat, err
	}
	if current.Mask&unix.STATX_MNT_ID == 0 || current.Mnt_id != mi.mountID ||
		unix.Mkdev(current.Dev_major, current.Dev_minor) != mi.deviceID {
		return stat, errors.New("mount changed or native mount ID unavailable")
	}
	err = unix.Fstatfs(fd, &stat)
	return stat, err
}

func statBlockBytes(stat *unix.Statfs_t) int64 {
	if stat.Frsize != 0 {
		return stat.Frsize
	}
	return stat.Bsize
}

func collectFilesystemUsage(mi *mountInfo, fs *v1.Filesystem, m *v1.Metadata) {
	stat, err := statLinuxMount(mi)
	if err != nil {
		limitation(m, "filesystem usage unavailable: "+fs.GetMount())
		return
	}
	var valid bool
	fs.TotalBytes, fs.FreeBytes, fs.AvailableBytes, valid = filesystemBytes(
		stat.Blocks, stat.Bfree, stat.Bavail, statBlockBytes(&stat),
	)
	if !valid {
		limitation(m, "invalid or overflowing filesystem block counters: "+fs.GetMount())
	}
	fs.TotalInodes, fs.FreeInodes = stat.Files, stat.Ffree
}

func filesystemBytes(blocks, free, available uint64, blockSize int64) (uint64, uint64, uint64, bool) {
	if blockSize <= 0 || available > free || free > blocks {
		return 0, 0, 0, false
	}
	total, a := multiply(blocks, uint64(blockSize))
	freeBytes, b := multiply(free, uint64(blockSize))
	availableBytes, c := multiply(available, uint64(blockSize))
	if !a || !b || !c {
		return 0, 0, 0, false
	}
	return total, freeBytes, availableBytes, true
}

func parseDiskStats(line string) (*v1.Disk, error) {
	f := strings.Fields(line)
	if len(f) < diskStatsMinimumFields {
		return nil, errors.New("short diskstats record")
	}
	if !utf8.ValidString(f[2]) || strings.IndexByte(f[2], 0) >= 0 {
		return nil, errors.New("invalid native block device name")
	}
	major, majorErr := strconv.ParseUint(f[0], 10, 32)
	if majorErr != nil {
		return nil, majorErr
	}
	minor, minorErr := strconv.ParseUint(f[1], 10, 32)
	if minorErr != nil {
		return nil, minorErr
	}
	values := [8]uint64{}
	for i, at := range [...]int{3, 7, 5, 9, 12, 6, 10, 11} {
		n, err := strconv.ParseUint(f[at], 10, 64)
		if err != nil {
			return nil, err
		}
		values[i] = n
	}
	readBytes, okRead := multiply(values[2], diskSectorBytes)
	writeBytes, okWrite := multiply(values[3], diskSectorBytes)
	if !okRead || !okWrite {
		return nil, errors.New("disk sector byte conversion overflow")
	}
	readNS, okRead := multiply(values[5], nanosecondsPerMillisecond) // Linux reports whole milliseconds.
	writeNS, okWrite := multiply(values[6], nanosecondsPerMillisecond)
	if !okRead || !okWrite {
		return nil, errors.New("disk time conversion overflow")
	}
	d := &v1.Disk{
		Name:         f[2],
		Reads:        values[0],
		Writes:       values[1],
		ReadBytes:    readBytes,
		WriteBytes:   writeBytes,
		IoTimeMs:     values[4],
		TimingSource: v1.DiskTimingSource_DISK_TIMING_SOURCE_LINUX_DISKSTATS,
		ReadTimeNs:   &readNS,
		WriteTimeNs:  &writeNS,
		InFlight:     &values[7],
		Major:        new(uint32(major)),
		Minor:        new(uint32(minor)),
	}
	if err := parseExtendedDiskStats(f, d); err != nil {
		return nil, err
	}
	return d, nil
}

// Field positions of /proc/diskstats after major, minor and name. Older
// kernels print fewer fields; absent fields stay unset, never zero.
const (
	diskStatsReadsMerged    = 4
	diskStatsWritesMerged   = 8
	diskStatsWeightedTime   = 13
	diskStatsDiscards       = 14
	diskStatsDiscardsMerged = 15
	diskStatsDiscardSectors = 16
	diskStatsDiscardTime    = 17
	diskStatsFlushes        = 18
	diskStatsFlushTime      = 19
	nanosecondsPerMS        = 1_000_000
)

func parseExtendedDiskStats(f []string, d *v1.Disk) error {
	for _, target := range [...]struct {
		out   **uint64
		at    int
		scale uint64
	}{
		{&d.ReadsMerged, diskStatsReadsMerged, 1},
		{&d.WritesMerged, diskStatsWritesMerged, 1},
		{&d.WeightedIoTimeNs, diskStatsWeightedTime, nanosecondsPerMS},
		{&d.Discards, diskStatsDiscards, 1},
		{&d.DiscardsMerged, diskStatsDiscardsMerged, 1},
		{&d.DiscardBytes, diskStatsDiscardSectors, diskSectorBytes},
		{&d.DiscardTimeNs, diskStatsDiscardTime, nanosecondsPerMS},
		{&d.Flushes, diskStatsFlushes, 1},
		{&d.FlushTimeNs, diskStatsFlushTime, nanosecondsPerMS},
	} {
		if target.at >= len(f) {
			return nil // Later fields are absent on this kernel.
		}
		n, err := strconv.ParseUint(f[target.at], 10, 64)
		if err != nil {
			return err
		}
		scaled, ok := multiply(n, target.scale)
		if !ok {
			return errors.New("disk counter conversion overflow")
		}
		*target.out = &scaled
	}
	return nil
}

// dropUnaccountedFlushes leaves the flush counters absent unless the device is a whole
// blk-mq disk. The kernel counts flushes only in the blk-mq flush machinery
// (block/blk-flush.c) on the whole disk; partitions and bio-based devices such as
// device mapper, md, zvols and NVMe multipath heads print a zero that measures nothing.
// Only blk-mq disks have an mq directory; a partition has none of its own.
func dropUnaccountedFlushes(sysRoot string, d *v1.Disk) {
	if d.Flushes == nil && d.FlushTimeNs == nil {
		return
	}
	path := sysRoot + "/dev/block/" + strconv.FormatUint(uint64(d.GetMajor()), 10) + ":" +
		strconv.FormatUint(uint64(d.GetMinor()), 10) + "/mq"
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		d.Flushes, d.FlushTimeNs = nil, nil
	}
}

// AssessCapability checks endpoint access without reading counters or mounts.
func (p *probe) AssessCapability(ctx context.Context) (v1.CapabilityStatus, string) {
	if p.kind != disksKind || ctx.Err() != nil {
		return v1.CapabilityStatus_CAP_NOT_ASSESSED, ""
	}
	fd, err := unix.Open(diskStatsPath, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err == nil {
		if unix.Close(fd) == nil {
			return v1.CapabilityStatus_CAP_NOT_ASSESSED, ""
		}
		return v1.CapabilityStatus_FAILED, "Closing native disk statistics endpoint failed"
	}
	switch {
	case errors.Is(err, os.ErrPermission):
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, "Native disk statistics endpoint is not readable"
	case errors.Is(err, os.ErrNotExist), errors.Is(err, unix.ENODEV), errors.Is(err, unix.ENOSYS):
		return v1.CapabilityStatus_CAP_API_MISSING, "Native disk statistics endpoint is absent"
	case errors.Is(err, unix.EMFILE), errors.Is(err, unix.ENFILE), errors.Is(err, unix.ENOMEM):
		return v1.CapabilityStatus_RESOURCE_LIMIT, "Native disk statistics endpoint could not be opened within resource limits"
	default:
		return v1.CapabilityStatus_FAILED, "Opening native disk statistics endpoint failed"
	}
}

func collectDisks(ctx context.Context, b *v1.Batch) error {
	f, err := os.Open(diskStatsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ENODEV) || errors.Is(err, unix.ENOSYS) {
			return extension.Status(v1.Code_NOT_FOUND, "native disk statistics endpoint is absent")
		}
		if errors.Is(err, unix.EMFILE) || errors.Is(err, unix.ENFILE) || errors.Is(err, unix.ENOMEM) {
			return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native disk statistics endpoint resource limit")
		}
		return err
	}
	defer closeNativeFile(f, b.GetMetadata())
	r := &io.LimitedReader{R: f, N: maxNativeBytes + 1}
	s := bufio.NewScanner(r)
	for s.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if len(b.GetRecords()) == maxRecords {
			enumerationGap(b.GetMetadata(), "disk scan reached 65536-record cap")
			break
		}
		d, parseErr := parseDiskStats(s.Text())
		if parseErr != nil {
			enumerationGap(b.GetMetadata(), "malformed native diskstats record omitted")
			continue
		}
		dropUnaccountedFlushes("/sys", d)
		b.Records = append(b.GetRecords(), &v1.Record{Id: d.GetName(), Value: &v1.Record_Disk{Disk: d}})
	}
	if scanErr := s.Err(); scanErr != nil {
		enumerationGap(b.GetMetadata(), fmt.Sprintf("disk scan incomplete: %v", scanErr))
	}
	if r.N <= 0 {
		enumerationGap(b.GetMetadata(), "disk scan reached 16MiB byte cap")
	}
	sortRecords(b)
	if ctx.Err() == nil {
		b.IoPressure = readPressure("/proc/pressure/io", true)
	}
	return nil
}
