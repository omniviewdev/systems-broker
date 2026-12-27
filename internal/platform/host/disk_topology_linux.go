//go:build linux

package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/devicedetails"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const diskDirectoryBatch = 32 // Entries read from a native block directory per call.

const (
	linuxBlockRoot         = "/sys/block"
	linuxBlockNumbers      = "/sys/dev/block"
	linuxSysDevices        = "/sys/devices/"
	linuxDiskMountBytes    = 256
	linuxDiskMountsPerRow  = 8
	linuxDiskMountsPerScan = 512
)

// DiskDetails returns verified whole block-device and local mount details.
func DiskDetails() extension.Probe { return devicedetails.Disk(collectDiskDetails) }

type linuxBlockTopology struct {
	byNumber map[uint64]*v1.DiskDetails
	byPath   map[string]*v1.DiskDetails
}

func collectDiskDetails(ctx context.Context, b *v1.Batch) error {
	m := b.GetMetadata()
	collectIdentity(ctx, m)
	topology, err := readLinuxBlockTopology(ctx, b)
	if err != nil || len(b.GetRecords()) == 0 {
		return err
	}
	if attachMountsErr := topology.attachMounts(ctx, m); attachMountsErr != nil {
		return attachMountsErr
	}
	sortRecords(b)
	return nil
}

func readLinuxBlockTopology(ctx context.Context, b *v1.Batch) (linuxBlockTopology, error) {
	var topology linuxBlockTopology
	dir, err := os.Open(linuxBlockRoot)
	if err != nil {
		return topology, err
	}
	m := b.GetMetadata()
	defer closeNativeFile(dir, m)
	topology.byNumber = make(map[uint64]*v1.DiskDetails)
	topology.byPath = make(map[string]*v1.DiskDetails)
	var entries int
	for {
		names, readErr := dir.Readdirnames(diskDirectoryBatch)
		for _, name := range names {
			if errErr := ctx.Err(); errErr != nil {
				return topology, errErr
			}
			if entries == devicedetails.MaxDevices {
				enumerationGap(m, "block topology reached its device limit")
				return topology, nil
			}
			entries++
			topology.addDevice(name, b)
		}
		if errors.Is(readErr, io.EOF) {
			return topology, nil
		}
		if readErr != nil {
			enumerationGap(m, "native block topology scan incomplete")
			return topology, nil
		}
	}
}

// addDevice records one /sys/block entry, or notes that it could not be identified.
func (t *linuxBlockTopology) addDevice(name string, b *v1.Batch) {
	m := b.GetMetadata()
	path, ok := linuxBlockPath(filepath.Join(linuxBlockRoot, name))
	if !ok || name != filepath.Base(path) || !utf8.ValidString(name) {
		enumerationGap(m, "some native block devices could not be identified")
		return
	}
	number, numberOK := linuxBlockNumber(path)
	if !numberOK || t.byNumber[number] != nil || t.byPath[path] != nil {
		enumerationGap(m, "some native block devices could not be identified")
		return
	}
	disk := &v1.DiskDetails{Name: name}
	classifyLinuxDisk(path, disk)
	t.byNumber[number], t.byPath[path] = disk, disk
	b.Records = append(b.GetRecords(), &v1.Record{Id: name, Value: &v1.Record_DiskDetails{DiskDetails: disk}})
}

func linuxBlockPath(link string) (string, bool) {
	target, err := os.Readlink(link)
	if err != nil {
		return "", false
	}
	path := filepath.Clean(target)
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(link), path)
	}
	return path, strings.HasPrefix(path, linuxSysDevices)
}

func linuxBlockNumber(path string) (uint64, bool) {
	raw, err := readSmall(filepath.Join(path, "dev"))
	if err != nil {
		return 0, false
	}
	dev, err := parseDeviceID(raw)
	return dev, err == nil && unix.Major(dev) != 0
}

func classifyLinuxDisk(path string, disk *v1.DiskDetails) {
	if strings.HasPrefix(path, linuxSysDevices+"virtual/block/") {
		disk.VirtualDevice = true
		return
	}
	var storageBus bool
	for ancestor := filepath.Dir(path); strings.HasPrefix(ancestor, linuxSysDevices); ancestor = filepath.Dir(ancestor) {
		link, err := os.Readlink(filepath.Join(ancestor, "subsystem"))
		if err != nil {
			continue
		}
		switch filepath.Base(link) {
		case "virtio", "xen", "vmbus":
			// A virtual queue's rotational flag is not evidence of the backing medium.
			disk.VirtualDevice = true
			return
		case "ata", "scsi", "nvme", "mmc":
			storageBus = true
		}
	}
	if !storageBus {
		return
	}
	rotational, err := readSmall(filepath.Join(path, "queue/rotational"))
	if err != nil {
		return
	}
	switch rotational {
	case "0":
		disk.Medium = v1.DiskMedium_DISK_MEDIUM_SSD
	case "1":
		disk.Medium = v1.DiskMedium_DISK_MEDIUM_HDD
	}
}

func (t *linuxBlockTopology) mountDisk(number uint64) *v1.DiskDetails {
	if disk := t.byNumber[number]; disk != nil {
		return disk
	}
	name := strconv.FormatUint(
		uint64(unix.Major(number)),
		10,
	) + ":" + strconv.FormatUint(
		uint64(unix.Minor(number)),
		10,
	)
	path, ok := linuxBlockPath(filepath.Join(linuxBlockNumbers, name))
	if !ok {
		return nil
	}
	disk := t.byPath[filepath.Dir(path)]
	if disk == nil {
		return nil
	}
	// Sysfs encodes the partition's whole-device parent in its directory,
	// independent of device name and of aliases such as /dev/root.
	partition, err := readSmall(filepath.Join(path, "partition"))
	index, parseErr := strconv.ParseUint(partition, 10, 32)
	if err != nil || parseErr != nil || index == 0 {
		return nil
	}
	if dev, identified := linuxBlockNumber(path); !identified || dev != number {
		return nil
	}
	return disk
}

// loadMountTree reads the complete mount table and indexes its mount tree.
// It returns a nil table, after recording a limitation, when the table is not
// complete or is ambiguous.
func loadMountTree(ctx context.Context, m *v1.Metadata) ([]mountInfo, *mountTree, error) {
	mountMetadata := &v1.Metadata{EnumerationComplete: new(true)}
	mounts, err := readMountInfo(ctx, mountMetadata)
	if err != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if complete := err == nil && mountMetadata.GetEnumerationComplete(); !complete {
		limitation(m, "disk mounts unavailable: complete mount table not visible")
		return nil, nil, nil
	}
	tree, err := indexMountTree(ctx, mounts)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		limitation(m, "disk mounts unavailable: native mount tree is ambiguous")
		return nil, nil, nil
	}
	return mounts, tree, nil
}

// diskVolume describes one mount, with capacity when the filesystem reports a valid one.
func diskVolume(mi *mountInfo, m *v1.Metadata) *v1.DiskVolume {
	volume := &v1.DiskVolume{Mount: mi.mount}
	stat, statErr := statLinuxMount(mi)
	if statErr == nil {
		total, _, avail, valid := filesystemBytes(stat.Blocks, stat.Bfree, stat.Bavail, statBlockBytes(&stat))
		if valid {
			volume.TotalBytes, volume.AvailableBytes = new(total), new(avail)
		}
	}
	if volume.TotalBytes == nil {
		limitation(m, "some disk mount capacities are unavailable or invalid")
	}
	return volume
}

func (t *linuxBlockTopology) attachMounts(ctx context.Context, m *v1.Metadata) error {
	mounts, tree, err := loadMountTree(ctx, m)
	if tree == nil {
		return err
	}
	var count int
	for at := range mounts {
		if errErr := ctx.Err(); errErr != nil {
			return errErr
		}
		mi := &mounts[at]
		if !safeLocalFilesystem(mi.fs) || unix.Major(mi.deviceID) == 0 {
			continue
		}
		disk := t.mountDisk(mi.deviceID)
		if disk == nil {
			limitation(m, "some local mounts have no verified whole block-device association")
			continue
		}
		if !tree.queryable(at, mounts) || !validLinuxDiskMount(mi.mount) {
			limitation(m, "some disk mounts are covered, ambiguous or have no bounded path")
			continue
		}
		if count == linuxDiskMountsPerScan {
			limitation(m, "disk topology reached its total mount limit")
			break
		}
		if len(disk.GetVolumes()) == linuxDiskMountsPerRow {
			limitation(m, "disk topology reached its per-device mount limit")
			continue
		}
		volume := diskVolume(mi, m)
		disk.Volumes = append(disk.GetVolumes(), volume)
		count++
	}
	return nil
}

func validLinuxDiskMount(path string) bool {
	return len(path) > 0 && len(path) <= linuxDiskMountBytes && path[0] == '/' && utf8.ValidString(path) &&
		!strings.ContainsFunc(
			path,
			func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) },
		)
}
