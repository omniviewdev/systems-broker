//go:build linux

package linuxprocess

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
	"github.com/omniviewdev/systems-broker/internal/resourceid"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	maxProcesses           = 65536
	maxDirectoryEntries    = maxProcesses + 4096
	maxFileBytes           = 64 << 10
	maxCollectionBytes     = 64 << 20
	maxStatBytes           = 16 << 10
	maxGlobalBytes         = 1 << 20
	maxIdentityBytes       = 256
	maxLinkBytes           = 4096
	directoryBatchSize     = 128
	maxProcessArguments    = 4096
	maxCollectionArguments = 65536
)

var (
	errLimit   = errors.New("process collection resource limit")
	errChanged = errors.New("process lifetime or parent changed during collection")
	// errNotSelected is a process outside the requested cgroup subtree; it is no issue.
	errNotSelected = errors.New("process outside the selected cgroup subtree")
)

type readFileFunc func(context.Context, *os.Root, string, int, []byte) ([]byte, error)
type cpuSample struct {
	user, system uint64
	when         time.Time
	pid          uint32
}

// cpuHistory is the two kept samples of one lifetime: the latest, and the
// one before it, at least minCPUInterval older. A read just after another
// read measures against the earlier one.
type cpuHistory struct {
	latest, earlier cpuSample
	hasEarlier      bool
}

// A CPU rate is measured between two samples of one lifetime that are
// minCPUInterval to maxCPUInterval apart. A sample older than the longest
// interval can never be used, so it is not kept.
const (
	minCPUInterval = 250 * time.Millisecond
	maxCPUInterval = 30 * time.Second
	// maxCPULifetimes bounds the lifetimes with kept samples, two each:
	// one complete collection, and the processes filtered collections
	// selected since.
	maxCPULifetimes = maxProcesses
)

type probe struct {
	root     string
	live     bool
	hz, page uint64
	clockErr error
	gate     chan struct{}
	previous map[string]cpuHistory
	readFile readFileFunc
	now      func() time.Time
}

var _ extension.Probe = (*probe)(nil)
var _ extension.ActionProbe = (*probe)(nil)
var _ extension.MembershipProbe = (*probe)(nil)

// New inspects this host's procfs. Runtime policy must separately authorize actions.
func New() extension.Probe { return newProbe("/", true) }

// NewAt reads a filesystem fixture root containing proc/ and etc/machine-id.
// Fixture probes never send signals, even when root is "/".
func NewAt(root string) extension.Probe { return newProbe(root, false) }

func newProbe(root string, live bool) *probe {
	hz, err := procfs.ClockTicks()
	gate := make(chan struct{}, 1)
	var page uint64
	if pageSize := os.Getpagesize(); pageSize > 0 {
		page = uint64(pageSize)
	} else {
		err = errors.Join(err, errors.New("native page size unavailable"))
	}
	gate <- struct{}{}
	return &probe{
		root:     root,
		live:     live,
		hz:       hz,
		page:     page,
		clockErr: err,
		gate:     gate,
		readFile: readNative,
		now:      time.Now,
	}
}

func contextError(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return extension.Status(v1.Code_DEADLINE_EXCEEDED, "process collection deadline exceeded")
	}
	return extension.Status(v1.Code_CANCELLED, "process operation cancelled")
}

func (p *probe) Descriptor() *v1.Descriptor { return descriptor() }

// AssessCapability verifies access to the proc directory without enumerating PIDs.
func (p *probe) AssessCapability(ctx context.Context) (v1.CapabilityStatus, string) {
	if ctx.Err() != nil {
		return v1.CapabilityStatus_CAP_NOT_ASSESSED, ""
	}
	if p.clockErr != nil {
		return v1.CapabilityStatus_UNSUPPORTED_KERNEL, "Native process clock ticks unavailable"
	}
	root, proc, err := p.openRoots()
	if err == nil {
		defer root.Close()
		defer proc.Close()
		var fd *os.File
		fd, err = proc.Open(".")
		if err == nil {
			if fd.Close() == nil {
				return v1.CapabilityStatus_CAP_NOT_ASSESSED, ""
			}
			return v1.CapabilityStatus_FAILED, "Closing native process directory failed"
		}
	}
	switch {
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ENODEV):
		return v1.CapabilityStatus_CAP_API_MISSING, "Native process directory is absent"
	case errors.Is(err, unix.EMFILE), errors.Is(err, unix.ENFILE), errors.Is(err, unix.ENOMEM):
		return v1.CapabilityStatus_RESOURCE_LIMIT, "Native process directory could not be opened within resource limits"
	default:
		return capabilityFailure(err), "Native process directory is not accessible"
	}
}

func (p *probe) Capability(ctx context.Context) *v1.Capability {
	capability := &v1.Capability{
		Descriptor_: p.Descriptor(),
		Status:      v1.CapabilityStatus_AVAILABLE,
		Source:      "linux/procfs",
		Reason:      "Native process inspection available; EXECUTE remains disabled by default server policy",
		Requirements: []string{
			"readable procfs identities and stat files",
			"ELF AT_CLKTCK",
			"pidfd_open and pidfd_send_signal for explicitly authorized EXECUTE",
		},
	}
	if p.clockErr != nil {
		capability.Status, capability.Reason = v1.CapabilityStatus_UNSUPPORTED_KERNEL, "Cannot obtain native USER_HZ from ELF AT_CLKTCK"
		return capability
	}
	root, proc, err := p.openRoots()
	if err != nil {
		capability.Status, capability.Reason = capabilityFailure(err), "Cannot open the process filesystem"
		return capability
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	_, err = s.facts(root, proc)
	if err != nil {
		capability.Status, capability.Reason = capabilityFailure(
			err,
		), "Stable host, boot, or PID namespace identity unavailable"
		return capability
	}
	if !p.live {
		capability.Reason = "Fixture inspection available; fixture probes do not permit EXECUTE"
	}
	return capability
}

func capabilityFailure(err error) v1.CapabilityStatus {
	if errors.Is(err, fs.ErrPermission) {
		return v1.CapabilityStatus_CAP_PERMISSION_DENIED
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errProcPIDNamespace) {
		return v1.CapabilityStatus_UNSUPPORTED_KERNEL
	}
	return v1.CapabilityStatus_FAILED
}

func (p *probe) openRoots() (*os.Root, *os.Root, error) {
	root, err := os.OpenRoot(p.root)
	if err != nil {
		return nil, nil, err
	}
	proc, err := root.OpenRoot("proc")
	if err != nil {
		return nil, nil, errors.Join(err, root.Close())
	}
	return root, proc, nil
}

type scan struct {
	p                                                                *probe
	ctx                                                              context.Context
	buffer                                                           []byte
	remaining                                                        int
	denied, gone, malformed, failed, changed, limited, parentMissing uint64
	cpuBaseline                                                      uint64
	arguments                                                        int
}

type facts struct {
	host, boot, namespace string
	bootNS                int64
}

func newScan(ctx context.Context, p *probe) *scan {
	return &scan{p: p, ctx: ctx, buffer: make([]byte, maxStatBytes+1), remaining: maxCollectionBytes}
}

func readNative(ctx context.Context, root *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readNativeFile(ctx, file, limit, buffer)
}

func readNativeFile(ctx context.Context, file *os.File, limit int, buffer []byte) ([]byte, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errMalformed
	}
	if cap(buffer) == 0 {
		buffer = make([]byte, min(limit+1, maxStatBytes))
	}
	buffer = buffer[:min(cap(buffer), limit+1)]
	used := 0
	for used <= limit {
		if contextErr := ctx.Err(); contextErr != nil {
			return buffer[:used], contextErr
		}
		if used == len(buffer) {
			grown := make([]byte, min(limit+1, max(1, len(buffer)+len(buffer))))
			copy(grown, buffer[:used])
			buffer = grown
		}
		n, readErr := file.Read(buffer[used:])
		used += n
		if used > limit {
			return buffer[:used], errLimit
		}
		if errors.Is(readErr, io.EOF) {
			return buffer[:used], nil
		}
		if readErr != nil {
			return buffer[:used], readErr
		}
		if n == 0 {
			return buffer[:used], io.ErrNoProgress
		}
	}
	return buffer[:used], errLimit
}

func (s *scan) read(root *os.Root, name string, limit int) ([]byte, error) {
	if s.remaining <= 0 {
		return nil, errLimit
	}
	if limit > s.remaining {
		limit = s.remaining
	}
	data, err := s.p.readFile(s.ctx, root, name, limit, s.buffer)
	if cap(data) > cap(s.buffer) {
		s.buffer = data[:cap(data)]
	}
	s.remaining -= len(data)
	return data, err
}

func (s *scan) link(root *os.Root, name string) (string, error) {
	if err := s.ctx.Err(); err != nil {
		return "", err
	}
	if s.remaining <= 0 {
		return "", errLimit
	}
	value, err := root.Readlink(name)
	if err != nil {
		return "", err
	}
	if len(value) > maxLinkBytes || len(value) > s.remaining {
		return "", errLimit
	}
	s.remaining -= len(value)
	return value, nil
}

func validIdentity(value string, boot bool) bool {
	if (!boot && len(value) != 32) || (boot && len(value) != 36) {
		return false
	}
	for i, digit := range []byte(value) {
		if boot && (i == 8 || i == 13 || i == 18 || i == 23) {
			if digit != '-' {
				return false
			}
		} else if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}

func (s *scan) facts(root, proc *os.Root) (facts, error) {
	var out facts
	data, err := s.read(root, "etc/machine-id", maxIdentityBytes)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) ||
		(err == nil && len(bytes.TrimSpace(data)) == 0) {
		data, err = s.read(root, "var/lib/dbus/machine-id", maxIdentityBytes)
	}
	if err != nil {
		return out, err
	}
	out.host = strings.TrimSpace(string(data))
	if !validIdentity(out.host, false) {
		return out, errMalformed
	}
	data, err = s.read(proc, "sys/kernel/random/boot_id", maxIdentityBytes)
	if err != nil {
		return out, err
	}
	out.boot = strings.TrimSpace(string(data))
	if !validIdentity(out.boot, true) {
		return out, errMalformed
	}
	if err = s.verifyProcPID(proc); err != nil {
		return out, err
	}
	out.namespace, err = s.link(proc, "self/ns/pid")
	if err != nil {
		return out, err
	}
	if !validNamespace(out.namespace) {
		return out, errMalformed
	}
	return out, nil
}

func (s *scan) issue(err error) {
	switch {
	case errors.Is(err, fs.ErrPermission):
		s.denied++
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ESRCH):
		s.gone++
	case errors.Is(err, errMalformed):
		s.malformed++
	case errors.Is(err, errChanged):
		s.changed++
	case errors.Is(err, errLimit):
		s.limited++
	default:
		s.failed++
	}
}

func (s *scan) limitations() []string {
	var out []string
	for _, item := range []struct {
		count uint64
		label string
	}{
		{s.denied, "permission denied"}, {s.gone, "vanished or missing files"}, {s.malformed, "malformed native data"},
		{s.failed, "native read failures"}, {s.changed, "lifetime or parent changed"}, {s.limited, "resource limits"},
		{s.parentMissing, "parent references unavailable"},
	} {
		if item.count != 0 {
			out = append(out, fmt.Sprintf("%s: %d", item.label, item.count))
		}
	}
	return out
}

// requestedSelection is the PID and cgroup subtree a request selects; zero and empty select all.
func requestedSelection(request *v1.Request) (uint32, string, error) {
	filter := request.GetFilter()
	if filter.GetPort() != 0 || filter.GetProtocol() != "" || filter.GetAddress() != "" ||
		filter.GetState() != "" || filter.GetNamespace() != "" {
		return 0, "", extension.Status(
			v1.Code_INVALID_ARGUMENT, "process collection supports only the PID and cgroup subtree filters",
		)
	}
	subtree := filter.GetCgroupSubtree()
	if subtree != "" && !linuxcgroup.ValidSubtree(subtree) {
		return 0, "", extension.Status(v1.Code_INVALID_ARGUMENT, "invalid cgroup subtree")
	}
	return filter.GetPid(), subtree, nil
}

func (p *probe) Collect(ctx context.Context, request *v1.Request) (*v1.Batch, error) {
	fields, err := requestedFields(request)
	if err != nil {
		return nil, err
	}
	pid, subtree, err := requestedSelection(request)
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	if p.clockErr != nil || p.hz == 0 || p.page == 0 {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"Native USER_HZ or page size unavailable; process counters cannot be converted safely",
		)
	}
	select {
	case <-ctx.Done():
		return nil, contextError(ctx)
	case <-p.gate:
	}
	defer func() { p.gate <- struct{}{} }()
	started := p.now()
	root, proc, err := p.openRoots()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENODEV) {
			return nil, extension.Status(v1.Code_NOT_FOUND, "native process directory is absent")
		}
		return nil, nativeError(ctx, err, "open procfs")
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(ctx, p)
	identity, err := s.facts(root, proc)
	if err != nil {
		return nil, nativeError(ctx, err, "obtain stable host, boot and PID namespace identity")
	}
	visible := s.metadata(proc, &identity)
	table, err := s.table(proc, identity, fields, pid, visible)
	if err != nil {
		return nil, err
	}
	if fields.cpu {
		p.keepSamples(&table, pid, subtree)
	}
	batch := &v1.Batch{
		Metadata: &v1.Metadata{
			HostId:    identity.host,
			BootId:    identity.boot,
			Namespace: identity.namespace,
			Source:    "linux/procfs",
		},
		Records:                 table.records,
		Kind:                    v1.EventKind_SNAPSHOT,
		SourceType:              "poll",
		CollectionStartUnixNano: started.UnixNano(),
	}
	metadata := batch.GetMetadata()
	complete := table.complete
	metadata.EnumerationComplete = &complete
	metadata.Limitations = s.limitations()
	metadata.Partial = len(metadata.GetLimitations()) != 0
	if metadata.GetPartial() {
		batch.SyncState = v1.SyncState_PARTIAL
	}
	if s.cpuBaseline != 0 {
		metadata.Limitations = append(
			metadata.GetLimitations(),
			fmt.Sprintf("cpu_cores baseline unavailable: %d", s.cpuBaseline),
		)
	}
	ended := p.now()
	batch.CollectionEndUnixNano, metadata.ObservedUnixNano = ended.UnixNano(), ended.UnixNano()
	return batch, nil
}

// keepSamples keeps a collection's CPU samples for the next rates. A
// complete unfiltered collection replaces them all, so processes that exited
// go. A filtered or incomplete one updates only what it read and keeps the
// samples of every other process with their own times; a complete PID
// selection also drops the PID's ended lifetimes. Samples no rate can use any
// more are dropped, and at most maxCPUSamples are kept.
func (p *probe) keepSamples(table *processTable, pid uint32, subtree string) {
	if pid == 0 && subtree == "" && table.complete {
		p.previous = table.samples
		return
	}
	if p.previous == nil {
		p.previous = make(map[string]cpuHistory, len(table.samples))
	}
	now := p.now()
	for id, history := range p.previous {
		switch {
		case now.Sub(history.latest.when) > maxCPUInterval || pid != 0 && subtree == "" && table.complete && history.latest.pid == pid:
			delete(p.previous, id)
		case history.hasEarlier && now.Sub(history.earlier.when) > maxCPUInterval:
			history.hasEarlier = false
			p.previous[id] = history
		}
	}
	for id, history := range table.samples {
		if _, known := p.previous[id]; known || len(p.previous) < maxCPULifetimes {
			p.previous[id] = history
		}
	}
}

func (s *scan) stat(root *os.Root) (processStat, error) {
	data, err := s.read(root, "stat", maxStatBytes)
	if err != nil {
		return processStat{}, err
	}
	return parseStat(data)
}

func (s *scan) parent(proc *os.Root, identity facts, child *processStat) (*v1.ProcessRef, error) {
	root, err := proc.OpenRoot(strconv.FormatUint(uint64(child.parent), 10))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	first, err := s.stat(root)
	if err != nil {
		return nil, err
	}
	last, err := s.stat(root)
	if err != nil {
		return nil, err
	}
	if first.pid != child.parent || last.pid != first.pid || first.start != last.start ||
		last.start > child.start {
		return nil, errChanged
	}
	return &v1.ProcessRef{
		HostId:     identity.host,
		BootId:     identity.boot,
		Namespace:  identity.namespace,
		Pid:        last.pid,
		StartToken: last.start,
	}, nil
}

func (s *scan) process(proc *os.Root, identity facts, pid uint32, fields fieldSet) (*v1.Record, cpuSample, error) {
	var sample cpuSample
	root, err := proc.OpenRoot(strconv.FormatUint(uint64(pid), 10))
	if err != nil {
		return nil, sample, err
	}
	defer root.Close()
	return s.processAt(root, proc, identity, pid, fields)
}

func (s *scan) processAt(
	root, proc *os.Root,
	identity facts,
	pid uint32,
	fields fieldSet,
) (*v1.Record, cpuSample, error) {
	var sample cpuSample
	first, err := s.stat(root)
	if err != nil {
		return nil, sample, err
	}
	if first.pid != pid {
		return nil, sample, errChanged
	}
	value := &v1.Process{}
	if fields.subtree != "" {
		// Membership is read before anything else of an unselected process,
		// and within the lifetime the stat reads below verify.
		if value.Cgroup, err = s.cgroup(root); err != nil {
			return nil, sample, err
		}
		if !linuxcgroup.InSubtree(value.GetCgroup(), fields.subtree) {
			return nil, sample, errNotSelected
		}
		fields.cgroup = false
	}
	s.enrich(root, value, fields)
	var parentErr error
	if first.parent != 0 {
		value.Parent, parentErr = s.parent(proc, identity, &first)
	}
	last, err := s.stat(root)
	if err != nil {
		return nil, sample, err
	}
	if last.pid != pid || last.start != first.start {
		return nil, sample, errChanged
	}
	if last.parent != first.parent {
		value.Parent = nil
		parentErr = errChanged
	}
	if parentErr != nil {
		s.parentMissing++
		s.issue(parentErr)
	}
	value.Ref = &v1.ProcessRef{
		HostId:     identity.host,
		BootId:     identity.boot,
		Namespace:  identity.namespace,
		Pid:        pid,
		StartToken: last.start,
	}
	if err = s.fillStats(value, &last, identity.bootNS); err != nil {
		return nil, sample, err
	}
	sample = cpuSample{user: value.GetCpuUserNs(), system: value.GetCpuSystemNs(), when: s.p.now(), pid: pid}
	id := resourceid.Process(value.GetRef())
	return &v1.Record{Id: id, Value: &v1.Record_Process{Process: value}}, sample, nil
}

func nativeError(ctx context.Context, err error, operation string) error {
	if ctx.Err() != nil {
		return contextError(ctx)
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, fs.ErrPermission), errors.Is(err, unix.EPERM):
		code = v1.Code_PERMISSION_DENIED
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ESRCH):
		code = v1.Code_RESOURCE_GONE
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EOPNOTSUPP), errors.Is(err, errProcPIDNamespace):
		code = v1.Code_UNSUPPORTED
	case errors.Is(err, unix.EMFILE),
		errors.Is(err, unix.ENFILE),
		errors.Is(err, unix.ENOMEM),
		errors.Is(err, errLimit):
		code = v1.Code_RESOURCE_EXHAUSTED
	case errors.Is(err, errChanged):
		code = v1.Code_STALE_IDENTITY
	}
	return extension.Status(code, "Cannot %s: %s", operation, code.String())
}
