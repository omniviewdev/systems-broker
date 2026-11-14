//go:build darwin

//nolint:testpackage // Native Darwin return conventions require private ABI bindings.
package portable

import (
	"errors"
	"testing"

	"golang.org/x/sys/unix"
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
