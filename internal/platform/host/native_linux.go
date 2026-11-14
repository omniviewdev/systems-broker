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
	"time"

	"github.com/shirou/gopsutil/v4/load"
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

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
	var clock unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &clock); err != nil {
		limitation(m, "monotonic clock unavailable")
	} else {
		var valid bool
		h.MonotonicNs, valid = clockTimesToNS(clock.Sec, clock.Nsec)
		if !valid {
			limitation(m, "invalid or overflowing monotonic clock")
		}
	}
	collectBootTime(ctx, h, m)
	if h.GetBootUnixNano() == 0 {
		limitation(m, "native boot time unavailable")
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
	limitation(m, logicalCPUTopologyLimitation)
}

func collectBootTime(ctx context.Context, h *v1.Host, m *v1.Metadata) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return
	}
	defer closeNativeFile(f, m)
	s := bufio.NewScanner(io.LimitReader(f, maxNativeBytes))
	for range maxRecords {
		if ctx.Err() != nil || !s.Scan() {
			break
		}
		line := s.Text()
		if !strings.HasPrefix(line, "btime ") {
			continue
		}
		seconds, parseErr := strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 10, 64)
		if parseErr == nil && seconds > 0 && seconds <= math.MaxInt64/int64(time.Second) {
			h.BootUnixNano = seconds * int64(time.Second)
		}
		break
	}
	if scanErr := s.Err(); scanErr != nil {
		limitation(m, "native boot time scan incomplete: "+scanErr.Error())
	}
}

// mountInfo contains only the native mount identity and options needed here.
type mountInfo struct {
	id, parent, device, mount, fs string
	readOnly                      bool
}

func parseMountInfo(line string) (mountInfo, error) {
	if strings.IndexByte(line, 0) >= 0 {
		return mountInfo{}, errors.New("NUL in mountinfo record")
	}
	f := strings.Fields(line)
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
	if _, err := strconv.ParseUint(f[0], 10, 64); err != nil {
		return mountInfo{}, errors.New("invalid native mount ID")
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
		readOnly: hasOption(f[5], "ro") || hasOption(f[separator+3], "ro"),
	}, nil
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
		fs := &v1.Filesystem{Device: mi.device, Mount: mi.mount, Type: mi.fs, ReadOnly: mi.readOnly}
		switch {
		case !b.GetMetadata().GetEnumerationComplete():
			limitation(b.GetMetadata(), "filesystem usage not queried because mount enumeration is incomplete")
		case !tree.queryable(at, mounts):
			limitation(b.GetMetadata(), "filesystem usage not queried for covered, ambiguous, or nonlocal mount path: "+
				mi.mount+" ("+mi.fs+")")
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

func collectFilesystemUsage(mi *mountInfo, fs *v1.Filesystem, m *v1.Metadata) {
	if !safeLocalFilesystem(mi.fs) {
		limitation(m, "filesystem usage not queried for remote, userspace, automount, or unknown filesystem: "+mi.fs)
		return
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(mi.mount, &stat); err != nil {
		limitation(m, "filesystem usage unavailable: "+mi.mount)
		return
	}
	var valid bool
	fs.TotalBytes, fs.FreeBytes, fs.AvailableBytes, valid = filesystemBytes(
		stat.Blocks, stat.Bfree, stat.Bavail, stat.Bsize,
	)
	if !valid {
		limitation(m, "invalid or overflowing filesystem block counters: "+mi.mount)
	}
	fs.TotalInodes, fs.FreeInodes = stat.Files, stat.Ffree
}

func filesystemBytes(blocks, free, available uint64, blockSize int64) (uint64, uint64, uint64, bool) {
	if blockSize <= 0 {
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
	if _, err := strconv.ParseUint(f[0], 10, 32); err != nil {
		return nil, err
	}
	if _, err := strconv.ParseUint(f[1], 10, 32); err != nil {
		return nil, err
	}
	values := [5]uint64{}
	for i, at := range [...]int{3, 7, 5, 9, 12} {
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
	return &v1.Disk{
		Name:       f[2],
		Reads:      values[0],
		Writes:     values[1],
		ReadBytes:  readBytes,
		WriteBytes: writeBytes,
		IoTimeMs:   values[4],
	}, nil
}

func collectDisks(ctx context.Context, b *v1.Batch) error {
	f, err := os.Open("/proc/diskstats")
	if err != nil {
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
		b.Records = append(b.GetRecords(), &v1.Record{Id: d.GetName(), Value: &v1.Record_Disk{Disk: d}})
	}
	if scanErr := s.Err(); scanErr != nil {
		enumerationGap(b.GetMetadata(), fmt.Sprintf("disk scan incomplete: %v", scanErr))
	}
	if r.N <= 0 {
		enumerationGap(b.GetMetadata(), "disk scan reached 16MiB byte cap")
	}
	sortRecords(b)
	return nil
}
