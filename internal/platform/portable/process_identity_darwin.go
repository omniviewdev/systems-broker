//go:build darwin

package portable

import (
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinCommLimit               = len(unix.ExternProc{}.P_comm) - 1 // XNU's MAXCOMLEN excludes its terminator.
	darwinPIDUniqueIdentifierInfo = 17                                // PROC_PIDUNIQIDENTIFIERINFO.
	maxDarwinExecutableIdentities = 4096
)

type darwinProcessImage struct {
	uniqueID uint64
	version  int32
}

// proc_uniqidentifierinfo from XNU's sys/proc_info_private.h. Keep the full 56-byte ABI.
// The process unique ID survives exec; XNU updates the PID version on exec.
type darwinUniqueIdentifierInfo struct {
	_        [16]byte // Main Mach-O UUID; identical copies can share it.
	uniqueID uint64
	_        uint64
	version  int32
	_        int32
	_        [2]uint64
}

// darwinExecutable is source-only. A path never populates a wire field implicitly.
type darwinExecutable struct {
	path, name string
	image      darwinProcessImage
}

type darwinCachedExecutable struct {
	darwinExecutable

	live bool
}

type darwinExecutableCache struct {
	mu      sync.Mutex
	entries map[int32]darwinCachedExecutable
	scratch darwinUniqueIdentifierInfo
}

func (api *darwinAPI) darwinProcessImage(pid int32) darwinProcessImage {
	api.executables.mu.Lock()
	defer api.executables.mu.Unlock()
	return api.readDarwinProcessImage(pid)
}

// readDarwinProcessImage requires the executable cache lock to protect its native buffer.
func (api *darwinAPI) readDarwinProcessImage(pid int32) darwinProcessImage {
	info := &api.executables.scratch
	const size = int32(unsafe.Sizeof(darwinUniqueIdentifierInfo{}))
	read, err := api.callBytes(func() int32 {
		return api.pidinfo(pid, darwinPIDUniqueIdentifierInfo, 0, unsafe.Pointer(info), size)
	})
	if err != nil || read != size || info.uniqueID == 0 {
		return darwinProcessImage{}
	}
	return darwinProcessImage{uniqueID: info.uniqueID, version: info.version}
}

func (api *darwinAPI) resolveDarwinExecutable(pid int32, image darwinProcessImage) darwinExecutable {
	if image == (darwinProcessImage{}) {
		return darwinExecutable{}
	}
	cache := &api.executables
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cached, exists := cache.entries[pid]
	if exists && cached.image == image {
		return cached.darwinExecutable
	}
	// Keep active entries stable at capacity instead of churning every poll.
	if !exists && len(cache.entries) >= maxDarwinExecutableIdentities {
		return darwinExecutable{}
	}
	path, _ := api.processExecutable(pid)
	if api.readDarwinProcessImage(pid) != image {
		return darwinExecutable{}
	}
	if cache.entries == nil {
		cache.entries = make(map[int32]darwinCachedExecutable)
	}
	// Cache denial too, but never transfer it to another image or PID lifetime.
	executable := darwinExecutableFromPath(path, image)
	cache.entries[pid] = darwinCachedExecutable{darwinExecutable: executable}
	return executable
}

func darwinExecutableFromPath(path string, image darwinProcessImage) darwinExecutable {
	executable := darwinExecutable{image: image}
	if strings.HasPrefix(path, "/") && !strings.HasSuffix(path, "/") {
		executable.path = path
		// The published name must not retain the path's backing string.
		executable.name = strings.Clone(path[strings.LastIndexByte(path, '/')+1:])
	}
	return executable
}

func (cache *darwinExecutableCache) trim(table []unix.KinfoProc) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if len(cache.entries) < maxDarwinExecutableIdentities {
		return
	}
	for i := range table {
		pid := table[i].Proc.P_pid
		if entry, ok := cache.entries[pid]; ok {
			entry.live = true
			cache.entries[pid] = entry
		}
	}
	for pid, entry := range cache.entries {
		if !entry.live {
			delete(cache.entries, pid)
		} else {
			entry.live = false
			cache.entries[pid] = entry
		}
	}
}
