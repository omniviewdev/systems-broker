//go:build linux

package linuxprocess

import (
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
)

func TestLinuxSelectedNamespaceDetail(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	fixtureWrite(t, root, "proc/42/status", "Name:\tworker\nNStgid:\t42\t7\t1\nNSpid:\t42\t7\t1\n")
	fixtureLink(t, root, "proc/42/ns/net", "net:[4026532001]")
	fixtureLink(t, root, "proc/42/ns/user", "user:[4026532002]")
	fixtureLink(t, root, "proc/42/ns/pid", "mnt:[4026532003]")
	fixtureWrite(t, root, "proc/42/uid_map", "         0     100000      65536\n     65536       1000          1\n")
	fixtureWrite(t, root, "proc/42/gid_map", "")
	ref := &v1.ProcessRef{
		HostId:     fixtureHost,
		BootId:     fixtureBoot,
		Namespace:  fixtureNamespace,
		Pid:        42,
		StartToken: 420,
	}
	detail, err := p.detail(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	namespaces := detail.GetNamespaces()
	if !processinventory.ValidNamespaceDetail(namespaces, 42) || namespaces.GetNestedPidsStatus() != v1.Code_OK ||
		len(namespaces.GetNestedPids()) != 3 || namespaces.GetNestedPids()[2] != 1 ||
		namespaces.GetUidMapStatus() != v1.Code_OK || len(namespaces.GetUidMap()) != 2 ||
		namespaces.GetUidMap()[0].GetOutside() != 100000 || namespaces.GetUidMap()[1].GetCount() != 1 ||
		namespaces.GetGidMapStatus() != v1.Code_OK || len(namespaces.GetGidMap()) != 0 {
		t.Fatalf("namespace detail: %v", namespaces)
	}
	want := map[string]v1.Code{
		"net":  v1.Code_OK,
		"user": v1.Code_OK,
		"pid":  v1.Code_INTERNAL,
		"time": v1.Code_UNSUPPORTED,
	}
	for _, namespace := range namespaces.GetNamespaces() {
		code, checked := want[namespace.GetType()]
		if checked && namespace.GetStatus() != code {
			t.Fatalf("%s namespace: %v", namespace.GetType(), namespace)
		}
	}
	if namespaces.GetNamespaces()[3].GetInode() != 4026532001 || !processinventory.DetailPartial(detail) {
		t.Fatalf("a mismatched namespace link is a failed read, not a value: %v", namespaces)
	}
}

func TestLinuxNamespaceParsersRejectMalformedValues(t *testing.T) {
	t.Parallel()
	if pids, err := parseNestedPIDs(
		[]byte("Name:\tx\nNSpid:\t9\t3\n"),
		9,
	); err != nil || len(pids) != 2 ||
		pids[1] != 3 {
		t.Fatalf("nested PIDs: %v %v", pids, err)
	}
	for _, status := range []string{"NSpid:\t8\t3\n", "NSpid:\t9\tx\n", "NSpid:\n", "NSpid:\t9\t0\n",
		"NSpid:" + strings.Repeat("\t9", processinventory.MaxNestedPIDs+1) + "\n"} {
		if _, err := parseNestedPIDs([]byte(status), 9); err == nil {
			t.Fatalf("accepted %q", status)
		}
	}
	if _, err := parseNestedPIDs(
		[]byte("Name:\tx\n"),
		9,
	); err == nil ||
		selectedFieldStatus(err) != v1.Code_UNSUPPORTED {
		t.Fatalf("a kernel without NSpid is unsupported: %v", err)
	}
	for _, idMap := range []string{"0 0\n", "0 0 0\n", "0 0 1 2\n", "0 -1 1\n", "0 0 4294967296\n",
		strings.Repeat("0 0 1\n", processinventory.MaxIDMapRanges+1)} {
		if _, err := parseIDMap([]byte(idMap)); err == nil {
			t.Fatalf("accepted id map %q", idMap)
		}
	}
	if ranges, err := parseIDMap([]byte("0 0 4294967295\n")); err != nil || ranges[0].GetCount() != 4294967295 {
		t.Fatalf("initial user namespace map: %v %v", ranges, err)
	}
}

func TestLinuxDescriptorDevicesAndInterfaces(t *testing.T) {
	t.Parallel()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	event, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(event)
	dir, err := os.Open("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	describe := func(fd int) *v1.ProcessFile {
		t.Helper()
		name := strconv.Itoa(fd)
		link, readErr := os.Readlink("/proc/self/fd/" + name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		class, kindErr := fdKind(int(dir.Fd()), name, []byte(link), selectedSocket{})
		if kindErr != nil {
			t.Fatal(kindErr)
		}
		row := &v1.ProcessFile{Kind: class.kind}
		class.describe(row, []byte(link))
		return row
	}
	device := describe(int(null.Fd()))
	var stat unix.Stat_t
	if err = unix.Stat(os.DevNull, &stat); err != nil {
		t.Fatal(err)
	}
	if device.GetKind() != "character-device" || device.GetDeviceMajor() != unix.Major(stat.Rdev) ||
		device.GetDeviceMinor() != unix.Minor(stat.Rdev) || device.FilesystemDeviceMajor == nil ||
		device.GetFilesystemDeviceMinor() != unix.Minor(stat.Dev) || device.AnonInodeType != nil {
		t.Fatalf("device numbers: %v", device)
	}
	anonymous := describe(event)
	if anonymous.GetKind() != "anon-inode" || anonymous.GetAnonInodeType() != "eventfd" ||
		anonymous.DeviceMajor != nil || anonymous.FilesystemDeviceMajor != nil {
		t.Fatalf("anonymous inode: %v", anonymous)
	}
	if name, ok := anonInodeType([]byte("anon_inode:kvm-vcpu:3")); !ok || name != "kvm-vcpu:3" {
		t.Fatalf("unbracketed anonymous inode class: %q", name)
	}
	for _, link := range []string{"anon_inode:", "anon_inode:[", "anon_inode:[a b]", "pipe:[1]"} {
		if _, ok := anonInodeType([]byte(link)); ok {
			t.Fatalf("accepted %q", link)
		}
	}
}

func TestLinuxFDInfoTunInterface(t *testing.T) {
	t.Parallel()
	const header = "pos:\t0\nflags:\t0100002\nmnt_id:\t28\nino:\t1061\n"
	info, err := parseFDInfo([]byte(header+"iff:\ttap100i0\n"), true)
	if err != nil || info.tun != "tap100i0" || info.inode != 1061 {
		t.Fatalf("tun fdinfo: %v %v", info, err)
	}
	if info, err = parseFDInfo([]byte(header+"iff:\ttap100i0\n"), false); err != nil || info.tun != "" {
		t.Fatalf("interfaces are read only for character devices: %v %v", info, err)
	}
	for _, name := range []string{"a/b", "a b", strings.Repeat("x", processinventory.MaxTunInterfaceBytes+1), ".."} {
		if info, err = parseFDInfo([]byte(header+"iff:\t"+name+"\n"), true); err != nil || info.tun != "" {
			t.Fatalf("invalid interface %q accepted: %v %v", name, info, err)
		}
	}
}

func TestLinuxNamespaceDetailWithLargeStatus(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	// A process with thousands of supplementary groups has a status file far above 16 KiB.
	groups := strings.Repeat(" 4294967294", 65536)
	fixtureWrite(t, root, "proc/42/status", "Name:\tworker\nGroups:"+groups+"\nNStgid:\t42\nNSpid:\t42\n")
	ref := &v1.ProcessRef{
		HostId:     fixtureHost,
		BootId:     fixtureBoot,
		Namespace:  fixtureNamespace,
		Pid:        42,
		StartToken: 420,
	}
	detail, err := p.detail(t.Context(), ref)
	if err != nil || detail.GetNamespaces().GetNestedPidsStatus() != v1.Code_OK ||
		len(detail.GetNamespaces().GetNestedPids()) != 1 {
		t.Fatalf("large status: %v %v", detail.GetNamespaces(), err)
	}
}
