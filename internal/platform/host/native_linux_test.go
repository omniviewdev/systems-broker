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

func TestDiskStatsRejectsInvalidCounters(t *testing.T) {
	t.Parallel()
	for _, line := range []string{"", "8 0 sda 1", "x 0 sda 10 1 100 3 20 2 200 4 0 55 60", "8 0 sda -1 1 100 3 20 2 200 4 0 55 60", "8 0 sda 10 1 18446744073709551615 3 20 2 200 4 0 55 60", "8 0 sda 10 1 100 3 20 2 NaN 4 0 55 60"} {
		if _, err := parseDiskStats(line); err == nil {
			t.Fatalf("accepted %q", line)
		}
	}
}

func TestNativeMemoryCountersSeparateStallsAndSwap(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := bufio.NewScanner(
		strings.NewReader(
			"some avg10=0.10 avg60=0.04 avg300=0.01 total=1500\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n",
		),
	)
	some, full := scanMemoryPair(ctx, s, "some", "full", psiTotal)
	if some == nil || *some != 1500 || full == nil || *full != 0 {
		t.Fatal("PSI must preserve cumulative stall microseconds, including zero")
	}

	s = bufio.NewScanner(strings.NewReader("pgpgin 999\npgpgout 999\npswpin 3\npswpout 7\n"))
	in, out := scanMemoryPair(ctx, s, "pswpin", "pswpout", swapPages)
	pageSize := uint64(os.Getpagesize())
	if in == nil || *in != 3*pageSize || out == nil || *out != 7*pageSize {
		t.Fatal("paging must use native swap pages, not generic page activity")
	}
}

func TestNativeMemoryCounterUnavailableDoesNotBecomeZero(t *testing.T) {
	t.Parallel()
	for _, vmstat := range []string{
		"pswpout 0\n",
		"pswpin 18446744073709551615\npswpout 0\n",
		"pswpin 2\npswpin 3\npswpout 0\n",
	} {
		s := bufio.NewScanner(strings.NewReader(vmstat))
		in, out := scanMemoryPair(t.Context(), s, "pswpin", "pswpout", swapPages)
		if in != nil || out == nil || *out != 0 {
			t.Fatalf("missing, overflowing or ambiguous counter changed independent readings: %q", vmstat)
		}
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
