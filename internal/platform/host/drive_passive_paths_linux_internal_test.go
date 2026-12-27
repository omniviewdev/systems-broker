//go:build linux

package host

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// forbiddenAttributes are enclosure component attributes whose read makes
// the kernel ses driver send RECEIVE DIAGNOSTIC RESULTS (page 2) through
// ses_get_page2_descriptor. A passive collection must never open them.
func forbiddenAttributes() []string {
	return []string{"status", "fault", "active", "locate", "power_status"}
}

// reviewedAttributes lists, per owner (the kernel code that serves the
// read), every attribute the collector may open. Each pair was checked in
// the kernel source (6.8, 6.12 and later) to return data the kernel already
// holds; docs/probes.md lists the result. The same name can be safe for one
// owner and not for another: virtio-blk "serial" sends VIRTIO_BLK_T_GET_ID,
// and mptsas "enclosure_identifier" requests a configuration page whose
// timeout resets the adapter. A pair not listed here fails the test.
func reviewedAttributes(owner string) []string {
	block := []string{"dev", "size", "removable", "hidden", "partition", "start", "rotational",
		"logical_block_size", "physical_block_size"}
	scsi := []string{"vendor", "model", "rev", "type", "state", "wwid", "vpd_pg80"}
	driver, _ := strings.CutPrefix(owner, "sas:")
	switch {
	case owner == "block" || owner == "block:virtio":
		return block
	case owner == "block:nvme":
		return append(block, "wwid")
	case owner == "dm":
		return []string{"name", "uuid"}
	case owner == "scsi:hpsa" || owner == "scsi:smartpqi":
		return append(scsi, "raid_level", "path_info")
	case strings.HasPrefix(owner, "scsi:"):
		return scsi
	case owner == "scsi_host":
		return []string{"proc_name"}
	case owner == "scsi_generic":
		return []string{"dev"}
	case owner == "sas:mptsas":
		return []string{"sas_address", "bay_identifier"}
	case driver != owner:
		return []string{"sas_address", "enclosure_identifier", "bay_identifier"}
	case owner == "enclosure":
		return []string{"id", "slot"}
	case owner == "nvme":
		return []string{"serial", "model", "subsysnqn"}
	case owner == "mmc":
		return []string{"name", "serial"}
	default:
		return nil
	}
}

// attributeOwner names the kernel code that serves a file read, from the
// file's place in the fixture tree.
func attributeOwner(root, rel string) string {
	dir := filepath.Dir(rel)
	if filepath.Base(dir) == "queue" {
		dir = filepath.Dir(dir) // Queue limits belong to the disk.
	}
	switch {
	case strings.HasPrefix(rel, "run/udev/data/"):
		return "udev"
	case strings.Contains(rel, "/enclosure/"):
		return "enclosure"
	case strings.Contains(dir, "/sas_device/"):
		return "sas:" + fixtureHostDriver(root, rel)
	case strings.Contains(dir, "/scsi_host/"):
		return "scsi_host"
	case strings.Contains(dir, "/scsi_generic/"):
		return "scsi_generic"
	case filepath.Base(dir) == "dm":
		return "dm"
	case fixtureBlockDir(root, dir):
		switch {
		case strings.Contains(dir, "/nvme"):
			return "block:nvme"
		case strings.Contains(dir, "/virtio"):
			return "block:virtio"
		}
		return "block"
	case validSCSIAddress(filepath.Base(dir)):
		return "scsi:" + fixtureHostDriver(root, rel)
	case strings.Contains(dir, "/nvme/"):
		return "nvme"
	case strings.Contains(dir, "/mmc"):
		return "mmc"
	}
	return "unknown"
}

// fixtureBlockDir reports a disk or partition directory.
func fixtureBlockDir(root, dir string) bool {
	if target, err := os.Readlink(
		filepath.Join(root, dir, "subsystem"),
	); err == nil &&
		filepath.Base(target) == "block" {
		return true
	}
	_, err := os.Stat(filepath.Join(root, dir, "partition"))
	return err == nil
}

// fixtureHostDriver reads the SCSI host driver of the host a path is below.
func fixtureHostDriver(root, rel string) string {
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		if strings.HasPrefix(part, "host") && validHostName(part) {
			driver, err := readSmall(filepath.Join(root, filepath.Join(parts[:i+1]...), "scsi_host", part, "proc_name"))
			if err == nil {
				return driver
			}
		}
	}
	return ""
}

func validHostName(name string) bool {
	digits := strings.TrimPrefix(name, "host")
	return digits != "" && strings.Trim(digits, "0123456789") == ""
}

// TestPassiveCollectionOpensOnlyReviewedAttributes records every file the
// collector opens under the fixture root with inotify. It fails for a
// forbidden enclosure attribute, for any attribute not reviewed for its
// owner, and for any SES device open.
func TestPassiveCollectionOpensOnlyReviewedAttributes(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(*testing.T) *sysfsFixture{
		"single-shelf": func(t *testing.T) *sysfsFixture { f, _ := buildSingleShelf(t, false); return f },
		"shared-shelf": func(t *testing.T) *sysfsFixture {
			return buildSharedShelfHost(t, 1, "0000:03:00.0", []sharedShelfDrive{
				{"sdb", "naa.5000cca0aaaa0001", 1, 0}, {"sdc", "naa.5000cca0aaaa0000", 0, 1},
			})
		},
		"mixed-host":   buildMixedHost,
		"sata-host":    buildSATAHost,
		"nvme-host":    buildNVMeHost,
		"virtio-guest": buildVirtioHost,
		"mptsas-host": func(t *testing.T) *sysfsFixture {
			f := newSysfsFixture(t)
			addShelfHost(f, shelfSpec{driver: "mptsas", host: 6, logicalID: shelfID, firmwareID: shelfID,
				components: 2, drives: []shelfDriveSpec{{"sdb", "naa.5000c500a1b2c3e1", 0x5000c500a1b2c301, 0, 0}}})
			return f
		},
		"dual-shelf": func(t *testing.T) *sysfsFixture {
			f, _ := buildDualShelf(t, shelfID, shelfID, true)
			return f
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := build(t)
			addForbiddenComponentAttributes(t, f)
			opened := recordOpens(t, f.root, func() {
				collectFixtureBatch(t, newDriveCollector(f.roots(), nil), 2*time.Second)
			})
			for _, path := range opened {
				base, owner := filepath.Base(path), attributeOwner(f.root, path)
				switch {
				case owner == "enclosure" && slices.Contains(forbiddenAttributes(), base):
					t.Fatalf("passive collection opened %s, which makes the kernel send an SES command", path)
				case strings.HasPrefix(path, "dev/sg") || strings.HasPrefix(path, "dev/bsg"):
					t.Fatalf("passive collection opened device node %s", path)
				case owner != "udev" && !slices.Contains(reviewedAttributes(owner), base):
					t.Fatalf("attribute %s of %s was not reviewed: %s", base, owner, path)
				}
			}
			if len(opened) == 0 {
				t.Fatal("no open was recorded")
			}
		})
	}
}

// addForbiddenComponentAttributes adds the kernel's command-issuing
// attributes to every enclosure component directory of the fixture.
func addForbiddenComponentAttributes(t *testing.T, f *sysfsFixture) {
	t.Helper()
	err := filepath.WalkDir(f.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 || d.Name() != "slot" {
			return err
		}
		for _, name := range forbiddenAttributes() {
			rel, relErr := filepath.Rel(f.root, filepath.Join(filepath.Dir(path), name))
			if relErr != nil {
				return relErr
			}
			f.write(rel, "unknown")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// openedFiles parses inotify events into the paths of opened files.
func openedFiles(buf []byte, dirs map[int32]string) []string {
	var out []string
	for offset := 0; offset+unix.SizeofInotifyEvent <= len(buf); {
		event := (*unix.InotifyEvent)(unsafe.Pointer(&buf[offset]))
		start := offset + unix.SizeofInotifyEvent
		name := strings.TrimRight(string(buf[start:start+int(event.Len)]), "\x00")
		offset = start + int(event.Len)
		if event.Mask&unix.IN_ISDIR == 0 && name != "" {
			out = append(out, filepath.Join(dirs[event.Wd], name))
		}
	}
	return out
}

// recordOpens watches every directory below root and returns the paths of
// regular files opened while run executes, relative to root.
func recordOpens(t *testing.T, root string, run func()) []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Skipf("inotify unavailable: %v", err)
	}
	defer func() { _ = unix.Close(fd) }()
	dirs := map[int32]string{}
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		wd, addErr := unix.InotifyAddWatch(fd, path, unix.IN_OPEN)
		if addErr != nil {
			return addErr
		}
		dirs[int32(wd)] = path
		return nil
	})
	if walkErr != nil {
		t.Fatal(walkErr)
	}
	run()
	var opened []string
	buf := make([]byte, 64<<10)
	for {
		n, readErr := unix.Read(fd, buf)
		if errors.Is(readErr, unix.EAGAIN) {
			break
		}
		if readErr != nil {
			t.Fatal(readErr)
		}
		opened = append(opened, openedFiles(buf[:n], dirs)...)
	}
	for i, path := range opened {
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			t.Fatal(relErr)
		}
		opened[i] = rel
	}
	slices.Sort(opened)
	return slices.Compact(opened)
}
