//go:build linux

package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	linuxDiskMountBytes    = 256
	linuxDiskMountsPerRow  = 8
	linuxDiskMountsPerScan = 512
	linuxKernelNameBytes   = 64
	linuxStackedPerDevice  = 64
	linuxPartitionsPerDisk = 128
	linuxDirEntriesPerScan = 1024
	// linuxClassEntries bounds host-wide directories such as SCSI devices,
	// SAS devices and by-path links: a host with 1,000 multipath disks fits.
	linuxClassEntries      = 16384
	linuxSectorBytes       = 512
	linuxTopologyDevices   = 8192
	linuxMetadataTextBytes = 256
)

// linuxRoots locates sysfs and devtmpfs. Tests substitute fixture trees.
type linuxRoots struct {
	sys string
	dev string
	run string // udev's device database lives below run/udev/data
}

func nativeLinuxRoots() linuxRoots { return linuxRoots{sys: "/sys", dev: "/dev", run: "/run"} }

func (r linuxRoots) devices() string { return filepath.Join(r.sys, "devices") + "/" }

// linuxBlockScan selects the bounded work of one walk. Only the drive
// topology probe reads stacking, capacity and identity evidence.
type linuxBlockScan struct {
	limit    int
	topology bool
}

// DiskDetails returns verified whole block-device and local mount details.
func DiskDetails() extension.Probe { return devicedetails.Disk(collectDiskDetails) }

type linuxBlockTopology struct {
	roots    linuxRoots
	byNumber map[uint64]*v1.DiskDetails
	byPath   map[string]*v1.DiskDetails
	nodes    []*linuxBlockNode
}

// linuxBlockNode keeps native evidence for one record of a topology walk.
type linuxBlockNode struct {
	disk     *v1.DiskDetails
	path     string
	ancestry linuxAncestry
	// layer marks kernel-created devices such as device-mapper, md and loop.
	layer bool
}

func collectDiskDetails(ctx context.Context, b *v1.Batch) error {
	m := b.GetMetadata()
	collectIdentity(ctx, m)
	topology, err := readLinuxBlockTopology(ctx, b, nativeLinuxRoots(), linuxBlockScan{limit: devicedetails.MaxDevices})
	if err != nil || len(b.GetRecords()) == 0 {
		return err
	}
	if attachMountsErr := topology.attachMounts(ctx, m); attachMountsErr != nil {
		return attachMountsErr
	}
	sortRecords(b)
	return nil
}

func readLinuxBlockTopology(
	ctx context.Context, b *v1.Batch, roots linuxRoots, scan linuxBlockScan,
) (linuxBlockTopology, error) {
	topology := linuxBlockTopology{roots: roots}
	blockRoot := filepath.Join(roots.sys, "block")
	dir, err := os.Open(blockRoot)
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
			if entries == scan.limit {
				enumerationGap(m, "block topology reached its device limit")
				return topology, nil
			}
			entries++
			topology.add(filepath.Join(blockRoot, name), scan.topology, b)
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

// add records one /sys/block entry, reading layers only for topology scans.
func (t *linuxBlockTopology) add(link string, layers bool, b *v1.Batch) {
	m := b.GetMetadata()
	name := filepath.Base(link)
	path, ok := linuxDevicePath(t.roots, link)
	if !ok || name != filepath.Base(path) || !utf8.ValidString(name) {
		enumerationGap(m, "some native block devices could not be identified")
		return
	}
	number, numberOK := linuxBlockNumber(path)
	if !numberOK && hiddenLinuxDisk(path) {
		return // NVMe multipath path nodes (nvmeXcYnZ): no device number; the head node is the disk.
	}
	if !numberOK || t.byNumber[number] != nil || t.byPath[path] != nil {
		enumerationGap(m, "some native block devices could not be identified")
		return
	}
	disk := &v1.DiskDetails{Name: name}
	ancestry := readLinuxAncestry(t.roots, path)
	layer := strings.HasPrefix(path, t.roots.devices()+"virtual/block/")
	classifyLinuxDisk(path, layer, &ancestry, disk)
	if layers {
		readLinuxBlockLayers(path, number, disk, m)
		t.nodes = append(t.nodes, &linuxBlockNode{disk: disk, path: path, ancestry: ancestry, layer: layer})
	}
	t.byNumber[number], t.byPath[path] = disk, disk
	b.Records = append(b.GetRecords(), &v1.Record{Id: name, Value: &v1.Record_DiskDetails{DiskDetails: disk}})
}

func linuxDevicePath(roots linuxRoots, link string) (string, bool) {
	path, ok := resolveLinuxLink(link)
	return path, ok && strings.HasPrefix(path, roots.devices())
}

// resolveLinuxLink resolves one sysfs symlink without following the target.
func resolveLinuxLink(link string) (string, bool) {
	target, err := os.Readlink(link)
	if err != nil {
		return "", false
	}
	path := filepath.Clean(target)
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(link), path)
	}
	return path, true
}

// hiddenLinuxDisk reports a disk the kernel marks hidden (GENHD_FL_HIDDEN).
// The "hidden" attribute reads a flag and sends no command.
func hiddenLinuxDisk(path string) bool {
	text, err := readSmall(filepath.Join(path, "hidden"))
	return err == nil && text == "1"
}

func linuxBlockNumber(path string) (uint64, bool) {
	raw, err := readSmall(filepath.Join(path, "dev"))
	if err != nil {
		return 0, false
	}
	dev, err := parseDeviceID(raw)
	return dev, err == nil && unix.Major(dev) != 0
}

// linuxAncestry summarizes the sysfs device ancestors of one device.
type linuxAncestry struct {
	endDevice   string
	host        string
	pci         string
	expanders   []string
	virtualBus  bool
	virtio      bool
	storageBus  bool
	nvme        bool
	usb         bool
	ata         bool
	mmc         bool
	fibre       bool
	iscsi       bool
	scsiHostBus bool
}

// readLinuxAncestry walks from start towards the devices root once.
func readLinuxAncestry(roots linuxRoots, start string) linuxAncestry {
	var a linuxAncestry
	for ancestor := start; strings.HasPrefix(ancestor, roots.devices()); ancestor = filepath.Dir(ancestor) {
		name := filepath.Base(ancestor)
		switch {
		case strings.HasPrefix(name, "end_device-") && a.endDevice == "":
			a.endDevice = ancestor
		case strings.HasPrefix(name, "expander-"):
			a.expanders = append(a.expanders, ancestor)
		case strings.HasPrefix(name, "rport-"):
			a.fibre = true
		case strings.HasPrefix(name, "session") && numericSuffix(name, "session"):
			a.iscsi = true
		case numericSuffix(name, "ata"):
			a.ata = true
		case numericSuffix(name, "host") && a.host == "":
			a.host = ancestor
		}
		link, err := os.Readlink(filepath.Join(ancestor, "subsystem"))
		if err != nil {
			continue
		}
		switch filepath.Base(link) {
		case "virtio":
			a.virtualBus, a.virtio = true, true
		case "xen", "vmbus":
			a.virtualBus = true
		case "nvme", "nvme-subsystem":
			a.nvme, a.storageBus = true, true
		case "ata", "scsi":
			a.storageBus, a.scsiHostBus = true, true
		case "mmc":
			a.mmc, a.storageBus = true, true
		case "usb":
			a.usb = true
		case "pci":
			if a.pci == "" {
				a.pci = name
			}
		}
	}
	return a
}

func numericSuffix(name, prefix string) bool {
	digits, ok := strings.CutPrefix(name, prefix)
	if !ok || digits == "" {
		return false
	}
	_, err := strconv.ParseUint(digits, 10, 32)
	return err == nil
}

func classifyLinuxDisk(path string, layer bool, a *linuxAncestry, disk *v1.DiskDetails) {
	if layer || a.virtualBus {
		// A virtual queue's rotational flag is not evidence of the backing medium.
		disk.VirtualDevice = true
		return
	}
	if !a.storageBus {
		return
	}
	if kind, err := readSmall(filepath.Join(path, "device/type")); err == nil && !linuxDriveSCSIType(kind) {
		return // Optical, tape and other SCSI devices have no drive medium.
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

// readLinuxBlockLayers reads capacity and stacking evidence. Every value is a
// cached kernel attribute; no device command is issued.
func readLinuxBlockLayers(path string, number uint64, disk *v1.DiskDetails, m *v1.Metadata) {
	disk.Major, disk.Minor = new(unix.Major(number)), new(unix.Minor(number))
	disk.SizeBytes = readLinuxSectors(filepath.Join(path, "size"))
	disk.LogicalBlockBytes = readLinuxUint32(filepath.Join(path, "queue/logical_block_size"))
	disk.PhysicalBlockBytes = readLinuxUint32(filepath.Join(path, "queue/physical_block_size"))
	if removable := readLinuxUint32(filepath.Join(path, "removable")); removable != nil && *removable <= 1 {
		disk.Removable = new(*removable == 1)
	}
	disk.Holders = readLinuxKernelNames(filepath.Join(path, "holders"), m)
	disk.Slaves = readLinuxKernelNames(filepath.Join(path, "slaves"), m)
	disk.DeviceMapperName = readLinuxText(filepath.Join(path, "dm/name"))
	disk.DeviceMapperUuid = readLinuxText(filepath.Join(path, "dm/uuid"))
	disk.Partitions = readLinuxPartitions(path, disk.GetName(), m)
}

func readLinuxPartitions(path, parent string, m *v1.Metadata) []*v1.BlockPartition {
	names := readLinuxDirNames(path, m)
	var partitions []*v1.BlockPartition
	for _, name := range names {
		if len(name) <= len(parent) || !strings.HasPrefix(name, parent) || !validKernelName(name) {
			continue
		}
		child := filepath.Join(path, name)
		number := readLinuxUint32(filepath.Join(child, "partition"))
		if number == nil {
			continue
		}
		dev, ok := linuxBlockNumber(child)
		if !ok {
			limitation(m, "some partitions could not be identified")
			continue
		}
		if len(partitions) == linuxPartitionsPerDisk {
			limitation(m, "block topology reached its per-device partition limit")
			break
		}
		partitions = append(partitions, &v1.BlockPartition{
			Name: name, Major: unix.Major(dev), Minor: unix.Minor(dev), Number: number,
			StartBytes: readLinuxSectors(filepath.Join(child, "start")),
			SizeBytes:  readLinuxSectors(filepath.Join(child, "size")),
			Holders:    readLinuxKernelNames(filepath.Join(child, "holders"), m),
		})
	}
	return partitions
}

// readLinuxDirNames returns sorted names of one bounded directory read.
func readLinuxDirNames(path string, m *v1.Metadata) []string {
	names, _ := readLinuxDirNamesLimit(path, linuxDirEntriesPerScan, m)
	return names
}

// readLinuxDirNamesLimit also reports whether the directory exists and was
// read completely within the limit.
func readLinuxDirNamesLimit(path string, limit int, m *v1.Metadata) ([]string, bool) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer closeNativeFile(dir, m)
	names, err := dir.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		limitation(m, "some native topology directories could not be read")
		return nil, false
	}
	complete := true
	if len(names) > limit {
		limitation(m, "some native topology directories exceed the entry limit")
		names, complete = names[:limit], false
	}
	slices.Sort(names)
	return names, complete
}

func readLinuxKernelNames(path string, m *v1.Metadata) []string {
	var out []string
	for _, name := range readLinuxDirNames(path, m) {
		if !validKernelName(name) {
			limitation(m, "some stacked block device names are invalid")
			continue
		}
		if len(out) == linuxStackedPerDevice {
			limitation(m, "block topology reached its stacked device limit")
			break
		}
		out = append(out, name)
	}
	return out
}

func validKernelName(name string) bool {
	return name != "" && len(name) <= linuxKernelNameBytes && name != "." && name != ".." &&
		printableLinuxText(name) && !strings.ContainsAny(name, "/ ")
}

func printableLinuxText(text string) bool {
	for i := range len(text) {
		if text[i] < ' ' || text[i] > '~' {
			return false
		}
	}
	return true
}

// readLinuxText returns a bounded printable attribute, or nil when it is
// absent, unreadable, empty or not printable ASCII.
func readLinuxText(path string) *string {
	text, err := readSmall(path)
	if err != nil || text == "" || len(text) > linuxMetadataTextBytes || !printableLinuxText(text) {
		return nil
	}
	return &text
}

func readLinuxUint32(path string) *uint32 {
	text, err := readSmall(path)
	if err != nil {
		return nil
	}
	value, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return nil
	}
	return new(uint32(value))
}

func readLinuxSectors(path string) *uint64 {
	text, err := readSmall(path)
	if err != nil {
		return nil
	}
	sectors, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return nil
	}
	bytes, ok := multiply(sectors, linuxSectorBytes)
	if !ok {
		return nil
	}
	return &bytes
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
	path, ok := linuxDevicePath(t.roots, filepath.Join(t.roots.sys, "dev/block", name))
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
