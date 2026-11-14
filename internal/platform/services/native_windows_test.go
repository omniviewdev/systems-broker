//go:build windows

package services //nolint:testpackage // Fixtures exercise private native SCM buffers, pointers, and status conversion.

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func utf16Buffer(values []uint16) (scmBuffer, *uint16) {
	return scmBuffer(unsafe.Slice((*byte)(unsafe.Pointer(&values[0])), len(values)*2)), &values[0]
}

func TestSCMDependenciesPreserveNativeNamesAndGroups(t *testing.T) {
	t.Parallel()
	values := utf16.Encode([]rune("Zeta\x00Alpha\x00+Storage\x00Alpha\x00\x00"))
	buffer, pointer := utf16Buffer(values)
	got, limited, err := buffer.dependencies(pointer)
	if err != nil || limited || !reflect.DeepEqual(got, []string{"Alpha", "Zeta", "group:Storage"}) {
		t.Fatalf("dependencies=%v limited=%v err=%v", got, limited, err)
	}
	values = values[:len(values)-1]
	buffer, pointer = utf16Buffer(values)
	if _, _, dependencyErr := buffer.dependencies(pointer); dependencyErr == nil {
		t.Fatal("accepted dependency list without final double terminator")
	}
}

func TestSCMTextRejectsInvalidNativeData(t *testing.T) {
	t.Parallel()
	values := []uint16{'A', 0xD834, 0xDD1E, 0}
	buffer, pointer := utf16Buffer(values)
	got, err := buffer.text(pointer)
	if err != nil || got != "A\U0001D11E" {
		t.Fatalf("text=%q err=%v", got, err)
	}
	values[2] = 'x'
	if _, textErr := buffer.text(pointer); textErr == nil {
		t.Fatal("invalid UTF-16 was silently replaced")
	}
	if _, pointerErr := buffer.text((*uint16)(unsafe.Add(unsafe.Pointer(pointer), 1))); pointerErr == nil {
		t.Fatal("accepted misaligned native string")
	}
	if _, bufferErr := scmBuffer(nil).text(pointer); bufferErr == nil {
		t.Fatal("accepted native pointer without a buffer")
	}
	values = []uint16{0, 0}
	partialBuffer, _ := utf16Buffer(values)
	partialBuffer = partialBuffer[:len(partialBuffer)-1]
	if _, boundsErr := partialBuffer.offset(&values[1]); boundsErr == nil {
		t.Fatal("accepted UTF-16 code unit beyond native buffer bounds")
	}
}

func TestSCMStatusConversionUsesPIDValidity(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state       uint32
		active, sub string
		pid         uint32
	}{
		{windows.SERVICE_STOPPED, "inactive", "stopped", 0},
		{windows.SERVICE_START_PENDING, "activating", "start-pending", 0},
		{windows.SERVICE_STOP_PENDING, "deactivating", "stop-pending", 0},
		{windows.SERVICE_RUNNING, "active", "running", 42},
		{windows.SERVICE_PAUSED, "inactive", "paused", 42},
		{windows.SERVICE_PAUSE_PENDING, "deactivating", "pause-pending", 42},
		{windows.SERVICE_CONTINUE_PENDING, "activating", "continue-pending", 42},
		{999, "unknown", "native-999", 0},
	}
	for _, tc := range cases {
		service := &v1.Service{}
		known := applyWindowsStatus(service, tc.state, 42)
		if service.GetActiveState() != tc.active || service.GetSubState() != tc.sub || service.GetMainPid() != tc.pid ||
			known != (tc.active != "unknown") {
			t.Fatalf("native state %d: %v known=%v", tc.state, service, known)
		}
	}
}

func TestSCMPageConversionBoundsPointersAndCount(t *testing.T) {
	t.Parallel()
	entryBytes := int(unsafe.Sizeof(windows.ENUM_SERVICE_STATUS_PROCESS{}))
	buffer := make(scmBuffer, entryBytes+128)
	entry := (*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buffer[0]))
	name := utf16.Encode([]rune("Example\x00"))
	display := utf16.Encode([]rune("Example service\x00"))
	namePointer := (*uint16)(unsafe.Pointer(&buffer[entryBytes]))
	displayPointer := (*uint16)(unsafe.Pointer(&buffer[entryBytes+len(name)*2]))
	copy(unsafe.Slice(namePointer, len(name)), name)
	copy(unsafe.Slice(displayPointer, len(display)), display)
	entry.ServiceName, entry.DisplayName = namePointer, displayPointer
	entry.ServiceStatusProcess.CurrentState, entry.ServiceStatusProcess.ProcessId = windows.SERVICE_RUNNING, 100
	services, err := decodeSCMPage(buffer, 1)
	if err != nil || len(services) != 1 {
		t.Fatalf("services=%v err=%v", services, err)
	}
	service := services[0]
	if service.GetName() != "Example" || service.GetDescription() != "Example service" ||
		service.GetManager() != "scm" ||
		service.GetMainPid() != 100 ||
		service.GetLoadState() != "registered" {
		t.Fatalf("service=%v", service)
	}
	if _, countErr := decodeSCMPage(buffer, ^uint32(0)); countErr == nil {
		t.Fatal("accepted native count outside page allocation")
	}
	entry.ServiceName = (*uint16)(unsafe.Add(unsafe.Pointer(&buffer[0]), len(buffer)))
	if _, pointerErr := decodeSCMPage(buffer, 1); pointerErr == nil {
		t.Fatal("accepted name outside page allocation")
	}
}

func TestSCMNativeErrorCodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  error
		code v1.Code
	}{
		{windows.ERROR_ACCESS_DENIED, v1.Code_PERMISSION_DENIED},
		{windows.ERROR_SERVICE_DOES_NOT_EXIST, v1.Code_RESOURCE_GONE},
		{windows.ERROR_SERVICE_MARKED_FOR_DELETE, v1.Code_RESOURCE_GONE},
		{windows.ERROR_DATABASE_DOES_NOT_EXIST, v1.Code_UNSUPPORTED},
		{windows.ERROR_INSUFFICIENT_BUFFER, v1.Code_RESOURCE_EXHAUSTED},
		{context.Canceled, v1.Code_CANCELLED},
	} {
		err := scmError(tc.err, "native query")
		var native *extension.Error
		if !errors.As(err, &native) || native.Code != tc.code {
			t.Fatalf("%v: %v", tc.err, err)
		}
	}
}

func FuzzSCMMultiString(f *testing.F) {
	f.Add([]byte{'A', 0, 0, 0, 0, 0})
	f.Add([]byte{0, 216, 0, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 2 {
			return
		}
		values := make([]uint16, len(data)/2)
		for index := range values {
			values[index] = uint16(data[index*2]) | uint16(data[index*2+1])<<8
		}
		buffer, pointer := utf16Buffer(values)
		result, _, err := buffer.dependencies(pointer)
		if err == nil && (len(result) > maxRelationships || !slices.IsSorted(result)) {
			t.Fatal("SCM dependency bounds or canonical order violated")
		}
	})
}
