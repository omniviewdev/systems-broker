//go:build linux

package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	linuxIdentityBytes    = 64
	linuxByPathBytes      = 255
	linuxLinkEntries      = 32768
	linuxZvolDepth        = 16
	linuxVPDHeaderBytes   = 4
	linuxVPDSerialPage    = 0x80
	linuxMegaraidPDLimit  = 2 // megaraid_sas presents passthrough drives on channels 0 and 1.
	linuxPathInfoBytes    = 4096
	linuxSCSIAddressParts = 4
	linuxRAIDNoLevel      = "N/A"
	linuxNoFirmwareBay    = 0xffff // mpt3sas reports this for devices outside an enclosure.
	linuxUdevDataBytes    = 64 << 10
)

// SCSI peripheral device types that are drives: direct access, reduced block
// commands and host-managed zoned block devices.
func linuxDriveSCSIType(kind string) bool { return kind == "0" || kind == "14" || kind == "20" }

// Hosts whose block devices are logical volumes unless the driver marks a
// device as a physical passthrough drive.
func linuxRAIDDriver(driver string) bool {
	switch driver {
	case "megaraid_sas", "megaraid", "aacraid", "hpsa", "smartpqi", "arcmsr", "3w-9xxx", "3w-sas", "3w-xxxx", "ips":
		return true
	default:
		return false
	}
}

// linuxDrivePath is one physical drive path before multipath merging.
type linuxDrivePath struct {
	node       *linuxBlockNode
	ref        *v1.DriveRef
	path       *v1.DrivePath
	scsiDevice string
	// group overrides the merge key: NVMe namespaces merge per subsystem and
	// identity, and USB paths never merge.
	group string
}

// linuxDevLinks indexes udev and driver symlinks by kernel device name.
type linuxDevLinks struct {
	byPath map[string]string
	md     map[string]string
	zvol   map[string]string
}

func readLinuxDevLinks(ctx context.Context, roots linuxRoots, known map[string]bool, m *v1.Metadata) linuxDevLinks {
	links := linuxDevLinks{byPath: map[string]string{}, md: map[string]string{}, zvol: map[string]string{}}
	scan := linuxLinkScan{ctx: ctx, known: known, m: m, budget: linuxLinkEntries}
	scan.walk(filepath.Join(roots.dev, "disk/by-path"), "", 0, links.byPath)
	scan.walk(filepath.Join(roots.dev, "md"), "", 0, links.md)
	scan.walk(filepath.Join(roots.dev, "zvol"), "", linuxZvolDepth, links.zvol)
	return links
}

// linuxLinkScan maps symlink names to whole-device kernel names under one
// shared entry budget.
type linuxLinkScan struct {
	ctx    context.Context
	known  map[string]bool
	m      *v1.Metadata
	budget int
}

func (s *linuxLinkScan) walk(dir, prefix string, depth int, out map[string]string) {
	names, _ := readLinuxDirNamesLimit(dir, linuxClassEntries, s.m)
	for _, name := range names {
		if s.ctx.Err() != nil {
			return
		}
		if s.budget == 0 {
			limitation(s.m, "device link scan reached its entry limit")
			return
		}
		s.budget--
		if !printableLinuxText(name) || name == "." || name == ".." {
			continue
		}
		s.entry(filepath.Join(dir, name), prefix+name, depth, out)
	}
}

// entry records one link. When a device has several names, the shortest and
// then lexically first is kept.
func (s *linuxLinkScan) entry(path, label string, depth int, out map[string]string) {
	info, err := os.Lstat(path)
	if err != nil {
		return
	}
	if info.IsDir() {
		if depth > 0 {
			s.walk(path, label+"/", depth-1, out)
		}
		return
	}
	target, err := os.Readlink(path)
	device := filepath.Base(target)
	if err != nil || len(label) > linuxByPathBytes || !s.known[device] {
		return // Partitions and unrelated nodes have no whole-device record.
	}
	if old, ok := out[device]; !ok || len(label) < len(old) || len(label) == len(old) && label < old {
		out[device] = label
	}
}

// readLinuxDrivePath reads identity for a non-layer whole device. It returns
// nil for devices that are not drives, such as optical drives or RAID volumes.
func readLinuxDrivePath(roots linuxRoots, node *linuxBlockNode, links *linuxDevLinks) *linuxDrivePath {
	disk := node.disk
	if node.layer {
		return nil // Includes an NVMe multipath head; its hidden per-controller nodes are the paths.
	}
	device, _ := resolveLinuxLink(filepath.Join(node.path, "device"))
	a := &node.ancestry
	path := &v1.DrivePath{BlockDevice: disk.GetName(), ByPath: optionalText(links.byPath[disk.GetName()])}
	out := &linuxDrivePath{node: node, path: path}
	scsiType, scsiErr := readSmall(filepath.Join(device, "type"))
	scsi := device != "" && scsiErr == nil
	if a.host != "" {
		path.HostDriver = readLinuxText(filepath.Join(a.host, "scsi_host", filepath.Base(a.host), "proc_name"))
	}
	if scsi {
		if !linuxDriveSCSIType(scsiType) {
			return nil
		}
		driver := path.GetHostDriver()
		if linuxRAIDDriver(driver) && !linuxPhysicalBehindRAID(device, driver) {
			disk.RaidController = &driver
			return nil
		}
		out.scsiDevice = device
		path.State = readLinuxText(filepath.Join(device, "state"))
		readLinuxControllerBay(device, path)
	} else if !a.storageBus && !a.virtualBus {
		return nil
	}
	if a.pci != "" && printableLinuxText(a.pci) {
		path.ControllerPci = &a.pci
	}
	readLinuxSASPath(a, path)
	out.ref = readLinuxDriveRef(roots, node, device, scsi, path)
	if transport := out.ref.GetTransport(); transport == v1.DriveTransport_DRIVE_TRANSPORT_NVME {
		// Namespaces and controller paths of one subsystem are one drive.
		subsystem := device
		if nqn := readLinuxText(filepath.Join(device, "subsysnqn")); nqn != nil {
			subsystem = *nqn
		}
		out.group = "\x00nvme\x00" + subsystem + "\x00" + out.ref.GetKey()
	} else if transport == v1.DriveTransport_DRIVE_TRANSPORT_USB {
		out.group = "\x00usb\x00" + disk.GetName() // Bridges clone identities across bays.
	}
	return out
}

func optionalText(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// linuxPhysicalBehindRAID recognizes driver-marked passthrough drives.
func linuxPhysicalBehindRAID(device, driver string) bool {
	switch driver {
	case "hpsa", "smartpqi":
		level, err := readSmall(filepath.Join(device, "raid_level"))
		return err == nil && level == linuxRAIDNoLevel
	case "megaraid_sas":
		parts := strings.Split(filepath.Base(device), ":")
		if len(parts) != linuxSCSIAddressParts {
			return false
		}
		channel, err := strconv.ParseUint(parts[1], 10, 32)
		return err == nil && channel < linuxMegaraidPDLimit
	default:
		return false
	}
}

// linuxTransport names the attachment. A RAID controller hides the physical
// link of its passthrough drives, so their transport stays unspecified.
func linuxTransport(a *linuxAncestry, scsi bool, hostDriver string) v1.DriveTransport {
	switch {
	case linuxRAIDDriver(hostDriver):
		return v1.DriveTransport_DRIVE_TRANSPORT_UNSPECIFIED
	case a.virtio:
		return v1.DriveTransport_DRIVE_TRANSPORT_VIRTIO
	case a.nvme:
		return v1.DriveTransport_DRIVE_TRANSPORT_NVME
	case a.usb:
		return v1.DriveTransport_DRIVE_TRANSPORT_USB
	case a.endDevice != "":
		return v1.DriveTransport_DRIVE_TRANSPORT_SAS
	case a.ata:
		return v1.DriveTransport_DRIVE_TRANSPORT_SATA
	case a.mmc:
		return v1.DriveTransport_DRIVE_TRANSPORT_MMC
	case a.fibre:
		return v1.DriveTransport_DRIVE_TRANSPORT_FIBRE_CHANNEL
	case a.iscsi:
		return v1.DriveTransport_DRIVE_TRANSPORT_ISCSI
	case scsi && a.scsiHostBus:
		return v1.DriveTransport_DRIVE_TRANSPORT_SCSI
	default:
		return v1.DriveTransport_DRIVE_TRANSPORT_UNSPECIFIED
	}
}

func readLinuxDriveRef(
	roots linuxRoots, node *linuxBlockNode, device string, scsi bool, path *v1.DrivePath,
) *v1.DriveRef {
	a := &node.ancestry
	ref := &v1.DriveRef{Transport: linuxTransport(a, scsi, path.GetHostDriver())}
	var wwid string
	switch {
	case scsi:
		ref.Vendor = readLinuxIdentity(filepath.Join(device, "vendor"))
		ref.Model = readLinuxIdentity(filepath.Join(device, "model"))
		ref.Serial = readLinuxVPDSerial(filepath.Join(device, "vpd_pg80"))
		wwid, _ = readSmall(filepath.Join(device, "wwid"))
	case a.nvme:
		// The serial and model identify the NVM subsystem. Namespace
		// identifiers (EUI-64, NGUID, UUID) identify namespaces, not drives.
		ref.Model = readLinuxIdentity(filepath.Join(device, "model"))
		ref.Serial = readLinuxIdentity(filepath.Join(device, "serial"))
	case a.mmc:
		ref.Model = readLinuxIdentity(filepath.Join(device, "name"))
		ref.Serial = readLinuxIdentity(filepath.Join(device, "serial"))
	case a.virtio:
		// The virtio-blk "serial" attribute sends VIRTIO_BLK_T_GET_ID to the
		// device and waits without a timeout; udev's copy is read instead.
		ref.Serial = readVirtioUdevSerial(roots, node.disk)
	}
	ref.Wwn = linuxWWN(wwid)
	if ref.Wwn != nil && path.SasAddress != nil &&
		strings.EqualFold(ref.GetWwn(), fmt.Sprintf("naa.%016x", path.GetSasAddress())) {
		// A translation layer derived the WWN from the port address; it follows the bay.
		ref.Wwn = nil
	}
	switch {
	case ref.Wwn != nil:
		ref.Key, ref.Strength = "wwn:"+ref.GetWwn(), v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_WWN
	case ref.Serial != nil:
		ref.Key, ref.Strength = serialKey(ref), v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_SERIAL
	default:
		pathKey(ref, path)
	}
	return ref
}

func serialKey(ref *v1.DriveRef) string {
	return "serial:" + keyPart(ref.GetVendor()) + ":" + keyPart(ref.GetModel()) + ":" + keyPart(ref.GetSerial())
}

// pathKey assigns the weakest unique keys. Paths and kernel names are unique
// on one host but change with cabling and across boots. Single-component keys
// keep their text: everything after the fixed prefix is the component.
func pathKey(ref *v1.DriveRef, path *v1.DrivePath) {
	if path.ByPath != nil {
		ref.Key, ref.Strength = "path:"+path.GetByPath(), v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_PATH
		return
	}
	ref.Key = "kernel:" + path.GetBlockDevice()
	ref.Strength = v1.DriveIdentityStrength_DRIVE_IDENTITY_STRENGTH_KERNEL_NAME
}

// keyPart percent-encodes the serial key separator so components cannot collide.
func keyPart(text string) string {
	if !strings.ContainsAny(text, "%:") {
		return text
	}
	return strings.NewReplacer("%", "%25", ":", "%3A").Replace(text)
}

// linuxWWN accepts only globally unique identifier forms. The kernel's "t10."
// and "nvme." forms embed vendor, model and serial and are not WWNs.
func linuxWWN(wwid string) *string {
	if len(wwid) > linuxMetadataTextBytes || !printableLinuxText(wwid) || strings.ContainsRune(wwid, ' ') {
		return nil
	}
	for _, prefix := range [...]string{"naa.", "eui.", "uuid."} {
		id, ok := strings.CutPrefix(wwid, prefix)
		if ok && strings.Trim(id, "0-") != "" {
			return &wwid
		}
	}
	return nil
}

func readLinuxIdentity(path string) *string {
	text, err := readSmall(path)
	if err != nil {
		return nil
	}
	return identityText(text)
}

// identityText trims and bounds one device-supplied identity string.
func identityText(text string) *string {
	text = strings.Trim(text, " \x00\t\n")
	if text == "" || len(text) > linuxIdentityBytes || !printableLinuxText(text) {
		return nil
	}
	return &text
}

// readLinuxVPDSerial decodes the kernel's cached Unit Serial Number VPD page.
func readLinuxVPDSerial(path string) *string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	page := make([]byte, linuxVPDHeaderBytes+linuxMetadataTextBytes)
	n, _ := f.Read(page)
	if f.Close() != nil || n < linuxVPDHeaderBytes || page[1] != linuxVPDSerialPage {
		return nil
	}
	length := int(binary.BigEndian.Uint16(page[2:4]))
	if linuxVPDHeaderBytes+length > n {
		return nil
	}
	return identityText(string(page[linuxVPDHeaderBytes : linuxVPDHeaderBytes+length]))
}

// readLinuxBounded reads a whole file of at most limit bytes.
func readLinuxBounded(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	b, readErr := io.ReadAll(io.LimitReader(f, limit+1))
	if readErr = errors.Join(readErr, f.Close()); readErr != nil {
		return "", readErr
	}
	if int64(len(b)) > limit {
		return "", errors.New("native file exceeds its size limit")
	}
	return string(b), nil
}

// readVirtioUdevSerial reads a virtio disk's serial from udev's device
// database (run/udev/data/b<major>:<minor>), which udev wrote when it added
// the device; it sends no command. The serial counts only when the same entry
// also carries udev's disk/by-id/virtio-<serial> link, so a stale or foreign
// ID_SERIAL is not taken. A missing or oversized entry yields nil.
func readVirtioUdevSerial(roots linuxRoots, disk *v1.DiskDetails) *string {
	if roots.run == "" || disk.Major == nil || disk.Minor == nil {
		return nil
	}
	name := "b" + strconv.FormatUint(uint64(disk.GetMajor()), 10) + ":" +
		strconv.FormatUint(uint64(disk.GetMinor()), 10)
	data, err := readLinuxBounded(filepath.Join(roots.run, "udev", "data", name), linuxUdevDataBytes)
	if err != nil {
		return nil
	}
	serial, linked := "", map[string]bool{}
	for line := range strings.SplitSeq(data, "\n") {
		if value, ok := strings.CutPrefix(line, "E:ID_SERIAL="); ok && serial == "" {
			serial = value
		} else if value, ok = strings.CutPrefix(line, "S:disk/by-id/virtio-"); ok {
			linked[value] = true
		}
	}
	if serial == "" || !linked[serial] {
		return nil
	}
	return identityText(serial)
}

// linuxEnclosureIdentifierSafe reports whether reading a SAS end device's
// enclosure_identifier returns cached data. mptsas requests a configuration
// page from its adapter instead and resets the adapter when that request
// times out, so it is never read there.
func linuxEnclosureIdentifierSafe(hostDriver string) bool { return hostDriver != "mptsas" }

func readLinuxSASPath(a *linuxAncestry, path *v1.DrivePath) {
	if a.endDevice != "" {
		attributes := filepath.Join(a.endDevice, "sas_device", filepath.Base(a.endDevice))
		path.SasAddress = readLinuxHex(filepath.Join(attributes, "sas_address"))
		if linuxEnclosureIdentifierSafe(path.GetHostDriver()) {
			path.FirmwareEnclosureIdentifier = readLinuxHex(filepath.Join(attributes, "enclosure_identifier"))
		}
		path.FirmwareBay = readLinuxUint32(filepath.Join(attributes, "bay_identifier"))
		if path.GetFirmwareBay() >= linuxNoFirmwareBay {
			path.FirmwareBay = nil
		}
	}
	for _, expander := range a.expanders {
		address := readLinuxHex(filepath.Join(expander, "sas_device", filepath.Base(expander), "sas_address"))
		if address != nil {
			path.ExpanderSasAddresses = append(path.GetExpanderSasAddresses(), *address)
		}
	}
}

func readLinuxHex(path string) *uint64 {
	text, err := readSmall(path)
	if err != nil {
		return nil
	}
	digits, ok := strings.CutPrefix(text, "0x")
	if !ok {
		return nil
	}
	value, err := strconv.ParseUint(digits, 16, 64)
	if err != nil || value == 0 {
		return nil
	}
	return &value
}

// readLinuxControllerBay parses the first physical line of hpsa or smartpqi
// path_info, such as "[6:2:1:0] Direct-Access PORT: 1I BOX: 1 BAY: 7 Active".
func readLinuxControllerBay(device string, path *v1.DrivePath) {
	text, err := readSmall(filepath.Join(device, "path_info"))
	if err != nil || len(text) > linuxPathInfoBytes {
		return
	}
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		port := -1
		for i := 0; i+1 < len(fields); i++ {
			if fields[i] == "PORT:" {
				port = i
				break
			}
		}
		if port < 0 {
			continue
		}
		for i := port; i+1 < len(fields); i += 2 {
			value := fields[i+1]
			switch fields[i] {
			case "PORT:":
				path.ControllerPort = identityText(value)
			case "BOX:":
				path.ControllerBox = parseLinuxUint32(value)
			case "BAY:":
				path.ControllerBay = parseLinuxUint32(value)
			default:
				return
			}
		}
		return
	}
}

func parseLinuxUint32(text string) *uint32 {
	value, err := strconv.ParseUint(text, 10, 32)
	if err != nil {
		return nil
	}
	return new(uint32(value))
}
