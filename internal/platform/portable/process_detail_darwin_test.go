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
		if !slices.Equal(unsafe.Slice(mib, count), []int32{unix.CTL_KERN, darwinKernProc, darwinKernProcPID, detailFixturePID}) {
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
		Ref: ref, Executable: proto.String(detailFixturePath), VirtualBytes: proto.Uint64(4096),
		CpuUserNs: proto.Uint64(1_000_000), CpuSystemNs: proto.Uint64(0), RssBytes: proto.Uint64(1024),
		PhysicalFootprintBytes: proto.Uint64(2048), DiskReadBytes: proto.Uint64(0), DiskWriteBytes: proto.Uint64(99),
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
			name:    "unavailable clock retains other measurements",
			fixture: darwinDetailFixture{frequencyErr: unix.EIO},
			want: &v1.ProcessDetail{
				Ref: ref, Executable: proto.String(detailFixturePath), VirtualBytes: proto.Uint64(4096),
				RssBytes: proto.Uint64(1024), PhysicalFootprintBytes: proto.Uint64(2048),
				DiskReadBytes: proto.Uint64(0), DiskWriteBytes: proto.Uint64(99), CpuStatus: v1.Code_INTERNAL,
			},
			clock: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := test.fixture
			fixture.identityReads = []detailIdentityRead{{seconds: detailFixtureSeconds}, {seconds: detailFixtureSeconds}}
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
	ref := processRef(identity, uint32(pid), token)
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
	assertNativeDetailMemoryAndDisk(t, api, int32(pid), after)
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
		detail.PhysicalFootprintBytes == nil || detail.DiskReadBytes == nil || detail.DiskWriteBytes == nil {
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

func assertNativeDetailMemoryAndDisk(t *testing.T, api *darwinAPI, pid int32, detail *v1.ProcessDetail) {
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
	if detail.GetDiskReadBytes() > raw[18] || detail.GetDiskWriteBytes() > raw[19] {
		t.Fatal("cumulative disk counts exceed newer Darwin rusage counts")
	}
}
