//go:build darwin

//nolint:testpackage // Pin known native bytes and ABI values independently of the production declarations.
package portable

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	inventoryFileSection       = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
	inventoryConnectionSection = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
)

func TestDarwinProcessInventoryFiles(t *testing.T) {
	t.Parallel()
	const filePath = "/fixture/selected.txt"
	const unixPath = "/fixture/selected.sock"
	api, fixture := darwinInventoryFixture(t, []darwinFDInfo{
		{fd: 9, kind: 1}, {fd: 7, kind: 2}, {fd: 6, kind: 6}, {fd: 5, kind: 1},
		{fd: 4, kind: 2}, {fd: 3, kind: 1}, {fd: 2, kind: 1},
	})
	api.pidfdinfo = func(pid, fd, flavor int32, buffer unsafe.Pointer, size int32) int32 {
		switch fd {
		case 2:
			assertInventoryFDRead(t, pid, flavor, size, 2, 1200)
			fixture.errno = int32(unix.EBADF)
			return 0
		case 3:
			assertInventoryFDRead(t, pid, flavor, size, 2, 1200)
			data := unsafe.Slice((*byte)(buffer), size)
			binary.LittleEndian.PutUint32(data, 1)
			binary.LittleEndian.PutUint32(data[16:], 1)
			binary.LittleEndian.PutUint16(data[28:], unix.S_IFREG)
			copy(data[176:], filePath+"\x00unrelated bytes")
		case 4:
			assertInventoryFDRead(t, pid, flavor, size, 3, 792)
			*(*darwinSocketFDInfo)(buffer) = inventorySocketFixture(unix.AF_INET, unix.IPPROTO_TCP, 2)
		case 5:
			assertInventoryFDRead(t, pid, flavor, size, 2, 1200)
			return size - 1
		case 6:
			assertInventoryFDRead(t, pid, flavor, size, 6, 184)
			*(*darwinProcFileInfo)(buffer) = darwinProcFileInfo{flags: 2, offset: 11, kind: 6}
		case 7:
			assertInventoryFDRead(t, pid, flavor, size, 3, 792)
			info := inventorySocketFixture(unix.AF_UNIX, 0, 3)
			raw := info.socket.protocolInfo[16:]
			raw[0], raw[1] = byte(len(unixPath)+3), unix.AF_UNIX
			copy(raw[2:], unixPath)
			*(*darwinSocketFDInfo)(buffer) = info
		default:
			t.Fatalf("files read fd %d outside the row budget", fd)
		}
		return size
	}
	identity, ref := detailFixtureRef()
	got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryFileSection, 3)
	want := &v1.ProcessInventory{
		Ref: ref, Section: inventoryFileSection, Truncated: true, Skipped: 2,
		Files: []*v1.ProcessFile{
			{Fd: 3, Kind: "file", Path: proto.String(filePath), Flags: proto.Uint32(1), Offset: proto.Int64(0),
				AccessMode: v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_ONLY},
			{Fd: 6, Kind: "pipe", Flags: proto.Uint32(2),
				AccessMode: v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_WRITE_ONLY},
			{Fd: 7, Kind: "unix-socket", Path: proto.String(unixPath), Flags: proto.Uint32(3),
				AccessMode: v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE},
		},
	}
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("inventory = %v, %v; want %v", got, err, want)
	}
}

func TestDarwinProcessInventoryConnections(t *testing.T) {
	t.Parallel()
	api, fixture := darwinInventoryFixture(t, []darwinFDInfo{
		{fd: 11, kind: 2}, {fd: 10, kind: 2}, {fd: 8, kind: 2}, {fd: 7, kind: 2},
		{fd: 6, kind: 2}, {fd: 3, kind: 1}, {fd: 5, kind: 2},
	})
	api.pidfdinfo = func(pid, fd, flavor int32, buffer unsafe.Pointer, size int32) int32 {
		assertInventoryFDRead(t, pid, flavor, size, 3, 792)
		var info darwinSocketFDInfo
		switch fd {
		case 5:
			info = inventorySocketFixture(unix.AF_INET, unix.IPPROTO_TCP, 2)
			binary.BigEndian.PutUint16(info.socket.protocolInfo[4:], 8443)
			binary.LittleEndian.PutUint32(info.socket.protocolInfo[80:], 1)
			copy(info.socket.protocolInfo[60:], []byte{127, 0, 0, 1})
		case 6:
			info = inventorySocketFixture(unix.AF_INET6, unix.IPPROTO_UDP, 1)
			binary.BigEndian.PutUint16(info.socket.protocolInfo[4:], 5353)
			binary.BigEndian.PutUint16(info.socket.protocolInfo[:], 53)
			local := netip.MustParseAddr("2001:db8::1").As16()
			remote := netip.MustParseAddr("2001:db8::2").As16()
			copy(info.socket.protocolInfo[48:], local[:])
			copy(info.socket.protocolInfo[32:], remote[:])
		case 7:
			fixture.errno = int32(unix.ENOTSOCK)
			return 0
		case 8:
			info = inventorySocketFixture(unix.AF_UNIX, 0, 3)
		case 10, 11:
			info = inventorySocketFixture(unix.AF_INET6, unix.IPPROTO_TCP, 0)
		default:
			t.Fatalf("connections read unrelated fd %d", fd)
		}
		*(*darwinSocketFDInfo)(buffer) = info
		return size
	}
	identity, ref := detailFixtureRef()
	got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryConnectionSection, 3)
	want := &v1.ProcessInventory{
		Ref: ref, Section: inventoryConnectionSection, Truncated: true, Skipped: 1,
		Connections: []*v1.ProcessConnection{
			{Fd: 5, Family: "ipv4", Protocol: "tcp", LocalAddress: new("127.0.0.1"),
				LocalPort: proto.Uint32(8443), State: new("LISTEN")},
			{
				Fd:           6,
				Family:       "ipv6",
				Protocol:     "udp",
				LocalAddress: new("2001:db8::1"),
				LocalPort: proto.Uint32(
					5353,
				),
				RemoteAddress: new("2001:db8::2"),
				RemotePort:    proto.Uint32(53),
			},
			{Fd: 10, Family: "ipv6", Protocol: "tcp"},
		},
	}
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("inventory = %v, %v; want %v", got, err, want)
	}
}

func TestDarwinProcessInventoryDescriptorBudget(t *testing.T) {
	t.Parallel()
	fds := make([]darwinFDInfo, darwinInventoryFDLimit+1)
	for i := range fds {
		fds[i] = darwinFDInfo{fd: int32(i), kind: 1}
	}
	fds[len(fds)-1].kind = 2
	api, _ := darwinInventoryFixture(t, fds)
	identity, ref := detailFixtureRef()
	got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryConnectionSection, 1)
	want := &v1.ProcessInventory{Ref: ref, Section: inventoryConnectionSection, Truncated: true}
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("inventory = %v, %v; want %v", got, err, want)
	}
}

func TestDarwinProcessInventoryListVisibility(t *testing.T) {
	t.Parallel()
	identity, ref := detailFixtureRef()
	t.Run("empty", func(t *testing.T) {
		t.Parallel()
		api, _ := darwinInventoryFixture(t, nil)
		got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryFileSection, 1)
		want := &v1.ProcessInventory{Ref: ref, Section: inventoryFileSection}
		if err != nil || !proto.Equal(got, want) {
			t.Fatalf("empty inventory = %v, %v; want %v", got, err, want)
		}
	})
	t.Run("denied after size hint", func(t *testing.T) {
		t.Parallel()
		api, fixture := darwinInventoryFixture(t, nil)
		readList := api.pidinfo
		api.pidinfo = func(pid, flavor int32, arg uint64, buffer unsafe.Pointer, size int32) int32 {
			if buffer == nil {
				return readList(pid, flavor, arg, buffer, size)
			}
			fixture.errno = int32(unix.EACCES)
			return 0
		}
		got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryFileSection, 1)
		assertInventoryFailure(t, got, err, v1.Code_PERMISSION_DENIED)
	})
}

func TestDarwinProcessInventoryDiscardsReusedPID(t *testing.T) {
	t.Parallel()
	api, fixture := darwinInventoryFixture(t, []darwinFDInfo{{fd: 3, kind: 1}})
	fixture.identityReads[1].seconds++
	read := false
	api.pidfdinfo = func(pid, fd, flavor int32, buffer unsafe.Pointer, size int32) int32 {
		assertInventoryFDRead(t, pid, flavor, size, 2, 1200)
		if fd != 3 {
			t.Fatalf("read unexpected descriptor %d", fd)
		}
		info := (*darwinVnodeFDPathInfo)(buffer)
		info.file.kind, info.mode = 1, unix.S_IFREG
		copy(info.path[:], "/fixture/private")
		read = true
		return size
	}
	identity, ref := detailFixtureRef()
	got, err := api.readProcessInventory(t.Context(), identity, ref, inventoryFileSection, 1)
	if !read {
		t.Fatal("stale identity did not occur after preparing a file row")
	}
	assertInventoryFailure(t, got, err, v1.Code_STALE_IDENTITY)
}

func darwinInventoryFixture(t *testing.T, descriptors []darwinFDInfo) (*darwinAPI, *darwinDetailFixture) {
	t.Helper()
	fixture := &darwinDetailFixture{identityReads: []detailIdentityRead{
		{seconds: detailFixtureSeconds}, {seconds: detailFixtureSeconds},
	}}
	api := fixture.api(t)
	api.pidinfo = func(pid, flavor int32, arg uint64, buffer unsafe.Pointer, size int32) int32 {
		if pid != detailFixturePID || flavor != 1 || arg != 0 {
			t.Fatalf("inventory issued an unselected descriptor list: pid=%d flavor=%d arg=%d", pid, flavor, arg)
		}
		if buffer == nil {
			return int32((len(descriptors) + 20) * 8)
		}
		if size <= 0 || size%8 != 0 || size > (darwinInventoryFDLimit+1)*8 {
			t.Fatalf("invalid descriptor list allocation: %d bytes", size)
		}
		return int32(copy(unsafe.Slice((*darwinFDInfo)(buffer), size/8), descriptors) * 8)
	}
	api.pidfdinfo = func(_, fd, _ int32, _ unsafe.Pointer, _ int32) int32 {
		t.Fatalf("unexpected read for fd %d", fd)
		return 0
	}
	return api, fixture
}

func inventorySocketFixture(family, protocol, kind int32) darwinSocketFDInfo {
	return darwinSocketFDInfo{
		file:   darwinProcFileInfo{flags: 3, kind: 2},
		socket: darwinSocketInfo{family: family, protocol: protocol, kind: kind},
	}
}

func assertInventoryFDRead(t *testing.T, pid, flavor, size, wantFlavor, wantSize int32) {
	t.Helper()
	if pid != detailFixturePID || flavor != wantFlavor || size != wantSize {
		t.Fatalf("invalid selected fd read: pid=%d flavor=%d size=%d; want %d/%d/%d",
			pid, flavor, size, detailFixturePID, wantFlavor, wantSize)
	}
}

func assertInventoryFailure(t *testing.T, got *v1.ProcessInventory, err error, want v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*extension.Error](err)
	if got != nil || !ok || status.Code != want {
		t.Fatalf("inventory = %v, %v; want no data and %s", got, err, want)
	}
}

func TestNativeDarwinProcessFileConnections(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual Darwin host")
	}
	file, err := os.CreateTemp(t.TempDir(), "owned-inventory-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	const offset = 12
	if _, seekErr := file.Seek(offset, io.SeekStart); seekErr != nil {
		t.Fatal(seekErr)
	}
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	address, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := listener.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var listenerFD uint32
	if err = raw.Control(func(fd uintptr) { listenerFD = uint32(fd) }); err != nil {
		t.Fatal(err)
	}
	ref := nativeInventoryRef(t)
	files := nativeInventorySection(t, ref, inventoryFileSection).GetFiles()
	fileIndex := slices.IndexFunc(files, func(row *v1.ProcessFile) bool { return row.GetFd() == uint32(file.Fd()) })
	if fileIndex < 0 {
		t.Fatal("owned file missing from selected process inventory")
	}
	row := files[fileIndex]
	observedPath, err := filepath.EvalSymlinks(row.GetPath())
	if err != nil {
		t.Fatal(err)
	}
	wantPath, err := filepath.EvalSymlinks(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if observedPath != wantPath || row.GetKind() != "file" || row.Flags == nil || row.GetOffset() != offset ||
		row.GetAccessMode() != v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE {
		t.Fatalf("owned file metadata mismatch: %v", row)
	}
	connections := nativeInventorySection(t, ref, inventoryConnectionSection).GetConnections()
	connectionIndex := slices.IndexFunc(
		connections,
		func(row *v1.ProcessConnection) bool { return row.GetFd() == listenerFD },
	)
	if connectionIndex < 0 {
		t.Fatal("owned listener missing from selected process inventory")
	}
	connection := connections[connectionIndex]
	if connection.GetFamily() != "ipv4" || connection.GetProtocol() != "tcp" ||
		connection.GetLocalAddress() != address.Addr().
			String() ||
		connection.GetLocalPort() != uint32(address.Port()) ||
		connection.GetState() != "LISTEN" || connection.RemoteAddress != nil || connection.RemotePort != nil {
		t.Fatalf("owned TCP listener metadata mismatch: %v", connection)
	}
}

func nativeInventoryRef(t *testing.T) *v1.ProcessRef {
	t.Helper()
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := api.identity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	token, err := api.processToken(t.Context(), int32(pid))
	if err != nil {
		t.Fatal(err)
	}
	return processRef(identity, uint32(pid), token)
}

func nativeInventorySection(t *testing.T, ref *v1.ProcessRef, section v1.ProcessInventorySection) *v1.ProcessInventory {
	t.Helper()
	result, err := ProcessInventory(t.Context(), ref, section, 128)
	if err != nil || !proto.Equal(result.GetRef(), ref) {
		t.Fatalf("selected native inventory = %v, %v", result, err)
	}
	return result
}

func TestDarwinProcessInventorySkipsNegativeDescriptors(t *testing.T) {
	t.Parallel()
	for _, section := range []v1.ProcessInventorySection{inventoryFileSection, inventoryConnectionSection} {
		t.Run(section.String(), func(t *testing.T) {
			t.Parallel()
			// Kind 2 is a socket; the fixture reads nothing, so a read would fail the test.
			api, _ := darwinInventoryFixture(t, []darwinFDInfo{{fd: -1, kind: 2}, {fd: -7, kind: 1}})
			identity, ref := detailFixtureRef()
			got, err := api.readProcessInventory(t.Context(), identity, ref, section, 4)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.GetFiles()) != 0 || len(got.GetConnections()) != 0 || got.GetSkipped() == 0 {
				t.Fatalf("negative descriptor became a row or was not counted: %v", got)
			}
		})
	}
}
