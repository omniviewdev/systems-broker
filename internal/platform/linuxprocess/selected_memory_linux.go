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

// cgroupMaxValue is the cgroup v2 spelling of "no limit".
const cgroupMaxValue = "max"

const (
	smapsRollupLimit = 16 << 10
	mountinfoLimit   = 512 << 10
	bytesPerKiB      = 1024
	bits32           = 32
	cpuMaxFields     = 2 // cpu.max holds a quota and a period.
	// mountinfo lines carry six fixed fields before the optional-field separator.
	mountinfoFixedFields = 6

	// smaps_rollup fields, as bits of the set that was seen.
	smapsPss            uint8 = 1
	smapsPrivateClean   uint8 = 2
	smapsPrivateDirty   uint8 = 4
	smapsPrivateHugetlb uint8 = 8
	// Pss and both private counters are required; huge-page memory is optional.
	smapsRequired = smapsPss | smapsPrivateClean | smapsPrivateDirty
)

func (s *scan) detailSmaps(target *os.Root, detail *v1.ProcessDetail) {
	data, err := s.read(target, "smaps_rollup", smapsRollupLimit)
	if err == nil {
		var pss, private uint64
		pss, private, err = parseSmapsRollup(data)
		if err == nil {
			detail.PssBytes, detail.PrivateResidentBytes = &pss, &private
		}
	}
	detail.SmapsStatus = new(selectedFieldStatus(err))
}

func parseSmapsRollup(data []byte) (uint64, uint64, error) {
	var seen uint8
	var pss, private uint64
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		key, raw, ok := bytes.Cut(line, []byte{':'})
		if !ok {
			continue
		}
		var flag uint8
		switch string(key) {
		case "Pss":
			flag = smapsPss
		case "Private_Clean":
			flag = smapsPrivateClean
		case "Private_Dirty":
			flag = smapsPrivateDirty
		case "Private_Hugetlb":
			flag = smapsPrivateHugetlb
		default:
			continue
		}
		value, ok := bytes.CutSuffix(bytes.TrimSpace(raw), []byte(" kB"))
		if !ok || seen&flag != 0 {
			return 0, 0, errMalformed
		}
		kb, parseErr := strconv.ParseUint(string(bytes.TrimSpace(value)), 10, 64)
		if parseErr != nil || kb > math.MaxUint64/bytesPerKiB {
			return 0, 0, errMalformed
		}
		seen |= flag
		n := kb * bytesPerKiB
		if flag == smapsPss {
			pss = n
		} else {
			if n > math.MaxUint64-private {
				return 0, 0, errMalformed
			}
			private += n
		}
	}
	if seen&smapsRequired != smapsRequired {
		return 0, 0, errMalformed
	}
	return pss, private, nil
}

type cgroupMembership struct {
	path, version string
}

func cgroupMemberships(data string) (cgroupMembership, cgroupMembership, cgroupMembership, error) {
	var memory, cpu, pids, unified cgroupMembership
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
		if setErr := setV1Memberships(controllers, name, &memory, &cpu, &pids); setErr != nil {
			return memory, cpu, pids, setErr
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

// setV1Memberships records the v1 hierarchy path for each tracked controller
// named in a comma-separated controller list.
func setV1Memberships(controllers, name string, memory, cpu, pids *cgroupMembership) error {
	for controller := range strings.SplitSeq(controllers, ",") {
		var target *cgroupMembership
		switch controller {
		case "memory":
			target = memory
		case "cpu":
			target = cpu
		case "pids":
			target = pids
		default:
			continue
		}
		if target.version != "" || !validCgroupPath(name) {
			return errMalformed
		}
		*target = cgroupMembership{name, "v1"}
	}
	return nil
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
		mount, rootLen, ok, err := parseCgroupMountLine(line, member, controller, bestRoot)
		if err != nil {
			return cgroupMount{}, err
		}
		if ok {
			bestRoot, result = rootLen, mount
		}
	}
	if bestRoot == 0 {
		return cgroupMount{}, fs.ErrNotExist
	}
	return result, nil
}

// cgroupMountMagic returns the filesystem magic of a mountinfo filesystem
// description when it is the hierarchy that member's version and controller name.
func cgroupMountMagic(post, version, controller string) (int64, bool) {
	fsType, rest, _ := strings.Cut(post, " ")
	if version != "v1" {
		return unix.CGROUP2_SUPER_MAGIC, fsType == "cgroup2"
	}
	_, options, found := strings.Cut(rest, " ")
	if fsType != "cgroup" || !found || !strings.Contains(","+options+",", ","+controller+",") {
		return 0, false
	}
	return unix.CGROUP_SUPER_MAGIC, true
}

// parseCgroupMountLine returns the cgroup mount that a mountinfo line describes
// for member, when it matches and its root is longer than bestRoot. The length
// of its root is returned for the next comparison.
func parseCgroupMountLine(
	line []byte, member cgroupMembership, controller string, bestRoot int,
) (cgroupMount, int, bool, error) {
	pre, post, found := bytes.Cut(line, []byte(" - "))
	if !found {
		return cgroupMount{}, 0, false, nil
	}
	magic, matches := cgroupMountMagic(string(post), member.version, controller)
	if !matches {
		return cgroupMount{}, 0, false, nil
	}
	fields := bytes.Fields(pre)
	if len(fields) < mountinfoFixedFields {
		return cgroupMount{}, 0, false, errMalformed
	}
	root := unescapeMountPath(string(fields[3]))
	if !validCgroupPath(root) {
		return cgroupMount{}, 0, false, nil
	}
	relative := "."
	if root != member.path {
		relative, found = strings.CutPrefix(member.path, strings.TrimSuffix(root, "/")+"/")
		if !found {
			return cgroupMount{}, 0, false, nil
		}
	}
	if len(root) <= bestRoot {
		return cgroupMount{}, 0, false, nil
	}
	point := unescapeMountPath(string(fields[4]))
	major, minor, _ := strings.Cut(string(fields[2]), ":")
	a, errA := strconv.ParseUint(major, 10, 32)
	b, errB := strconv.ParseUint(minor, 10, 32)
	id, errID := strconv.ParseUint(string(fields[0]), 10, 64)
	if !validCgroupPath(point) || errA != nil || errB != nil || errID != nil {
		return cgroupMount{}, 0, false, errMalformed
	}
	mount := cgroupMount{strings.TrimPrefix(point, "/"), relative, unix.Mkdev(uint32(a), uint32(b)), id, magic}
	if mount.point == "" {
		mount.point = "."
	}
	return mount, len(root), true, nil
}

func unescapeMountPath(value string) string {
	if !strings.Contains(value, `\`) {
		return value
	}
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}

func verifyCgroupFile(file *os.File, mount cgroupMount) error {
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		return err
	}
	var fsStat unix.Statfs_t
	if err := unix.Fstatfs(int(file.Fd()), &fsStat); err != nil {
		return err
	}
	if stat.Dev != mount.device || fsStat.Type != mount.magic {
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
		file, openErr := base.Open(".")
		if openErr != nil {
			return openErr
		}
		openErr = verifyCgroupFile(file, mount)
		_ = file.Close()
		if openErr != nil {
			return openErr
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
	if verifyCgroupFileErr := verifyCgroupFile(file, mount); verifyCgroupFileErr != nil {
		return "", verifyCgroupFileErr
	}
	data, err := readNativeFile(s.ctx, file, min(limit, s.remaining), s.buffer)
	if cap(data) > cap(s.buffer) {
		s.buffer = data[:cap(data)]
	}
	s.remaining -= len(data)
	return strings.TrimSpace(string(data)), err
}

// cgroupController is one tracked controller of a process's cgroup detail.
type cgroupController struct {
	name    string
	member  cgroupMembership
	read    func(*v1.ProcessCgroupDetail, *os.Root, cgroupMount)
	missing func(v1.Code)
}

// resolveCgroupMounts finds the mount of each controller's hierarchy. Controllers
// whose mount is missing get their status set; the others are marked pending.
// A v2 hierarchy is looked up once and shared by its controllers.
func resolveCgroupMounts(mountinfo []byte, controllers []cgroupController) ([]cgroupMount, []bool) {
	mounts := make([]cgroupMount, len(controllers))
	pending := make([]bool, len(controllers))
	var unifiedMount cgroupMount
	var unifiedErr error
	haveUnified := false
	for i, ctl := range controllers {
		var mountErr error
		if ctl.member.version == "v2" && haveUnified {
			mounts[i], mountErr = unifiedMount, unifiedErr
		} else {
			mounts[i], mountErr = findCgroupMount(mountinfo, ctl.member, ctl.name)
			if ctl.member.version == "v2" {
				unifiedMount, unifiedErr, haveUnified = mounts[i], mountErr, true
			}
		}
		if mountErr != nil {
			ctl.missing(selectedFieldStatus(mountErr))
		} else {
			pending[i] = true
		}
	}
	return mounts, pending
}

// readCgroupControllers reads every pending controller. Controllers on the same
// mount are read together from one opened group.
func (s *scan) readCgroupControllers(
	root *os.Root, out *v1.ProcessCgroupDetail, controllers []cgroupController, mounts []cgroupMount, pending []bool,
) {
	sharing := func(i int, mount cgroupMount, apply func(cgroupController)) {
		for j := i; j < len(controllers); j++ {
			if pending[j] && mounts[j] == mount {
				apply(controllers[j])
				pending[j] = false
			}
		}
	}
	for i, mount := range mounts {
		if !pending[i] {
			continue
		}
		withCgroupErr := s.withCgroup(root, mount, func(group *os.Root) {
			sharing(i, mount, func(c cgroupController) { c.read(out, group, mount) })
		})
		if withCgroupErr != nil {
			sharing(i, mount, func(c cgroupController) { c.missing(selectedFieldStatus(withCgroupErr)) })
		}
	}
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
	data, err = s.read(proc, "self/mountinfo", mountinfoLimit)
	if err != nil {
		return unavailableCgroup(err)
	}
	out := &v1.ProcessCgroupDetail{MemoryVersion: memory.version, CpuVersion: cpu.version, TasksVersion: tasks.version}
	controllers := []cgroupController{
		{"memory", memory, s.cgroupMemory, func(code v1.Code) {
			out.MemoryCurrentStatus, out.MemoryMaxStatus, out.MemoryLimitEventsStatus = code, code, code
		}},
		{"cpu", cpu, s.cgroupCPU, func(code v1.Code) { out.CpuStatus, out.CpuPeriodsStatus = code, code }},
		{"pids", tasks, s.cgroupTasks, func(code v1.Code) { out.TasksCurrentStatus, out.TasksMaxStatus = code, code }},
	}
	mounts, pending := resolveCgroupMounts(data, controllers)
	s.readCgroupControllers(root, out, controllers, mounts, pending)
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
	if out.GetMemoryVersion() == "v1" {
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
		err = applyMemoryMax(out, value)
	}
	out.MemoryMaxStatus = selectedFieldStatus(err)
	err = s.memoryLimitEvents(out, group, mount)
	out.MemoryLimitEventsStatus = selectedFieldStatus(err)
}

// memoryLimitEvents records how often the memory limit was hit, with the
// identity of the group it was read from.
func (s *scan) memoryLimitEvents(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) error {
	name := "memory.events.local"
	if out.GetMemoryVersion() == "v1" {
		name = "memory.failcnt"
	}
	raw, err := s.readCgroup(group, mount, name)
	if err != nil {
		return err
	}
	if out.GetMemoryVersion() == "v2" {
		if raw, err = cgroupStatField(raw, cgroupMaxValue); err != nil {
			return err
		}
	}
	n, err := parseCgroupCounter(raw)
	if err != nil {
		return err
	}
	out.MemoryGroupIdentity, err = s.cgroupIdentity(group, mount)
	if err != nil {
		return err
	}
	out.MemoryLimitEvents = &n
	return nil
}

// readCPULimit reads a group's CPU quota and period, and the spelling of "no quota".
func (s *scan) readCPULimit(
	group *os.Root, mount cgroupMount, version string,
) (string, string, string, error) {
	if version == "v1" {
		quota, err := s.readCgroup(group, mount, "cpu.cfs_quota_us")
		if err != nil {
			return quota, "", "-1", err
		}
		period, err := s.readCgroup(group, mount, "cpu.cfs_period_us")
		return quota, period, "-1", err
	}
	raw, err := s.readCgroup(group, mount, "cpu.max")
	if err != nil {
		return "", "", cgroupMaxValue, err
	}
	fields := strings.Fields(raw)
	if len(fields) != cpuMaxFields {
		return "", "", cgroupMaxValue, errMalformed
	}
	return fields[0], fields[1], cgroupMaxValue, nil
}

// applyCPULimit records the quota and period only when both are valid.
func applyCPULimit(out *v1.ProcessCgroupDetail, quota, period, unlimited string) error {
	p, err := parseCgroupCounter(period)
	if err == nil && p == 0 {
		err = errMalformed
	}
	if err != nil {
		return err
	}
	if quota == unlimited {
		out.CpuUnlimited = true
	} else {
		q, quotaErr := parseCgroupCounter(quota)
		if quotaErr == nil && q == 0 {
			quotaErr = errMalformed
		}
		if quotaErr != nil {
			return quotaErr
		}
		out.CpuQuotaUs = &q
	}
	out.CpuPeriodUs = &p
	return nil
}

// cpuThrottling records the throttling counters, with the identity of the group
// they were read from.
func (s *scan) cpuThrottling(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) error {
	raw, err := s.readCgroup(group, mount, "cpu.stat")
	if err != nil {
		return err
	}
	periods, err := cgroupStatCounter(raw, "nr_periods")
	if err != nil {
		return err
	}
	throttled, err := cgroupStatCounter(raw, "nr_throttled")
	if err != nil {
		return err
	}
	out.CpuGroupIdentity, err = s.cgroupIdentity(group, mount)
	if err != nil {
		return err
	}
	out.CpuPeriods, out.CpuThrottledPeriods = &periods, &throttled
	return nil
}

func (s *scan) cgroupCPU(out *v1.ProcessCgroupDetail, group *os.Root, mount cgroupMount) {
	quota, period, unlimited, err := s.readCPULimit(group, mount, out.GetCpuVersion())
	if err == nil {
		err = applyCPULimit(out, quota, period, unlimited)
	}
	out.CpuStatus = selectedFieldStatus(err)
	out.CpuPeriodsStatus = selectedFieldStatus(s.cpuThrottling(out, group, mount))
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
		if value == cgroupMaxValue {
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
		if verifyCgroupFileErr := verifyCgroupFile(file, mount); verifyCgroupFileErr != nil {
			return "", verifyCgroupFileErr
		}
	}
	var stat unix.Stat_t
	if fstatErr := unix.Fstat(int(file.Fd()), &stat); fstatErr != nil {
		return "", fstatErr
	}
	// Kernfs inode identity includes a generation on 64-bit kernels.
	return fmt.Sprintf("%x:%x:%x", mount.id, stat.Dev, stat.Ino), nil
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

// applyMemoryMax records a cgroup memory limit, or that the group is unlimited.
func applyMemoryMax(out *v1.ProcessCgroupDetail, value string) error {
	if out.GetMemoryVersion() == "v2" && value == cgroupMaxValue {
		out.MemoryUnlimited = true
		return nil
	}
	n, err := parseCgroupCounter(value)
	if err != nil {
		return err
	}
	pageSize := os.Getpagesize()
	if pageSize <= 0 {
		return errMalformed
	}
	page := uint64(pageSize)
	// v1 exports the page-counter sentinel as a page-aligned byte count.
	unlimited := uint64(math.MaxInt64) / page * page
	if strconv.IntSize == bits32 {
		unlimited = uint64(math.MaxInt32) * page
	}
	if out.GetMemoryVersion() == "v1" && n == unlimited {
		out.MemoryUnlimited = true
		return nil
	}
	out.MemoryMaxBytes = &n
	return nil
}
