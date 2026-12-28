//go:build darwin

package portable

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// Limit descriptor reads separately from rows: a process can have thousands of
// files but very few sockets. One extra descriptor detects a full scan budget.
const darwinInventoryFDLimit = 2048

// ProcessInventory samples one section of ref's verified lifetime. The caller
// validates ref, including the PID range, and supplies a positive row limit.
func ProcessInventory(
	ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection, limit int,
) (*v1.ProcessInventory, error) {
	api, err := loadDarwin()
	if err != nil {
		return nil, extension.Status(v1.Code_UNSUPPORTED, "native Darwin process inventory unavailable")
	}
	identity, err := api.identity(ctx)
	if err != nil {
		return nil, darwinFailure("process inventory host identity", err)
	}
	return api.readProcessInventory(ctx, identity, ref, section, limit)
}

func (api *darwinAPI) readProcessInventory(
	ctx context.Context, identity nativeIdentity, ref *v1.ProcessRef, section v1.ProcessInventorySection, limit int,
) (*v1.ProcessInventory, error) {
	if err := api.verifyProcessDetailTarget(ctx, identity, ref); err != nil {
		return nil, err
	}
	pid := darwinPID(ref.GetPid())
	result := &v1.ProcessInventory{Ref: processRef(identity, ref.GetPid(), ref.GetStartToken()), Section: section}
	var readErr error
	switch section {
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES,
		v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_CONNECTIONS:
		readErr = api.readProcessFDInventory(ctx, pid, limit, result)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS:
		result.Threads, result.Truncated, result.Skipped, readErr = api.processThreads(ctx, pid, limit)
	case v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_UNSPECIFIED:
		fallthrough
	default:
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "unknown process inventory section")
	}
	if err := api.verifyProcessDetailLifetime(ctx, pid, ref.GetStartToken()); err != nil {
		return nil, err
	}
	if readErr != nil {
		return nil, readErr
	}
	return result, nil
}

func (api *darwinAPI) readProcessFDInventory(
	ctx context.Context, pid int32, limit int, result *v1.ProcessInventory,
) error {
	fds, truncated, err := api.inventoryFDs(ctx, pid)
	if err != nil {
		if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) {
			return extension.Status(v1.Code_UNSUPPORTED, "native process descriptor list unavailable")
		}
		return darwinFailure("process descriptor list", err)
	}
	result.Truncated = truncated
	if result.GetSection() == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_FILES {
		return api.inventoryFiles(ctx, pid, fds, limit, result)
	}
	return api.inventoryConnections(ctx, pid, fds, limit, result)
}

func (api *darwinAPI) inventoryFDs(ctx context.Context, pid int32) ([]darwinFDInfo, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	size, err := api.callBytes(func() int32 { return api.pidinfo(pid, darwinPIDListFDs, 0, nil, 0) })
	if err != nil || size == 0 {
		return nil, false, err
	}
	if size%int32(darwinFDSize) != 0 {
		return nil, false, unix.EIO
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, false, ctxErr
	}
	fds := make([]darwinFDInfo, min(int(size)/darwinFDSize, darwinInventoryFDLimit+1))
	bytes := darwinBufferBytes(len(fds) * darwinFDSize)
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDListFDs, 0, unsafe.Pointer(&fds[0]), bytes)
	})
	if err != nil {
		return nil, false, err
	}
	if read > bytes || read%int32(darwinFDSize) != 0 {
		return nil, false, unix.EIO
	}
	fds = fds[:int(read)/darwinFDSize]
	// A negative entry is not a descriptor. The section readers skip and count
	// it, so one bad entry marks the list partial and does not fail it.
	slices.SortFunc(fds, func(a, b darwinFDInfo) int { return cmp.Compare(a.fd, b.fd) })
	// A full buffer can also mean the table grew after the size hint.
	return fds[:min(len(fds), darwinInventoryFDLimit)], read == bytes, nil
}
