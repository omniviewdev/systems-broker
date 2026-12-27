//go:build linux

package linuxprocess //nolint:testpackage // Pinned procfs, clock, and CPU-cache fixtures require private hooks.

import (
	"context"
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const fixtureHost = "0123456789abcdef0123456789abcdef"
const fixtureBoot = "01234567-89ab-cdef-0123-456789abcdef"
const fixtureNamespace = "pid:[4026531836]"

func fixtureWrite(t testing.TB, root, path, value string) {
	t.Helper()
	path = filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0600); err != nil {
		t.Fatal(err)
	}
}

func fixtureLink(t testing.TB, root, path, target string) {
	t.Helper()
	path = filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func fixtureProcess(t testing.TB, root string, pid uint32, start uint64) {
	t.Helper()
	prefix := "proc/" + strconv.FormatUint(uint64(pid), 10) + "/"
	fixtureWrite(t, root, prefix+"stat", statFixture(pid, 0, "worker (poll))(", start, 151, 29, 5))
	fixtureWrite(t, root, prefix+"status", "Name:\tworker\nUid:\t1000\t1001\t1002\t1003\nGid:\t20\t21\t22\t23\n")
}

func fixtureProbe(t testing.TB, pids ...uint32) (*probe, string) {
	t.Helper()
	root := t.TempDir()
	fixtureWrite(t, root, "etc/machine-id", fixtureHost+"\n")
	fixtureWrite(t, root, "proc/sys/kernel/random/boot_id", fixtureBoot+"\n")
	fixtureWrite(t, root, "proc/stat", "cpu 1 2 3 4\nbtime 1700000000\nprocesses 4\n")
	fixtureWrite(t, root, "proc/self/status", "NSpid:\t"+strconv.Itoa(os.Getpid())+"\n")
	fixtureWrite(t, root, "proc/self/mountinfo", "31 22 0:28 / /proc rw,nosuid,nodev,noexec - proc proc rw\n")
	fixtureLink(t, root, "proc/self/ns/pid", fixtureNamespace)
	for _, pid := range pids {
		fixtureProcess(t, root, pid, uint64(pid)*10)
	}
	p := NewAt(root).(*probe)
	// Fixture units are explicit and independent of the test runner's page size.
	p.hz, p.page, p.clockErr = 100, 4096, nil
	return p, root
}

func mustCollect(t testing.TB, p *probe, fields ...string) *v1.Batch {
	t.Helper()
	batch, err := p.Collect(t.Context(), requestWithFields(fields...))
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func processRecord(t testing.TB, batch *v1.Batch, pid uint32) *v1.Record {
	t.Helper()
	for _, record := range batch.GetRecords() {
		if record.GetProcess().GetRef().GetPid() == pid {
			return record
		}
	}
	t.Fatalf("PID %d absent from %d records", pid, len(batch.GetRecords()))
	return nil
}

func requireCode(t testing.TB, err error, code v1.Code) {
	t.Helper()
	var status *extension.Error
	if !errors.As(err, &status) || status.Code != code {
		t.Fatalf("error=%v; want %s", err, code)
	}
}

func TestCollectBasicStableReference(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42, 10)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 10, "worker (poll))(", 420, 151, 29, 5))
	batch := mustCollect(t, p)
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("complete native scan lost membership proof: %v", batch.GetMetadata())
	}
	if len(batch.GetRecords()) != 2 || batch.GetRecords()[0].GetProcess().GetRef().GetPid() != 10 {
		t.Fatalf("unstable ordering: %v", batch.GetRecords())
	}
	record := processRecord(t, batch, 42)
	value := record.GetProcess()
	wantID := fixtureHost + "/" + fixtureBoot + "/" + fixtureNamespace + "/42/420"
	if record.GetId() != wantID || value.GetRef().GetHostId() != fixtureHost ||
		value.GetRef().GetBootId() != fixtureBoot || value.GetRef().GetNamespace() != fixtureNamespace {
		t.Fatalf("bad reference: %v", record)
	}
	if value.GetParent() == nil || value.GetParent().GetPid() != 10 || value.GetParent().GetStartToken() != 100 ||
		value.GetParent().GetNamespace() != fixtureNamespace {
		t.Fatalf("bad parent: %v", value.GetParent())
	}
	if !proto.Equal(value.GetParent(), processRecord(t, batch, 10).GetProcess().GetRef()) {
		t.Fatal("parent reference differs from the verified parent record")
	}
	if value.CpuUserNs == nil || value.CpuSystemNs == nil || value.RssBytes == nil ||
		value.VirtualBytes == nil || value.Threads == nil {
		t.Fatalf("available stat counters lack presence: %v", value)
	}
	if value.GetCpuUserNs() != 1_510_000_000 || value.GetCpuSystemNs() != 290_000_000 ||
		value.GetRssBytes() != 20480 || value.GetVirtualBytes() != 81920 || value.GetThreads() != 3 ||
		value.GetStartUnixNano() != 1_700_000_004_200_000_000 {
		t.Fatalf("bad units: %v", value)
	}
	if value.GetUserId() != "1000" || value.GetGroupId() != "20" {
		t.Fatalf("UID/GID must be real credentials: %v", value)
	}
	if batch.GetMetadata().GetNamespace() != fixtureNamespace || batch.GetSourceType() != "poll" ||
		batch.GetMetadata().GetSource() != "linux/procfs" {
		t.Fatalf("bad metadata: %v", batch)
	}
}

func TestCollectPIDSelectorReturnsOnlyTarget(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 30, 42)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 10, "child", 420, 151, 29, 5))
	parentReads := 0
	p.readFile = func(ctx context.Context, dir *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if strings.HasSuffix(dir.Name(), "/30") {
			t.Fatal("PID selection inspected an unrelated process")
		}
		if strings.HasSuffix(dir.Name(), "/10") && name == "stat" {
			parentReads++
		}
		return readNative(ctx, dir, name, limit, buffer)
	}
	var consumer extension.Probe = p
	batch, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 42}})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() || parentReads != 2 {
		t.Fatalf("PID selection was not a bounded complete lookup: parents=%d batch=%v", parentReads, batch)
	}
	record := batch.GetRecords()[0]
	value := record.GetProcess()
	wantID := fixtureHost + "/" + fixtureBoot + "/" + fixtureNamespace + "/42/420"
	if record.GetId() != wantID || value.GetRef().GetPid() != 42 {
		t.Fatalf("PID selection changed the stable identity: %v", record)
	}
	wantParent := &v1.ProcessRef{
		HostId: fixtureHost, BootId: fixtureBoot, Namespace: fixtureNamespace, Pid: 10, StartToken: 100,
	}
	if !proto.Equal(value.GetParent(), wantParent) {
		t.Fatalf("PID selection lost the verified parent: %v", value.GetParent())
	}
}

func TestCollectPIDSelectorExitIsEmptyAndPrunesCPU(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 30, 42)
	var consumer extension.Probe = p
	request := &v1.Request{Fields: []string{"cpu_cores"}, Filter: &v1.Filter{Pid: 42}}
	first, err := consumer.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.GetRecords()) != 1 || len(p.previous) != 1 {
		t.Fatalf("PID selection retained unrelated CPU samples: %v", first)
	}
	if err = os.RemoveAll(filepath.Join(root, "proc/42")); err != nil {
		t.Fatal(err)
	}
	empty, err := consumer.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty.GetRecords()) != 0 || empty.GetMetadata().GetPartial() ||
		!empty.GetMetadata().GetEnumerationComplete() || len(p.previous) != 0 {
		t.Fatalf("absent selected PID did not produce an empty complete result: %v", empty)
	}
}

func TestCollectPIDSelectorUnavailableIsPartial(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, 42)
	p.readFile = func(ctx context.Context, root *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if strings.HasSuffix(root.Name(), "/42") && name == "stat" {
			return nil, &os.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return readNative(ctx, root, name, limit, buffer)
	}
	var consumer extension.Probe = p
	batch, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 42}})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
		batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("unavailable selected PID was treated as absent: %v", batch)
	}
}

func TestCollectPIDSelectorFieldFailureStillEnumerates(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, 42)
	var consumer extension.Probe = p
	request := &v1.Request{Fields: []string{"read_bytes"}, Filter: &v1.Filter{Pid: 42}}
	batch, err := consumer.Collect(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || !batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("field failure changed selected PID enumeration: %v", batch)
	}
}

func TestCollectRejectsUnsupportedFilters(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		filter *v1.Filter
	}{
		{name: "port", filter: &v1.Filter{Port: 80}},
		{name: "protocol", filter: &v1.Filter{Protocol: "tcp"}},
		{name: "address", filter: &v1.Filter{Address: "127.0.0.1"}},
		{name: "state", filter: &v1.Filter{State: "running"}},
		{name: "namespace", filter: &v1.Filter{Namespace: fixtureNamespace}},
		{name: "combined PID", filter: &v1.Filter{Pid: 42, Protocol: "tcp"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			consumer := NewAt(t.TempDir())
			batch, err := consumer.Collect(t.Context(), &v1.Request{Filter: test.filter})
			requireCode(t, err, v1.Code_INVALID_ARGUMENT)
			if batch != nil {
				t.Fatalf("unsupported filter returned records: %v", batch)
			}
		})
	}
}

// A cgroup subtree selects whole path components of the v2 line, read in the
// same verified lifetime as the record, and the record carries it as proof.
func TestCollectCgroupSubtreeSelectsWholeComponents(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 20, 30, 40, 50, 60)
	for pid, cgroup := range map[string]string{
		"10": "0::/lxc/201\n",
		"20": "0::/lxc/201/ns/user.slice\n",
		"30": "0::/lxc/2010\n",
		"40": "0::/lxc.monitor/201\n",
		"60": "12:pids:/lxc/201\n0::/system.slice/pve-container@201.service\n",
	} {
		fixtureWrite(t, root, "proc/"+pid+"/cgroup", cgroup)
	}
	statusReads := 0
	p.readFile = func(ctx context.Context, dir *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if name == "status" && (strings.HasSuffix(dir.Name(), "/30") || strings.HasSuffix(dir.Name(), "/40")) {
			statusReads++
		}
		return readNative(ctx, dir, name, limit, buffer)
	}
	var consumer extension.Probe = p
	batch, err := consumer.Collect(
		t.Context(),
		&v1.Request{Fields: []string{"cpu_cores"}, Filter: &v1.Filter{CgroupSubtree: "lxc/201"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 2 || statusReads != 0 {
		t.Fatalf("selection %v read %d unselected processes", batch.GetRecords(), statusReads)
	}
	for pid, want := range map[uint32]string{10: "0::/lxc/201", 20: "0::/lxc/201/ns/user.slice"} {
		if got := processRecord(t, batch, pid).GetProcess().GetCgroup(); got != want {
			t.Fatalf("PID %d carries cgroup %q, want %q", pid, got, want)
		}
	}
	// PID 50 has no cgroup file: its membership is unknown, so the selection is not complete.
	if !batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() || len(p.previous) != 2 {
		t.Fatalf("unknown membership was treated as absent: %v", batch.GetMetadata())
	}
	selected, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 20, CgroupSubtree: "lxc/201"}})
	if err != nil || len(selected.GetRecords()) != 1 || !selected.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("PID inside the subtree: %v %v", selected, err)
	}
	outside, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 30, CgroupSubtree: "lxc/201"}})
	if err != nil || len(outside.GetRecords()) != 0 || !outside.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("PID outside the subtree: %v %v", outside, err)
	}
	all, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{CgroupSubtree: "."}})
	if err != nil || len(all.GetRecords()) != 5 {
		t.Fatalf("the root subtree: %v %v", all, err)
	}
}

// A process whose PID is reused while its cgroup is read is never selected.
func TestCollectCgroupSubtreeRejectsAChangedLifetime(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	fixtureWrite(t, root, "proc/42/cgroup", "0::/qemu.slice/300.scope\n")
	changeFixtureOnSecondStat(t, p, root, true)
	batch, err := p.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{CgroupSubtree: "qemu.slice/300.scope"}})
	if err != nil || len(batch.GetRecords()) != 0 || batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("a reused PID was selected: %v %v", batch, err)
	}
}

func TestCollectRejectsInvalidCgroupSubtrees(t *testing.T) {
	t.Parallel()
	for _, subtree := range []string{"/lxc/201", "lxc/201/", "lxc//201", "lxc/../201", "./lxc", "lxc/\x00", "\xff", strings.Repeat("a", 1025)} {
		_, err := NewAt(t.TempDir()).Collect(t.Context(), &v1.Request{Filter: &v1.Filter{CgroupSubtree: subtree}})
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
}

// A live process that left the subtree is proved absent from the selection.
func TestConfirmAbsentCgroupSubtree(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 20)
	fixtureWrite(t, root, "proc/10/cgroup", "0::/lxc/201\n")
	fixtureWrite(t, root, "proc/20/cgroup", "0::/lxc/201/ns\n")
	request := &v1.Request{Filter: &v1.Filter{CgroupSubtree: "lxc/201"}}
	before, err := p.Collect(t.Context(), request)
	if err != nil || len(before.GetRecords()) != 2 {
		t.Fatalf("%v %v", before, err)
	}
	fixtureWrite(t, root, "proc/20/cgroup", "0::/system.slice\n")
	absent, err := p.ConfirmAbsent(t.Context(), request, before.GetRecords())
	if len(absent) != 1 || absent[0] != processRecord(t, before, 20).GetId() || err == nil {
		t.Fatalf("moved process not proved absent, or the staying one was: absent=%v err=%v", absent, err)
	}
}

func TestCollectPIDSelectorAbsentVisibilityIsIncomplete(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, mountinfo string }{
		{name: "restricted", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,hidepid=2\n"},
		{name: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, root := fixtureProbe(t, 30)
			if test.mountinfo == "" {
				if removeErr := os.Remove(filepath.Join(root, "proc/self/mountinfo")); removeErr != nil {
					t.Fatal(removeErr)
				}
			} else {
				fixtureWrite(t, root, "proc/self/mountinfo", test.mountinfo)
			}
			var consumer extension.Probe = p
			batch, err := consumer.Collect(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 42}})
			if err != nil {
				t.Fatal(err)
			}
			if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
				batch.GetMetadata().GetEnumerationComplete() {
				t.Fatalf("uncertain selected PID visibility was treated as absence: %v", batch)
			}
		})
	}
}

func TestCollectLazyEnrichmentAndImmutability(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 42)
	for _, pid := range []string{"10", "42"} {
		prefix := "proc/" + pid + "/"
		fixtureLink(t, root, prefix+"exe", "/usr/bin/worker (deleted)")
		fixtureWrite(t, root, prefix+"cmdline", "worker\x00--public-fixture\x00\x00")
		fixtureWrite(t, root, prefix+"io", "rchar: 999\nwchar: 999\nread_bytes: 0\nwrite_bytes: 8192\n")
		fixtureWrite(t, root, prefix+"cgroup", "0::/user.slice/workload\n2:cpu,cpuacct:/legacy\n")
	}
	reads := make(map[string]int)
	p.readFile = func(ctx context.Context, dir *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if name == "environ" {
			t.Fatal("environment must never be read")
		}
		reads[name]++
		return readNative(ctx, dir, name, limit, buffer)
	}
	base := mustCollect(t, p)
	frozen := proto.Clone(base).(*v1.Batch)
	value := processRecord(t, base, 42).GetProcess()
	if value.Executable != nil || value.GetArguments() != nil || value.ReadBytes != nil || value.WriteBytes != nil ||
		value.GetCgroup() != "" ||
		value.CpuCores != nil {
		t.Fatalf("eager enrichment: %v", value)
	}
	for _, path := range []string{"cmdline", "io", "cgroup"} {
		if reads[path] != 0 {
			t.Fatalf("eager read %s", path)
		}
	}
	zeroStat := strings.Fields(statFixture(42, 0, "worker", 420, 0, 0, 0))
	zeroStat[19] = "0" // stat field 20: thread count.
	zeroStat[22] = "0" // stat field 23: virtual bytes.
	fixtureWrite(t, root, "proc/42/stat", strings.Join(zeroStat, " ")+"\n")
	enriched := mustCollect(t, p, "executable", "arguments", "read_bytes", "write_bytes", "cgroup")
	value = processRecord(t, enriched, 42).GetProcess()
	if value.Executable == nil || value.GetExecutable() != "/usr/bin/worker (deleted)" ||
		len(value.GetArguments()) != 3 || value.GetArguments()[2] != "" ||
		value.ReadBytes == nil || value.GetReadBytes() != 0 ||
		value.WriteBytes == nil || value.GetWriteBytes() != 8192 ||
		value.GetCgroup() != "0::/user.slice/workload\n2:cpu,cpuacct:/legacy" {
		t.Fatalf("bad enrichment: %v", value)
	}
	assertProcessMetricIsolation(t, enriched)
	if enriched.GetMetadata().GetPartial() {
		t.Fatalf("unexpected partial: %v", enriched.GetMetadata().GetLimitations())
	}
	if !proto.Equal(base, frozen) {
		t.Fatal("later collection mutated an earlier batch")
	}
	onlyRead := processRecord(t, mustCollect(t, p, "read_bytes"), 42).GetProcess()
	if onlyRead.ReadBytes == nil || onlyRead.WriteBytes != nil {
		t.Fatal("I/O fields must preserve explicit selection")
	}
}

func TestCollectFailuresArePartial(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, path, content, field string
		remove                     bool
		records                    int
	}{
		{name: "missing stat", path: "stat", remove: true, records: 0},
		{name: "missing status", path: "status", remove: true, records: 1},
		{name: "malformed stat", path: "stat", content: "42 (broken) S", records: 0},
		{name: "malformed credentials", path: "status", content: "Uid: 0 0 0 0\nGid: nope\n", records: 1},
		{name: "missing executable", field: "executable", records: 1},
		{name: "malformed io", path: "io", content: "read_bytes: -1\nwrite_bytes: 8\n", field: "read_bytes", records: 1},
		{name: "malformed arguments", path: "cmdline", content: "unterminated", field: "arguments", records: 1},
		{name: "oversized arguments", path: "cmdline", content: strings.Repeat("x", maxFileBytes+1), field: "arguments", records: 1},
		{name: "too many arguments", path: "cmdline", content: strings.Repeat("\x00", maxProcessArguments+1), field: "arguments", records: 1},
		{name: "malformed cgroup", path: "cgroup", content: "0::relative\n", field: "cgroup", records: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, root := fixtureProbe(t, 42)
			applyFixtureFailure(t, root, test.path, test.content, test.remove)
			var fields []string
			if test.field != "" {
				fields = append(fields, test.field)
			}
			batch := mustCollect(t, p, fields...)
			if !batch.GetMetadata().GetPartial() || batch.GetSyncState() != v1.SyncState_PARTIAL ||
				len(batch.GetMetadata().GetLimitations()) == 0 || len(batch.GetRecords()) != test.records {
				t.Fatalf("failure not reported: %v", batch)
			}
			if batch.GetMetadata().GetEnumerationComplete() != (test.records == 1) {
				t.Fatalf("field caveat confused with omitted identity: %v", batch)
			}
			if test.path == "status" && test.records == 1 &&
				(batch.GetRecords()[0].GetProcess().GetUserId() != "" ||
					batch.GetRecords()[0].GetProcess().GetGroupId() != "") {
				t.Fatal("unavailable credentials must not become root")
			}
		})
	}
}

func applyFixtureFailure(t *testing.T, root, path, content string, remove bool) {
	t.Helper()
	if remove {
		if err := os.Remove(filepath.Join(root, "proc/42", path)); err != nil {
			t.Fatal(err)
		}
	} else if path != "" {
		fixtureWrite(t, root, "proc/42/"+path, content)
	}
}

func TestCollectPermissionDeniedDeterministic(t *testing.T) {
	t.Parallel()
	for _, deniedFile := range []string{"stat", "status", "io"} {
		t.Run(deniedFile, func(t *testing.T) {
			t.Parallel()
			p, _ := fixtureProbe(t, 42)
			p.readFile = func(ctx context.Context, root *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
				if strings.HasSuffix(root.Name(), "/42") && name == deniedFile {
					return nil, &os.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
				}
				return readNative(ctx, root, name, limit, buffer)
			}
			batch := mustCollect(t, p, "read_bytes")
			if !batch.GetMetadata().GetPartial() ||
				!strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), ";"), "permission denied") {
				t.Fatalf("missing permission report: %v", batch)
			}
			if batch.GetMetadata().GetEnumerationComplete() != (deniedFile != "stat") {
				t.Fatalf("permission failure lost membership distinction: %v", batch)
			}
			if deniedFile == "stat" && len(batch.GetRecords()) != 0 {
				t.Fatal("inaccessible stat produced a record")
			}
		})
	}
}

func TestCollectExitAndPIDReuse(t *testing.T) {
	t.Parallel()
	for _, reuse := range []bool{false, true} {
		t.Run("reuse="+strconv.FormatBool(reuse), func(t *testing.T) {
			t.Parallel()
			p, root := fixtureProbe(t, 42)
			oldID := processRecord(t, mustCollect(t, p), 42).GetId()
			changeFixtureOnSecondStat(t, p, root, reuse)
			batch := mustCollect(t, p)
			if len(batch.GetRecords()) != 0 || !batch.GetMetadata().GetPartial() ||
				batch.GetMetadata().GetEnumerationComplete() {
				t.Fatalf("raced lifetime accepted or treated as absence: %v", batch)
			}
			if reuse {
				p.readFile = readNative
				newID := processRecord(t, mustCollect(t, p), 42).GetId()
				if newID == oldID {
					t.Fatal("PID reuse retained identity")
				}
			}
		})
	}
}

func TestCollectExitWithUnrelatedFieldFailure(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 42)
	if err := os.Remove(filepath.Join(root, "proc/10/status")); err != nil {
		t.Fatal(err)
	}
	before := mustCollect(t, p)
	exitedID := processRecord(t, before, 42).GetId()
	if len(before.GetRecords()) != 2 || !before.GetMetadata().GetPartial() {
		t.Fatalf("field failure hid a present process: %v", before)
	}
	if err := os.RemoveAll(filepath.Join(root, "proc/42")); err != nil {
		t.Fatal(err)
	}
	after := mustCollect(t, p)
	if len(after.GetRecords()) != 1 || !after.GetMetadata().GetPartial() ||
		!after.GetMetadata().GetEnumerationComplete() || after.GetRecords()[0].GetId() == exitedID ||
		after.GetRecords()[0].GetProcess().GetRef().GetPid() != 10 {
		t.Fatalf("unrelated unavailable field prevented confirmed exit: %v", after)
	}
	absent, err := p.ConfirmAbsent(t.Context(), nil, []*v1.Record{processRecord(t, before, 42)})
	if err != nil || len(absent) != 1 || absent[0] != exitedID {
		t.Fatalf("missing visible PID lacked authoritative proof: absent=%v err=%v", absent, err)
	}
	if len(before.GetRecords()) != 2 || processRecord(t, before, 42).GetId() != exitedID {
		t.Fatal("later exit mutated the previous snapshot")
	}
}

func TestConfirmAbsentMixedLifetimes(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 42, 43, 44, 45)
	before := mustCollect(t, p, "cpu_cores")
	frozen := proto.Clone(before).(*v1.Batch)
	for _, path := range []string{"proc/42", "proc/44/stat"} {
		if err := os.RemoveAll(filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	fixtureWrite(t, root, "proc/43/stat", statFixture(43, 0, "replacement", 999, 0, 0, 1))
	p.readFile = func(ctx context.Context, dir *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if strings.HasSuffix(dir.Name(), "/10") && name == "stat" {
			return nil, &os.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return readNative(ctx, dir, name, limit, buffer)
	}
	current := mustCollect(t, p)
	if len(current.GetRecords()) != 2 || !current.GetMetadata().GetPartial() ||
		current.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("uncertain native identities incorrectly proved membership: %v", current)
	}
	if processRecord(t, current, 43).GetId() == processRecord(t, before, 43).GetId() ||
		processRecord(t, current, 45).GetId() != processRecord(t, before, 45).GetId() {
		t.Fatal("observed process lifetimes lost their identity")
	}
	absent, err := p.ConfirmAbsent(t.Context(), nil, before.GetRecords())
	if err == nil || len(absent) != 2 || absent[0] != processRecord(t, before, 42).GetId() ||
		absent[1] != processRecord(t, before, 43).GetId() {
		t.Fatalf("confirmed exits and unresolved identities lost separation: absent=%v err=%v", absent, err)
	}
	if len(p.previous) != 5 || !proto.Equal(before, frozen) {
		t.Fatal("membership proof mutated CPU samples or an immutable candidate")
	}
}

func TestConfirmAbsentRequiresKnownVisibilityForMissingPID(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, mountinfo string }{
		{name: "restricted", mountinfo: "31 22 0:28 / /proc rw - proc proc rw,hidepid=2\n"},
		{name: "unknown"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			p, root := fixtureProbe(t, 42)
			before := mustCollect(t, p)
			if err := os.RemoveAll(filepath.Join(root, "proc/42")); err != nil {
				t.Fatal(err)
			}
			if test.mountinfo == "" {
				if err := os.Remove(filepath.Join(root, "proc/self/mountinfo")); err != nil {
					t.Fatal(err)
				}
			} else {
				fixtureWrite(t, root, "proc/self/mountinfo", test.mountinfo)
			}
			requireUnknownAbsence(t, p, before.GetRecords())
			fixtureProcess(t, root, 42, 999)
			requireSingleAbsenceProof(t, p, before.GetRecords()[0])
		})
	}
}

func requireUnknownAbsence(t testing.TB, p *probe, candidates []*v1.Record) {
	t.Helper()
	absent, err := p.ConfirmAbsent(t.Context(), nil, candidates)
	if err == nil || len(absent) != 0 {
		t.Fatalf("hidden PID confused with confirmed exit: absent=%v err=%v", absent, err)
	}
}

func requireSingleAbsenceProof(t testing.TB, p *probe, candidate *v1.Record) {
	t.Helper()
	absent, err := p.ConfirmAbsent(t.Context(), nil, []*v1.Record{candidate})
	if err != nil || len(absent) != 1 || absent[0] != candidate.GetId() {
		t.Fatalf("different start token failed to prove old lifetime ended: absent=%v err=%v", absent, err)
	}
}

func TestConfirmAbsentPIDSelectionAndWholePassFailures(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 30, 42)
	before := mustCollect(t, p)
	absent, err := p.ConfirmAbsent(t.Context(), &v1.Request{Filter: &v1.Filter{Pid: 42}}, before.GetRecords())
	if err == nil || len(absent) != 1 || absent[0] != processRecord(t, before, 30).GetId() {
		t.Fatalf("PID selector and retained live row lost separation: absent=%v err=%v", absent, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	absent, err = p.ConfirmAbsent(ctx, nil, before.GetRecords())
	requireCode(t, err, v1.Code_CANCELLED)
	if len(absent) != 0 {
		t.Fatal("cancelled proof returned removals")
	}
	fixtureWrite(t, root, "proc/sys/kernel/random/boot_id", "invalid-boot-id\n")
	absent, err = p.ConfirmAbsent(t.Context(), nil, before.GetRecords())
	if err == nil || len(absent) != 0 {
		t.Fatalf("unverified host lifetime confirmed removals: absent=%v err=%v", absent, err)
	}
	fixtureWrite(t, root, "proc/sys/kernel/random/boot_id", "89abcdef-0123-4567-89ab-cdef01234567\n")
	absent, err = p.ConfirmAbsent(t.Context(), nil, before.GetRecords())
	if err != nil || len(absent) != 2 {
		t.Fatalf("verified new boot retained old query membership: absent=%v err=%v", absent, err)
	}
	p.root = filepath.Join(root, "missing-root")
	if absent, err = p.ConfirmAbsent(t.Context(), nil, nil); err != nil || len(absent) != 0 {
		t.Fatalf("empty proof inspected native state: absent=%v err=%v", absent, err)
	}
}

func changeFixtureOnSecondStat(t *testing.T, p *probe, root string, reuse bool) {
	t.Helper()
	reads := 0
	p.readFile = func(ctx context.Context, dir *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if strings.HasSuffix(dir.Name(), "/42") && name == "stat" {
			reads++
			if reads == 2 {
				changeFixtureLifetime(t, root, reuse)
			}
		}
		return readNative(ctx, dir, name, limit, buffer)
	}
}

func changeFixtureLifetime(t *testing.T, root string, reuse bool) {
	t.Helper()
	if reuse {
		fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "replacement", 999, 0, 0, 1))
	} else if err := os.Remove(filepath.Join(root, "proc/42/stat")); err != nil {
		t.Fatal(err)
	}
}

func TestCollectParentReuseRejected(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 42)
	fixtureWrite(t, root, "proc/10/stat", statFixture(10, 0, "reused parent", 500, 0, 0, 1))
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 10, "child", 420, 0, 0, 1))
	batch := mustCollect(t, p)
	child := processRecord(t, batch, 42).GetProcess()
	if child.GetParentPid() != 10 || child.GetParent() != nil || !batch.GetMetadata().GetPartial() {
		t.Fatalf("reused parent identity accepted: %v", batch)
	}
}

func TestCollectReparentPreservesLifetime(t *testing.T) {
	t.Parallel()
	p, fixtureRoot := fixtureProbe(t, 10, 11, 42)
	fixtureWrite(t, fixtureRoot, "proc/42/stat", statFixture(42, 10, "child", 420, 0, 0, 1))
	before := processRecord(t, mustCollect(t, p), 42)
	reads := 0
	p.readFile = func(ctx context.Context, root *os.Root, name string, limit int, buffer []byte) ([]byte, error) {
		if strings.HasSuffix(root.Name(), "/42") && name == "stat" {
			reads++
			if reads == 2 {
				fixtureWrite(t, fixtureRoot, "proc/42/stat", statFixture(42, 11, "child", 420, 0, 0, 1))
			}
		}
		return readNative(ctx, root, name, limit, buffer)
	}
	batch := mustCollect(t, p)
	child := processRecord(t, batch, 42)
	if child.GetId() != before.GetId() || child.GetProcess().GetParentPid() != 11 ||
		child.GetProcess().GetParent() != nil || !batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() {
		t.Fatalf("reparented child lost its lifetime or gained a stale parent: %v", batch)
	}
}

func TestCollectRejectsAncestorProcfsPIDView(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	pid := strconv.Itoa(os.Getpid())
	fixtureWrite(t, root, "proc/self/status", "NSpid:\t"+pid+"\t"+pid+"\n")
	batch, err := p.Collect(t.Context(), nil)
	requireCode(t, err, v1.Code_UNSUPPORTED)
	if batch != nil {
		t.Fatal("mismatched PID namespace emitted process references")
	}
}

// A filtered read updates only the samples of what it selected: a full read
// one interval after its own first read still measures every process, and
// each rate uses the times of its own two samples.
func TestCollectCPUFilteredReadsKeepOtherBaselines(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 10, 20, 30)
	fixtureWrite(t, root, "proc/10/cgroup", "0::/lxc/201\n")
	fixtureWrite(t, root, "proc/20/cgroup", "0::/system.slice\n")
	fixtureWrite(t, root, "proc/30/cgroup", "0::/system.slice\n")
	when := time.Now()
	p.now = func() time.Time { return when }
	collect := func(filter *v1.Filter) *v1.Batch {
		t.Helper()
		batch, err := p.Collect(t.Context(), &v1.Request{Fields: []string{"cpu_cores"}, Filter: filter})
		if err != nil {
			t.Fatal(err)
		}
		return batch
	}
	collect(nil)
	when = when.Add(500 * time.Millisecond)
	fixtureWrite(t, root, "proc/10/stat", statFixture(10, 0, "guest", 100, 201, 29, 5))
	if c := processRecord(t, collect(&v1.Filter{CgroupSubtree: "lxc/201"}), 10).GetProcess(); c.GetCpuCores() != 1 {
		t.Fatalf("filtered rate over its own 0.5 s: %v", c.CpuCores)
	}
	collect(&v1.Filter{Pid: 30})
	when = when.Add(500 * time.Millisecond)
	fixtureWrite(t, root, "proc/10/stat", statFixture(10, 0, "guest", 100, 251, 29, 5))
	fixtureWrite(t, root, "proc/20/stat", statFixture(20, 0, "busy", 200, 251, 29, 5))
	full := collect(nil)
	for pid, want := range map[uint32]float64{10: 1, 20: 1, 30: 0} {
		if c := processRecord(t, full, pid).GetProcess(); c.CpuCores == nil || c.GetCpuCores() != want {
			t.Errorf("PID %d after interleaved filtered reads: %v, want %v", pid, c.CpuCores, want)
		}
	}
	if slices.ContainsFunc(
		full.GetMetadata().GetLimitations(),
		func(l string) bool { return strings.HasPrefix(l, "cpu_cores") },
	) {
		t.Fatalf("baselines lost: %v", full.GetMetadata().GetLimitations())
	}
	// A read sooner than the shortest interval after the latest sample
	// measures against the earlier one, never over 10 ms, and keeps the
	// latest, so the next read still has a long enough interval.
	when = when.Add(10 * time.Millisecond)
	if c := processRecord(
		t,
		collect(&v1.Filter{Pid: 20}),
		20,
	).GetProcess(); c.CpuCores == nil ||
		math.Abs(c.GetCpuCores()-1/1.01) > 1e-9 {
		t.Fatalf("a rate 10 ms after the latest sample: %v, want 1 s of CPU over 1.01 s", c.CpuCores)
	}
	when = when.Add(490 * time.Millisecond)
	fixtureWrite(t, root, "proc/20/stat", statFixture(20, 0, "busy", 200, 301, 29, 5))
	if c := processRecord(t, collect(nil), 20).GetProcess(); c.CpuCores == nil || c.GetCpuCores() != 1 {
		t.Fatalf("rate after a too-early read: %v", c.CpuCores)
	}
	// Samples of processes no complete read can use any more are dropped.
	if err := os.RemoveAll(filepath.Join(root, "proc/30")); err != nil {
		t.Fatal(err)
	}
	collect(&v1.Filter{Pid: 30})
	if _, kept := p.previous[processRecord(t, full, 30).GetId()]; kept {
		t.Fatal("a selected process that exited kept its sample")
	}
	when = when.Add(31 * time.Second)
	collect(&v1.Filter{Pid: 10})
	if len(p.previous) != 1 {
		t.Fatalf("samples older than the longest interval kept: %d", len(p.previous))
	}
}

// A read just after another view's read measures against the older sample
// of each lifetime: the newest one at least minCPUInterval before it.
func TestCollectCPUBackToBackReadsUseTheOlderSample(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	when := time.Now()
	p.now = func() time.Time { return when }
	mustCollect(t, p, "cpu_cores") // A primes
	when = when.Add(time.Second)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "worker", 420, 251, 29, 5))
	mustCollect(t, p, "cpu_cores") // B primes, one second later
	when = when.Add(50 * time.Millisecond)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "worker", 420, 256, 29, 5))
	value := processRecord(t, mustCollect(t, p, "cpu_cores"), 42).GetProcess() // A reads at once
	if value.CpuCores == nil || value.GetCpuCores() != 1 {
		t.Fatalf("A's read 50 ms after B's: %v, want 1 over 1.05 s", value.CpuCores)
	}
	// A reader every 200 ms gets a rate from its third read on.
	when = when.Add(time.Minute)
	got := 0
	for range 6 {
		if processRecord(t, mustCollect(t, p, "cpu_cores"), 42).GetProcess().CpuCores != nil {
			got++
		}
		when = when.Add(200 * time.Millisecond)
	}
	if got != 4 {
		t.Fatalf("%d of 6 reads 200 ms apart had a rate, want 4", got)
	}
	if len(p.previous) != 1 {
		t.Fatalf("%d lifetimes kept", len(p.previous))
	}
}

func TestCollectCPUUsesMonotonicOneCoreDelta(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	when := time.Now()
	p.now = func() time.Time { return when }
	first := mustCollect(t, p, "cpu_cores")
	if processRecord(t, first, 42).GetProcess().CpuCores != nil || first.GetMetadata().GetPartial() {
		t.Fatalf("initial CPU baseline should be absent, not fabricated: %v", first)
	}
	when = when.Add(2 * time.Second)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "worker", 420, 351, 129, 5))
	second := mustCollect(t, p, "cpu_cores")
	value := processRecord(t, second, 42).GetProcess()
	if value.CpuCores == nil || value.GetCpuCores() != 1.5 {
		t.Fatalf("one-core usage=%v; want 1.5", value.CpuCores)
	}
	if processRecord(t, first, 42).GetProcess().CpuCores != nil {
		t.Fatal("sample cache mutated previous snapshot")
	}
	when = when.Add(time.Second)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "reset", 420, 1, 0, 5))
	reset := mustCollect(t, p, "cpu_cores")
	if processRecord(t, reset, 42).GetProcess().CpuCores != nil || !reset.GetMetadata().GetPartial() {
		t.Fatal("decreasing cumulative counters must not produce a rate")
	}
	when = when.Add(time.Second)
	fixtureWrite(t, root, "proc/42/stat", statFixture(42, 0, "replacement", 999, 10, 0, 5))
	reused := mustCollect(t, p, "cpu_cores")
	if processRecord(t, reused, 42).GetProcess().CpuCores != nil {
		t.Fatal("CPU delta crossed process lifetimes")
	}
	when = when.Add(31 * time.Second)
	if p := processRecord(t, mustCollect(t, p, "cpu_cores"), 42).GetProcess(); p.CpuCores != nil {
		t.Fatal("CPU delta crossed a stale sampling gap")
	}
	when = when.Add(time.Second)
	if p := processRecord(
		t,
		mustCollect(t, p, "cpu_cores"),
		42,
	).GetProcess(); p.CpuCores == nil ||
		p.GetCpuCores() != 0 {
		t.Fatal("measured idle process CPU not preserved")
	}
	if err := os.RemoveAll(filepath.Join(root, "proc/42")); err != nil {
		t.Fatal(err)
	}
	mustCollect(t, p, "cpu_cores")
	if len(p.previous) != 0 {
		t.Fatal("exited process CPU sample retained")
	}
}

func TestCollectIdentityAndVisibilityFailures(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	fixtureWrite(t, root, "proc/self/mountinfo", "31 22 0:28 / /proc rw - proc proc rw,hidepid=2\n")
	batch := mustCollect(t, p)
	if !batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() {
		t.Fatal("hidepid restrictions must not prove complete membership")
	}
	fixtureWrite(t, root, "etc/machine-id", "not-a-stable-host-id\n")
	if _, err := p.Collect(t.Context(), nil); err == nil {
		t.Fatal("missing stable host identity must not produce fabricated IDs")
	}
	if p.Capability(t.Context()).GetStatus() == v1.CapabilityStatus_AVAILABLE {
		t.Fatal("invalid stable identity advertised as available")
	}
}

func TestCollectFallbackMachineIDAndTraversal(t *testing.T) {
	t.Parallel()
	p, root := fixtureProbe(t, 42)
	if err := os.Remove(filepath.Join(root, "etc/machine-id")); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, root, "var/lib/dbus/machine-id", fixtureHost+"\n")
	fixtureWrite(t, root, "proc/not-a-pid/stat", "must not parse")
	fixtureWrite(t, root, "proc/042/stat", "must not parse")
	fixtureWrite(t, root, "proc/4294967296/stat", "must not parse")
	batch := mustCollect(t, p)
	if len(batch.GetRecords()) != 1 || batch.GetMetadata().GetPartial() {
		t.Fatalf("numeric entry validation failed: %v", batch)
	}
	outside := t.TempDir()
	if err := os.Remove(filepath.Join(root, "proc/42/status")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "status"), filepath.Join(root, "proc/42/status")); err != nil {
		t.Fatal(err)
	}
	batch = mustCollect(t, p)
	if !batch.GetMetadata().GetPartial() || processRecord(t, batch, 42).GetProcess().GetUserId() != "" {
		t.Fatal("proc file symlink escaped pinned process root")
	}
}

func TestCollectionCancellationAndByteBound(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, 42)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := p.Collect(ctx, nil)
	requireCode(t, err, v1.Code_CANCELLED)
	<-p.gate
	ctx, cancel = context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		_, collectErr := p.Collect(ctx, nil)
		result <- collectErr
	}()
	cancel()
	select {
	case collectErr := <-result:
		requireCode(t, collectErr, v1.Code_CANCELLED)
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation blocked behind another collection")
	}
	p.gate <- struct{}{}
	root, proc, err := p.openRoots()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	defer proc.Close()
	s := newScan(t.Context(), p)
	s.remaining = 8
	data, err := s.read(proc, "42/status", maxFileBytes)
	if !errors.Is(err, errLimit) || len(data) > 9 || s.remaining > 0 {
		t.Fatalf("read budget not enforced: bytes=%d remaining=%d err=%v", len(data), s.remaining, err)
	}
	if _, readErr := s.read(proc, "42/stat", maxFileBytes); !errors.Is(readErr, errLimit) {
		t.Fatal("read continued after collection budget exhausted")
	}
	table, err := s.table(proc, facts{}, fieldSet{}, 0, true)
	if err != nil || len(table.records) != 0 || table.complete {
		t.Fatalf("exhausted byte budget proved absence: table=%v err=%v", table, err)
	}
}

func BenchmarkSequentialScan(b *testing.B) {
	for _, count := range []int{16, 128, 1024} {
		b.Run(strconv.Itoa(count), func(b *testing.B) {
			pids := make([]uint32, count)
			for i := range pids {
				pids[i] = uint32(i + 10)
			}
			p, _ := fixtureProbe(b, pids...)
			b.ReportAllocs()
			var scanned *v1.Batch
			for b.Loop() {
				var err error
				scanned, err = p.Collect(b.Context(), nil)
				if err != nil {
					b.Fatal(err)
				}
			}
			if len(scanned.GetRecords()) != count {
				b.Fatalf("scanned %d processes; want %d", len(scanned.GetRecords()), count)
			}
		})
	}
}

func assertProcessMetricIsolation(t *testing.T, batch *v1.Batch) {
	t.Helper()
	zero := processRecord(t, batch, 42).GetProcess()
	if zero.CpuUserNs == nil || zero.CpuSystemNs == nil || zero.RssBytes == nil ||
		zero.VirtualBytes == nil || zero.Threads == nil ||
		zero.GetCpuUserNs() != 0 || zero.GetCpuSystemNs() != 0 || zero.GetRssBytes() != 0 ||
		zero.GetVirtualBytes() != 0 || zero.GetThreads() != 0 {
		t.Fatalf("measured zero stat counters became unavailable: %v", zero)
	}
	other := processRecord(t, batch, 10).GetProcess()
	if other.GetCpuUserNs() != 1_510_000_000 || other.GetCpuSystemNs() != 290_000_000 ||
		other.GetRssBytes() != 20480 || other.GetVirtualBytes() != 81920 || other.GetThreads() != 3 {
		t.Fatalf("stat counter storage leaked across records: %v", other)
	}
}
