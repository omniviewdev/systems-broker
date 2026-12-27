//go:build linux

package linuxprocess

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strconv"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processinventory"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ReadInventory samples only the requested section for one verified lifetime.
func ReadInventory(
	ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection, limit int,
) (*v1.ProcessInventory, error) {
	return selectedProbe().inventory(ctx, ref, section, limit)
}

func (p *probe) inventory(
	ctx context.Context, ref *v1.ProcessRef, section v1.ProcessInventorySection, limit int,
) (*v1.ProcessInventory, error) {
	if !processinventory.ValidSection(section) || limit <= 0 || limit > processinventory.MaxRows {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "invalid process inventory section or limit")
	}
	result := &v1.ProcessInventory{Section: section}
	err := p.withSelected(ctx, ref, func(s *scan, _, _, target *os.Root, _ processStat) error {
		if section == v1.ProcessInventorySection_PROCESS_INVENTORY_SECTION_THREADS {
			return s.inventoryThreads(target, result, limit)
		}
		return s.inventoryFDs(target, result, limit)
	})
	if err != nil {
		return nil, err
	}
	result.Ref = copySelectedRef(ref)
	return result, nil
}

type procNumber struct {
	name string
	id   uint32
}

// Count native entries before parsing, so malformed or changing directories
// cannot bypass the scan limit. Read just one additional entry to detect a cap.
func procNumbers(ctx context.Context, dir *os.File, limit int) ([]procNumber, bool, error) {
	numbers := make([]procNumber, 0, min(limit, directoryBatchSize))
	for remaining := limit; ; {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		names, err := dir.Readdirnames(min(remaining+1, directoryBatchSize))
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		for _, name := range names[:min(remaining, len(names))] {
			n, parseErr := strconv.ParseUint(name, 10, 31)
			if parseErr != nil {
				return nil, false, errMalformed
			}
			numbers = append(numbers, procNumber{name: name, id: uint32(n)})
		}
		if len(names) > remaining || errors.Is(err, io.EOF) {
			slices.SortFunc(numbers, func(a, b procNumber) int { return cmp.Compare(a.id, b.id) })
			return numbers, len(names) > remaining, nil
		}
		remaining -= len(names)
	}
}

func (s *scan) inventoryThreads(target *os.Root, result *v1.ProcessInventory, limit int) error {
	task, err := target.OpenRoot("task")
	if err != nil {
		return nativeError(s.ctx, err, "open selected process threads")
	}
	defer task.Close()
	dir, err := task.Open(".")
	if err != nil {
		return nativeError(s.ctx, err, "list selected process threads")
	}
	ids, truncated, err := procNumbers(s.ctx, dir, limit)
	_ = dir.Close()
	if err != nil {
		return nativeError(s.ctx, err, "list selected process threads")
	}
	if s.p.hz == 0 {
		return extension.Status(v1.Code_UNSUPPORTED, "native thread CPU timebase unavailable")
	}
	result.Truncated = truncated
	result.Threads = make([]*v1.ProcessThread, 0, len(ids))
	for _, id := range ids {
		if errErr := s.ctx.Err(); errErr != nil {
			return errErr
		}
		row, inventoryThreadErr := s.inventoryThread(task, id)
		switch {
		case errors.Is(inventoryThreadErr, errLimit):
			result.Truncated = true
			return nil
		case inventoryThreadErr != nil:
			result.Skipped++
		default:
			result.Threads = append(result.Threads, row)
		}
	}
	return nil
}

func (s *scan) inventoryThread(task *os.Root, id procNumber) (*v1.ProcessThread, error) {
	thread, err := task.OpenRoot(id.name)
	if err != nil {
		return nil, err
	}
	defer thread.Close()
	first, err := s.stat(thread)
	if err != nil {
		return nil, err
	}
	last, err := s.stat(thread)
	if err != nil {
		return nil, err
	}
	if first.pid != id.id || last.pid != id.id || last.start != first.start || processExited(last.state) {
		return nil, errChanged
	}
	user, err := ticksToNS(last.user, s.p.hz)
	if err != nil {
		return nil, err
	}
	system, err := ticksToNS(last.system, s.p.hz)
	if err != nil {
		return nil, err
	}
	row := &v1.ProcessThread{
		ThreadId:        uint64(id.id),
		CpuUserNs:       &user,
		CpuSystemNs:     &system,
		CurrentPriority: &last.priority,
	}
	if last.name != "" {
		row.Name = &last.name
	}
	if state := threadState(last.state); state != "" {
		row.State = &state
	}
	return row, nil
}

func threadState(state string) string {
	switch state {
	case "R":
		return "running"
	case "S", "I":
		return "waiting"
	case "D":
		return "uninterruptible"
	case "T", "t":
		return "stopped"
	case "P":
		return "parked"
	case "W":
		return "waking"
	case "K":
		return "wakekill"
	default:
		return ""
	}
}

func procObjectInode(link []byte, kind string) (uint64, error) {
	if len(link) <= len(kind)+3 || string(link[:len(kind)]) != kind || link[len(kind)] != ':' ||
		link[len(kind)+1] != '[' || link[len(link)-1] != ']' {
		return 0, errMalformed
	}
	inode, err := decimal(link[len(kind)+2 : len(link)-1])
	if inode == 0 || err != nil {
		return 0, errMalformed
	}
	return inode, nil
}
