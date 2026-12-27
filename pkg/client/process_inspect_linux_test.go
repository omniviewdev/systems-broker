//go:build linux

package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const (
	linuxInspectFixture = "BROKER_LINUX_INSPECT_FIXTURE"
	inspectThreadName   = "inspect-test"
	inspectFileOffset   = 7
)

type linuxInspectConnection struct {
	Fd       uint32 `json:"fd"`
	Protocol string `json:"protocol"`
	IP       string `json:"ip"`
	State    string `json:"state"`
	Port     uint32 `json:"port"`
	Peer     uint32 `json:"peer"`
}

type linuxInspectReady struct {
	PID         uint32                   `json:"pid"`
	Thread      uint64                   `json:"thread"`
	Exe         string                   `json:"exe"`
	File        string                   `json:"file"`
	Unix        string                   `json:"unix"`
	FileFD      uint32                   `json:"fileFd"`
	UnixFD      uint32                   `json:"unixFd"`
	OpenPathFD  uint32                   `json:"openPathFd"`
	WriteBytes  uint64                   `json:"writeBytes"`
	Connections []linuxInspectConnection `json:"connections"`
}

// TestNativeLinuxSelectedCgroup uses an administrator-provisioned service with
// 48 MiB MemoryMax and 25% CPUQuota, plus the SSH session, init, and kthreadd.
func TestNativeLinuxSelectedCgroup(t *testing.T) {
	t.Parallel()
	binary, pidText := os.Getenv("BROKER_LINUX_INSPECT_BINARY"), os.Getenv("BROKER_LINUX_CGROUP_PID")
	if binary == "" || pidText == "" || os.Geteuid() == 0 {
		t.Skip("set BROKER_LINUX_INSPECT_BINARY and BROKER_LINUX_CGROUP_PID as a nonroot Linux user")
	}
	pid, err := strconv.ParseUint(pidText, 10, 32)
	if err != nil || pid <= 1 {
		t.Fatalf("invalid service PID: %q", pidText)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sdk, err := client.Local(ctx, binary, &client.LocalOptions{AllowProcessDetail: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	proc := fmt.Sprintf("/proc/%d/", pid)
	membership, ok := strings.CutPrefix(readTrimmed(t, proc+"cgroup"), "0::/")
	if !ok || membership == "" || strings.Contains(membership, "\n") {
		t.Fatalf("expected non-root v2 membership, got %q", membership)
	}
	groupPath := "/sys/fs/cgroup/" + membership + "/"
	const maxBytes = 48 << 20
	const quota, period = 25_000, 100_000
	if memoryMax := readTrimmed(
		t, groupPath+"memory.max",
	); memoryMax != strconv.Itoa(maxBytes) ||
		readTrimmed(t, groupPath+"cpu.max") != "25000 100000" {
		t.Fatal("service must have 48 MiB MemoryMax and 25% CPUQuota at 100 ms")
	}
	current, err := strconv.ParseUint(readTrimmed(t, groupPath+"memory.current"), 10, 64)
	if err != nil || current == 0 {
		t.Fatalf("invalid kernel memory.current: %d, %v", current, err)
	}
	pss, private := linuxSmapsTotals(readTrimmed(t, proc+"smaps_rollup"))
	detail := sampleLinuxProcess(ctx, t, sdk, uint32(pid))
	group := detail.GetCgroup()
	t.Logf(
		"pid=%d kernel pss=%d private=%d current=%d max=%d cpu=%d/%d; broker pss=%d private=%d current=%d max=%d cpu=%d/%d",
		pid,
		pss*1024,
		private*1024,
		current,
		maxBytes,
		quota,
		period,
		detail.GetPssBytes(),
		detail.GetPrivateResidentBytes(),
		group.GetMemoryCurrentBytes(),
		group.GetMemoryMaxBytes(),
		group.GetCpuQuotaUs(),
		group.GetCpuPeriodUs(),
	)
	if !linuxDetailMatchesKernel(detail, pss, private, current) || group.GetMemoryMaxBytes() != maxBytes ||
		group.GetCpuQuotaUs() != quota || group.GetCpuPeriodUs() != period ||
		group.GetMemoryVersion() != "v2" || group.GetCpuVersion() != "v2" {
		t.Fatalf("selected cgroup or process counters differ from native references: %v", detail)
	}
	requireLinuxSessionAndRootCgroups(ctx, t, sdk)
}

// requireLinuxSessionAndRootCgroups checks the unlimited session, the denied PID 1, and the root cgroup of kthreadd.
func requireLinuxSessionAndRootCgroups(ctx context.Context, t *testing.T, sdk *client.Client) {
	t.Helper()
	self := sampleLinuxProcess(ctx, t, sdk, uint32(os.Getpid())).GetCgroup()
	if !self.GetMemoryUnlimited() || !self.GetCpuUnlimited() || self.MemoryMaxBytes != nil || self.CpuQuotaUs != nil {
		t.Fatalf("unlimited session limits did not remain unlimited: %v", self)
	}
	t.Logf("unlimited session: memory=max cpu=max/%d", self.GetCpuPeriodUs())
	init := sampleLinuxProcess(ctx, t, sdk, 1)
	if init.GetSmapsStatus() != v1.Code_PERMISSION_DENIED || init.PssBytes != nil || init.PrivateResidentBytes != nil {
		t.Fatalf("PID 1 denial produced process memory metrics: %v", init)
	}
	if readTrimmed(t, "/proc/2/cgroup") != "0::/" {
		t.Fatal("expected kthreadd in the root cgroup")
	}
	rootGroup := sampleLinuxProcess(ctx, t, sdk, 2).GetCgroup()
	if rootGroup.GetMemoryCurrentStatus() != v1.Code_UNSUPPORTED ||
		rootGroup.GetMemoryMaxStatus() != v1.Code_UNSUPPORTED ||
		rootGroup.GetCpuStatus() != v1.Code_UNSUPPORTED ||
		rootGroup.GetMemoryUnlimited() ||
		rootGroup.GetCpuUnlimited() {
		t.Fatalf("missing root controls produced cgroup metrics: %v", rootGroup)
	}
	t.Logf("pid=1 smaps=%s; root cgroup memory.current=%s memory.max=%s cpu.max=%s", init.GetSmapsStatus(),
		rootGroup.GetMemoryCurrentStatus(), rootGroup.GetMemoryMaxStatus(), rootGroup.GetCpuStatus())
}

func readTrimmed(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}

func sampleLinuxProcess(ctx context.Context, t *testing.T, sdk *client.Client, pid uint32) *v1.ProcessDetail {
	t.Helper()
	list, callErr := sdk.Call(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_LIST, Filter: &v1.Filter{Pid: pid}},
	)
	if callErr != nil || len(list.GetRecords()) != 1 {
		t.Fatalf("get process %d: %v, %v", pid, list, callErr)
	}
	batch, callErr := sdk.ProcessDetail(ctx, list.GetRecords()[0].GetProcess().GetRef())
	if callErr != nil {
		t.Fatal(callErr)
	}
	return batch.GetProcessDetail()
}

// linuxSmapsTotals sums proportional and private resident kilobytes from smaps_rollup.
func linuxSmapsTotals(rollup string) (uint64, uint64) {
	var pss, private uint64
	for line := range strings.SplitSeq(rollup, "\n") {
		switch fields := strings.Fields(line); {
		case len(fields) != 3 || fields[2] != "kB":
			continue
		case fields[0] == "Pss:":
			_, _ = fmt.Sscan(fields[1], &pss)
		case fields[0] == "Private_Clean:" || fields[0] == "Private_Dirty:" || fields[0] == "Private_Hugetlb:":
			var n uint64
			_, _ = fmt.Sscan(fields[1], &n)
			private += n
		}
	}
	return pss, private
}

// linuxDetailMatchesKernel reports whether the broker's memory counters agree with the kernel's within 1 MiB.
func linuxDetailMatchesKernel(detail *v1.ProcessDetail, pssKB, privateKB, current uint64) bool {
	delta := func(a, b uint64) uint64 { return max(a, b) - min(a, b) }
	return pssKB != 0 && privateKB != 0 && detail.GetPssBytes() != 0 && detail.GetPrivateResidentBytes() != 0 &&
		delta(detail.GetPssBytes(), pssKB*1024) <= 1<<20 &&
		delta(detail.GetPrivateResidentBytes(), privateKB*1024) <= 1<<20 &&
		delta(detail.GetCgroup().GetMemoryCurrentBytes(), current) <= 1<<20
}

// linuxInspectionFixture is the same-user sibling process that the broker inspects.
type linuxInspectionFixture struct {
	command *exec.Cmd
	stdin   io.WriteCloser
	decoder *json.Decoder
	ready   linuxInspectReady
}

func startLinuxInspectionFixture(ctx context.Context, t *testing.T) *linuxInspectionFixture {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := exec.CommandContext(ctx, binary, "-test.run=^TestLinuxInspectionFixture$")
	fixture.Env = append(os.Environ(), linuxInspectFixture+"=1")
	fixture.Stderr = os.Stderr
	in, err := fixture.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := fixture.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if startErr := fixture.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	t.Cleanup(func() {
		if fixture.ProcessState == nil {
			_ = in.Close()
			_ = fixture.Process.Kill()
			_ = fixture.Wait()
		}
	})
	started := &linuxInspectionFixture{command: fixture, stdin: in, decoder: json.NewDecoder(out)}
	if decodeErr := started.decoder.Decode(&started.ready); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	return started
}

// linuxDetailIsComplete reports whether the detail matches the fixture and carries every native field.
func linuxDetailIsComplete(batch *v1.Batch, err error, ready *linuxInspectReady) bool {
	detail := batch.GetProcessDetail()
	return err == nil && batch.GetMetadata().GetSource() == "linux/procfs" &&
		detail.GetExecutable() == ready.Exe && detail.GetRssBytes() != 0 &&
		detail.GetVirtualBytes() >= detail.GetRssBytes() &&
		detail.CpuUserNs != nil && detail.CpuSystemNs != nil && detail.GetPageFaults() != 0 &&
		detail.DiskReadBytes != nil && detail.DiskWriteBytes != nil && detail.GetDiskWriteBytes() == ready.WriteBytes &&
		detail.PhysicalFootprintBytes == nil &&
		detail.SmapsStatus != nil && detail.GetSmapsStatus() == v1.Code_OK && detail.GetPssBytes() != 0 &&
		detail.GetPrivateResidentBytes() != 0 &&
		detail.PageIns == nil && detail.IdleWakeups == nil && detail.InterruptWakeups == nil
}

// linuxDetailShowsDenial reports whether denied fields are absent and available fields remain.
func linuxDetailShowsDenial(batch *v1.Batch, err error) bool {
	detail := batch.GetProcessDetail()
	return err == nil && batch.GetMetadata().GetPartial() &&
		detail.GetExecutableStatus() == v1.Code_PERMISSION_DENIED &&
		detail.GetRusageStatus() == v1.Code_PERMISSION_DENIED && detail.Executable == nil &&
		detail.DiskReadBytes == nil && detail.DiskWriteBytes == nil && detail.RssBytes != nil &&
		detail.CpuUserNs != nil && detail.GetSmapsStatus() == v1.Code_PERMISSION_DENIED &&
		detail.PssBytes == nil && detail.PrivateResidentBytes == nil
}

func hasLinuxFixtureThread(threads []*v1.ProcessThread, ready *linuxInspectReady) bool {
	var found bool
	for _, thread := range threads {
		if thread.GetThreadId() == ready.Thread {
			found = thread.GetName() == inspectThreadName && thread.CpuUserNs != nil &&
				thread.CpuSystemNs != nil && thread.CurrentPriority != nil && thread.BasePriority == nil
		}
	}
	return found
}

// TestNativeLinuxSelectedProcess uses a separate, opt-in real broker and a
// same-user sibling fixture. No fixture broker or inherited descriptor is used.
func TestNativeLinuxSelectedProcess(t *testing.T) {
	t.Parallel()
	path := os.Getenv("BROKER_LINUX_INSPECT_BINARY")
	if path == "" || os.Geteuid() == 0 {
		t.Skip("set BROKER_LINUX_INSPECT_BINARY and run as a nonroot Linux user")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	fixture := startLinuxInspectionFixture(ctx, t)
	ready := &fixture.ready

	sdk, err := client.Local(ctx, path, &client.LocalOptions{AllowProcessDetail: true, AllowProcessInventory: true})
	if err != nil {
		t.Fatal(err)
	}
	defer sdk.Close()
	list, err := sdk.Call(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_LIST, Filter: &v1.Filter{Pid: ready.PID}},
	)
	if err != nil || len(list.GetRecords()) != 1 {
		t.Fatalf("select fixture lifetime: %v, %v", list, err)
	}
	ref := list.GetRecords()[0].GetProcess().GetRef()
	batch, err := sdk.ProcessDetail(ctx, ref)
	if !linuxDetailIsComplete(batch, err, ready) {
		t.Fatalf("native Linux detail unavailable or invalid: %v, %v", batch, err)
	}
	checkLinuxNamespaces(t, batch.GetProcessDetail().GetNamespaces(), ready.PID)

	const (
		files   = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES
		sockets = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS
		threads = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	)
	inventory := func(section v1.ProcessInventorySection) *v1.ProcessInventory {
		t.Helper()
		innerBatch, processInventoryErr := sdk.ProcessInventory(ctx, ref, section)
		if processInventoryErr != nil || innerBatch.GetMetadata().GetSource() != "linux/procfs" ||
			innerBatch.GetMetadata().GetPartial() {
			t.Fatalf("native %s unavailable or incomplete: %v, %v", section, innerBatch, processInventoryErr)
		}
		return innerBatch.GetProcessInventory()
	}
	checkLinuxFixtureFiles(t, inventory(files), ready)
	checkLinuxFixtureSockets(t, inventory(sockets), ready.Connections)
	if !hasLinuxFixtureThread(inventory(threads).GetThreads(), ready) {
		t.Fatalf("native thread %d was not observed", ready.Thread)
	}

	stale := proto.CloneOf(ref)
	stale.StartToken++
	batch, err = sdk.ProcessDetail(ctx, stale)
	requireLinuxInspectStatus(t, batch, err, v1.Code_STALE_IDENTITY)
	batch, err = sdk.ProcessInventory(ctx, stale, threads)
	requireLinuxInspectStatus(t, batch, err, v1.Code_STALE_IDENTITY)
	foreign := proto.CloneOf(ref)
	foreign.HostId = strings.Repeat("0", 32)
	batch, err = sdk.ProcessDetail(ctx, foreign)
	requireLinuxInspectStatus(t, batch, err, v1.Code_STALE_IDENTITY)
	t.Log("selected PID kept its source host and rejected a foreign host reference")

	if _, err = io.WriteString(fixture.stdin, "d"); err != nil {
		t.Fatal(err)
	}
	var denied bool
	if err = fixture.decoder.Decode(&denied); err != nil || !denied {
		t.Fatalf("disable fixture ptrace reads: %v", err)
	}
	batch, err = sdk.ProcessDetail(ctx, ref)
	if !linuxDetailShowsDenial(batch, err) {
		t.Fatalf("native denial hid available memory/CPU or reported denied fields: %v, %v", batch, err)
	}
	for _, section := range []v1.ProcessInventorySection{files, sockets} {
		batch, err = sdk.ProcessInventory(ctx, ref, section)
		requireLinuxInspectStatus(t, batch, err, v1.Code_PERMISSION_DENIED)
	}
	if err = fixture.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err = fixture.command.Wait(); err != nil {
		t.Fatal(err)
	}
	batch, err = sdk.ProcessDetail(ctx, ref)
	requireLinuxInspectStatus(t, batch, err, v1.Code_RESOURCE_GONE)
	batch, err = sdk.ProcessInventory(ctx, ref, threads)
	requireLinuxInspectStatus(t, batch, err, v1.Code_RESOURCE_GONE)
}

func requireLinuxInspectStatus(t *testing.T, batch *v1.Batch, err error, code v1.Code) {
	t.Helper()
	status, ok := errors.AsType[*client.Error](err)
	if batch != nil || !ok || status.Code != code {
		t.Fatalf("expected %s without data, got %v, %v", code, batch, err)
	}
}

func checkLinuxFixtureFiles(t *testing.T, inventory *v1.ProcessInventory, ready *linuxInspectReady) {
	t.Helper()
	found := make(map[uint32]*v1.ProcessFile, len(inventory.GetFiles()))
	for _, file := range inventory.GetFiles() {
		found[file.GetFd()] = file
	}
	for _, inet := range ready.Connections {
		if found[inet.Fd] != nil {
			t.Fatalf("IP descriptor %d leaked into files", inet.Fd)
		}
	}
	file := found[ready.FileFD]
	if file.GetPath() != ready.File || file.GetKind() != "file" || file.GetOffset() != inspectFileOffset ||
		file.GetFlags()&unix.O_APPEND == 0 || file.GetAccessMode() != v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_READ_WRITE {
		t.Fatalf("file lost native flags/position: %v", file)
	}
	var stat unix.Stat_t
	if err := unix.Stat(ready.File, &stat); err != nil {
		t.Fatal(err)
	}
	if file.FilesystemDeviceMajor == nil || file.GetFilesystemDeviceMajor() != unix.Major(stat.Dev) ||
		file.GetFilesystemDeviceMinor() != unix.Minor(stat.Dev) || file.DeviceMajor != nil ||
		file.AnonInodeType != nil {
		t.Fatalf("regular file lost its filesystem device: %v", file)
	}
	pathOnly := found[ready.OpenPathFD]
	if pathOnly.GetPath() != ready.File || pathOnly.GetFlags()&unix.O_PATH == 0 || pathOnly.Offset != nil ||
		pathOnly.GetAccessMode() != v1.ProcessFileAccessMode_PROCESS_FILE_ACCESS_MODE_UNSPECIFIED {
		t.Fatalf("O_PATH descriptor is not a readable file: %v", pathOnly)
	}
	socket := found[ready.UnixFD]
	if socket.GetKind() != "unix-socket" || socket.GetPath() != ready.Unix {
		t.Fatalf("Unix socket did not retain its native name: %v", socket)
	}
}

func checkLinuxNamespaces(t *testing.T, namespaces *v1.ProcessNamespaceDetail, pid uint32) {
	t.Helper()
	if len(namespaces.GetNestedPids()) == 0 || namespaces.GetNestedPids()[0] != pid ||
		namespaces.GetUidMapStatus() != v1.Code_OK || len(namespaces.GetUidMap()) == 0 {
		t.Fatalf("namespace detail: %v", namespaces)
	}
	for _, namespace := range namespaces.GetNamespaces() {
		link, err := os.Readlink("/proc/" + strconv.FormatUint(uint64(pid), 10) + "/ns/" + namespace.GetType())
		if err != nil {
			continue // The kernel lacks this namespace type.
		}
		if namespace.GetStatus() != v1.Code_OK ||
			link != namespace.GetType()+":["+strconv.FormatUint(namespace.GetInode(), 10)+"]" {
			t.Fatalf("%s namespace: %v, native %q", namespace.GetType(), namespace, link)
		}
	}
}

func checkLinuxFixtureSockets(t *testing.T, inventory *v1.ProcessInventory, want []linuxInspectConnection) {
	t.Helper()
	matches := make(map[uint32]linuxInspectConnection, len(want))
	for _, socket := range want {
		matches[socket.Fd] = socket
	}
	for _, row := range inventory.GetConnections() {
		socket, ok := matches[row.GetFd()]
		family := "ipv4"
		if socket.IP == "::1" {
			family = "ipv6"
		}
		if !ok || row.GetProtocol() != socket.Protocol || row.GetState() != socket.State ||
			row.GetFamily() != family || row.GetLocalAddress() != socket.IP || row.GetLocalPort() != socket.Port ||
			row.GetRemotePort() != socket.Peer || (socket.Peer != 0) != (row.GetRemoteAddress() == socket.IP) {
			t.Fatalf("incorrect selected TCP/UDP endpoint: %v; want %#v", row, socket)
		}
		delete(matches, row.GetFd())
	}
	if len(matches) != 0 {
		t.Fatalf("missed selected socket descriptors: %v", matches)
	}
}

func TestLinuxInspectionFixture(t *testing.T) {
	t.Parallel()
	if os.Getenv(linuxInspectFixture) != "1" {
		t.Skip("native inspection child only")
	}
	dir := t.TempDir()
	ready := linuxInspectReady{
		PID:  uint32(os.Getpid()),
		File: filepath.Join(dir, "selected-data"),
		Unix: filepath.Join(dir, "selected.sock"),
	}
	var err error
	ready.Exe, err = os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(ready.File, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if _, err = file.Write(make([]byte, 4096)); err != nil {
		t.Fatal(err)
	}
	if err = file.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err = file.Seek(inspectFileOffset, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	pathFD, err := unix.Open(ready.File, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pathFD)
	ready.FileFD, ready.OpenPathFD = uint32(file.Fd()), uint32(pathFD)
	unixListener, err := net.ListenUnix("unix", &net.UnixAddr{Name: ready.Unix, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer unixListener.Close()
	ready.UnixFD = linuxFixtureSocketFD(t, unixListener)
	addLinuxFixtureSockets(t, &ready)
	ready.Thread = startLinuxFixtureThread(t)
	// tmpfs does not necessarily charge writes to storage I/O. Compare against
	// the native counter instead of treating a measured zero as a missing value.
	data, err := os.ReadFile("/proc/self/io")
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if value, ok := bytes.CutPrefix(line, []byte("write_bytes:")); ok {
			ready.WriteBytes, err = strconv.ParseUint(string(bytes.TrimSpace(value)), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	encoder := json.NewEncoder(os.Stdout)
	if err = encoder.Encode(ready); err != nil {
		t.Fatal(err)
	}
	var command [1]byte
	if _, err = io.ReadFull(os.Stdin, command[:]); err != nil || command[0] != 'd' {
		t.Fatalf("fixture command: %v", err)
	}
	if err = unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err = encoder.Encode(true); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func addLinuxFixtureSockets(t *testing.T, ready *linuxInspectReady) {
	t.Helper()
	listen, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listen.Close() })
	dial, err := net.DialTCP("tcp4", nil, listen.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dial.Close() })
	peer, err := listen.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udp.Close() })
	ipv6, err := net.ListenTCP("tcp6", &net.TCPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ipv6.Close() })
	server, dialPort := uint32(listen.Addr().(*net.TCPAddr).Port), uint32(dial.LocalAddr().(*net.TCPAddr).Port)
	dup, err := unix.FcntlInt(uintptr(linuxFixtureSocketFD(t, listen)), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(dup) })
	ready.Connections = []linuxInspectConnection{
		{linuxFixtureSocketFD(t, listen), "tcp", "127.0.0.1", "LISTEN", server, 0},
		{uint32(dup), "tcp", "127.0.0.1", "LISTEN", server, 0},
		{linuxFixtureSocketFD(t, dial), "tcp", "127.0.0.1", "ESTABLISHED", dialPort, server},
		{linuxFixtureSocketFD(t, peer), "tcp", "127.0.0.1", "ESTABLISHED", server, dialPort},
		{linuxFixtureSocketFD(t, udp), "udp", "127.0.0.1", "UNCONN", uint32(udp.LocalAddr().(*net.UDPAddr).Port), 0},
		{linuxFixtureSocketFD(t, ipv6), "tcp", "::1", "LISTEN", uint32(ipv6.Addr().(*net.TCPAddr).Port), 0},
	}
}

func linuxFixtureSocketFD(t *testing.T, socket syscall.Conn) uint32 {
	t.Helper()
	raw, err := socket.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var fd uint32
	if err = raw.Control(func(value uintptr) { fd = uint32(value) }); err != nil {
		t.Fatal(err)
	}
	return fd
}

func startLinuxFixtureThread(t *testing.T) uint64 {
	t.Helper()
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	type threadResult struct {
		tid uint64
		err error
	}
	started := make(chan threadResult, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		name := []byte(inspectThreadName + "\x00")
		err := unix.Prctl(unix.PR_SET_NAME, uintptr(unsafe.Pointer(&name[0])), 0, 0, 0)
		runtime.KeepAlive(name)
		started <- threadResult{uint64(unix.Gettid()), err}
		<-done
	}()
	result := <-started
	if result.err != nil {
		t.Fatal(result.err)
	}
	return result.tid
}
