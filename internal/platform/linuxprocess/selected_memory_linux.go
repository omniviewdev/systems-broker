//go:build linux

package linuxprocess

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func (s *scan) detailSmaps(target *os.Root, detail *v1.ProcessDetail) {
	data, err := s.read(target, "smaps_rollup", 16<<10)
	if err == nil {
		var pss, private uint64
		pss, private, err = parseSmapsRollup(data)
		if err == nil {
			detail.PssBytes, detail.PrivateResidentBytes = &pss, &private
		}
	}
	detail.SmapsStatus = new(selectedFieldStatus(err))
}

func parseSmapsRollup(data []byte) (pss, private uint64, err error) {
	var seen uint8
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		key, raw, ok := bytes.Cut(line, []byte{':'})
		if !ok {
			continue
		}
		var flag uint8
		switch string(key) {
		case "Pss":
			flag = 1
		case "Private_Clean":
			flag = 2
		case "Private_Dirty":
			flag = 4
		case "Private_Hugetlb":
			flag = 8
		default:
			continue
		}
		value, ok := bytes.CutSuffix(bytes.TrimSpace(raw), []byte(" kB"))
		if !ok || seen&flag != 0 {
			return 0, 0, errMalformed
		}
		kb, parseErr := strconv.ParseUint(string(bytes.TrimSpace(value)), 10, 64)
		if parseErr != nil || kb > math.MaxUint64/1024 {
			return 0, 0, errMalformed
		}
		seen |= flag
		n := kb * 1024
		if flag == 1 {
			pss = n
		} else {
			if n > math.MaxUint64-private {
				return 0, 0, errMalformed
			}
			private += n
		}
	}
	if seen&7 != 7 {
		return 0, 0, errMalformed
	}
	return pss, private, nil
}

type cgroupMembership struct {
	path, version string
}

func cgroupMemberships(data string) (memory, cpu, pids cgroupMembership, err error) {
	var unified cgroupMembership
	for line := range strings.SplitSeq(strings.TrimSuffix(data, "\n"), "\n") {
		id, rest, ok := strings.Cut(line, ":")
		controllers, name, found := strings.Cut(rest, ":")
		if !ok || !found || id == "" {
			return memory, cpu, pids, errMalformed
		}
		if id == "0" && controllers == "" {
			if unified.version != "" || !validCgroupPath(name) {
				return memory, cpu, pids, errMalformed
			}
			unified = cgroupMembership{name, "v2"}
			continue
		}
		for controller := range strings.SplitSeq(controllers, ",") {
			var target *cgroupMembership
			switch controller {
			case "memory":
				target = &memory
			case "cpu":
				target = &cpu
			case "pids":
				target = &pids
			default:
				continue
			}
			if target.version != "" || !validCgroupPath(name) {
				return memory, cpu, pids, errMalformed
			}
			*target = cgroupMembership{name, "v1"}
		}
	}
	if memory.version == "" {
		memory = unified
	}
	if cpu.version == "" {
		cpu = unified
	}
	if pids.version == "" {
		pids = unified
	}
	return memory, cpu, pids, nil
}

func validCgroupPath(value string) bool {
	return path.IsAbs(value) && path.Clean(value) == value && !strings.ContainsAny(value, "\x00\n")
}

type cgroupMount struct {
	point, relative string
	device, id      uint64
	magic           int64
}

// mountinfo is the broker's own view. Match both the hierarchy and the
// mount's root; never guess a mount or strip unmatched path components.
func findCgroupMount(mountinfo []byte, member cgroupMembership, controller string) (cgroupMount, error) {
	var result cgroupMount
	if member.version == "" {
		return result, fs.ErrNotExist
	}
	bestRoot := 0
	for line := range bytes.SplitSeq(mountinfo, []byte{'\n'}) {
		pre, post, ok := bytes.Cut(line, []byte(" - "))
		if !ok {
			continue
		}
		fsType, rest, _ := strings.Cut(string(post), " ")
		magic := int64(unix.CGROUP2_SUPER_MAGIC)
		if member.version == "v1" {
			_, options, ok := strings.Cut(rest, " ")
			if fsType != "cgroup" || !ok || !strings.Contains(","+options+",", ","+controller+",") {
				continue
			}
			magic = unix.CGROUP_SUPER_MAGIC
		} else if fsType != "cgroup2" {
			continue
		}
		fields := bytes.Fields(pre)
		if len(fields) < 6 {
			return cgroupMount{}, errMalformed
		}
		root := unescapeMountPath(string(fields[3]))
		if !validCgroupPath(root) {
			continue
		}
		relative := "."
		if root != member.path {
			var ok bool
			relative, ok = strings.CutPrefix(member.path, strings.TrimSuffix(root, "/")+"/")
			if !ok {
				continue
			}
		}
		if len(root) <= bestRoot {
			continue
		}
		point := unescapeMountPath(string(fields[4]))
		major, minor, _ := strings.Cut(string(fields[2]), ":")
		a, errA := strconv.ParseUint(major, 10, 32)
		b, errB := strconv.ParseUint(minor, 10, 32)
		id, errID := strconv.ParseUint(string(fields[0]), 10, 64)
		if !validCgroupPath(point) || errA != nil || errB != nil || errID != nil {
			return cgroupMount{}, errMalformed
		}
		bestRoot = len(root)
		result = cgroupMount{strings.TrimPrefix(point, "/"), relative, unix.Mkdev(uint32(a), uint32(b)), id, magic}
		if result.point == "" {
			result.point = "."
		}
	}
	if bestRoot == 0 {
		return cgroupMount{}, fs.ErrNotExist
	}
	return result, nil
}

var mountPathEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

func unescapeMountPath(value string) string { return mountPathEscapes.Replace(value) }

func verifyCgroupFile(file *os.File, mount cgroupMount) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	var fsStat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &fsStat); err != nil {
		return err
	}
	if uint64(stat.Dev) != mount.device || int64(fsStat.Type) != mount.magic {
		return errMalformed
	}
	// Reject same-device bind mounts of another group when mount IDs exist.
	var extended unix.Statx_t
	err := unix.Statx(int(file.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &extended)
	if err != nil && !errors.Is(err, unix.ENOSYS) {
		return err
	}
	if extended.Mask&unix.STATX_MNT_ID != 0 && extended.Mnt_id != mount.id {
		return errMalformed
	}
	return nil
}

func (s *scan) withCgroup(root *os.Root, mount cgroupMount, read func(*os.Root)) error {
	base, err := root.OpenRoot(mount.point)
	if err != nil {
		return err
	}
	defer base.Close()
	if s.p.live {
		file, err := base.Open(".")
		if err != nil {
			return err
		}
		err = verifyCgroupFile(file, mount)
		_ = file.Close()
		if err != nil {
			return err
		}
	}
	group, err := base.OpenRoot(mount.relative)
	if err != nil {
		return err
	}
	defer group.Close()
	read(group)
	return nil
}

func (s *scan) readCgroup(group *os.Root, mount cgroupMount, name string) (string, error) {
	const limit = 1024
	if !s.p.live {
		data, err := s.read(group, name, limit)
		return strings.TrimSpace(string(data)), err
	}
	if err := s.ctx.Err(); err != nil {
		return "", err
	}
	if s.remaining <= 0 {
		return "", errLimit
	}
	file, err := group.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if err := verifyCgroupFile(file, mount); err != nil {
		return "", err
	}
	data, err := readNativeFile(s.ctx, file, min(limit, s.remaining), s.buffer)
	if cap(data) > cap(s.buffer) {
		s.buffer = data[:cap(data)]
	}
	s.remaining -= len(data)
	return strings.TrimSpace(string(data)), err
}

func (s *scan) detailCgroup(root, proc, target *os.Root) *v1.ProcessCgroupDetail {
	const membershipLimit = 64 << 10
	data, err := s.read(target, "cgroup", membershipLimit)
	if err != nil {
		return unavailableCgroup(err)
	}
	membership := string(data) // The scan reuses the buffer for subsequent reads.
	memory, cpu, tasks, err := cgroupMemberships(membership)
	if err != nil {
		return unavailableCgroup(err)
	}
	data, err = s.read(proc, "self/mountinfo", 512<<10)
	if err != nil {
		return unavailableCgroup(err)
	}
	out := &v1.ProcessCgroupDetail{MemoryVersion: memory.version, CpuVersion: cpu.version, TasksVersion: tasks.version}
	type controller struct {
		name    string
		member  cgroupMembership
		read    func(*v1.ProcessCgroupDetail, *os.Root, cgroupMount)
		missing func(v1.Code)
	}
	controllers := [...]controller{
		{"memory", memory, s.cgroupMemory, func(code v1.Code) {
			out.MemoryCurrentStatus, out.MemoryMaxStatus, out.MemoryLimitEventsStatus = code, code, code
		}},
		{"cpu", cpu, s.cgroupCPU, func(code v1.Code) { out.CpuStatus, out.CpuPeriodsStatus = code, code }},
		{"pids", tasks, s.cgroupTasks, func(code v1.Code) { out.TasksCurrentStatus, out.TasksMaxStatus = code, code }},
	}
	var mounts [len(controllers)]cgroupMount
	var pending [len(controllers)]bool
	var mountErrors [len(controllers)]error
	unified := -1
	for i, ctl := range controllers {
		if ctl.member.version == "v2" && unified >= 0 {
			mounts[i], mountErrors[i] = mounts[unified], mountErrors[unified]
		} else {
			mounts[i], mountErrors[i] = findCgroupMount(data, ctl.member, ctl.name)
			if ctl.member.version == "v2" {
				unified = i
			}
		}
		if err := mountErrors[i]; err != nil {
			ctl.missing(selectedFieldStatus(err))
		} else {
			pending[i] = true
		}
	}
	for i, mount := range mounts {
		if !pending[i] {
			continue
		}
		err := s.withCgroup(root, mount, func(group *os.Root) {
			for j := i; j < len(controllers); j++ {
				if pending[j] && mounts[j] == mount {
					controllers[j].read(out, group, mount)
					pending[j] = false
				}
			}
		})
		if err != nil {
			for j := i; j < len(controllers); j++ {
				if pending[j] && mounts[j] == mount {
					controllers[j].missing(selectedFieldStatus(err))
					pending[j] = false
				}
			}
		}
	}
	latest, err := s.read(target, "cgroup", membershipLimit)
	if err != nil {
		return unavailableCgroup(err)
	}
	if membership != string(latest) {
		return unavailableCgroup(errMalformed)
	}
	return out
}

func unavailableCgroup(err error) *v1.ProcessCgroupDetail {
	code := selectedFieldStatus(err)
	return &v1.ProcessCgroupDetail{
		MemoryCurrentStatus: code, MemoryMaxStatus: code, CpuStatus: code,
		CpuPeriodsStatus: code, MemoryLimitEventsStatus: code, TasksCurrentStatus: code, TasksMaxStatus: code,
	}
}

func (s *scan) cgroupMemory(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) {
	current, maxName := "memory.current", "memory.max"
	if out.MemoryVersion == "v1" {
		current, maxName = "memory.usage_in_bytes", "memory.limit_in_bytes"
	}
	value, err := s.readCgroup(group, mount, current)
	if err == nil {
		var n uint64
		n, err = parseCgroupCounter(value)
		if err == nil {
			out.MemoryCurrentBytes = &n
		}
	}
	out.MemoryCurrentStatus = selectedFieldStatus(err)
	value, err = s.readCgroup(group, mount, maxName)
	if err == nil {
		var n uint64
		if out.MemoryVersion == "v2" && value == "max" {
			out.MemoryUnlimited = true
		} else {
			n, err = parseCgroupCounter(value)
			if err == nil {
				page := uint64(os.Getpagesize())
				// v1 exports the page-counter sentinel as a page-aligned byte count.
				unlimited := uint64(math.MaxInt64) / page * page
				if strconv.IntSize == 32 {
					unlimited = uint64(math.MaxInt32) * page
				}
				if out.MemoryVersion == "v1" && n == unlimited {
					out.MemoryUnlimited = true
				} else {
					out.MemoryMaxBytes = &n
				}
			}
		}
	}
	out.MemoryMaxStatus = selectedFieldStatus(err)
	name := "memory.events.local"
	if out.MemoryVersion == "v1" {
		name = "memory.failcnt"
	}
	raw, err := s.readCgroup(group, mount, name)
	if err == nil {
		if out.MemoryVersion == "v2" {
			raw, err = cgroupStatField(raw, "max")
		}
		if err == nil {
			var n uint64
			n, err = parseCgroupCounter(raw)
			if err == nil {
				out.MemoryGroupIdentity, err = s.cgroupIdentity(group, mount)
				if err == nil {
					out.MemoryLimitEvents = &n
				}
			}
		}
	}
	out.MemoryLimitEventsStatus = selectedFieldStatus(err)
}

func (s *scan) cgroupCPU(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) {
	var quota, period string
	var err error
	unlimited := "max"
	if out.CpuVersion == "v1" {
		unlimited = "-1"
		quota, err = s.readCgroup(group, mount, "cpu.cfs_quota_us")
		if err == nil {
			period, err = s.readCgroup(group, mount, "cpu.cfs_period_us")
		}
	} else {
		var raw string
		raw, err = s.readCgroup(group, mount, "cpu.max")
		if err == nil {
			fields := strings.Fields(raw)
			if len(fields) != 2 {
				err = errMalformed
			} else {
				quota, period = fields[0], fields[1]
			}
		}
	}
	if err == nil {
		var p uint64
		p, err = parseCgroupCounter(period)
		if err == nil && p == 0 {
			err = errMalformed
		}
		if err == nil {
			if quota == unlimited {
				out.CpuUnlimited = true
			} else {
				var q uint64
				q, err = parseCgroupCounter(quota)
				if err == nil && q == 0 {
					err = errMalformed
				}
				if err == nil {
					out.CpuQuotaUs = &q
				}
			}
			if err == nil {
				out.CpuPeriodUs = &p
			}
		}
	}
	out.CpuStatus = selectedFieldStatus(err)
	raw, err := s.readCgroup(group, mount, "cpu.stat")
	if err == nil {
		var periods, throttled uint64
		periods, err = cgroupStatCounter(raw, "nr_periods")
		if err == nil {
			throttled, err = cgroupStatCounter(raw, "nr_throttled")
		}
		if err == nil {
			out.CpuGroupIdentity, err = s.cgroupIdentity(group, mount)
			if err == nil {
				out.CpuPeriods, out.CpuThrottledPeriods = &periods, &throttled
			}
		}
	}
	out.CpuPeriodsStatus = selectedFieldStatus(err)
}

func (s *scan) cgroupTasks(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) {
	value, err := s.readCgroup(group, mount, "pids.current")
	if err == nil {
		var n uint64
		n, err = parseCgroupCounter(value)
		if err == nil {
			out.TasksCurrent = &n
		}
	}
	out.TasksCurrentStatus = selectedFieldStatus(err)
	value, err = s.readCgroup(group, mount, "pids.max")
	if err == nil {
		if value == "max" {
			out.TasksUnlimited = true
		} else {
			var n uint64
			n, err = parseCgroupCounter(value)
			if err == nil {
				out.TasksMax = &n
			}
		}
	}
	out.TasksMaxStatus = selectedFieldStatus(err)
}

func (s *scan) cgroupIdentity(group *os.Root, mount cgroupMount) (string, error) {
	file, err := group.Open(".")
	if err != nil {
		return "", err
	}
	defer file.Close()
	if s.p.live {
		if err := verifyCgroupFile(file, mount); err != nil {
			return "", err
		}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return "", err
	}
	// Kernfs inode identity includes a generation on 64-bit kernels.
	return fmt.Sprintf("%x:%x:%x", mount.id, uint64(stat.Dev), stat.Ino), nil
}

func cgroupStatField(raw, key string) (string, error) {
	var value string
	for line := range strings.SplitSeq(raw, "\n") {
		name, rest, _ := strings.Cut(line, " ")
		if name == key {
			if value != "" || rest == "" {
				return "", errMalformed
			}
			value = strings.TrimSpace(rest)
		}
	}
	if value == "" {
		return "", fs.ErrNotExist
	}
	return value, nil
}

func cgroupStatCounter(raw, key string) (uint64, error) {
	value, err := cgroupStatField(raw, key)
	if err != nil {
		return 0, err
	}
	return parseCgroupCounter(value)
}

func parseCgroupCounter(value string) (uint64, error) {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, errMalformed
	}
	return n, nil
}
