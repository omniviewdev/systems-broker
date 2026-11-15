//go:build darwin

//nolint:testpackage // Native Darwin return conventions require private ABI bindings.
package portable

import (
	"errors"
	"math"
	"os"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestDarwinCallReturnConventions(t *testing.T) {
	t.Parallel()
	// These fixtures test result interpretation, not native surface availability.
	tests := []struct {
		name       string
		result     int32
		errno      int32
		wantStatus error
		wantBytes  error
	}{
		{name: "zero-without-errno"},
		{
			name: "zero-with-errno", errno: int32(unix.ETIMEDOUT),
			wantBytes: unix.ETIMEDOUT,
		},
		{
			name: "zero-permission", errno: int32(unix.EPERM),
			wantBytes: unix.EPERM,
		},
		{
			name: "zero-access-denied", errno: int32(unix.EACCES),
			wantBytes: unix.EACCES,
		},
		{
			name: "zero-not-found", errno: int32(unix.ENOENT),
			wantBytes: unix.ENOENT,
		},
		{
			name: "zero-process-gone", errno: int32(unix.ESRCH),
			wantBytes: unix.ESRCH,
		},
		{
			name: "negative-permission", result: -1, errno: int32(unix.EPERM),
			wantStatus: unix.EPERM, wantBytes: unix.EPERM,
		},
		{
			name: "negative-not-found", result: -1, errno: int32(unix.ESRCH),
			wantStatus: unix.ESRCH, wantBytes: unix.ESRCH,
		},
		{
			name: "negative-without-errno", result: -1,
			wantStatus: unix.EIO, wantBytes: unix.EIO,
		},
		{
			name: "positive-with-errno", result: 32, errno: int32(unix.EACCES),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var errno int32
			var errnoCalls, functionCalls int
			api := &darwinAPI{errno: func() *int32 {
				errnoCalls++
				return &errno
			}}
			call := func() int32 {
				functionCalls++
				if errno != 0 {
					t.Fatalf("errno was not cleared before call: %d", errno)
				}
				errno = test.errno
				return test.result
			}
			errno = int32(unix.EBUSY)
			if err := api.callStatus(call); !errors.Is(err, test.wantStatus) {
				t.Fatalf("status error: got %v, want %v", err, test.wantStatus)
			}
			errno = int32(unix.EBUSY)
			result, err := api.callBytes(call)
			if result != test.result || !errors.Is(err, test.wantBytes) {
				t.Fatalf("byte result: got (%d, %v), want (%d, %v)", result, err, test.result, test.wantBytes)
			}
			if errnoCalls != 2 || functionCalls != 2 {
				t.Fatalf(
					"each call must capture errno once and invoke function once: errno=%d, function=%d",
					errnoCalls,
					functionCalls,
				)
			}
		})
	}
}

func TestDarwinStatusCallNativeSuccessAndFailure(t *testing.T) {
	t.Parallel()
	api, err := loadDarwin()
	if err != nil {
		t.Fatalf("load native Darwin bindings: %v", err)
	}
	tests := []struct {
		name              string
		sysctl            string
		errnoAfterSuccess int32
		wantResult        int32
		wantError         error
	}{
		{
			name: "successful-sysctl-with-retained-errno", sysctl: "kern.ostype",
			errnoAfterSuccess: int32(unix.ETIMEDOUT),
		},
		{
			name: "failed-sysctl-with-native-errno", sysctl: "kern.systems_broker_errno_regression_missing",
			wantResult: -1, wantError: unix.ENOENT,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var size uintptr
			var result int32
			statusErr := api.callStatus(func() int32 {
				result = api.sysctlbyname(test.sysctl, nil, &size, nil, 0)
				if result == 0 && test.errnoAfterSuccess != 0 {
					// Force the permitted stale-errno state after a real successful sysctl.
					*api.errno() = test.errnoAfterSuccess
				}
				return result
			})
			if result != test.wantResult || !errors.Is(statusErr, test.wantError) {
				t.Fatalf(
					"sysctl result: got (%d, %v), want (%d, %v)",
					result,
					statusErr,
					test.wantResult,
					test.wantError,
				)
			}
			if result == 0 && size == 0 {
				t.Fatal("successful native sysctl returned an empty size")
			}
		})
	}
}

func TestDarwinNativeProcessCPUAndRSS(t *testing.T) {
	t.Parallel()
	if os.Getenv("BROKER_NATIVE_CONFORMANCE") != "1" {
		t.Skip("set BROKER_NATIVE_CONFORMANCE=1 on the actual Darwin host")
	}
	const (
		workTime    = 250 * time.Millisecond
		memoryBytes = 32 << 20
		pageStride  = 4096
	)
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	frequency, err := api.timeFrequency(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	collector := Processes()
	request := &v1.Request{Fields: []string{"cpu_cores"}, Filter: &v1.Filter{Pid: uint32(os.Getpid())}}
	first, err := collector.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetRecords()) != 1 || first.GetRecords()[0].GetProcess().CpuCores != nil {
		t.Fatal("first native process CPU sample must expose an unknown baseline")
	}
	var usageBefore, usageAfter unix.Rusage
	if err = unix.Getrusage(unix.RUSAGE_SELF, &usageBefore); err != nil {
		t.Fatal(err)
	}
	before := darwinNativeSelfMetrics(t, api, frequency)
	memory := make([]byte, memoryBytes)
	for index := 0; index < len(memory); index += pageStride {
		memory[index] = byte(index/pageStride + 1)
	}
	var work uint64 = 1
	for until := time.Now().Add(workTime); time.Now().Before(until); {
		work = work*6364136223846793005 + 1
	}
	runtime.KeepAlive(work)
	after := darwinNativeSelfMetrics(t, api, frequency)
	if err = unix.Getrusage(unix.RUSAGE_SELF, &usageAfter); err != nil {
		t.Fatal(err)
	}
	// getrusage has a public timeval ABI. Compare against native task counters
	// around the same work, not against a desired CPU percentage or wall time.
	taskCPU := float64(after.GetCpuUserNs()-before.GetCpuUserNs()) +
		float64(after.GetCpuSystemNs()-before.GetCpuSystemNs())
	rusageCPU := float64(darwinRusageCPU(&usageAfter) - darwinRusageCPU(&usageBefore))
	const tolerance = 25 * time.Millisecond
	if rusageCPU <= 0 || math.Abs(taskCPU-rusageCPU) > rusageCPU/4+float64(tolerance) {
		t.Fatalf("task CPU units differ from getrusage: task=%.0fns, rusage=%.0fns", taskCPU, rusageCPU)
	}
	second, err := collector.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	runtime.KeepAlive(memory)
	if len(second.GetRecords()) != 1 {
		t.Fatal("native CPU fixture lost its process lifetime")
	}
	entry := second.GetRecords()[0].GetProcess()
	if entry.CpuCores == nil || entry.GetCpuCores() <= 0 || math.IsInf(entry.GetCpuCores(), 0) ||
		math.IsNaN(entry.GetCpuCores()) || entry.RssBytes == nil || entry.GetRssBytes() == 0 {
		t.Fatal("native controlled CPU/memory work did not expose a useful CPU rate and known RSS")
	}
}

func darwinNativeSelfMetrics(t *testing.T, api *darwinAPI, frequency uint64) *v1.Process {
	t.Helper()
	entry := &v1.Process{}
	var notes limitations
	if !api.processMetrics(int32(os.Getpid()), entry, frequency, &notes) ||
		entry.CpuUserNs == nil || entry.CpuSystemNs == nil || entry.RssBytes == nil {
		t.Fatal("native same-user task CPU or RSS unavailable")
	}
	return entry
}

func darwinRusageCPU(usage *unix.Rusage) int64 {
	return (usage.Utime.Sec+usage.Stime.Sec)*int64(time.Second) +
		(int64(usage.Utime.Usec)+int64(usage.Stime.Usec))*int64(time.Microsecond)
}
