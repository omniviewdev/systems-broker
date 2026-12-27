//go:build linux

package linuxprocess

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/internal/serviceprocesses"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	cgroupTypeLimit          = 32
	cgroupDirectoryBatch     = 32
	cgroupCPUStatLimit       = 4096
	cgroupMemoryCurrentLimit = 32
	// cpu.stat reports usage_usec in microseconds.
	nanosecondsPerMicrosecond = 1000
)

const (
	serviceCgroupDirectories = 128
	serviceCgroupDepth       = 16
	serviceCgroupEntries     = 4096
	serviceCgroupPIDLines    = 4 * serviceprocesses.MaxMembers
	serviceProcBytes         = 4 << 20
	serviceCgroupPathBytes   = 4096
)

// ReadServiceCgroup observes only a manager-qualified cgroup v2 subtree and the
// explicitly named procfs PIDs it contains. The caller revalidates the manager.
func ReadServiceCgroup(
	ctx context.Context,
	out *v1.ServiceProcessesSnapshot,
	path string,
	id uint64,
	invocation string,
	busPeer uint32,
) error {
	p := selectedProbe()
	root, proc, err := p.openRoots()
	if err != nil {
		return nativeError(ctx, err, "open service process namespace")
	}
	defer root.Close()
	defer proc.Close()
	s, identity, err := serviceProcessScan(ctx, p, root, proc, busPeer)
	if err != nil {
		return err
	}
	if path == "" {
		out.SampledMonotonicNs, err = serviceprocesses.SampleClock()
		return err
	}
	mount, group, err := s.openNativeServiceGroup(root, proc, path, id)
	if err != nil {
		return err
	}
	defer group.Close()

	walker := cgroupPIDWalk{ctx: ctx, candidates: make(map[uint32]serviceCgroupLocation)}
	if err = walker.walk(group, path, 0); err != nil {
		return nativeError(ctx, err, "enumerate selected service cgroup")
	}
	if walker.limited {
		serviceMembershipGap(out, "Selected cgroup membership exceeded its read bound")
	}
	if walker.incomplete {
		serviceMembershipGap(out, "Some descendant cgroups or their membership were unavailable or changed")
	}
	out.Processes = s.serviceMembers(proc, identity, serviceCgroupRoot{group, path}, walker.candidates, out)
	if err = ctx.Err(); err != nil {
		return err
	}
	out.SampledMonotonicNs, err = serviceprocesses.SampleClock()
	if err != nil {
		return err
	}
	out.Cgroup = &v1.ServiceProcessCgroup{Generation: resourceid.Hash("cgroup", identity.host, identity.boot,
		out.GetManagerGeneration(), invocation, strconv.FormatUint(id, 10))}
	s.serviceGroupTotals(group, out)

	// The held fd cannot switch to another group. Reopen by native path to catch
	// removal, recreation, and mount changes before accepting the result.
	current, err := openServiceGroup(root, mount, id)
	if err != nil {
		return nativeError(ctx, err, "revalidate selected service cgroup")
	}
	_ = current.Close()
	return nil
}

// ReadServiceMainRow proves a single PID belongs to the selected native service
// cgroup and observes its process lifetime. It does not traverse the cgroup.
func ReadServiceMainRow(ctx context.Context, path string, id uint64, pid, busPeer uint32) string {
	p := selectedProbe()
	root, proc, err := p.openRoots()
	if err != nil {
		return ""
	}
	defer root.Close()
	defer proc.Close()
	s, identity, err := serviceProcessScan(ctx, p, root, proc, busPeer)
	if err != nil {
		return ""
	}
	mount, group, err := s.openNativeServiceGroup(root, proc, path, id)
	if err != nil {
		return ""
	}
	defer group.Close()

	target, err := proc.OpenRoot(strconv.FormatUint(uint64(pid), 10))
	if err != nil {
		return ""
	}
	defer target.Close()
	selected := serviceCgroupRoot{group, path}
	location := serviceCgroupLocation{path: path, allowDescendants: true}
	first, err := s.serviceProcessStat(target, selected, location, pid, nil)
	if err != nil {
		return ""
	}
	last, err := s.serviceProcessStat(target, selected, location, pid, &first.start)
	if err != nil {
		return ""
	}
	current, err := openServiceGroup(root, mount, id)
	if err != nil {
		return ""
	}
	_ = current.Close()
	return resourceid.Process(&v1.ProcessRef{
		HostId: identity.host, BootId: identity.boot, Namespace: identity.namespace, Pid: pid, StartToken: last.start,
	})
}

func serviceProcessScan(ctx context.Context, p *probe, root, proc *os.Root, busPeer uint32) (*scan, facts, error) {
	mount, err := proc.Open(".")
	if err != nil {
		return nil, facts{}, nativeError(ctx, err, "open service procfs source")
	}
	err = selectedProcFilesystem(int(mount.Fd()))
	_ = mount.Close()
	if err != nil {
		return nil, facts{}, nativeError(ctx, err, "verify service procfs source")
	}
	s := &scan{p: p, ctx: ctx, remaining: serviceProcBytes}
	identity, err := s.facts(root, proc)
	if err == nil {
		err = s.verifyNamespacePID(proc, strconv.FormatUint(uint64(busPeer), 10)+"/status", busPeer)
	}
	if err != nil {
		return nil, facts{}, nativeError(ctx, err, "verify service process and system bus PID namespace")
	}
	return s, identity, nil
}

func (s *scan) openNativeServiceGroup(root, proc *os.Root, path string, id uint64) (cgroupMount, *os.File, error) {
	if path == "/" || len(path) >= serviceCgroupPathBytes || !validCgroupPath(path) {
		return cgroupMount{}, nil, extension.Status(
			v1.Code_STALE_IDENTITY,
			"systemd reported an invalid selected cgroup path",
		)
	}
	mountinfo, err := s.read(proc, "self/mountinfo", maxGlobalBytes)
	if err != nil {
		return cgroupMount{}, nil, nativeError(s.ctx, err, "read service cgroup mount identity")
	}
	mount, err := findCgroupMount(mountinfo, cgroupMembership{path, "v2"}, "")
	if errors.Is(err, os.ErrNotExist) {
		return cgroupMount{}, nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"selected systemd cgroup has no visible cgroup v2 mount",
		)
	}
	if err != nil {
		return cgroupMount{}, nil, nativeError(s.ctx, err, "read selected cgroup mount identity")
	}
	group, err := openServiceGroup(root, mount, id)
	if err != nil {
		return cgroupMount{}, nil, nativeError(s.ctx, err, "open verified selected service cgroup")
	}
	return mount, group, nil
}

func openServiceGroup(root *os.Root, mount cgroupMount, id uint64) (*os.File, error) {
	base, err := root.OpenFile(mount.point, os.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	var filesystem unix.Statfs_t
	if err = unix.Fstatfs(int(base.Fd()), &filesystem); err != nil {
		return nil, err
	}
	// Do not accept a same-device bind overlay when the kernel cannot prove
	// the mount ID. openat2 then forbids crossings below this verified mount.
	var mountID unix.Statx_t
	if err = unix.Statx(int(base.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &mountID); err != nil {
		return nil, err
	}
	if mountID.Mask&unix.STATX_MNT_ID == 0 {
		return nil, unix.EOPNOTSUPP
	}
	if mountID.Mnt_id != mount.id || unix.Mkdev(mountID.Dev_major, mountID.Dev_minor) != mount.device ||
		filesystem.Type != mount.magic {
		return nil, errChanged
	}
	group, err := openCgroupAt(base, mount.relative, unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	var info unix.Stat_t
	if err = unix.Fstat(int(group.Fd()), &info); err == nil && (info.Ino != id || info.Nlink == 0) {
		err = errChanged
	}
	if err != nil {
		_ = group.Close()
		return nil, err
	}
	return group, nil
}

func openCgroupAt(parent *os.File, name string, flags uint64) (*os.File, error) {
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC | flags,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

type serviceCgroupRoot struct {
	file *os.File
	path string
}

type serviceCgroupLocation struct {
	path             string
	allowDescendants bool
}

type cgroupPIDWalk struct {
	ctx                            context.Context
	candidates                     map[uint32]serviceCgroupLocation
	entries, directories, pidLines int
	limited, incomplete            bool
	scratch                        [4096]byte
}

func (w *cgroupPIDWalk) walk(group *os.File, path string, depth int) error {
	w.directories++
	kind, typeErr := readCgroupControlFile(w.ctx, group, "cgroup.type", cgroupTypeLimit, w.scratch[:])
	threaded := typeErr == nil && bytes.Equal(bytes.TrimSpace(kind), []byte("domain threaded"))
	if typeErr != nil {
		w.incomplete = true
	}
	if err := w.readPIDs(group, serviceCgroupLocation{path: path, allowDescendants: threaded}); err != nil {
		return err
	}
	// A threaded domain's cgroup.procs already lists all processes in that
	// subtree. The threaded children do not expose cgroup.procs for reads.
	if threaded {
		return nil
	}
	for !w.limited {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		entries, err := group.ReadDir(min(cgroupDirectoryBatch, serviceCgroupEntries-w.entries+1))
		for _, entry := range entries {
			if w.visitEntry(group, path, depth, entry) {
				break
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// visitEntry accounts for one directory entry and walks it when it is a child
// cgroup. It reports whether the scan of this directory must stop.
func (w *cgroupPIDWalk) visitEntry(group *os.File, path string, depth int, entry os.DirEntry) bool {
	w.entries++
	if w.entries > serviceCgroupEntries {
		w.limited = true
		return true
	}
	if !entry.IsDir() {
		return false
	}
	if depth == serviceCgroupDepth || w.directories == serviceCgroupDirectories ||
		len(path)+1+len(entry.Name()) >= serviceCgroupPathBytes {
		w.limited = true
		return true
	}
	child, openErr := openCgroupAt(group, entry.Name(), unix.O_DIRECTORY)
	if openErr != nil {
		w.incomplete = true
		return false
	}
	walkErr := w.walk(child, path+"/"+entry.Name(), depth+1)
	_ = child.Close()
	if walkErr != nil {
		w.incomplete = true
	}
	return w.limited || w.ctx.Err() != nil
}

func (w *cgroupPIDWalk) readPIDs(group *os.File, location serviceCgroupLocation) error {
	file, err := openCgroupAt(group, "cgroup.procs", 0)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(w.scratch[:], len(w.scratch))
	for lines.Scan() {
		if errErr := w.ctx.Err(); errErr != nil {
			return errErr
		}
		w.pidLines++
		if w.pidLines > serviceCgroupPIDLines {
			w.limited = true
			break
		}
		pid, parseErr := decimal32(lines.Bytes())
		if parseErr != nil || pid == 0 || pid > math.MaxInt32 {
			// A zero can denote a member outside the reader's PID namespace.
			w.incomplete = true
			continue
		}
		if previous, seen := w.candidates[pid]; seen {
			if location != previous {
				w.incomplete = true
			}
			continue
		}
		if len(w.candidates) == serviceprocesses.MaxMembers {
			w.limited = true
			break
		}
		w.candidates[pid] = location
	}
	return lines.Err()
}

func (s *scan) serviceMembers(proc *os.Root, identity facts, root serviceCgroupRoot,
	candidates map[uint32]serviceCgroupLocation, out *v1.ServiceProcessesSnapshot,
) []*v1.ServiceProcessMember {
	if len(candidates) == 0 {
		return nil
	}
	members := make([]*v1.ServiceProcessMember, 0, len(candidates))
	incomplete, metricsMissing := false, false
	for pid, location := range candidates {
		if s.ctx.Err() != nil {
			return nil
		}
		member, err := s.serviceMember(proc, identity, root, pid, location, candidates)
		if err != nil {
			incomplete = true
			continue
		}
		metricsMissing = metricsMissing || member.CpuTimeNs == nil || member.ResidentBytes == nil
		members = append(members, member)
	}
	if incomplete {
		serviceMembershipGap(out, "Some cgroup members changed or could not be verified in procfs")
	}
	if metricsMissing {
		serviceMembershipGap(out, "Some verified process counters were unavailable")
	}
	slices.SortFunc(members, func(a, b *v1.ServiceProcessMember) int {
		return cmp.Compare(a.GetRef().GetPid(), b.GetRef().GetPid())
	})
	for _, member := range members {
		if parent := member.GetParent(); parent != nil {
			i, found := slices.BinarySearchFunc(
				members,
				parent.GetPid(),
				func(row *v1.ServiceProcessMember, pid uint32) int {
					return cmp.Compare(row.GetRef().GetPid(), pid)
				},
			)
			if found && proto.Equal(members[i].GetRef(), parent) {
				member.Parent, member.ParentRowId = members[i].GetRef(), members[i].GetRowId()
			} else {
				member.Parent = nil
			}
		}
	}
	return members
}

func (s *scan) serviceMember(
	proc *os.Root,
	identity facts,
	root serviceCgroupRoot,
	pid uint32,
	location serviceCgroupLocation,
	candidates map[uint32]serviceCgroupLocation,
) (*v1.ServiceProcessMember, error) {
	// A procfs directory fd pins the kernel PID object, not its numeric name.
	target, err := proc.OpenRoot(strconv.FormatUint(uint64(pid), 10))
	if err != nil {
		return nil, err
	}
	defer target.Close()
	first, err := s.serviceProcessStat(target, root, location, pid, nil)
	if err != nil {
		return nil, err
	}
	var parent *v1.ProcessRef
	if _, candidate := candidates[first.parent]; candidate && first.parent != pid {
		parent, _ = s.parent(proc, identity, &first)
	}
	last, err := s.serviceProcessStat(target, root, location, pid, &first.start)
	if err != nil {
		return nil, err
	}
	ref := &v1.ProcessRef{
		HostId:     identity.host,
		BootId:     identity.boot,
		Namespace:  identity.namespace,
		Pid:        pid,
		StartToken: last.start,
	}
	member := &v1.ServiceProcessMember{Ref: ref, RowId: resourceid.Process(ref), Name: last.name}
	if last.parent == first.parent {
		member.Parent = parent
	}
	if last.user <= math.MaxUint64-last.system {
		if cpu, conversionErr := ticksToNS(last.user+last.system, s.p.hz); conversionErr == nil {
			member.CpuTimeNs = &cpu
		}
	}
	if s.p.page != 0 && last.rssPages <= math.MaxUint64/s.p.page {
		member.ResidentBytes = new(last.rssPages * s.p.page)
	}
	return member, nil
}

func (s *scan) serviceProcessStat(target *os.Root, root serviceCgroupRoot, location serviceCgroupLocation,
	pid uint32, start *uint64,
) (processStat, error) {
	current, err := s.stat(target)
	if err != nil {
		return processStat{}, err
	}
	if current.pid != pid || start != nil && current.start != *start || processExited(current.state) {
		return processStat{}, errChanged
	}
	return current, s.confirmServiceGroup(target, root, location)
}

func (s *scan) confirmServiceGroup(target *os.Root, root serviceCgroupRoot, location serviceCgroupLocation) error {
	data, err := s.read(target, "cgroup", maxFileBytes)
	if err != nil {
		return err
	}
	matched := false
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if path, ok := bytes.CutPrefix(line, []byte("0::")); ok {
			member := string(path)
			if matched ||
				member != location.path &&
					(!location.allowDescendants || !root.containsDescendant(location.path, member)) {
				return errChanged
			}
			matched = true
		}
	}
	if !matched {
		return errChanged
	}
	return nil
}

func (root serviceCgroupRoot) containsDescendant(base, member string) bool {
	if len(member) >= serviceCgroupPathBytes || !strings.HasPrefix(member, base+"/") || !validCgroupPath(member) {
		return false
	}
	relative, ok := strings.CutPrefix(member, root.path+"/")
	if !ok {
		return false
	}
	// Resolve the reported subgroup below the pinned root without following
	// symlinks or crossing mounts.
	child, err := openCgroupAt(root.file, relative, unix.O_DIRECTORY)
	if err != nil {
		return false
	}
	_ = child.Close()
	return true
}

func (s *scan) serviceGroupTotals(group *os.File, out *v1.ServiceProcessesSnapshot) {
	if raw, err := readCgroupControlFile(s.ctx, group, "cpu.stat", cgroupCPUStatLimit, s.buffer); err == nil {
		out.Cgroup.CpuTimeNs = serviceCgroupCPU(raw)
	}
	if raw, err := readCgroupControlFile(
		s.ctx,
		group,
		"memory.current",
		cgroupMemoryCurrentLimit,
		s.buffer,
	); err == nil {
		if current, parseErr := decimal(bytes.TrimSpace(raw)); parseErr == nil {
			out.Cgroup.MemoryCurrentBytes = &current
		}
	}
	if out.Cgroup.CpuTimeNs == nil || out.Cgroup.MemoryCurrentBytes == nil {
		serviceMembershipGap(out, "Some selected cgroup counters were unavailable")
	}
}

func readCgroupControlFile(ctx context.Context, group *os.File, name string, limit int, buffer []byte) ([]byte, error) {
	file, err := openCgroupAt(group, name, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readNativeFile(ctx, file, limit, buffer)
}

func serviceCgroupCPU(raw []byte) *uint64 {
	var usage *uint64
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if value, ok := bytes.CutPrefix(line, []byte("usage_usec ")); ok {
			us, err := decimal(value)
			if usage != nil || err != nil || us > math.MaxUint64/nanosecondsPerMicrosecond {
				return nil
			}
			usage = new(us * nanosecondsPerMicrosecond)
		}
	}
	return usage
}

func serviceMembershipGap(out *v1.ServiceProcessesSnapshot, note string) {
	out.Partial = true
	out.Limitations = append(out.GetLimitations(), note)
}
