//go:build darwin

//nolint:testpackage // Exercise native topology proofs without exporting IOKit bindings.
package host

import (
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDiskTopologyProviderPaths(t *testing.T) {
	t.Parallel()
	const (
		physical  = 80
		alternate = 81
	)
	links := map[uint32][]uint32{
		// Snapshot -> volume -> container -> synthetic media -> APFS scheme ->
		// physical store -> partition scheme -> whole physical disk.
		12: {13}, 13: {14}, 14: {15}, 15: {16}, 16: {17}, 17: {18}, 18: {physical},
		19: {20}, 20: {physical},
		21: {22}, 22: {physical},
		23: {17, alternate},
		24: {17},
		26: {27}, 27: {26},
	}
	roots := map[uint64]*v1.DiskDetails{
		fixtureRegistryID(physical):  {Name: "disk0"},
		fixtureRegistryID(alternate): {Name: "disk8"},
	}
	for _, tc := range []struct {
		name  string
		entry uint32
		want  string
	}{
		{name: "direct whole disk", entry: physical, want: "disk0"},
		{name: "direct partition", entry: 19, want: "disk0"},
		{name: "APFS volume", entry: 13, want: "disk0"},
		{name: "APFS sealed snapshot", entry: 12, want: "disk0"},
		{name: "non-storage provider", entry: 21},
		{name: "multiple providers", entry: 23},
		{name: "invalidated iterator", entry: 24},
		{name: "missing provider", entry: 25},
		{name: "cyclic provider graph", entry: 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			i := fixtureDiskTopology(links, 22, 24)
			got := i.diskRoot(t.Context(), tc.entry, roots, 0)
			if got.GetName() != tc.want {
				t.Fatalf("disk root = %q; want %q", got.GetName(), tc.want)
			}
		})
	}
}

func fixtureRegistryID(entry uint32) uint64 { return 1<<32 + uint64(entry) }

func fixtureDiskTopology(links map[uint32][]uint32, nonStorage, invalid uint32) *diskTopology {
	const iteratorBit = 1 << 31
	positions := make(map[uint32][]uint32)
	return &diskTopology{
		ioKit: &ioKit{
			next: func(iterator uint32) uint32 {
				if rest := positions[iterator]; len(rest) != 0 {
					positions[iterator] = rest[1:]
					return rest[0]
				}
				return 0
			},
			release: func(uint32) int32 { return 0 },
			conforms: func(entry uint32, class string) bool {
				return class == "IOStorage" && entry != nonStorage
			},
		},
		parents: func(entry uint32, plane string, iterator *uint32) int32 {
			if plane != diskServicePlane {
				return 1
			}
			*iterator = entry | iteratorBit
			positions[*iterator] = links[entry]
			return 0
		},
		iteratorValid: func(iterator uint32) bool { return iterator != invalid|iteratorBit },
		registryID: func(entry uint32, id *uint64) int32 {
			*id = fixtureRegistryID(entry)
			return 0
		},
	}
}

func TestDiskTopologyCachedMountFiltering(t *testing.T) {
	t.Parallel()
	const local = unix.MNT_LOCAL
	long := "/" + strings.Repeat("é", 128)
	atLimit := "/" + strings.Repeat("é", 127) + "a"
	stats := []unix.Statfs_t{
		fixtureDiskStat(atLimit, "/dev/disk8s1", local),
		fixtureDiskStat("/Volumes/covered", "/dev/disk0s2", local),
		fixtureDiskStat("/Volumes/covered", "server:/remote", 0),
		fixtureDiskStat("/remote", "/dev/disk0s2", 0),
		fixtureDiskStat("/dev", "devfs", local),
		fixtureDiskStat("/missing", "/dev/disk0s", local),
		fixtureDiskStat("/forged", "/dev/disk0s2/child", local),
		fixtureDiskStat("relative", "/dev/disk0s2", local),
		fixtureDiskStat("/invalid\xff", "/dev/disk0s2", local),
		fixtureDiskStat("/control\x1f", "/dev/disk0s2", local),
		fixtureDiskStat("/format\u202e", "/dev/disk0s2", local),
		fixtureDiskStat("/separator\u2028", "/dev/disk0s2", local),
		fixtureDiskStat(long, "/dev/disk0s2", local),
		fixtureDiskStat("/", "/dev/disk3s1s1", local),
	}
	m := &v1.Metadata{}
	mounts := localDiskMounts(stats, m)
	if len(mounts) != 2 || mounts[0].path != "/" || mounts[0].source != "disk3s1s1" ||
		mounts[1].path != atLimit || mounts[1].source != "disk8s1" {
		t.Fatal("cached mount filtering lost a valid mount or kept an unverified mount")
	}
	if !m.GetPartial() {
		t.Fatal("discarded local mount evidence without reporting a limitation")
	}
}

func fixtureDiskStat(path, source string, flags uint32) unix.Statfs_t {
	s := unix.Statfs_t{Flags: flags, Bsize: 4_096, Blocks: 10, Bavail: 2}
	copy(s.Mntonname[:], path)
	copy(s.Mntfromname[:], source)
	return s
}

func TestDiskTopologyCachedCapacity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		blockSize          uint32
		blocks, available  uint64
		wantTotal, wantAvl *uint64
	}{
		{name: "available not free", blockSize: 4_096, blocks: 2_000_000, available: 2, wantTotal: new(uint64(8_192_000_000)), wantAvl: new(uint64(8_192))},
		{name: "zero is measured", blockSize: 4_096, wantTotal: new(uint64(0)), wantAvl: new(uint64(0))},
		{name: "undefined block size", blockSize: math.MaxUint32, blocks: 8, available: 2},
		{name: "zero block size", blocks: 8, available: 2},
		{name: "undefined available", blockSize: 1, blocks: 8, available: math.MaxUint64, wantTotal: new(uint64(8))},
		{name: "undefined total", blockSize: 1, blocks: math.MaxUint64, available: 2, wantAvl: new(uint64(2))},
		{name: "overflowing total", blockSize: 2, blocks: math.MaxUint64/2 + 1, available: 2, wantAvl: new(uint64(4))},
		{name: "inconsistent available", blockSize: 1, blocks: 8, available: 9, wantTotal: new(uint64(8))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stat := &unix.Statfs_t{Bsize: tc.blockSize, Blocks: tc.blocks, Bavail: tc.available, Bfree: tc.blocks}
			volume := cachedDiskVolume(diskMount{path: "/", stat: stat})
			if !equalDiskCapacity(volume.AvailableBytes, tc.wantAvl) ||
				!equalDiskCapacity(volume.TotalBytes, tc.wantTotal) {
				t.Fatal("capacity changed value or failed to preserve its presence")
			}
		})
	}
}

func equalDiskCapacity(a, b *uint64) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func TestDiskTopologyMountBudgets(t *testing.T) {
	t.Parallel()
	const diskCount = 65
	var disks [diskCount]*v1.DiskDetails
	var stats []unix.Statfs_t
	resolved := make(map[string]*v1.DiskDetails)
	for disk := diskCount - 1; disk >= 0; disk-- {
		disks[disk] = &v1.DiskDetails{Name: fmt.Sprintf("disk%d", disk)}
		for j := maxDiskMountsPerRow; j >= 0; j-- {
			source := fmt.Sprintf("disk%ds%d", disk, j+1)
			mount := fmt.Sprintf("/volume/%02d/%02d", disk, j)
			resolved[source] = disks[disk]
			stats = append(stats, fixtureDiskStat(mount, "/dev/"+source, unix.MNT_LOCAL))
		}
	}
	m := &v1.Metadata{}
	if err := appendDiskVolumes(t.Context(), localDiskMounts(stats, m), m, func(mount diskMount) *v1.DiskDetails {
		return resolved[mount.source]
	}); err != nil {
		t.Fatal(err)
	}
	for disk, details := range disks {
		volumes := details.GetVolumes()
		want := 8
		if disk == 64 {
			want = 0
		}
		if len(volumes) != want {
			t.Fatalf("disk %d has %d mounts; want %d", disk, len(volumes), want)
		}
		for j, volume := range volumes {
			if volume.GetMount() != fmt.Sprintf("/volume/%02d/%02d", disk, j) {
				t.Fatal("mount budget did not select stable path order")
			}
		}
	}
	if !m.GetPartial() {
		t.Fatal("mount budget loss was not reported")
	}
}

// bootVolumeCapacity returns the capacity of the local boot filesystem, read
// independently of the topology code, and fails unless it is a local APFS volume.
func bootVolumeCapacity(t *testing.T) uint64 {
	t.Helper()
	// Independent capacity reference for the local boot filesystem only.
	var root unix.Statfs_t
	if err := unix.Statfs("/", &root); err != nil {
		t.Fatalf("boot filesystem reference: %v", err)
	}
	if root.Flags&unix.MNT_LOCAL == 0 || unix.ByteSliceToString(root.Fstypename[:]) != "apfs" {
		t.Fatal("native disk verification requires a local APFS boot volume")
	}
	wantTotal, ok := multiply(root.Blocks, uint64(root.Bsize))
	if !ok || wantTotal == 0 {
		t.Fatal("boot filesystem reference has no usable capacity")
	}
	return wantTotal
}

// verifyBootVolumes checks every "/" volume in the batch against wantTotal and
// returns how many there are.
func verifyBootVolumes(t *testing.T, b *v1.Batch, wantTotal uint64) int {
	t.Helper()
	var roots int
	for _, record := range b.GetRecords() {
		disk := record.GetDiskDetails()
		for _, volume := range disk.GetVolumes() {
			if volume.GetMount() != "/" {
				continue
			}
			roots++
			if disk.GetLocation() == v1.DiskLocation_DISK_LOCATION_UNSPECIFIED ||
				disk.GetMedium() == v1.DiskMedium_DISK_MEDIUM_UNSPECIFIED {
				t.Fatal("boot filesystem lacks native physical classification")
			}
			if volume.GetTotalBytes() != wantTotal || volume.AvailableBytes == nil ||
				volume.GetAvailableBytes() > wantTotal {
				t.Fatal("boot filesystem capacity disagrees with the native reference")
			}
			t.Logf(
				"verified APFS boot volume: location=%s medium=%s available=%d total=%d",
				disk.GetLocation(),
				disk.GetMedium(),
				volume.GetAvailableBytes(),
				volume.GetTotalBytes(),
			)
		}
	}
	return roots
}

func TestDiskTopologyNativeAPFS(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_DARWIN_DISK_INTEGRATION") != "1" {
		t.Skip("set SYSTEMS_BROKER_DARWIN_DISK_INTEGRATION=1 on a physical Mac with an APFS boot volume")
	}
	if os.Geteuid() == 0 || os.Geteuid() != os.Getuid() {
		t.Fatal("native disk verification requires a regular unprivileged user")
	}
	wantTotal := bootVolumeCapacity(t)
	ctx, cancel := context.WithTimeout(t.Context(), maxCollectionTime)
	defer cancel()
	b := &v1.Batch{Metadata: &v1.Metadata{}}
	if err := collectDiskDetails(ctx, b); err != nil {
		t.Fatal(err)
	}
	if roots := verifyBootVolumes(t, b, wantTotal); roots != 1 {
		t.Fatalf("verified APFS boot volume associations: %d; want 1 (%v)", roots, b.GetMetadata().GetLimitations())
	}
}
