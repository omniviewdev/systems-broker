//go:build linux

package linuxcgroup

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	sourceName          = "linux/cgroup2"
	maxFileBytes        = 64 << 10
	maxMountinfoBytes   = 1 << 20
	maxIdentityBytes    = 128
	maxCollectionBytes  = 64 << 20
	maxDirectoryEntries = 1 << 20
	maxIODevices        = 256
	maxPathBytes        = 4096
	directoryBuffer     = 16 << 10
	kernfsHandleType    = 0xfe // FILEID_KERNFS: an 8-byte kernfs node ID.
	kernfsHandleBytes   = 8
	rootCgroupID        = 1
	valueChunk          = 64
)

var errBudget = errors.New("resource group read budget exhausted")

type probe struct {
	root string
	live bool
	gate chan struct{}
	now  func() time.Time
	// hook runs before each group file read. Only internal tests set it.
	hook func(group, file string)
}

var _ extension.Probe = (*probe)(nil)

// New reads this host's cgroup2 hierarchy at /sys/fs/cgroup.
func New() extension.Probe { return newProbe("/", true) }

func newProbe(root string, live bool) *probe {
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	return &probe{root: root, live: live, gate: gate, now: time.Now}
}

func (p *probe) Descriptor() *v1.Descriptor { return descriptor() }

// Capability classifies the mounted hierarchy and opens its root without enumerating groups.
func (p *probe) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: descriptor(),
		Status:      v1.CapabilityStatus_AVAILABLE,
		Source:      sourceName,
		Reason:      "cgroup2 hierarchy mounted at " + hierarchyMountPoint,
		Requirements: []string{
			"cgroup2 at " + hierarchyMountPoint,
			"openat2 (Linux 5.6 or later)",
			"readable group files",
		},
	}
	if ctx.Err() != nil {
		capability.Status, capability.Reason = v1.CapabilityStatus_CAP_NOT_ASSESSED, ""
		return capability
	}
	session, err := p.open()
	if err != nil {
		capability.Status, capability.Reason = capabilityStatus(err)
		return capability
	}
	session.close()
	return capability
}

func capabilityStatus(err error) (v1.CapabilityStatus, string) {
	if hierarchy, ok := errors.AsType[*hierarchyError](err); ok {
		return v1.CapabilityStatus_UNSUPPORTED_KERNEL, hierarchy.reason
	}
	switch {
	case errors.Is(err, unix.ENOSYS):
		return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "openat2 is unavailable; Linux 5.6 or later is required"
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED, "cgroup2 hierarchy or broker identity is not readable"
	default:
		return v1.CapabilityStatus_FAILED, "cgroup2 hierarchy could not be verified"
	}
}

func (p *probe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	selected, err := parseRequest(request)
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, contextError(ctx)
	case <-p.gate:
	}
	defer func() { p.gate <- struct{}{} }()
	started := p.now()
	session, err := p.open()
	if err != nil {
		return nil, openError(ctx, err)
	}
	defer session.close()
	c := &collector{
		ctx: ctx, probe: p, session: session, selected: selected, remaining: maxCollectionBytes,
		buffer: session.buffer, directory: make([]byte, directoryBuffer),
		seen: make(map[uint64]struct{}),
	}
	for _, root := range selected.roots {
		limited := c.issues.limited
		if !c.stopped {
			c.walkRoot(root)
		}
		// Byte order of names decides which groups fit under max_groups, so name
		// every root whose subtree was not read completely.
		if c.stopped || c.issues.limited != limited {
			c.cut = append(c.cut, strconv.Quote(root))
		}
	}
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	ended := p.now()
	complete := c.complete()
	metadata := &v1.Metadata{
		HostId: session.identity.host, BootId: session.identity.boot, Namespace: session.identity.namespace,
		Source: sourceName, ObservedUnixNano: ended.UnixNano(), EnumerationComplete: &complete,
		Limitations: c.limitations(), Partial: c.partial(),
	}
	batch := &v1.Batch{
		Metadata: metadata, Records: c.records, Kind: v1.EventKind_SNAPSHOT, SourceType: "poll",
		CollectionStartUnixNano: started.UnixNano(), CollectionEndUnixNano: ended.UnixNano(),
	}
	if metadata.GetPartial() {
		batch.SyncState = v1.SyncState_PARTIAL
	}
	return batch, nil
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "resource group collection deadline exceeded")
	}
	return extension.Status(v1.Code_CANCELLED, "resource group collection cancelled")
}

func openError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return contextError(ctx)
	}
	if hierarchy, ok := errors.AsType[*hierarchyError](err); ok {
		return extension.Status(v1.Code_UNSUPPORTED, "%s", hierarchy.reason)
	}
	switch {
	case errors.Is(err, unix.ENOSYS):
		return extension.Status(v1.Code_UNSUPPORTED, "openat2 is unavailable; Linux 5.6 or later is required")
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return extension.Status(v1.Code_PERMISSION_DENIED, "cgroup2 hierarchy or broker identity is not readable")
	case errors.Is(err, unix.EMFILE), errors.Is(err, unix.ENFILE), errors.Is(err, unix.ENOMEM):
		return extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"cgroup2 hierarchy could not be opened within resource limits",
		)
	default:
		return extension.Status(v1.Code_INTERNAL, "cgroup2 hierarchy could not be verified")
	}
}

type identity struct{ host, boot, namespace string }

// session holds the verified hierarchy root and the broker identity for one collection.
type session struct {
	root, mount int
	mountID     uint64
	// buffer holds one file at a time for the whole collection.
	buffer   []byte
	identity identity
}

func (s *session) close() {
	_ = unix.Close(s.mount)
	_ = unix.Close(s.root)
}

func (p *probe) open() (*session, error) {
	root, err := unix.Open(p.root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	s := &session{root: root, mount: -1}
	// Most mount tables fit the small buffer; a table above 64 KiB gets one larger read.
	buffer := make([]byte, maxFileBytes+1)
	mountinfo, err := readAt(root, "proc/self/mountinfo", buffer, maxFileBytes, 0)
	if errors.Is(err, errBudget) {
		buffer = make([]byte, maxMountinfoBytes+1)
		mountinfo, err = readAt(root, "proc/self/mountinfo", buffer, maxMountinfoBytes, 0)
	}
	var mount unifiedMount
	if err == nil {
		mount, err = findUnifiedMount(mountinfo)
	}
	if err == nil {
		s.identity, err = readIdentity(root, buffer)
	}
	if err == nil {
		s.mount, err = openDirectory(root, hierarchyMountPoint[1:], unix.RESOLVE_BENEATH|unix.RESOLVE_NO_SYMLINKS)
	}
	if err == nil && p.live {
		err = verifyMount(s.mount, mount)
	}
	if err != nil {
		if s.mount >= 0 {
			_ = unix.Close(s.mount)
		}
		_ = unix.Close(root)
		return nil, err
	}
	s.mountID, s.buffer = mount.id, buffer
	return s, nil
}

// verifyMount proves the opened directory is the cgroup2 mount named by mountinfo.
func verifyMount(fd int, mount unifiedMount) error {
	var filesystem unix.Statfs_t
	if err := unix.Fstatfs(fd, &filesystem); err != nil {
		return err
	}
	var extended unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &extended); err != nil {
		return err
	}
	if filesystem.Type != unix.CGROUP2_SUPER_MAGIC || extended.Mask&unix.STATX_MNT_ID == 0 ||
		extended.Mnt_id != mount.id || extended.Dev_major != mount.major || extended.Dev_minor != mount.minor {
		return ErrMalformed
	}
	return nil
}

func readIdentity(root int, buffer []byte) (identity, error) {
	var out identity
	raw, err := readAt(root, "etc/machine-id", buffer, maxIdentityBytes, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EACCES) || err == nil && len(bytes.TrimSpace(raw)) == 0 {
		raw, err = readAt(root, "var/lib/dbus/machine-id", buffer, maxIdentityBytes, 0)
	}
	if err != nil {
		return out, err
	}
	out.host = string(bytes.TrimSpace(raw))
	raw, err = readAt(root, "proc/sys/kernel/random/boot_id", buffer, maxIdentityBytes, 0)
	if err != nil {
		return out, err
	}
	out.boot = string(bytes.TrimSpace(raw))
	n, err := unix.Readlinkat(root, "proc/self/ns/cgroup", buffer[:maxIdentityBytes])
	if err != nil {
		return out, err
	}
	out.namespace = string(buffer[:n])
	if !hexIdentity(out.host, false) || !hexIdentity(out.boot, true) || !cgroupNamespace(out.namespace) {
		return out, ErrMalformed
	}
	return out, nil
}

func hexIdentity(value string, uuid bool) bool {
	if !uuid && len(value) != 32 || uuid && len(value) != 36 {
		return false
	}
	for i := range len(value) {
		c := value[i]
		if uuid && (i == 8 || i == 13 || i == 18 || i == 23) {
			if c != '-' {
				return false
			}
		} else if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func cgroupNamespace(value string) bool {
	inode, ok := bytes.CutPrefix([]byte(value), []byte("cgroup:["))
	if !ok {
		return false
	}
	inode, ok = bytes.CutSuffix(inode, []byte("]"))
	n, err := decimal(inode)
	return ok && err == nil && n != 0
}

func openDirectory(dir int, name string, resolve uint64) (int, error) {
	return unix.Openat2(dir, name, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC | unix.O_NOFOLLOW,
		Resolve: resolve,
	})
}

// Group paths never follow symlinks, magic links or other mounts, and stay below dir.
const groupResolve = unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_MAGICLINKS

// readAt reads one bounded file below dir into buffer. resolve zero permits the
// trusted procfs and identity paths of the broker root, such as /proc/self.
func readAt(dir int, name string, buffer []byte, limit int, resolve uint64) ([]byte, error) {
	var fd int
	var err error
	if resolve == 0 {
		fd, err = unix.Openat(dir, name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	} else {
		fd, err = unix.Openat2(dir, name, &unix.OpenHow{
			Flags: unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOFOLLOW, Resolve: resolve,
		})
	}
	if err != nil {
		return nil, err
	}
	defer unix.Close(fd)
	return readBounded(func(p []byte) (int, error) { return unix.Read(fd, p) }, buffer, limit)
}

// readBounded reads into buffer until read returns 0 or more than limit bytes arrive.
// A short read is not the end: seq files such as mountinfo return about one page per read.
func readBounded(read func([]byte) (int, error), buffer []byte, limit int) ([]byte, error) {
	buffer = buffer[:min(len(buffer), limit+1)]
	used := 0
	for {
		n, readErr := read(buffer[used:])
		if errors.Is(readErr, unix.EINTR) {
			continue
		}
		if readErr != nil {
			return nil, readErr
		}
		if n == 0 {
			return buffer[:used], nil
		}
		used += n
		if used > limit {
			return nil, errBudget
		}
	}
}

type issues struct {
	limited, missingRoots, deniedGroups, rejectedGroups, failedGroups, invalidNames, gone int
	deniedFields, malformedFields, failedFields                                           int
}

type collector struct {
	ctx               context.Context
	probe             *probe
	session           *session
	selected          selection
	buffer, directory []byte
	remaining         int
	entries           int
	records           []*v1.Record
	seen              map[uint64]struct{}
	io                []ioDevice
	hostPressure      int8 // 0 unknown, 1 present, -1 absent
	stopped           bool
	issues            issues
	cut               []string // Quoted roots whose subtree a bound cut.
}

func (c *collector) complete() bool {
	i := c.issues
	return i.limited == 0 && i.deniedGroups == 0 && i.rejectedGroups == 0 && i.failedGroups == 0 && i.invalidNames == 0
}

func (c *collector) partial() bool {
	i := c.issues
	return !c.complete() || i.deniedFields != 0 || i.malformedFields != 0 || i.failedFields != 0
}

func (c *collector) limitations() []string {
	i := c.issues
	var out []string
	for _, item := range [...]struct {
		count int
		label string
	}{
		{i.limited, "max_groups or a native read bound reached; unread groups remain unknown"},
		{i.missingRoots, "selected roots absent"},
		{i.deniedGroups, "groups not readable"},
		{i.rejectedGroups, "groups rejected: symlink, mount crossing or path bound"},
		{i.failedGroups, "groups that could not be identified"},
		{i.invalidNames, "group names that are not UTF-8"},
		{i.gone, "groups removed during the read and omitted"},
		{i.deniedFields, "fields denied"},
		{i.malformedFields, "fields malformed"},
		{i.failedFields, "fields failed or exceeded a read bound"},
	} {
		if item.count != 0 {
			out = append(out, fmt.Sprintf("%s: %d", item.label, item.count))
		}
	}
	if len(c.cut) != 0 {
		out = append(out, "roots not fully read: "+strings.Join(c.cut, ", "))
	}
	return out
}

// directoryIssue counts a group directory that could not be opened. A removed
// directory is simply absent: it no longer belongs to the snapshot.
func (c *collector) directoryIssue(err error) {
	switch {
	case errors.Is(err, unix.ENOENT):
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		c.issues.deniedGroups++
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.EXDEV), errors.Is(err, unix.ENOTDIR):
		c.issues.rejectedGroups++
	default:
		c.issues.failedGroups++
	}
}

func (c *collector) walkRoot(root string) {
	fd, err := openDirectory(c.session.mount, root, groupResolve)
	if errors.Is(err, unix.ENOENT) {
		c.issues.missingRoots++
		return
	}
	if err != nil {
		c.directoryIssue(err)
		return
	}
	defer unix.Close(fd)
	var parent *v1.ResourceGroupRef
	if root != "." {
		parentPath := path.Dir(root)
		parentFD, openErr := openDirectory(c.session.mount, parentPath, groupResolve)
		if openErr == nil {
			if id, idErr := c.objectID(parentFD); idErr == nil {
				parent = c.ref(parentPath, id)
			}
			_ = unix.Close(parentFD)
		}
		if parent == nil {
			c.issues.failedFields++
		}
	}
	c.walk(fd, root, parent, 0)
}

func (c *collector) ref(groupPath string, id uint64) *v1.ResourceGroupRef {
	s := c.session.identity
	return &v1.ResourceGroupRef{HostId: s.host, BootId: s.boot, Namespace: s.namespace, Path: groupPath, ObjectId: id}
}

// objectID returns the kernfs node ID of a held group directory. Fixtures use the inode.
func (c *collector) objectID(fd int) (uint64, error) {
	if !c.probe.live {
		var stat unix.Stat_t
		if err := unix.Fstat(fd, &stat); err != nil {
			return 0, err
		}
		return stat.Ino, nil
	}
	handle, mountID, err := unix.NameToHandleAt(fd, "", unix.AT_EMPTY_PATH)
	if err != nil {
		return 0, err
	}
	if mountID < 0 {
		return 0, ErrMalformed
	}
	raw := handle.Bytes()
	if handle.Type() != kernfsHandleType || len(raw) != kernfsHandleBytes || uint64(mountID) != c.session.mountID {
		return 0, ErrMalformed
	}
	return binary.NativeEndian.Uint64(raw), nil
}

func (c *collector) walk(fd int, groupPath string, parent *v1.ResourceGroupRef, level int) {
	if c.ctx.Err() != nil {
		c.stopped = true
		return
	}
	id, err := c.objectID(fd)
	if err != nil {
		c.issues.failedGroups++
		return
	}
	ref := c.ref(groupPath, id)
	if _, duplicate := c.seen[id]; !duplicate {
		if len(c.records) == c.selected.maxGroups {
			c.issues.limited++
			c.stopped = true
			return
		}
		c.seen[id] = struct{}{}
		group := c.readGroup(fd, ref, parent)
		if group == nil {
			c.issues.gone++
			return
		}
		c.records = append(c.records, &v1.Record{
			Id:    resourceRecordID(ref.GetHostId(), ref.GetBootId(), ref.GetNamespace(), id),
			Value: &v1.Record_ResourceGroup{ResourceGroup: group},
		})
	}
	if level == c.selected.depth {
		return
	}
	names, err := c.children(fd)
	if err != nil {
		c.directoryIssue(err)
		return
	}
	for _, name := range names {
		if c.stopped {
			return
		}
		child := name
		if groupPath != "." {
			child = groupPath + "/" + name
		}
		if len(child) > maxPathBytes {
			c.issues.rejectedGroups++
			continue
		}
		childFD, openErr := openDirectory(fd, name, groupResolve)
		if openErr != nil {
			c.directoryIssue(openErr)
			continue
		}
		c.walk(childFD, child, ref, level+1)
		_ = unix.Close(childFD)
	}
}

// monotonicNow reads CLOCK_MONOTONIC, the clock every rate of one host boot is based on.
func monotonicNow() (uint64, bool) {
	var now unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &now); err != nil {
		return 0, false
	}
	nanoseconds := now.Nano()
	if nanoseconds <= 0 {
		return 0, false
	}
	return uint64(nanoseconds), true
}

// resourceRecordID keys a record by group lifetime: a replaced group with the same
// path gets a new ID, so watches report a deletion and a creation, never an update.
func resourceRecordID(host, boot, namespace string, id uint64) string {
	return resourceid.Hash("resource-group", host, boot, namespace, strconv.FormatUint(id, 10))
}

// children lists subdirectory names in byte order. The list is bounded by the
// groups still allowed plus one, so a cap is detected without buffering a huge directory.
func (c *collector) children(fd int) ([]string, error) {
	var names []string
	allowed := c.selected.maxGroups - len(c.records) + 1
	for {
		n, err := unix.Getdents(fd, c.directory)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		done := n == 0
		if err == nil && !done {
			names, done, err = c.addChildren(c.directory[:n], names, allowed)
		}
		if err != nil {
			return nil, err
		}
		if done {
			slices.Sort(names)
			return names, nil
		}
	}
}

func (c *collector) addChildren(entries []byte, names []string, allowed int) ([]string, bool, error) {
	for len(entries) != 0 {
		kind, name, rest, err := nextDirent(entries)
		if err != nil {
			return nil, true, err
		}
		entries = rest
		c.entries++
		switch {
		case c.entries > maxDirectoryEntries:
			c.issues.limited++
			c.stopped = true
			return names, true, nil
		case kind != unix.DT_DIR && kind != unix.DT_UNKNOWN || len(name) == 0 ||
			string(name) == "." || string(name) == "..":
		case !utf8.Valid(name):
			c.issues.invalidNames++
		default:
			names = append(names, string(name))
			if len(names) == allowed {
				// More children than groups still allowed: the snapshot cannot be complete.
				c.issues.limited++
				return names, true, nil
			}
		}
	}
	return names, false, nil
}

// nextDirent decodes struct linux_dirent64: ino u64, off s64, reclen u16, type u8, name.
func nextDirent(entries []byte) (byte, []byte, []byte, error) {
	const reclenOffset, typeOffset, nameOffset = 16, 18, 19
	if len(entries) < nameOffset {
		return 0, nil, nil, ErrMalformed
	}
	size := int(binary.NativeEndian.Uint16(entries[reclenOffset:]))
	if size < nameOffset || size > len(entries) {
		return 0, nil, nil, ErrMalformed
	}
	name := entries[nameOffset:size]
	if end := bytes.IndexByte(name, 0); end >= 0 {
		name = name[:end]
	}
	return entries[typeOffset], name, entries[size:], nil
}

// controller bits from cgroup.controllers.
const (
	controllerCPU = 1 << iota
	controllerMemory
	controllerPids
	controllerIO
)

// group reads one held directory. Every file is opened below the held descriptor,
// so a removed or replaced group cannot contribute another lifetime's values.
type group struct {
	c              *collector
	fd             int
	path           string
	values         []uint64
	controllers    uint8
	controllersSet int8 // 0 unread, 1 read, -1 unreadable
	pressure       int8 // 0 unread, 1 enabled, -1 disabled, -2 no cgroup.pressure
	absent, gone   bool
	issues         issues
}

func (c *collector) readGroup(fd int, ref, parent *v1.ResourceGroupRef) *v1.ResourceGroup {
	g := &group{c: c, fd: fd, path: ref.GetPath()}
	out := &v1.ResourceGroup{Ref: ref, Parent: parent}
	raw, err := g.read("cgroup.events")
	if err == nil {
		var events groupEvents
		events, err = parseGroupEvents(raw)
		if err == nil {
			out.Populated = new(events.populated.Value == 1)
			if events.frozen.Present {
				out.Frozen = new(events.frozen.Value == 1)
			}
		}
	}
	out.EventsStatus = g.status(err, 0)
	fields := c.selected.fields
	counters := fields.cpu || fields.anyMemory() || fields.pids || fields.io || fields.pressure
	// Each group's own read window dates its counters; a busy host can spread one
	// collection over a long time, but a single group's reads stay short.
	var start uint64
	var started bool
	if counters {
		start, started = monotonicNow()
	}
	if fields.cpu {
		out.Cpu = g.cpu()
	}
	if fields.anyMemory() {
		out.Memory = g.memory(fields)
	}
	if fields.pids {
		out.Pids = g.pids()
	}
	if fields.io {
		out.Io = g.io()
	}
	if fields.pressure {
		out.Pressure = g.pressureStats(ref.GetObjectId() != rootCgroupID)
	}
	if end, ended := monotonicNow(); started && ended {
		out.ReadStartMonotonicNs, out.ReadEndMonotonicNs = &start, &end
	}
	// A missing file is only missing if the group still exists afterwards. A
	// group removed at any point before this check yields no record at all.
	if g.gone || g.absent && !g.alive() {
		return nil
	}
	c.issues.deniedFields += g.issues.deniedFields
	c.issues.malformedFields += g.issues.malformedFields
	c.issues.failedFields += g.issues.failedFields
	return out
}

func (g *group) read(name string) ([]byte, error) {
	if hook := g.c.probe.hook; hook != nil {
		hook(g.path, name)
	}
	if g.c.remaining <= 0 {
		return nil, errBudget
	}
	raw, err := readAt(g.fd, name, g.c.buffer, min(maxFileBytes, g.c.remaining), groupResolve)
	g.c.remaining -= len(raw)
	return raw, err
}

func (g *group) alive() bool {
	var stat unix.Stat_t
	return unix.Fstatat(g.fd, "cgroup.controllers", &stat, unix.AT_SYMLINK_NOFOLLOW) == nil
}

func (g *group) u64(value uint64) *uint64 {
	if len(g.values) == cap(g.values) {
		g.values = make([]uint64, 0, valueChunk)
	}
	g.values = append(g.values, value)
	return &g.values[len(g.values)-1]
}

// enabled reports whether cgroup.controllers lists the controller, and whether that is known.
func (g *group) enabled(controller uint8) (bool, bool) {
	if g.controllersSet == 0 {
		g.controllersSet = -1
		raw, err := g.read("cgroup.controllers")
		switch {
		case err == nil:
			g.controllersSet = 1
			for name := range bytes.FieldsSeq(raw) {
				switch string(name) {
				case "cpu":
					g.controllers |= controllerCPU
				case "memory":
					g.controllers |= controllerMemory
				case "pids":
					g.controllers |= controllerPids
				case "io":
					g.controllers |= controllerIO
				}
			}
		case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENODEV):
			g.gone = true
		}
	}
	return g.controllers&controller != 0, g.controllersSet == 1
}

// absence classifies a file or key the kernel does not expose for this group.
func (g *group) absence(controller uint8) v1.ResourceGroupFieldStatus {
	if controller == 0 {
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MISSING
	}
	enabled, known := g.enabled(controller)
	switch {
	case !known:
		g.issues.failedFields++
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_FAILED
	case enabled:
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MISSING
	default:
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_CONTROLLER_DISABLED
	}
}

func (g *group) status(err error, controller uint8) v1.ResourceGroupFieldStatus {
	switch {
	case err == nil:
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK
	case errors.Is(err, unix.ENOENT):
		g.absent = true
		return g.absence(controller)
	case errors.Is(err, unix.ENODEV):
		// Kernfs refuses reads of an open file after its group is removed.
		g.gone = true
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_FAILED
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		g.issues.deniedFields++
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_PERMISSION_DENIED
	case errors.Is(err, ErrMalformed):
		g.issues.malformedFields++
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_MALFORMED
	default:
		g.issues.failedFields++
		return v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_FAILED
	}
}

func (g *group) value(name string, controller uint8) (v1.ResourceGroupFieldStatus, *uint64) {
	raw, err := g.read(name)
	var n uint64
	if err == nil {
		n, err = ParseCounter(trimValue(raw))
	}
	status := g.status(err, controller)
	if err != nil {
		return status, nil
	}
	return status, g.u64(n)
}

func (g *group) limit(name string, controller uint8) *v1.ResourceGroupLimit {
	raw, err := g.read(name)
	out := &v1.ResourceGroupLimit{}
	if err == nil {
		var n uint64
		n, out.Unlimited, err = ParseLimit(trimValue(raw))
		if err == nil && !out.GetUnlimited() {
			out.Value = g.u64(n)
		}
	}
	out.Status = g.status(err, controller)
	return out
}
