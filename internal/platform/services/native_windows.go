//go:build windows

package services

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc/mgr"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxSCMPageBytes        = 256 << 10
	maxSCMConfigBytes      = 8 << 10
	maxSCMSnapshotBytes    = 16 << 20
	scmUTF16Bytes          = 2
	scmInitialDependencies = 4
	scmInitialServices     = 256
	utf16HighStart         = 0xD800
	utf16HighEnd           = 0xDBFF
	utf16LowStart          = 0xDC00
	utf16LowEnd            = 0xDFFF
	unknownServiceState    = "unknown"
)

type scmBuffer []byte

func (buffer scmBuffer) offset(pointer *uint16) (int, error) {
	if pointer == nil {
		return -1, nil
	}
	if len(buffer) < scmUTF16Bytes || len(buffer) > maxSCMPageBytes {
		return 0, extension.Status(v1.Code_INTERNAL, "SCM string has no bounded native buffer")
	}
	base := uintptr(unsafe.Pointer(&buffer[0]))
	address := uintptr(unsafe.Pointer(pointer))
	if address < base {
		return 0, extension.Status(v1.Code_INTERNAL, "SCM string pointer lies outside its native buffer")
	}
	offset := address - base
	if offset > maxSCMPageBytes || offset > uintptr(len(buffer)-scmUTF16Bytes) ||
		address%scmUTF16Bytes != 0 {
		return 0, extension.Status(v1.Code_INTERNAL, "SCM string pointer lies outside its native buffer")
	}
	return int(offset), nil
}

func (buffer scmBuffer) text(pointer *uint16) (string, error) {
	offset, err := buffer.offset(pointer)
	if err != nil || offset == -1 {
		return "", err
	}
	values := unsafe.Slice(pointer, (len(buffer)-offset)/scmUTF16Bytes)
	for index, value := range values {
		if index > maxTextBytes/scmUTF16Bytes {
			return "", extension.Status(v1.Code_RESOURCE_EXHAUSTED, "SCM text exceeds field limit")
		}
		if value == 0 {
			return scmUTF16(values[:index])
		}
	}
	return "", extension.Status(v1.Code_INTERNAL, "SCM string has no terminator inside its native buffer")
}

func (buffer scmBuffer) dependencies(pointer *uint16) ([]string, bool, error) {
	offset, err := buffer.offset(pointer)
	if err != nil || offset == -1 {
		return nil, false, err
	}
	values := unsafe.Slice(pointer, (len(buffer)-offset)/scmUTF16Bytes)
	result := make([]string, 0, scmInitialDependencies)
	start := 0
	for index, value := range values {
		if value != 0 {
			continue
		}
		if start == index {
			slices.Sort(result)
			return slices.Compact(result), false, nil
		}
		if len(result) == maxRelationships {
			slices.Sort(result)
			return slices.Compact(result), true, nil
		}
		if index-start > maxTextBytes/scmUTF16Bytes {
			return nil, false, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "SCM dependency exceeds field limit")
		}
		name, decodeErr := scmUTF16(values[start:index])
		if decodeErr != nil {
			return nil, false, decodeErr
		}
		if group, found := strings.CutPrefix(name, "+"); found {
			name = "group:" + group
		}
		result = append(result, name)
		start = index + 1
	}
	return nil, false, extension.Status(
		v1.Code_INTERNAL,
		"SCM dependency list has no double terminator inside its native buffer",
	)
}

func scmUTF16(values []uint16) (string, error) {
	for index := 0; index < len(values); index++ {
		value := values[index]
		if value < utf16HighStart || value > utf16LowEnd {
			continue
		}
		if value > utf16HighEnd || index+1 == len(values) ||
			values[index+1] < utf16LowStart || values[index+1] > utf16LowEnd {
			return "", extension.Status(v1.Code_INTERNAL, "SCM returned invalid UTF-16")
		}
		index++
	}
	value := string(utf16.Decode(values))
	if len(value) > maxTextBytes {
		return "", extension.Status(v1.Code_RESOURCE_EXHAUSTED, "SCM UTF-8 text exceeds field limit")
	}
	return value, nil
}

func windowsState(state uint32) (string, string, bool) {
	switch state {
	case windows.SERVICE_STOPPED:
		return "inactive", "stopped", false
	case windows.SERVICE_START_PENDING:
		return "activating", "start-pending", false
	case windows.SERVICE_STOP_PENDING:
		return "deactivating", "stop-pending", false
	case windows.SERVICE_RUNNING:
		return "active", "running", true
	case windows.SERVICE_CONTINUE_PENDING:
		return "activating", "continue-pending", true
	case windows.SERVICE_PAUSE_PENDING:
		return "deactivating", "pause-pending", true
	case windows.SERVICE_PAUSED:
		return "inactive", "paused", true
	default:
		return unknownServiceState, fmt.Sprintf("native-%d", state), false
	}
}

func applyWindowsStatus(service *v1.Service, state, pid uint32) bool {
	active, sub, pidValid := windowsState(state)
	service.ActiveState, service.SubState = active, sub
	service.MainPid = 0
	if pidValid {
		service.MainPid = pid
	}
	return active != unknownServiceState
}

func decodeSCMPage(buffer scmBuffer, count uint32) ([]*v1.Service, error) {
	if count > maxServices || uint64(count)*uint64(unsafe.Sizeof(windows.ENUM_SERVICE_STATUS_PROCESS{})) >
		uint64(len(buffer)) {
		return nil, extension.Status(v1.Code_INTERNAL, "SCM service count exceeds its native buffer")
	}
	if count == 0 {
		return nil, nil
	}
	entries := unsafe.Slice((*windows.ENUM_SERVICE_STATUS_PROCESS)(unsafe.Pointer(&buffer[0])), int(count))
	services := make([]*v1.Service, 0, int(count))
	for index := range entries {
		entry := &entries[index]
		name, err := buffer.text(entry.ServiceName)
		if err != nil {
			return nil, err
		}
		if name == "" {
			return nil, extension.Status(v1.Code_INTERNAL, "SCM returned an empty service name")
		}
		display, err := buffer.text(entry.DisplayName)
		if err != nil {
			return nil, err
		}
		service := &v1.Service{
			Name: name, Description: display, LoadState: "registered", Manager: "scm", Scope: "local",
		}
		applyWindowsStatus(service, entry.ServiceStatusProcess.CurrentState, entry.ServiceStatusProcess.ProcessId)
		services = append(services, service)
	}
	return services, nil
}

func enumerateSCM(ctx context.Context, handle windows.Handle) ([]*v1.Service, bool, error) {
	buffer := make(scmBuffer, maxSCMPageBytes)
	services := make([]*v1.Service, 0, scmInitialServices)
	var resume uint32
	budget := maxSCMSnapshotBytes
	for range maxServices {
		if err := ctx.Err(); err != nil {
			return services, true, err
		}
		previous := resume
		var needed, count uint32
		err := windows.EnumServicesStatusEx(
			handle,
			windows.SC_ENUM_PROCESS_INFO,
			windows.SERVICE_WIN32,
			windows.SERVICE_STATE_ALL,
			&buffer[0],
			maxSCMPageBytes,
			&needed,
			&count,
			&resume,
			nil,
		)
		if err != nil && !errors.Is(err, windows.ERROR_MORE_DATA) {
			return services, true, err
		}
		page, decodeErr := decodeSCMPage(buffer, count)
		if decodeErr != nil {
			return services, true, decodeErr
		}
		for _, service := range page {
			budget -= len(service.GetName()) + len(service.GetDescription())
			if len(services) == maxServices || budget < 0 {
				return services, true, nil
			}
			services = append(services, service)
		}
		if err == nil {
			return services, false, nil
		}
		if count == 0 || resume == previous {
			return services, true, extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"SCM enumeration made no progress within its 256 KiB page bound",
			)
		}
	}
	return services, true, nil
}

func collectServices(ctx, caller context.Context) (*v1.Batch, error) {
	start := time.Now()
	// mgr.Connect requests SC_MANAGER_ALL_ACCESS. Open the same public manager
	// handle with only CONNECT and ENUMERATE rights and retain mgr cleanup.
	handle, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT|windows.SC_MANAGER_ENUMERATE_SERVICE)
	if err != nil {
		return nil, scmError(err, "open local service manager")
	}
	manager := &mgr.Mgr{Handle: handle}
	var batch *v1.Batch
	defer func() {
		if closeErr := manager.Disconnect(); closeErr != nil && batch != nil {
			partial(batch, "SCM handle cleanup failed: "+closeErr.Error())
		}
	}()
	services, limited, enumerateErr := enumerateSCM(ctx, handle)
	if callerErr := caller.Err(); callerErr != nil {
		return nil, nativeError(callerErr, "enumerate local services")
	}
	if enumerateErr != nil && len(services) == 0 {
		return nil, scmError(enumerateErr, "enumerate local services")
	}
	batch = &v1.Batch{
		Metadata: &v1.Metadata{
			Source:           "windows:local-service-control-manager",
			ObservedUnixNano: time.Now().UnixNano(),
			Limitations: []string{
				"Win32 services in the local SCM only; drivers are excluded and SCM can omit services without SERVICE_QUERY_STATUS access",
				"Wants has no SCM equivalent; Requires contains configured dependencies, with group: references for load-order groups",
				"Description uses the native SCM display name; registered load_state does not mean the executable is loaded",
				"Native local SCM calls are synchronous; cancellation is checked between calls, and polling can miss intermediate transitions",
			},
		},
		Kind:                    v1.EventKind_SNAPSHOT,
		SyncState:               v1.SyncState_SYNCHRONIZED,
		SourceType:              "snapshot",
		CollectionStartUnixNano: start.UnixNano(),
	}
	if limited {
		partial(batch, "SCM native record, byte, page or collection time limit reached")
	}
	if enumerateErr != nil {
		partial(batch, "SCM enumeration stopped: "+scmError(enumerateErr, "enumeration").Error())
	}
	slices.SortFunc(
		services,
		func(left, right *v1.Service) int { return strings.Compare(left.GetName(), right.GetName()) },
	)
	failed := querySCMDetails(ctx, handle, services, batch)
	if callerErr := caller.Err(); callerErr != nil {
		return nil, nativeError(callerErr, "query local services")
	}
	if failed > 0 {
		partial(
			batch,
			fmt.Sprintf(
				"SCM detail queries unavailable for %d services (access, disappearance, native error or deadline); dependencies may be unknown",
				failed,
			),
		)
	}
	batch.Records = make([]*v1.Record, 0, len(services))
	for _, service := range services {
		batch.Records = append(batch.Records, serviceRecord(service))
	}
	batch.CollectionEndUnixNano = time.Now().UnixNano()
	return batch, nil
}

func querySCMDetails(ctx context.Context, handle windows.Handle, services []*v1.Service, batch *v1.Batch) int {
	budget := maxRelationshipTotal
	textBudget := maxSCMSnapshotBytes
	for _, service := range services {
		textBudget -= len(service.GetName()) + len(service.GetDescription())
	}
	failed := 0
	for _, service := range services {
		if ctx.Err() != nil {
			failed++
			continue
		}
		if queryErr := querySCMService(ctx, handle, service); queryErr != nil {
			failed++
		}
		if service.GetActiveState() == unknownServiceState {
			partial(batch, "SCM returned an unrecognized native service state")
		}
		if len(service.GetRequires()) > budget {
			clear(service.GetRequires()[budget:])
			service.Requires = service.GetRequires()[:budget]
			partial(batch, "SCM collection relationship limit reached")
		}
		budget -= len(service.GetRequires())
		for index, dependency := range service.GetRequires() {
			if len(dependency) > textBudget {
				clear(service.GetRequires()[index:])
				service.Requires = service.GetRequires()[:index]
				partial(batch, "SCM collection retained text limit reached")
				break
			}
			textBudget -= len(dependency)
		}
	}
	return failed
}

func querySCMService(ctx context.Context, manager windows.Handle, service *v1.Service) error {
	name, err := windows.UTF16PtrFromString(service.GetName())
	if err != nil {
		return nativeError(err, "encode SCM service name")
	}
	handle, openErr := windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS|windows.SERVICE_QUERY_CONFIG)
	configAvailable := openErr == nil
	if errors.Is(openErr, windows.ERROR_ACCESS_DENIED) {
		handle, openErr = windows.OpenService(manager, name, windows.SERVICE_QUERY_STATUS)
	}
	if openErr != nil {
		return scmError(openErr, "open local service")
	}
	native := &mgr.Service{Name: service.GetName(), Handle: handle}
	defer native.Close()
	status, statusErr := native.Query()
	if statusErr == nil {
		applyWindowsStatus(service, uint32(status.State), status.ProcessId)
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return nativeError(contextErr, "query local service")
	}
	if !configAvailable {
		return extension.Status(v1.Code_PERMISSION_DENIED, "SCM service configuration is not readable")
	}
	// Query only the fixed-size public config, retaining dependencies alone.
	// mgr.Config grows buffers without a bound and reads unrelated properties.
	buffer := make(scmBuffer, maxSCMConfigBytes)
	var needed uint32
	configErr := windows.QueryServiceConfig(
		handle,
		(*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buffer[0])),
		maxSCMConfigBytes,
		&needed,
	)
	if configErr != nil {
		return scmError(configErr, "query SCM dependencies")
	}
	config := (*windows.QUERY_SERVICE_CONFIG)(unsafe.Pointer(&buffer[0]))
	dependencies, limited, dependencyErr := buffer.dependencies(config.Dependencies)
	if dependencyErr != nil {
		return dependencyErr
	}
	service.Requires = dependencies
	if limited {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "SCM service relationship limit reached")
	}
	if statusErr != nil {
		return scmError(statusErr, "query SCM status")
	}
	return nil
}

func scmError(err error, operation string) error {
	switch {
	case errors.Is(err, windows.ERROR_ACCESS_DENIED):
		return extension.Status(v1.Code_PERMISSION_DENIED, "%s: native access denied", operation)
	case errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST), errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE):
		return extension.Status(v1.Code_RESOURCE_GONE, "%s: service disappeared", operation)
	case errors.Is(err, windows.ERROR_DATABASE_DOES_NOT_EXIST):
		return extension.Status(v1.Code_UNSUPPORTED, "%s: local SCM database is unavailable", operation)
	case errors.Is(err, windows.ERROR_INSUFFICIENT_BUFFER), errors.Is(err, windows.ERROR_MORE_DATA):
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "%s: native service buffer limit reached", operation)
	default:
		return nativeError(err, operation)
	}
}
