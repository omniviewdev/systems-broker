//go:build windows

package portable

import (
	"context"
	"errors"
	"math"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	windowsProcessHeaderBytes    = int(unsafe.Sizeof(windows.SYSTEM_PROCESS_INFORMATION{}))
	windowsProcessPathUnits      = 32768
	windowsCommandLineBufferSize = 512
	windowsCommandLineReads      = 3
	windowsTokenUnavailable      = "native token identity unavailable for protected or inaccessible processes; SID fields are unknown"
	windowsExecutableUnavailable = "native executable paths unavailable for one or more processes"
	windowsArgumentsUnavailable  = "native arguments unavailable for one or more processes"
)

func mapWindowsProcess(
	identity nativeIdentity,
	info *windows.SYSTEM_PROCESS_INFORMATION,
	name string,
) (*v1.Process, error) {
	if info.UniqueProcessID == 0 || info.UniqueProcessID > math.MaxUint32 ||
		info.InheritedFromUniqueProcessID > math.MaxUint32 || info.CreateTime <= 0 {
		return nil, errors.New("native process has no usable creation identity")
	}
	started, ok := windowsStartUnixNano(uint64(info.CreateTime))
	if !ok {
		return nil, errors.New("native process creation time exceeds timestamp bound")
	}
	user, userOK := windows100ns(info.UserTime)
	system, systemOK := windows100ns(info.KernelTime)
	if info.ReadTransferCount < 0 || info.WriteTransferCount < 0 {
		return nil, errors.New("native process I/O counter is negative")
	}
	// Keep optional metric values in one owned allocation per process.
	values := struct {
		user, system, resident, virtual, read, write uint64
		threads                                      uint32
	}{
		user: user, system: system,
		resident: uint64(info.WorkingSetSize), virtual: uint64(info.VirtualSize),
		read: uint64(info.ReadTransferCount), write: uint64(info.WriteTransferCount),
		threads: info.NumberOfThreads,
	}
	entry := &v1.Process{
		Ref:       processRef(identity, uint32(info.UniqueProcessID), uint64(info.CreateTime)),
		ParentPid: uint32(info.InheritedFromUniqueProcessID), Name: name,
		RssBytes: &values.resident, VirtualBytes: &values.virtual,
		Threads: &values.threads, ReadBytes: &values.read, WriteBytes: &values.write, StartUnixNano: started,
	}
	if userOK {
		entry.CpuUserNs = &values.user
	}
	if systemOK {
		entry.CpuSystemNs = &values.system
	}
	return entry, nil
}

func windowsProcesses(
	ctx context.Context,
	identity nativeIdentity,
	request *v1.Request,
	notes *limitations,
	sampling *processSampling,
) ([]*v1.Record, error) {
	buffer, err := windowsQuerySystem(ctx, windows.SystemProcessInformation)
	if err != nil {
		return nil, err
	}
	// SystemProcessInformation returns one native accounting snapshot. Use one
	// monotonic instant for every row, before optional per-process enrichment.
	sampledAt := sampling.now()
	var records []*v1.Record
	enrichmentBytes, count := 0, 0
	complete := true
	for offset := 0; offset < len(buffer); {
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, contextErr
		}
		info, next, recordErr := windowsProcessRecord(buffer, offset)
		if recordErr != nil {
			return nil, recordErr
		}
		offset = next
		count++
		if count > maxProcesses {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native process count exceeds %d", maxProcesses)
		}
		// PID 0 is the idle/kernel entry, outside the addressable user-process domain.
		if info.UniqueProcessID == 0 {
			continue
		}
		name, nameErr := windowsNativeString(buffer, info.ImageName)
		if nameErr != nil {
			return nil, extension.Status(v1.Code_INTERNAL, "%v", nameErr)
		}
		entry, mapErr := mapWindowsProcess(identity, info, name)
		if mapErr != nil {
			complete = false
			notes.add("one or more native processes lacked a usable creation identity or counter; records were omitted")
			continue
		}
		if entry.CpuUserNs == nil || entry.CpuSystemNs == nil {
			notes.add("native process CPU counter conversion exceeded its bound; affected CPU fields are unknown")
		}
		sampling.capture(entry, sampledAt)
		windowsEnrichProcess(ctx, entry, request, notes)
		enrichmentBytes += processEnrichmentBytes(entry)
		if enrichmentBytes > maxNativeBytes {
			return nil, extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"native process enrichment exceeds aggregate byte limit",
			)
		}
		records = append(records, processRecord(entry))
	}
	if len(records) == 0 {
		complete = false
		notes.add("native process enumeration returned no addressable user-process records")
	}
	notes.enumerationComplete = &complete
	notes.add("Windows SystemProcessInformation does not expose a single process state; state is unknown")
	attachParents(records)
	return records, nil
}

func windowsProcessRecord(
	buffer []byte,
	offset int,
) (*windows.SYSTEM_PROCESS_INFORMATION, int, error) {
	if offset < 0 || offset > len(buffer) || len(buffer)-offset < windowsProcessHeaderBytes {
		return nil, 0, extension.Status(v1.Code_INTERNAL, "truncated native process record")
	}
	info := (*windows.SYSTEM_PROCESS_INFORMATION)(unsafe.Pointer(&buffer[offset]))
	if info.NextEntryOffset == 0 {
		return info, len(buffer), nil
	}
	if int64(info.NextEntryOffset) < int64(windowsProcessHeaderBytes) ||
		int64(info.NextEntryOffset) > int64(len(buffer)-offset-windowsProcessHeaderBytes) {
		return nil, 0, extension.Status(v1.Code_INTERNAL, "invalid native process record offset")
	}
	return info, offset + int(info.NextEntryOffset), nil
}

func windowsEnrichProcess(ctx context.Context, entry *v1.Process, request *v1.Request, notes *limitations) {
	if ctx.Err() != nil {
		return
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, entry.GetRef().GetPid())
	if err != nil {
		notes.add(windowsTokenUnavailable)
		if wants(request, "executable") {
			notes.add(windowsExecutableUnavailable)
		}
		if wants(request, "arguments") {
			notes.add(windowsArgumentsUnavailable)
		}
		return
	}
	defer func() {
		if closeErr := windows.CloseHandle(handle); closeErr != nil {
			notes.add("native process handle close failed")
		}
	}()
	var created, exited, kernel, user windows.Filetime
	timeErr := windows.GetProcessTimes(handle, &created, &exited, &kernel, &user)
	if timeErr != nil || windowsFiletime(created) != entry.GetRef().GetStartToken() {
		notes.add("native process exited or PID was reused before enrichment; enrichment was omitted")
		return
	}
	windowsProcessSIDs(handle, entry, notes)
	windowsEnrichFields(ctx, handle, entry, request, notes)
}

func windowsEnrichFields(
	ctx context.Context,
	handle windows.Handle,
	entry *v1.Process,
	request *v1.Request,
	notes *limitations,
) {
	if ctx.Err() != nil {
		return
	}
	if wants(request, "executable") {
		path, pathErr := windowsExecutable(handle)
		if pathErr != nil {
			notes.add(windowsExecutableUnavailable)
		} else {
			entry.Executable = &path
		}
	}
	if ctx.Err() != nil {
		return
	}
	if wants(request, "arguments") {
		args, argumentErr := windowsArguments(ctx, handle)
		if argumentErr != nil {
			notes.add(windowsArgumentsUnavailable)
		} else {
			entry.Arguments = args
		}
	}
}

func windowsProcessSIDs(handle windows.Handle, entry *v1.Process, notes *limitations) {
	var token windows.Token
	if err := windows.OpenProcessToken(handle, windows.TOKEN_QUERY, &token); err != nil {
		notes.add(windowsTokenUnavailable)
		return
	}
	defer func() {
		if closeErr := token.Close(); closeErr != nil {
			notes.add("native process token close failed")
		}
	}()
	account, userErr := token.GetTokenUser()
	if userErr == nil && account.User.Sid != nil {
		entry.UserId = account.User.Sid.String()
	}
	group, groupErr := token.GetTokenPrimaryGroup()
	if groupErr == nil && group.PrimaryGroup != nil {
		entry.GroupId = group.PrimaryGroup.String()
	}
	if entry.GetUserId() == "" || entry.GetGroupId() == "" {
		notes.add("one or more native access tokens did not expose user or primary-group SID")
	}
}

func windowsExecutable(handle windows.Handle) (string, error) {
	var path [windowsProcessPathUnits]uint16
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(handle, 0, &path[0], &size); err != nil {
		return "", err
	}
	if size == 0 || size > uint32(len(path)) {
		return "", errors.New("invalid native executable path length")
	}
	return windows.UTF16ToString(path[:size]), nil
}

func windowsArguments(ctx context.Context, handle windows.Handle) ([]string, error) {
	size := uint32(windowsCommandLineBufferSize)
	for range windowsCommandLineReads {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if size == 0 || size > maxArgumentBytes {
			return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native command line exceeds byte bound")
		}
		buffer := make([]byte, size)
		var returned uint32
		queryErr := windows.NtQueryInformationProcess(
			handle, windows.ProcessCommandLineInformation, unsafe.Pointer(&buffer[0]), size, &returned,
		)
		if queryErr == nil {
			return windowsDecodeArguments(buffer, returned)
		}
		clear(buffer)
		if !errors.Is(queryErr, windows.STATUS_INFO_LENGTH_MISMATCH) &&
			!errors.Is(queryErr, windows.STATUS_BUFFER_TOO_SMALL) {
			return nil, queryErr
		}
		if returned > size {
			size = returned
		} else {
			size *= windowsBufferGrowth
		}
	}
	return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native command line changed during three bounded reads")
}

func windowsDecodeArguments(buffer []byte, returned uint32) ([]string, error) {
	defer clear(buffer)
	if uint64(returned) > uint64(len(buffer)) || returned < uint32(unsafe.Sizeof(windows.NTUnicodeString{})) {
		return nil, errors.New("invalid native command-line result")
	}
	buffer = buffer[:returned]
	line, err := windowsNativeString(buffer, *(*windows.NTUnicodeString)(unsafe.Pointer(&buffer[0])))
	if err != nil {
		return nil, err
	}
	args, err := windows.DecomposeCommandLine(line)
	if len(args) > maxArguments {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "native argument count exceeds bound")
	}
	return args, err
}
