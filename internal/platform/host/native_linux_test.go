//go:build linux

//nolint:testpackage // Tests exercise private native parsers, filesystem filtering, and unit conversions.
package host

import (
	"bufio"
	"math"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestMountInfoPreservesNativeIdentityAndEscapes(t *testing.T) {
	t.Parallel()
	m, err := parseMountInfo(
		`36 25 8:1 /root\040dir /mnt\040space\134name ro,nosuid shared:1 - ext4 /dev/disk\040one rw,errors=remount-ro`,
	)
	if err != nil {
		t.Fatal(err)
	}
	if m.id != "36" || m.mountID != 36 || m.deviceID != unix.Mkdev(8, 1) ||
		m.mount != "/mnt space\\name" || m.device != "/dev/disk one" || m.fs != "ext4" || !m.readOnly {
		t.Fatalf("wrong mount: %+v", m)
	}
	m, err = parseMountInfo(`37 25 8:1 / /bind rw - ext4 /dev/sda1 ro`)
	if err != nil || !m.readOnly {
		t.Fatal("superblock read-only flag lost")
	}
	m, err = parseMountInfo(`38 25 8:1 / /bind rw - ext4 /dev/sda1 rw,errors=remount-ro`)
	if err != nil || m.readOnly {
		t.Fatal("errors=remount-ro is not a read-only mount")
	}
	m, err = parseMountInfo("39 25 8:1 / /no\u00a0break rw - ext4 /dev/sda1 rw")
	if err != nil || m.mount != "/no\u00a0break" {
		t.Fatalf("kernel pathname with Unicode space split into fields: %q %v", m.mount, err)
	}
}

func TestMountInfoRejectsMalformedInput(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "short mountinfo", "x 25 8:1 / / rw - ext4 /dev/sda rw", "3 2 8:1 / / rw ext4 /dev/sda rw", `3 2 8:1 / /bad\04 rw - ext4 /dev/sda rw`, `3 2 8:1 / /bad\999 rw - ext4 /dev/sda rw`} {
		if _, err := parseMountInfo(line); err == nil {
			t.Fatalf("accepted malformed %q", line)
		}
	}
}

func TestMountEscapesDecodeExactlyOnce(t *testing.T) {
	t.Parallel()
	got, err := unescapeMount(`\134040\011\012`)
	if err != nil || got != "\\040\t\n" {
		t.Fatalf("%q %v", got, err)
	}
	for _, bad := range []string{`\`, `\0`, `\04`, `\000`, `\777`} {
		if _, parseErr := unescapeMount(bad); parseErr == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
}

func TestRemoteAndUserspaceMountsNeverTriggerStatfs(t *testing.T) {
	t.Parallel()
	for _, fs := range []string{"nfs", "nfs4", "cifs", "smb3", "autofs", "fuse", "fuse.sshfs", "9p", "ceph", "overlay", "unknown"} {
		if safeLocalFilesystem(fs) {
			t.Fatalf("unsafe filesystem %q allowed", fs)
		}
	}
	for _, fs := range []string{"ext4", "xfs", "tmpfs", "proc", "sysfs", "btrfs"} {
		if !safeLocalFilesystem(fs) {
			t.Fatalf("known local filesystem %q rejected", fs)
		}
	}
}

func TestFilesystemBlockUnitsAndOverflow(t *testing.T) {
	t.Parallel()
	total, free, available, ok := filesystemBytes(100, 40, 30, 4096)
	if !ok || total != 409600 || free != 163840 || available != 122880 {
		t.Fatalf("units wrong: %d %d %d %t", total, free, available, ok)
	}
	// Free includes root-reserved space; available must remain distinct.
	if free == available {
		t.Fatal("reserved blocks lost")
	}
	for _, size := range []int64{0, -1} {
		if _, _, _, validSize := filesystemBytes(1, 1, 1, size); validSize {
			t.Fatalf("accepted block size %d", size)
		}
	}
	if overflowTotal, overflowFree, avail, validOverflow := filesystemBytes(
		math.MaxUint64,
		1,
		1,
		4096,
	); validOverflow || overflowTotal != 0 || overflowFree != 0 ||
		avail != 0 {
		t.Fatal("overflowing block count exposed")
	}
}

func TestDiskStatsUses512ByteSectors(t *testing.T) {
	t.Parallel()
	// Native sector counters use 512 bytes, regardless of device logical or
	// physical sector size. Discard and flush fields do not change indices.
	for _, suffix := range []string{"", " 20 0 50 0 1 2"} {
		d, err := parseDiskStats("8 0 sda 10 1 100 3 20 2 200 4 0 55 60" + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if d.GetName() != "sda" || d.GetReads() != 10 || d.GetWrites() != 20 ||
			d.GetReadBytes() != 51200 || d.GetWriteBytes() != 102400 || d.GetIoTimeMs() != 55 {
			t.Fatalf("wrong disk conversion: %v", d)
		}
		if d.GetTimingSource() != v1.DiskTimingSource_DISK_TIMING_SOURCE_LINUX_DISKSTATS ||
			d.GetReadTimeNs() != 3_000_000 || d.GetWriteTimeNs() != 4_000_000 ||
			d.InFlight == nil || d.GetInFlight() != 0 {
			t.Fatalf("wrong disk timing conversion: %v", d)
		}
	}
	d, err := parseDiskStats("8 0 sda 10 1 100 0 20 2 200 0 7 55 60")
	if err != nil || d.GetInFlight() != 7 || d.ReadTimeNs == nil || d.GetReadTimeNs() != 0 {
		t.Fatalf("lost native in-flight gauge or zero read time: %v, %v", d, err)
	}
}

func TestDiskStatsExtendedFieldsAreAbsentOnOlderKernels(t *testing.T) {
	t.Parallel()
	const base = "259 3 nvme0n1 10 1 100 3 20 2 200 4 0 55 60"
	old, err := parseDiskStats(base)
	if err != nil {
		t.Fatal(err)
	}
	if old.GetMajor() != 259 || old.GetMinor() != 3 || old.GetReadsMerged() != 1 || old.GetWritesMerged() != 2 ||
		old.GetWeightedIoTimeNs() != 60_000_000 || old.Discards != nil || old.DiscardBytes != nil || old.Flushes != nil {
		t.Fatalf("14-field record: %v", old)
	}
	discards, err := parseDiskStats(base + " 0 0 0 0")
	if err != nil {
		t.Fatal(err)
	}
	if discards.Discards == nil || discards.GetDiscards() != 0 || discards.DiscardTimeNs == nil ||
		discards.Flushes != nil {
		t.Fatalf("18-field record must report measured zero discards and absent flushes: %v", discards)
	}
	full, err := parseDiskStats(base + " 5 6 8 9 11 12")
	if err != nil {
		t.Fatal(err)
	}
	if full.GetDiscards() != 5 || full.GetDiscardsMerged() != 6 || full.GetDiscardBytes() != 8*512 ||
		full.GetDiscardTimeNs() != 9_000_000 || full.GetFlushes() != 11 || full.GetFlushTimeNs() != 12_000_000 {
		t.Fatalf("20-field record: %v", full)
	}
	if _, err = parseDiskStats(base + " 0 0 18446744073709551615 0"); err == nil {
		t.Fatal("accepted overflowing discard sectors")
	}
}

func TestDiskStatsRejectsInvalidCounters(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "8 0 sda 1", "x 0 sda 10 1 100 3 20 2 200 4 0 55 60", "8 0 sda -1 1 100 3 20 2 200 4 0 55 60", "8 0 sda 10 1 18446744073709551615 3 20 2 200 4 0 55 60", "8 0 sda 10 1 100 3 20 2 NaN 4 0 55 60"} {
		if _, err := parseDiskStats(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
}

func TestNativeMemoryDetailKeepsUnitsAndAbsence(t *testing.T) {
	t.Parallel()
	const meminfo = "MemTotal:       16000000 kB\nMemFree:          100 kB\nMemAvailable:    8000000 kB\n" +
		"Buffers:            0 kB\nCached:         2000 kB\nSReclaimable:     30 kB\nSUnreclaim:  40 kB\n" +
		"Dirty:              7 kB\nDirty:              8 kB\nShmem: 12\nCommitLimit: 99 kB\n" +
		"HugePages_Total:       4\nHugePages_Free:        3\nHugepagesize:       2048 kB\n"
	table := scanMeminfo(t.Context(), bufio.NewScanner(strings.NewReader(meminfo)))
	detail := memoryDetail(&table)
	if detail.GetFreeBytes() != 100*1024 || detail.BuffersBytes == nil || detail.GetBuffersBytes() != 0 ||
		detail.GetCachedBytes() != 2000*1024 || detail.GetSlabReclaimableBytes() != 30*1024 ||
		detail.GetSlabUnreclaimableBytes() != 40*1024 || detail.GetCommitLimitBytes() != 99*1024 {
		t.Fatalf("meminfo bytes: %v", detail)
	}
	if detail.GetHugePagesTotal() != 4 || detail.GetHugePagesFree() != 3 || detail.GetHugePageSizeBytes() != 2<<20 {
		t.Fatalf("huge pages are counts and the size is bytes: %v", detail)
	}
	if detail.DirtyBytes != nil || detail.ShmemBytes != nil || detail.WritebackBytes != nil {
		t.Fatalf("repeated, unitless or missing lines must stay absent: %v", detail)
	}
	empty := scanMeminfo(t.Context(), bufio.NewScanner(strings.NewReader("MemTotal: 1 kB\nMemAvailable: 1 kB\n")))
	if memoryDetail(&empty) != nil {
		t.Fatal("detail without any detail line must be absent")
	}
}

func TestNativeVmstatCountersStayIndependent(t *testing.T) {
	t.Parallel()
	const vmstat = "pgpgin 999\npswpin 3\npswpout 7\npgmajfault 11\npgscan_kswapd 20\npgsteal_kswapd 18\n" +
		"pgscan_direct 5\npgscan_direct 6\nallocstall_dma32 1\nallocstall_normal 2\nallocstall_movable 0\n" +
		"oom_kill 0\nworkingset_refault_file x\n"
	table := scanVmstat(t.Context(), bufio.NewScanner(strings.NewReader(vmstat)))
	h := &v1.Host{}
	applyVmstat(h, &table, 4096)
	if h.GetSwapInBytes() != 3*4096 || h.GetSwapOutBytes() != 7*4096 {
		t.Fatalf("swap traffic uses swap pages, not page activity: %v", h)
	}
	vm := h.GetVmstat()
	if vm.GetPageSizeBytes() != 4096 || vm.OomKills == nil || vm.GetOomKills() != 0 || vm.GetMajorFaults() != 11 ||
		vm.GetScannedKswapdPages() != 20 || vm.GetReclaimedKswapdPages() != 18 || vm.GetAllocationStalls() != 3 {
		t.Fatalf("vmstat counters: %v", vm)
	}
	if vm.ScannedDirectPages != nil || vm.RefaultsFile != nil || vm.ReclaimedDirectPages != nil {
		t.Fatalf("repeated, malformed or missing counters must stay absent: %v", vm)
	}
	for _, raw := range []string{"pswpout 0\n", "pswpin 18446744073709551615\npswpout 0\n", "pswpin 2\npswpin 3\npswpout 0\n"} {
		table = scanVmstat(t.Context(), bufio.NewScanner(strings.NewReader(raw)))
		h = &v1.Host{}
		applyVmstat(h, &table, 4096)
		if h.SwapInBytes != nil || h.SwapOutBytes == nil || h.GetSwapOutBytes() != 0 || h.GetVmstat() != nil {
			t.Fatalf("missing, overflowing or ambiguous counter changed independent readings: %q", raw)
		}
	}
	table = scanVmstat(
		t.Context(),
		bufio.NewScanner(strings.NewReader("allocstall_normal 18446744073709551615\nallocstall_dma 1\n")),
	)
	h = &v1.Host{}
	applyVmstat(h, &table, 4096)
	if h.GetVmstat() != nil {
		t.Fatalf("an overflowing stall sum must stay absent: %v", h.GetVmstat())
	}
}

func timex(status int32, offset, maxError, estError, freq, tick int64) *unix.Timex {
	return &unix.Timex{
		Status: status, Offset: offset, Maxerror: maxError, Esterror: estError, Freq: freq, Tick: tick, Tai: 37,
	}
}

func TestClockFromTimexIsTypedAndBounded(t *testing.T) {
	t.Parallel()
	synced := clockFromTimex(timeOK, timex(0x2001, -1500, 200, 30, 65536*3/2, 10_000), 100)
	if !synced.GetSynchronized() || synced.GetState() != v1.ClockState_CLOCK_STATE_OK {
		t.Fatalf("synchronized clock: %v", synced)
	}
	if synced.GetOffsetNs() != -1500 || synced.GetMaximumErrorNs() != 200_000 ||
		synced.GetEstimatedErrorNs() != 30_000 || synced.GetFrequencyPpm() != 1.5 || synced.GetTaiOffsetSeconds() != 37 {
		t.Fatalf("synchronized nanosecond clock: %v", synced)
	}
	micro := clockFromTimex(timeOK, timex(0x0001, 25, 0, 0, 0, 10_000), 100)
	if micro.GetOffsetNs() != 25_000 {
		t.Fatalf("microsecond offset must be scaled: %v", micro)
	}
	for _, unsynced := range []*v1.HostClock{
		clockFromTimex(timeError, timex(0x0040, 0, 16_000_000, 16_000_000, 0, 10_000), 100),
		clockFromTimex(timeOK, timex(0x0040, 0, 1, 1, 0, 10_000), 100),
		clockFromTimex(timeError, timex(0, 0, 1, 1, 0, 10_000), 100),
	} {
		if unsynced.GetSynchronized() {
			t.Fatalf("unsynchronized clock reported synchronized: %v", unsynced)
		}
	}
	if clockFromTimex(99, timex(0, 0, 0, 0, 0, 10_000), 100).GetState() != v1.ClockState_CLOCK_STATE_UNSPECIFIED {
		t.Fatal("unknown kernel state must not be named")
	}
	for _, bad := range []*unix.Timex{
		timex(0, 0, -1, 0, 0, 10_000), timex(0, 0, 0, -1, 0, 10_000), timex(-1, 0, 0, 0, 0, 10_000),
		timex(0, 0, 0, 0, 0, 0), timex(0, math.MaxInt64, 0, 0, 0, 10_000),
	} {
		if clockFromTimex(timeOK, bad, 100) != nil {
			t.Fatalf("impossible timex accepted: %+v", bad)
		}
	}
}

// The kernel splits a frequency correction between tick (whole microseconds per
// USER_HZ tick, 100 ppm each at 100 Hz) and freq. Values measured on the PVE sandbox,
// where chronyc tracking reported "Frequency: 2.301 ppm slow".
func TestClockFrequencyIncludesTick(t *testing.T) {
	t.Parallel()
	clock := clockFromTimex(timeOK, timex(0x2001, 0, 0, 0, 6_704_074, 9_999), 100)
	if got := clock.GetFrequencyPpm(); math.Abs(got-2.2960) > 0.0001 {
		t.Fatalf("frequency %v ppm, want 2.296", got)
	}
	// At USER_HZ 250 one microsecond of tick is 250 ppm.
	clock = clockFromTimex(timeOK, timex(0x2001, 0, 0, 0, 0, 4_001), 250)
	if got := clock.GetFrequencyPpm(); got != 250 {
		t.Fatalf("frequency %v ppm, want 250", got)
	}
	if clockFromTimex(timeOK, timex(0, 0, 0, 0, 0, 10_000), 0) != nil {
		t.Fatal("unknown USER_HZ accepted")
	}
}

func FuzzMountInfo(f *testing.F) {
	for _, seed := range []string{`36 25 8:1 / / rw - ext4 /dev/sda rw`, `5 1 0:1 / /mnt\040one ro shared:2 - nfs server:/mnt ro`, "", "bad"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, line string) {
		mount, err := parseMountInfo(line)
		if err == nil && (mount.id == "" || strings.Contains(mount.mount, "\x00")) {
			t.Fatal("invalid mount accepted")
		}
	})
}

func FuzzDiskStats(f *testing.F) {
	for _, seed := range []string{"8 0 sda 10 1 100 3 20 2 200 4 0 55 60", "", "8 0 sda 1"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, line string) {
		d, err := parseDiskStats(line)
		if err == nil && (d.GetName() == "" || d.GetReadBytes()%diskSectorBytes != 0 ||
			d.GetWriteBytes()%diskSectorBytes != 0) {
			t.Fatal("invalid disk record accepted")
		}
	})
}

func BenchmarkParseDiskStats(b *testing.B) {
	const line = "259 0 nvme0n1 38187 823 1829433 9283 189344 29821 3982981 18443 0 20983 27839 0 0 0 0 129 82"
	b.ReportAllocs()
	for range b.N {
		if _, err := parseDiskStats(line); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkParseMountInfo(b *testing.B) {
	const line = `36 25 8:1 / /mnt\040space rw,nosuid shared:1 - ext4 /dev/sda1 rw,errors=remount-ro`
	b.ReportAllocs()
	for range b.N {
		if _, err := parseMountInfo(line); err != nil {
			b.Fatal(err)
		}
	}
}

// The kernel counts flushes only in the blk-mq flush machinery of a whole disk.
// Partitions and bio-based devices (device mapper, md, zvols, NVMe multipath heads)
// print zero, which is not a measurement.
func TestFlushCountersOnlyForRequestBasedWholeDisks(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(root+"/dev/block/8:0/mq", 0o755); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/dev/block/8:1", "/dev/block/253:1"} {
		if err := os.MkdirAll(root+dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const counters = " 10 1 100 3 20 2 200 4 0 55 60 5 6 8 9 11 12"
	for line, accounted := range map[string]bool{
		"8 0 sda" + counters: true, "8 1 sda1" + counters: false, "253 1 dm-1" + counters: false,
		"8 16 sdb" + counters: false,
	} {
		d, err := parseDiskStats(line)
		if err != nil {
			t.Fatal(err)
		}
		dropUnaccountedFlushes(root, d)
		if (d.Flushes != nil) != accounted || (d.FlushTimeNs != nil) != accounted || d.GetDiscards() != 5 {
			t.Fatalf("%q: flushes %v, want present=%t", line, d, accounted)
		}
	}
}
