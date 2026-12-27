//go:build darwin

package host

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	diskServicePlane     = "IOService"
	maxDiskDetailRows    = 256
	maxDiskMediaEntries  = 4096
	maxDiskProviderHops  = 32
	maxDiskMountBytes    = 256
	maxDiskMountsPerRow  = 8
	maxDiskMountsPerScan = 512
	maxDiskMountBuffer   = 16 << 20
)

type diskTopology struct {
	*ioKit

	matchBSD       func(uint32, uint32, string) uintptr
	matchService   func(uint32, uintptr) uint32
	parents        func(uint32, string, *uint32) int32
	iteratorValid  func(uint32) bool
	registryID     func(uint32, *uint64) int32
	cfType         func(uintptr) uintptr
	booleanType    uintptr
	dictionaryType uintptr
	numberType     uintptr
	stringType     uintptr
}

func openDiskTopology() (*diskTopology, error) {
	kit, err := openIOKit()
	if err != nil {
		return nil, err
	}
	i := &diskTopology{ioKit: kit}
	var booleanType, dictionaryType, numberType, stringType func() uintptr
	for _, binding := range []struct {
		handle uintptr
		name   string
		target any
	}{
		{kit.io, "IOBSDNameMatching", &i.matchBSD},
		{kit.io, "IOServiceGetMatchingService", &i.matchService},
		{kit.io, "IORegistryEntryGetParentIterator", &i.parents},
		{kit.io, "IOIteratorIsValid", &i.iteratorValid},
		{kit.io, "IORegistryEntryGetRegistryEntryID", &i.registryID},
		{kit.cf, "CFGetTypeID", &i.cfType},
		{kit.cf, "CFBooleanGetTypeID", &booleanType},
		{kit.cf, "CFDictionaryGetTypeID", &dictionaryType},
		{kit.cf, "CFNumberGetTypeID", &numberType},
		{kit.cf, "CFStringGetTypeID", &stringType},
	} {
		if bindErr := bindNative(binding.handle, binding.name, binding.target); bindErr != nil {
			return nil, errors.Join(bindErr, i.close())
		}
	}
	i.booleanType = booleanType()
	i.dictionaryType = dictionaryType()
	i.numberType = numberType()
	i.stringType = stringType()
	return i, nil
}

func collectDiskDetails(ctx context.Context, b *v1.Batch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	i, err := openDiskTopology()
	if err != nil {
		return err
	}
	defer func() {
		if i.close() != nil {
			limitation(b.GetMetadata(), "native disk topology libraries could not be closed")
		}
	}()
	roots, err := i.wholeDisks(ctx, b.GetMetadata())
	if err != nil || len(roots) == 0 {
		return err
	}
	if attachErr := i.attachMounts(ctx, roots, b.GetMetadata()); attachErr != nil {
		return attachErr
	}
	for _, disk := range roots {
		b.Records = append(
			b.GetRecords(),
			&v1.Record{Id: disk.GetName(), Value: &v1.Record_DiskDetails{DiskDetails: disk}},
		)
	}
	sortRecords(b)
	return ctx.Err()
}

func (i *diskTopology) wholeDisks(ctx context.Context, m *v1.Metadata) (map[uint64]*v1.DiskDetails, error) {
	matching := i.matching("IOMedia")
	if matching == 0 {
		return nil, errors.New("IOKit media matching unavailable")
	}
	var iterator uint32
	if i.services(0, matching, &iterator) != 0 {
		return nil, errors.New("IOKit media iterator unavailable")
	}
	defer i.release(iterator)
	roots := make(map[uint64]*v1.DiskDetails)
	names := make(map[string]uint64)
	for scanned := range maxDiskMediaEntries + 1 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		media := i.next(iterator)
		if media == 0 {
			break
		}
		if scanned == maxDiskMediaEntries {
			i.release(media)
			limitation(m, "disk topology media scan reached its entry limit")
			break
		}
		id, disk := i.physicalDisk(media, m)
		i.release(media)
		if disk == nil {
			continue
		}
		name := disk.GetName()
		if prior, seen := names[name]; seen {
			if prior != id {
				delete(roots, prior)
				names[name] = 0
				limitation(m, "disk topology omitted an ambiguous whole disk name")
			}
			continue
		}
		if len(names) == maxDiskDetailRows {
			limitation(m, "disk topology reached its whole disk limit")
			continue
		}
		names[name], roots[id] = id, disk
	}
	if !i.iteratorValid(iterator) {
		limitation(m, "IOKit media changed during disk topology collection")
		clear(roots)
	}
	return roots, nil
}

// physicalDisk requires the same whole-media/block-driver relationship as the
// I/O counter collector, plus an affirmed physical interconnect location.
func (i *diskTopology) physicalDisk(media uint32, m *v1.Metadata) (uint64, *v1.DiskDetails) {
	whole := i.getProperty(media, "Whole")
	if whole == 0 {
		return 0, nil
	}
	isWhole := i.cfType(whole) == i.booleanType && i.boolean(whole)
	i.cfRelease(whole)
	if !isWhole {
		return 0, nil
	}
	driver := i.onlyParent(media)
	if driver == 0 {
		return 0, nil
	}
	defer i.release(driver)
	if !i.conforms(driver, "IOBlockStorageDriver") {
		return 0, nil
	}
	device := i.onlyParent(driver)
	if device == 0 {
		limitation(m, "whole disk native device unavailable")
		return 0, nil
	}
	defer i.release(device)
	if !i.conforms(device, "IOBlockStorageDevice") {
		limitation(m, "whole disk native device unavailable")
		return 0, nil
	}
	protocol := i.getProperty(device, "Protocol Characteristics")
	if protocol != 0 {
		defer i.cfRelease(protocol)
	}
	locationHint := i.characteristic(protocol, "Physical Interconnect Location")
	if locationHint == "File" || locationHint == "RAM" ||
		i.characteristic(protocol, "Physical Interconnect") == "Virtual Interface" {
		return 0, nil
	}
	location, physical := physicalDiskLocation(locationHint)
	if !physical {
		limitation(m, "whole disk has no verified physical interconnect location")
		return 0, nil
	}
	name := i.diskStringProperty(media, "BSD Name")
	id := i.entryID(media)
	if id == 0 || !validDiskBSDName(name, false) {
		limitation(m, "whole disk native identity unavailable")
		return 0, nil
	}
	var medium v1.DiskMedium
	if properties := i.getProperty(device, "Device Characteristics"); properties != 0 {
		medium = physicalDiskMedium(i.characteristic(properties, "Medium Type"))
		i.cfRelease(properties)
	}
	return id, &v1.DiskDetails{Name: name, Location: location, Medium: medium}
}

// These exact strings are defined in the public IOKit storage headers
// IOStorageProtocolCharacteristics.h and IOStorageDeviceCharacteristics.h.
func physicalDiskLocation(location string) (v1.DiskLocation, bool) {
	switch location {
	case "Internal":
		return v1.DiskLocation_DISK_LOCATION_INTERNAL, true
	case "External":
		return v1.DiskLocation_DISK_LOCATION_EXTERNAL, true
	case "Internal/External":
		return v1.DiskLocation_DISK_LOCATION_UNSPECIFIED, true
	default:
		return v1.DiskLocation_DISK_LOCATION_UNSPECIFIED, false
	}
}

func physicalDiskMedium(medium string) v1.DiskMedium {
	switch medium {
	case "Solid State":
		return v1.DiskMedium_DISK_MEDIUM_SSD
	case "Rotational":
		return v1.DiskMedium_DISK_MEDIUM_HDD
	default:
		return v1.DiskMedium_DISK_MEDIUM_UNSPECIFIED
	}
}

func (i *diskTopology) characteristic(dictionary uintptr, field string) string {
	if dictionary == 0 || i.cfType(dictionary) != i.dictionaryType {
		return ""
	}
	key := i.key(field)
	if key == 0 {
		return ""
	}
	defer i.cfRelease(key)
	return i.diskString(i.dictionary(dictionary, key))
}

func (i *diskTopology) diskStringProperty(media uint32, property string) string {
	value := i.getProperty(media, property)
	if value == 0 {
		return ""
	}
	defer i.cfRelease(value)
	return i.diskString(value)
}

func (i *diskTopology) diskString(value uintptr) string {
	var buf [32]byte
	if value == 0 || i.cfType(value) != i.stringType ||
		!i.stringCopy(value, &buf[0], int64(len(buf)), cfStringEncodingUTF8) {
		return ""
	}
	return unix.ByteSliceToString(buf[:])
}

func (i *diskTopology) diskNumberProperty(media uint32, property string) (int64, bool) {
	value := i.getProperty(media, property)
	if value == 0 {
		return 0, false
	}
	defer i.cfRelease(value)
	if i.cfType(value) != i.numberType {
		return 0, false
	}
	var n int64
	ok := i.number(value, cfNumberSInt64Type, &n)
	return n, ok
}

func (i *diskTopology) entryID(entry uint32) uint64 {
	var id uint64
	if i.registryID(entry, &id) != 0 {
		return 0
	}
	return id
}

// onlyParent returns one retained provider. Never select a first parent from
// a multi-provider or changing graph (for example, a multi-store container).
func (i *diskTopology) onlyParent(entry uint32) uint32 {
	var iterator uint32
	if i.parents(entry, diskServicePlane, &iterator) != 0 {
		return 0
	}
	defer i.release(iterator)
	parent := i.next(iterator)
	if parent == 0 {
		return 0
	}
	if other := i.next(iterator); other != 0 {
		i.release(other)
		i.release(parent)
		return 0
	}
	if !i.iteratorValid(iterator) {
		i.release(parent)
		return 0
	}
	return parent
}

// diskRoot follows IOStorage provider links, not BSD name prefixes. An APFS
// snapshot can reach a volume, a container and its physical store this way.
// Whole is not a stopping condition: a synthesized container is whole too.
func (i *diskTopology) diskRoot(
	ctx context.Context,
	entry uint32,
	roots map[uint64]*v1.DiskDetails,
	hops int,
) *v1.DiskDetails {
	if hops >= maxDiskProviderHops || ctx.Err() != nil {
		return nil
	}
	if root := roots[i.entryID(entry)]; root != nil {
		return root
	}
	parent := i.onlyParent(entry)
	if parent == 0 {
		return nil
	}
	defer i.release(parent)
	if !i.conforms(parent, "IOStorage") {
		return nil
	}
	return i.diskRoot(ctx, parent, roots, hops+1)
}

func (i *diskTopology) mountDisk(
	ctx context.Context,
	mount diskMount,
	roots map[uint64]*v1.DiskDetails,
) *v1.DiskDetails {
	match := i.matchBSD(0, 0, mount.source)
	if match == 0 {
		return nil
	}
	media := i.matchService(0, match)
	if media == 0 {
		return nil
	}
	defer i.release(media)
	if !i.conforms(media, "IOMedia") {
		return nil
	}
	// Confirm the cached mount's exact source with the media's dev_t as
	// well. Native disk filesystems such as APFS report this in fsid[0];
	// omit mounts on filesystems where that evidence is unavailable.
	dev := uint64(int64(mount.stat.Fsid.Val[0]) & math.MaxUint32)
	major, majorOK := i.diskNumberProperty(media, "BSD Major")
	minor, minorOK := i.diskNumberProperty(media, "BSD Minor")
	if !majorOK || !minorOK || major != int64(unix.Major(dev)) || minor != int64(unix.Minor(dev)) {
		return nil
	}
	return i.diskRoot(ctx, media, roots, 0)
}

func cachedDiskMounts(m *v1.Metadata) []unix.Statfs_t {
	// MNT_NOWAIT reads cached data only. Never open a mount path or refresh
	// capacity: a remote, covered or replaced mount must not cause I/O.
	count, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
	if err != nil {
		limitation(m, "cached disk mount table unavailable")
		return nil
	}
	if count == 0 {
		return nil
	}
	if count >= maxDiskMountBuffer/int(unsafe.Sizeof(unix.Statfs_t{})) {
		limitation(m, "cached disk mount table exceeded its buffer limit")
		return nil
	}
	stats := make([]unix.Statfs_t, count+1)
	n, err := unix.Getfsstat(stats, unix.MNT_NOWAIT)
	if err != nil || n >= len(stats) {
		limitation(m, "complete cached disk mount table unavailable")
		return nil
	}
	limitation(m, "disk mount capacities are cached; mount and media observations are not atomic")
	return stats[:n]
}

func (i *diskTopology) attachMounts(ctx context.Context, roots map[uint64]*v1.DiskDetails, m *v1.Metadata) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return appendDiskVolumes(ctx, localDiskMounts(cachedDiskMounts(m), m), m, func(mount diskMount) *v1.DiskDetails {
		return i.mountDisk(ctx, mount, roots)
	})
}

func appendDiskVolumes(
	ctx context.Context,
	mounts []diskMount,
	m *v1.Metadata,
	resolve func(diskMount) *v1.DiskDetails,
) error {
	var emitted int
	for _, mount := range mounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		if emitted == maxDiskMountsPerScan {
			limitation(m, "disk topology reached its total mount limit")
			break
		}
		disk := resolve(mount)
		if disk == nil {
			limitation(m, "some disk mounts lack a verified single physical disk association")
			continue
		}
		if len(disk.GetVolumes()) == maxDiskMountsPerRow {
			limitation(m, "disk topology reached its per-disk mount limit")
			continue
		}
		volume := cachedDiskVolume(mount)
		if volume.TotalBytes == nil || volume.AvailableBytes == nil {
			limitation(m, "some disk mount capacity counters are unavailable or invalid")
		}
		disk.Volumes = append(disk.GetVolumes(), volume)
		emitted++
	}
	return ctx.Err()
}

type diskMount struct {
	path   string
	source string // Exact IOMedia BSD name from the kernel, without /dev/.
	stat   *unix.Statfs_t
}

func localDiskMounts(stats []unix.Statfs_t, m *v1.Metadata) []diskMount {
	var mounts []diskMount
	counts := make(map[string]uint8)
	for j := range stats {
		s := &stats[j]
		if s.Flags&unix.MNT_LOCAL == 0 || !bytes.HasPrefix(s.Mntfromname[:], []byte("/dev/disk")) {
			continue
		}
		source := string(terminatedBytes(s.Mntfromname[len("/dev/") : len("/dev/")+32]))
		if !validDiskBSDName(source, true) {
			limitation(m, "some local disk mounts have no usable native source")
			continue
		}
		path := string(terminatedBytes(s.Mntonname[:maxDiskMountBytes+1]))
		if !validDiskMountPath(path) {
			limitation(m, "some disk mounts have no usable bounded path")
			continue
		}
		counts[path] = 0
		mounts = append(mounts, diskMount{path: path, source: source, stat: s})
	}
	if len(mounts) == 0 {
		return nil
	}
	// A local disk mount can be covered by another entry, including a
	// remote filesystem. Do not attribute a path with ambiguous ownership.
	for j := range stats {
		path := terminatedBytes(stats[j].Mntonname[:maxDiskMountBytes+1])
		if count, candidate := counts[string(path)]; candidate && count < 2 {
			counts[string(path)] = count + 1
		}
	}
	mounts = slices.DeleteFunc(mounts, func(mount diskMount) bool {
		if counts[mount.path] == 1 {
			return false
		}
		limitation(m, "some disk mount paths have ambiguous ownership")
		return true
	})
	slices.SortFunc(mounts, func(a, b diskMount) int { return cmp.Compare(a.path, b.path) })
	return mounts
}

func terminatedBytes(field []byte) []byte {
	if terminated, _, found := bytes.Cut(field, []byte{0}); found {
		return terminated
	}
	return nil
}

// Validate syntax only; never interpret a slice suffix as an ownership edge.
func validDiskBSDName(name string, slicesOK bool) bool {
	numbers, ok := strings.CutPrefix(name, "disk")
	if !ok || len(name) >= 32 {
		return false
	}
	for {
		number, rest, more := strings.Cut(numbers, "s")
		if len(number) == 0 || len(number) > 10 || len(number) > 1 && number[0] == '0' {
			return false
		}
		for j := range len(number) {
			if number[j] < '0' || number[j] > '9' {
				return false
			}
		}
		if !more {
			return true
		}
		if !slicesOK {
			return false
		}
		numbers = rest
	}
}

func validDiskMountPath(path string) bool {
	return len(path) > 0 && len(path) <= maxDiskMountBytes && path[0] == '/' && utf8.ValidString(path) &&
		!strings.ContainsFunc(
			path,
			func(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) },
		)
}

func cachedDiskVolume(mount diskMount) *v1.DiskVolume {
	v := &v1.DiskVolume{Mount: mount.path}
	s := mount.stat
	if s.Bsize == 0 || s.Bsize == math.MaxUint32 {
		return v
	}
	// getfsstat sets undefined counters to -1 (unsigned here). Preserve
	// each valid counter independently, and never add APFS shared space.
	if total, ok := multiply(s.Blocks, uint64(s.Bsize)); s.Blocks != math.MaxUint64 && ok {
		v.TotalBytes = new(total)
	}
	if available, ok := multiply(s.Bavail, uint64(s.Bsize)); s.Bavail != math.MaxUint64 && s.Bavail <= s.Blocks && ok {
		v.AvailableBytes = new(available)
	}
	return v
}
