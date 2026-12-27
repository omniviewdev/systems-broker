//go:build darwin

//nolint:testpackage // Exercise the precise Darwin ABI and selected-PID revalidation.
package portable

import (
	"errors"
	"math"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	detailFixturePID       = 42
	detailFixtureSeconds   = 1234
	detailFixtureMicrosec  = 17
	detailFixturePath      = "/fixture/executable"
	detailFixtureFrequency = 24_000_000
	detailRusageWords      = 20
	detailThreadInfoBytes  = 112
	detailThreadFixtureID  = 1 << 55
	detailThreadSection    = v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS
	nativeThreadFixtureCap = 128
)

type detailIdentityRead struct {
	seconds int64
	state   int8
	err     unix.Errno
}

type darwinDetailFixture struct {
	identityReads []detailIdentityRead
	calls         []string
	errno         int32
	pathErr       unix.Errno
	virtualErr    unix.Errno
	rusageErr     unix.Errno
	frequencyErr  unix.Errno
}

func detailFixtureRef() (nativeIdentity, *v1.ProcessRef) {
	identity := nativeIdentity{host: "fixture-host", boot: "fixture-boot", namespace: "host"}
	return identity, processRef(identity, detailFixturePID, detailFixtureSeconds*1_000_000+detailFixtureMicrosec)
}

func (f *darwinDetailFixture) api(t *testing.T) *darwinAPI {
	t.Helper()
	return &darwinAPI{
		errno:  func() *int32 { return &f.errno },
		sysctl: f.sysctl(t),
		pidpath: func(pid int32, buffer unsafe.Pointer, size uint32) int32 {
			f.checkPID(t, pid, "path")
			copied := copy(unsafe.Slice((*byte)(buffer), size), detailFixturePath)
			if f.pathErr != 0 {
				f.errno = int32(f.pathErr)
				return 0
			}
			return int32(copied)
		},
		pidinfo: func(pid, flavor int32, _ uint64, buffer unsafe.Pointer, size int32) int32 {
			f.checkPID(t, pid, "virtual")
			if flavor != darwinPIDTaskInfo || size != 96 {
				t.Fatalf("task-info flavor/size = %d/%d", flavor, size)
			}
			*(*uint64)(buffer) = 4096
			*(*int32)(unsafe.Add(buffer, 52)) = 71
			if f.virtualErr != 0 {
				f.errno = int32(f.virtualErr)
				return 0
			}
			return size
		},
		pidRusage: f.rusage(t),
		sysctlbyname: func(name string, buffer unsafe.Pointer, size *uintptr, _ unsafe.Pointer, _ uintptr) int32 {
			if name != "hw.tbfrequency" || *size != 8 {
				t.Fatalf("unexpected native clock read: %s/%d", name, *size)
			}
			f.calls = append(f.calls, "clock")
			if f.frequencyErr != 0 {
				f.errno = int32(f.frequencyErr)
				return -1
			}
			*(*uint64)(buffer) = detailFixtureFrequency
			return 0
		},
	}
}

func (f *darwinDetailFixture) sysctl(
	t *testing.T,
) func(*int32, uint32, unsafe.Pointer, *uintptr, unsafe.Pointer, uintptr) int32 {
	t.Helper()
	return func(mib *int32, count uint32, buffer unsafe.Pointer, size *uintptr, _ unsafe.Pointer, _ uintptr) int32 {
		if !slices.Equal(
			unsafe.Slice(mib, count),
			[]int32{unix.CTL_KERN, darwinKernProc, darwinKernProcPID, detailFixturePID},
		) {
			t.Fatalf("detail performed a non-selected sysctl: %v", unsafe.Slice(mib, count))
		}
		f.calls = append(f.calls, "identity")
		if len(f.identityReads) == 0 {
			t.Fatal("unexpected additional lifetime read")
		}
		read := f.identityReads[0]
		f.identityReads = f.identityReads[1:]
		if read.err != 0 {
			f.errno = int32(read.err)
			return -1
		}
		if read.seconds == 0 {
			*size = 0
			return 0
		}
		info := (*unix.KinfoProc)(buffer)
		info.Proc.P_pid, info.Proc.P_stat = detailFixturePID, read.state
		info.Proc.P_starttime.Sec, info.Proc.P_starttime.Usec = read.seconds, detailFixtureMicrosec
		return 0
	}
}

func (f *darwinDetailFixture) rusage(t *testing.T) func(int32, int32, unsafe.Pointer) int32 {
	t.Helper()
	return func(pid, flavor int32, buffer unsafe.Pointer) int32 {
		f.checkPID(t, pid, "rusage")
		if flavor != 2 || unsafe.Sizeof(darwinRusageInfoV2{}) != 160 {
			t.Fatal("incorrect public Darwin rusage V2 ABI")
		}
		words := unsafe.Slice((*uint64)(buffer), detailRusageWords)
		words[2], words[3] = detailFixtureFrequency/1000, 0
		words[4], words[5], words[6], words[7] = 3, 0, 14, 257
		words[8], words[9], words[18], words[19] = 1024, 2048, 0, 99
		if f.rusageErr != 0 {
			f.errno = int32(f.rusageErr)
			return -1
		}
		return 0
	}
}

func (f *darwinDetailFixture) checkPID(t *testing.T, pid int32, call string) {
	t.Helper()
	if pid != detailFixturePID {
		t.Fatalf("%s read unselected PID %d", call, pid)
	}
	f.calls = append(f.calls, call)
}

func TestDarwinProcessDetailAvailability(t *testing.T) {
	t.Parallel()
	identity, ref := detailFixtureRef()
	good := &v1.ProcessDetail{
		Ref:                    ref,
		Executable:             proto.String(detailFixturePath),
		VirtualBytes:           proto.Uint64(4096),
		CpuUserNs:              proto.Uint64(1_000_000),
		CpuSystemNs:            proto.Uint64(0),
		RssBytes:               proto.Uint64(1024),
		PhysicalFootprintBytes: proto.Uint64(2048),
		DiskReadBytes:          proto.Uint64(0),
		DiskWriteBytes:         proto.Uint64(99),
		PageFaults: proto.Uint64(
			71,
		),
		PageIns:          proto.Uint64(14),
		IdleWakeups:      proto.Uint64(3),
		InterruptWakeups: proto.Uint64(0),
	}
	for _, test := range []struct {
		name    string
		fixture darwinDetailFixture
		want    *v1.ProcessDetail
		clock   bool
	}{
		{name: "native values and measured zero", want: good, clock: true},
		{
			name:    "native denial never returns touched buffers",
			fixture: darwinDetailFixture{pathErr: unix.EPERM, virtualErr: unix.EACCES, rusageErr: unix.EPERM},
			want: &v1.ProcessDetail{
				Ref: ref, ExecutableStatus: v1.Code_PERMISSION_DENIED, VirtualStatus: v1.Code_PERMISSION_DENIED,
				RusageStatus: v1.Code_PERMISSION_DENIED, CpuStatus: v1.Code_PERMISSION_DENIED,
			},
		},
		{
			name:    "unavailable rusage retains task counters",
			fixture: darwinDetailFixture{rusageErr: unix.EACCES},
			want: &v1.ProcessDetail{
				Ref: ref, Executable: proto.String(detailFixturePath), VirtualBytes: proto.Uint64(4096),
				PageFaults: proto.Uint64(71), RusageStatus: v1.Code_PERMISSION_DENIED, CpuStatus: v1.Code_PERMISSION_DENIED,
			},
		},
		{
			name:    "unavailable clock retains other measurements",
			fixture: darwinDetailFixture{frequencyErr: unix.EIO},
			want: &v1.ProcessDetail{
				Ref: ref, Executable: proto.String(detailFixturePath), VirtualBytes: proto.Uint64(4096),
				RssBytes: proto.Uint64(1024), PhysicalFootprintBytes: proto.Uint64(2048),
				DiskReadBytes: proto.Uint64(0), DiskWriteBytes: proto.Uint64(99), CpuStatus: v1.Code_INTERNAL,
				PageFaults: proto.Uint64(71), PageIns: proto.Uint64(14), IdleWakeups: proto.Uint64(3), InterruptWakeups: proto.Uint64(0),
			},
			clock: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := test.fixture
			fixture.identityReads = []detailIdentityRead{
				{seconds: detailFixtureSeconds},
				{seconds: detailFixtureSeconds},
			}
			detail, err := fixture.api(t).readProcessDetail(t.Context(), identity, ref)
			if err != nil || !proto.Equal(detail, test.want) {
				t.Fatalf("detail = %v, %v; want %v", detail, err, test.want)
			}
			wantCalls := []string{"identity", "path", "virtual", "rusage"}
			if test.clock {
				wantCalls = append(wantCalls, "clock")
			}
			wantCalls = append(wantCalls, "identity")
			if !slices.Equal(fixture.calls, wantCalls) {
				t.Fatalf("native calls = %v, want %v", fixture.calls, wantCalls)
			}
		})
	}
}

func TestDarwinProcessDetailRejectsChangedLifetime(t *testing.T) {
	t.Parallel()
	identity, ref := detailFixtureRef()
	current := detailIdentityRead{seconds: detailFixtureSeconds}
	reused := detailIdentityRead{seconds: detailFixtureSeconds + 1}
	for _, test := range []struct {
		name   string
		reads  []detailIdentityRead
		status v1.Code
		before bool
	}{
		{"already reused", []detailIdentityRead{reused}, v1.Code_STALE_IDENTITY, true},
		{"reused during detail", []detailIdentityRead{current, reused}, v1.Code_STALE_IDENTITY, false},
		{"exited during detail", []detailIdentityRead{current, {}}, v1.Code_RESOURCE_GONE, false},
		{
			"zombie after detail",
			[]detailIdentityRead{current, {seconds: detailFixtureSeconds, state: darwinProcessZombie}},
			v1.Code_RESOURCE_GONE, false,
		},
		{"identity denied after detail", []detailIdentityRead{current, {err: unix.EPERM}}, v1.Code_PERMISSION_DENIED, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := darwinDetailFixture{identityReads: test.reads}
			detail, err := fixture.api(t).readProcessDetail(t.Context(), identity, ref)
			status, typed := errors.AsType[*extension.Error](err)
			if detail != nil || !typed || status.Code != test.status {
				t.Fatalf("detail = %v, %v; want no detail and %s", detail, err, test.status)
			}
			if test.before && !slices.Equal(fixture.calls, []string{"identity"}) {
				t.Fatalf("read fields before verifying lifetime: %v", fixture.calls)
			}
		})
	}
}

func TestNativeDarwinProcessDetail(t *testing.T) {
	t.Parallel()
	api, ref := nativeDetailRef(t)
	before, usageBefore := nativeDetailSample(t, ref)
	var work uint64 = 1
	for until := time.Now().Add(120 * time.Millisecond); time.Now().Before(until); {
		work = work*6364136223846793005 + 1
	}
	runtime.KeepAlive(work)
	after, usageAfter := nativeDetailSample(t, ref)
	delta := float64(after.GetCpuUserNs()-before.GetCpuUserNs()) +
		float64(after.GetCpuSystemNs()-before.GetCpuSystemNs())
	reference := float64(darwinRusageCPU(&usageAfter) - darwinRusageCPU(&usageBefore))
	if reference <= 0 || math.Abs(delta-reference) > reference/4+float64(15*time.Millisecond) {
		t.Fatalf("process CPU units differ from getrusage: detail=%.0fns native=%.0fns", delta, reference)
	}
	assertNativeDetailExecutable(t, after.GetExecutable())
	assertNativeDetailCounters(t, api, int32(ref.GetPid()), after)
	t.Logf("native detail: user=%dns system=%dns virtual=%dB resident=%dB footprint=%dB disk_read=%dB disk_write=%dB",
		after.GetCpuUserNs(), after.GetCpuSystemNs(), after.GetVirtualBytes(), after.GetRssBytes(),
		after.GetPhysicalFootprintBytes(), after.GetDiskReadBytes(), after.GetDiskWriteBytes())
}

func nativeDetailSample(t *testing.T, ref *v1.ProcessRef) (*v1.ProcessDetail, unix.Rusage) {
	t.Helper()
	detail, err := ProcessDetail(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(detail.GetRef(), ref) || detail.Executable == nil || detail.CpuUserNs == nil ||
		detail.CpuSystemNs == nil || detail.VirtualBytes == nil || detail.RssBytes == nil ||
		detail.PhysicalFootprintBytes == nil || detail.DiskReadBytes == nil || detail.DiskWriteBytes == nil ||
		detail.PageFaults == nil || detail.PageIns == nil || detail.IdleWakeups == nil || detail.InterruptWakeups == nil ||
		detail.PssBytes != nil || detail.PrivateResidentBytes != nil || detail.SmapsStatus != nil || detail.GetCgroup() != nil {
		t.Fatal("same-user process detail omitted verified identity or native fields")
	}
	var usage unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	return detail, usage
}

func assertNativeDetailExecutable(t *testing.T, path string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil || !os.SameFile(file, want) {
		t.Fatal("native path does not identify the running test executable")
	}
}

func assertNativeDetailCounters(t *testing.T, api *darwinAPI, pid int32, detail *v1.ProcessDetail) {
	t.Helper()
	var raw [detailRusageWords]uint64
	if err := api.callStatus(func() int32 {
		return api.pidRusage(pid, 2, unsafe.Pointer(&raw[0]))
	}); err != nil {
		t.Fatal(err)
	}
	var metrics darwinTaskInfo
	size := int32(unsafe.Sizeof(metrics))
	count, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDTaskInfo, 0, unsafe.Pointer(&metrics), size)
	})
	const memoryTolerance = 16 << 20 // Runtime can allocate or reclaim while the reference is read.
	if err != nil || count != size || detail.GetVirtualBytes() == 0 ||
		math.Abs(float64(detail.GetVirtualBytes())-float64(metrics.virtualSize)) > memoryTolerance ||
		detail.GetRssBytes() == 0 || math.Abs(float64(detail.GetRssBytes())-float64(raw[8])) > memoryTolerance ||
		detail.GetPhysicalFootprintBytes() == 0 ||
		math.Abs(float64(detail.GetPhysicalFootprintBytes())-float64(raw[9])) > memoryTolerance {
		t.Fatal("native virtual, resident or footprint bytes differ from the selected process")
	}
	t.Logf("Darwin libproc reference: resident=%dB footprint=%dB", raw[8], raw[9])
	if detail.GetDiskReadBytes() > raw[18] || detail.GetDiskWriteBytes() > raw[19] {
		t.Fatal("cumulative disk counts exceed newer Darwin rusage counts")
	}
	if detail.GetPageFaults() == 0 || detail.GetPageFaults() > uint64(metrics.faults) ||
		detail.GetPageIns() > raw[6] || detail.GetIdleWakeups() > raw[4] || detail.GetInterruptWakeups() > raw[5] {
		t.Fatal("cumulative fault, page-in, or wakeup counts differ from the selected process")
	}
}

type darwinDetailThreadList struct {
	ids   []uint64
	errno unix.Errno
	short bool
}

func (f *darwinDetailFixture) withThreadReads(
	t *testing.T, limit int, list darwinDetailThreadList,
	sample func(id uint64, buffer unsafe.Pointer) (int32, unix.Errno),
) *darwinAPI {
	t.Helper()
	api := f.api(t)
	api.pidinfo = func(pid, flavor int32, arg uint64, buffer unsafe.Pointer, size int32) int32 {
		switch flavor {
		case 28:
			f.checkPID(t, pid, "thread IDs")
			if arg != 0 || int(size) != (limit+1)*8 {
				t.Fatalf("thread list argument/byte bound = %d/%d, want 0/%d", arg, size, (limit+1)*8)
			}
			copied := copy(unsafe.Slice((*uint64)(buffer), size/8), list.ids)
			if list.errno != 0 {
				f.errno = int32(list.errno)
				return 0
			}
			read := int32(copied * 8)
			if list.short {
				read--
			}
			return read
		case 15:
			f.checkPID(t, pid, "thread info")
			if size != detailThreadInfoBytes || sample == nil {
				t.Fatalf("unexpected lookup of thread %d with buffer size %d", arg, size)
			}
			read, errno := sample(arg, buffer)
			f.errno = int32(errno)
			return read
		default:
			t.Fatalf("thread sample issued unrelated native lookup %d", flavor)
			return 0
		}
	}
	return api
}

func writeDetailThread(buffer unsafe.Pointer, state int32, name string) {
	raw := unsafe.Slice((*byte)(buffer), detailThreadInfoBytes)
	clear(raw)
	cpu := unsafe.Slice((*uint64)(buffer), 2)
	cpu[0], cpu[1] = 2_750_000, 0
	fields := unsafe.Slice((*int32)(unsafe.Add(buffer, 16)), 8)
	fields[2], fields[5], fields[6], fields[7] = state, 46, 31, 63
	copy(raw[48:], name)
}

func TestDarwinProcessThreadsBoundedSelection(t *testing.T) {
	t.Parallel()
	const limit, id = 5, detailThreadFixtureID
	for _, name := range []string{"exact fit", "over cap"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			list := darwinDetailThreadList{ids: []uint64{id + 4, id, id + 3, id + 1, id + 2}}
			overCap := name == "over cap"
			if overCap {
				list.ids = append(list.ids, id+5, id+6)
			}
			var calls []uint64
			var fixture darwinDetailFixture
			api := fixture.withThreadReads(
				t,
				limit,
				list,
				func(threadID uint64, buffer unsafe.Pointer) (int32, unix.Errno) {
					calls = append(calls, threadID)
					writeDetailThread(buffer, 3, "native worker")
					switch threadID {
					case id + 1:
						return 0, unix.ESRCH
					case id + 2:
						return 0, unix.EPERM
					case id + 3:
						return detailThreadInfoBytes - 1, 0
					case id + 4:
						writeDetailThread(buffer, 99, "\xff")
					}
					return detailThreadInfoBytes, 0
				},
			)
			rows, truncated, skipped, err := api.processThreads(t.Context(), detailFixturePID, limit)
			if err != nil || truncated != overCap || skipped != 3 {
				t.Fatalf("bounded thread result: truncated=%v skipped=%d err=%v", truncated, skipped, err)
			}
			want := &v1.ProcessInventory{Threads: []*v1.ProcessThread{
				{
					ThreadId: id, Name: proto.String("native worker"), State: proto.String("waiting"),
					CpuUserNs: proto.Uint64(2_750_000), CpuSystemNs: proto.Uint64(0),
					CurrentPriority: proto.Int32(46), BasePriority: proto.Int32(31),
				},
				{
					ThreadId: id + 4, CpuUserNs: proto.Uint64(2_750_000), CpuSystemNs: proto.Uint64(0),
					CurrentPriority: proto.Int32(46), BasePriority: proto.Int32(31),
				},
			}}
			if got := (&v1.ProcessInventory{Threads: rows}); !proto.Equal(got, want) {
				t.Fatalf("threads = %v, want %v", got, want)
			}
			if !slices.Equal(calls, []uint64{id, id + 1, id + 2, id + 3, id + 4}) {
				t.Fatalf("thread lookup attempted wrong thread IDs or exceeded cap: %v", calls)
			}
		})
	}
}

func TestDarwinProcessThreadsRejectsFailedList(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		errno  unix.Errno
		short  bool
		status v1.Code
	}{
		{"denied", unix.EACCES, false, v1.Code_PERMISSION_DENIED},
		{"unavailable flavor", unix.EINVAL, false, v1.Code_UNSUPPORTED},
		{"process gone", unix.ESRCH, false, v1.Code_RESOURCE_GONE},
		{"incomplete ID", 0, true, v1.Code_INTERNAL},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var fixture darwinDetailFixture
			api := fixture.withThreadReads(t, 1, darwinDetailThreadList{
				ids: []uint64{detailThreadFixtureID}, errno: test.errno, short: test.short,
			}, nil)
			rows, truncated, skipped, err := api.processThreads(t.Context(), detailFixturePID, 1)
			status, typed := errors.AsType[*extension.Error](err)
			if rows != nil || truncated || skipped != 0 || !typed || status.Code != test.status {
				t.Fatalf(
					"failed thread list = %v/%v/%d, %v; want no data and %s",
					rows,
					truncated,
					skipped,
					err,
					test.status,
				)
			}
		})
	}
}

func TestDarwinProcessThreadsRejectsChangedLifetime(t *testing.T) {
	t.Parallel()
	identity, ref := detailFixtureRef()
	fixture := darwinDetailFixture{
		identityReads: []detailIdentityRead{{seconds: detailFixtureSeconds}, {seconds: detailFixtureSeconds + 1}},
	}
	api := fixture.withThreadReads(t, 1, darwinDetailThreadList{ids: []uint64{detailThreadFixtureID}},
		func(_ uint64, buffer unsafe.Pointer) (int32, unix.Errno) {
			writeDetailThread(buffer, 1, "reused PID worker")
			return detailThreadInfoBytes, 0
		},
	)
	inventory, err := api.readProcessInventory(t.Context(), identity, ref, detailThreadSection, 1)
	status, typed := errors.AsType[*extension.Error](err)
	if inventory != nil || !typed || status.Code != v1.Code_STALE_IDENTITY {
		t.Fatalf("inventory = %v, %v; want no data and STALE_IDENTITY", inventory, err)
	}
	if !slices.Equal(fixture.calls, []string{"identity", "thread IDs", "thread info", "identity"}) {
		t.Fatalf("thread sample was not fenced around all native reads: %v", fixture.calls)
	}
}

func TestNativeDarwinProcessThreads(t *testing.T) {
	t.Parallel()
	_, ref := nativeDetailRef(t)
	const name = "broker-native-thread-fixture"
	sample := startNativeDetailThread(t, name)
	inventory, err := ProcessInventory(t.Context(), ref, detailThreadSection, nativeThreadFixtureCap)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(inventory.GetThreads(), func(row *v1.ProcessThread) bool {
		return row.GetThreadId() == sample.id
	})
	if !proto.Equal(inventory.GetRef(), ref) || index < 0 {
		t.Fatalf("selected thread %d not found for the verified process: %v", sample.id, inventory)
	}
	row := inventory.GetThreads()[index]
	if row.GetName() != name || row.GetState() == "" || row.CurrentPriority == nil || row.BasePriority == nil ||
		row.CpuUserNs == nil || row.CpuSystemNs == nil {
		t.Fatalf("named thread lacks native details: %v", row)
	}
	observed := float64(row.GetCpuUserNs() + row.GetCpuSystemNs())
	reference := float64(sample.cpu.Nano())
	if reference <= 0 || math.Abs(observed-reference) > reference/4+float64(2*time.Millisecond) {
		t.Fatalf(
			"thread CPU units differ from CLOCK_THREAD_CPUTIME_ID: detail=%.0fns native=%.0fns",
			observed,
			reference,
		)
	}
}

type nativeDetailThreadSample struct {
	id  uint64
	cpu unix.Timespec
	err error
}

func startNativeDetailThread(t *testing.T, name string) nativeDetailThreadSample {
	t.Helper()
	var setName func(string) int32
	var threadID func(uintptr, *uint64) int32
	purego.RegisterLibFunc(&setName, purego.RTLD_DEFAULT, "pthread_setname_np")
	purego.RegisterLibFunc(&threadID, purego.RTLD_DEFAULT, "pthread_threadid_np")

	ready := make(chan nativeDetailThreadSample, 1)
	release, done := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(release)
		<-done
	})
	go func() {
		// Retire this OS thread on exit so its native name cannot leak to another test.
		runtime.LockOSThread()
		defer close(done)
		var sample nativeDetailThreadSample
		if status := setName(name); status != 0 {
			ready <- nativeDetailThreadSample{err: unix.Errno(status)}
			return
		}
		if status := threadID(0, &sample.id); status != 0 {
			ready <- nativeDetailThreadSample{err: unix.Errno(status)}
			return
		}
		var work uint64 = 1
		for until := time.Now().Add(35 * time.Millisecond); time.Now().Before(until); {
			work = work*6364136223846793005 + 1
		}
		runtime.KeepAlive(work)
		sample.err = unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &sample.cpu)
		ready <- sample
		<-release
	}()
	sample := <-ready
	if sample.err != nil {
		t.Fatal(sample.err)
	}
	return sample
}

func nativeDetailRef(t testing.TB) (*darwinAPI, *v1.ProcessRef) {
	t.Helper()
	if os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual Darwin host")
	}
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
	return api, processRef(identity, uint32(pid), token)
}

func BenchmarkNativeDarwinSelectedProcess(b *testing.B) {
	_, ref := nativeDetailRef(b)
	b.Run("overview", func(b *testing.B) {
		for b.Loop() {
			if _, err := ProcessDetail(b.Context(), ref); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("threads", func(b *testing.B) {
		for b.Loop() {
			if _, err := ProcessInventory(b.Context(), ref, detailThreadSection, nativeThreadFixtureCap); err != nil {
				b.Fatal(err)
			}
		}
	})
}
