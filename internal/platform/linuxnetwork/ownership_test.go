//nolint:testpackage // Private procfs fixtures exercise owner visibility, bounds, races, and inode reuse.
package linuxnetwork

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func testStat(pid uint32, start uint64, comm string) []byte {
	fields := make([]string, 20)
	fields[0] = "S"
	for i := range 18 {
		fields[i+1] = "0"
	}
	fields[19] = strconv.FormatUint(start, 10)
	return fmt.Appendf(nil, "%d (%s) %s\n", pid, comm, strings.Join(fields, " "))
}

func createTaskFixture(t testing.TB, dir string, tid uint32, namespace string, start uint64, inodes ...uint64) {
	t.Helper()
	for _, name := range []string{"fd", "ns"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "stat"), testStat(tid, start, "has ) a\nname"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"pid": "pid:[9]", "net": namespace} {
		if err := os.Symlink(target, filepath.Join(dir, "ns", name)); err != nil {
			t.Fatal(err)
		}
	}
	for i, inode := range inodes {
		if err := os.Symlink(fmt.Sprintf("socket:[%d]", inode), filepath.Join(dir, "fd", strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
}

func createProcessFixture(
	t testing.TB,
	root string,
	pid uint32,
	namespace string,
	start uint64,
	inodes ...uint64,
) string {
	t.Helper()
	dir := filepath.Join(root, strconv.FormatUint(uint64(pid), 10))
	createTaskFixture(t, dir, pid, namespace, start, inodes...)
	if err := os.MkdirAll(filepath.Join(dir, "task"), 0700); err != nil {
		t.Fatal(err)
	}
	// The leader's /task/PID view exposes the same files as /PID.
	if err := os.Symlink("..", filepath.Join(dir, "task", strconv.FormatUint(uint64(pid), 10))); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProcessFixtureLeaderTaskView(t *testing.T) {
	t.Parallel()
	dir := createProcessFixture(t, t.TempDir(), 100, "net:[42]", 1000, 99)
	task := filepath.Join(dir, "task", "100")
	leaderStat, err := os.Stat(filepath.Join(dir, "stat"))
	if err != nil {
		t.Fatal(err)
	}
	taskStat, err := os.Stat(filepath.Join(task, "stat"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(leaderStat, taskStat) {
		t.Fatal("leader task view must resolve to the containing process")
	}
	for path, expected := range map[string]string{
		filepath.Join(task, "ns", "net"): "net:[42]",
		filepath.Join(task, "fd", "0"):   "socket:[99]",
	} {
		actual, linkErr := os.Readlink(path)
		if linkErr != nil || actual != expected {
			t.Fatalf("leader task link %s = %q, want %q: %v", path, actual, expected, linkErr)
		}
	}
}

func testOwnershipLimits() ownershipLimits {
	return ownershipLimits{processes: 100, tasks: 100, fds: 1000, references: 1000}
}

func TestOwnershipFindsAllStableVisibleOwners(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	createProcessFixture(t, root, 200, "net:[42]", 2000, 99, 99)
	createProcessFixture(t, root, 100, "net:[42]", 1000, 99, 100)
	createProcessFixture(t, root, 300, "net:[43]", 3000, 99)
	result, err := scanOwners(
		t.Context(),
		root,
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}, 100: {}},
		testOwnershipLimits(),
	)
	if err != nil || !result.complete || len(result.issues.values) != 0 {
		t.Fatalf("owner scan: %+v %v", result, err)
	}
	if len(result.owners[99]) != 2 || result.owners[99][0].GetPid() != 100 || result.owners[99][1].GetPid() != 200 ||
		len(result.owners[100]) != 1 {
		t.Fatalf("shared owners were lost, duplicated, or crossed namespaces: %v", result.owners)
	}
	owner := result.owners[99][0]
	if owner.GetHostId() != "host" || owner.GetBootId() != "boot" || owner.GetNamespace() != "pid:[9]" ||
		owner.GetStartToken() != 1000 {
		t.Fatalf("incomplete stable process reference: %v", owner)
	}
	result, err = scanOwners(
		t.Context(),
		root,
		"net:[43]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}, 100: {}},
		testOwnershipLimits(),
	)
	if err != nil || !result.complete || len(result.issues.values) != 0 ||
		len(result.owners[99]) != 1 || result.owners[99][0].GetPid() != 300 || len(result.owners[100]) != 0 {
		t.Fatalf("reverse namespace scan leaked or lost socket owners: %+v %v", result, err)
	}
}

func TestOwnershipScansPrivateThreadTablesAndNamespaces(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := createProcessFixture(t, root, 100, "net:[43]", 1000, 99)
	createTaskFixture(t, filepath.Join(dir, "task", "101"), 101, "net:[42]", 1001, 100, 100)
	createTaskFixture(t, filepath.Join(dir, "task", "102"), 102, "net:[43]", 1002, 101)
	result, err := scanOwners(
		t.Context(),
		root,
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}, 100: {}, 101: {}},
		testOwnershipLimits(),
	)
	if err != nil || !result.complete || len(result.owners[99]) != 0 || len(result.owners[101]) != 0 ||
		len(result.owners[100]) != 1 {
		t.Fatalf("private thread ownership: %+v %v", result, err)
	}
	if owner := result.owners[100][0]; owner.GetPid() != 100 || owner.GetStartToken() != 1000 {
		t.Fatalf("thread reference must identify stable containing process: %v", owner)
	}
}

func TestOwnershipReportsMissingIdentityAndVisibility(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := createProcessFixture(t, root, 100, "net:[42]", 1000, 99)
	if err := os.Remove(filepath.Join(dir, "ns", "pid")); err != nil {
		t.Fatal(err)
	}
	result, err := scanOwners(
		t.Context(),
		root,
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}},
		testOwnershipLimits(),
	)
	if err != nil || result.complete || len(result.owners) != 0 || len(result.issues.values) == 0 {
		t.Fatalf("unreadable process identity was hidden: %+v %v", result, err)
	}
	result, err = scanOwners(
		t.Context(),
		root,
		"net:[42]",
		"",
		"boot",
		map[uint64]struct{}{99: {}},
		testOwnershipLimits(),
	)
	if err != nil || result.complete || len(result.owners) != 0 {
		t.Fatalf("owner reference fabricated without host identity: %+v %v", result, err)
	}
	result, err = scanOwners(
		t.Context(),
		filepath.Join(root, "missing"),
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}},
		testOwnershipLimits(),
	)
	if err != nil || result.complete || len(result.issues.values) == 0 {
		t.Fatalf("missing procfs was hidden: %+v %v", result, err)
	}
}

func TestOwnershipKeepsKnownOwnersWhenTaskVisibilityIsPartial(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := createProcessFixture(t, root, 100, "net:[42]", 1000, 99)
	private := filepath.Join(dir, "task", "101")
	createTaskFixture(t, private, 101, "net:[42]", 1001, 100)
	if err := os.Remove(filepath.Join(private, "ns", "net")); err != nil {
		t.Fatal(err)
	}
	result, err := scanOwners(
		t.Context(),
		root,
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}, 100: {}},
		testOwnershipLimits(),
	)
	if err != nil || result.complete || len(result.owners[99]) != 1 || len(result.owners[100]) != 0 {
		t.Fatalf("known partial owners were lost or unknown owners invented: %+v %v", result, err)
	}
}

func TestOwnershipBounds(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"processes", "tasks", "fds", "references"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			createProcessFixture(t, root, 100, "net:[42]", 1000, 99, 100)
			createProcessFixture(t, root, 200, "net:[42]", 2000, 99, 100)
			limits := testOwnershipLimits()
			switch kind {
			case "processes":
				limits.processes = 1
			case "tasks":
				limits.tasks = 1
			case "fds":
				limits.fds = 1
			case "references":
				limits.references = 1
			}
			result, err := scanOwners(
				t.Context(),
				root,
				"net:[42]",
				"host",
				"boot",
				map[uint64]struct{}{99: {}, 100: {}},
				limits,
			)
			if err != nil || result.complete || len(result.issues.values) == 0 {
				t.Fatalf("bound was not reported: %+v %v", result, err)
			}
			if kind == "references" || kind == "fds" {
				count := 0
				for _, owners := range result.owners {
					count += len(owners)
				}
				if count > 1 {
					t.Fatalf("owner bound exceeded: %d", count)
				}
			}
		})
	}
}

func TestOwnershipCancellation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	createProcessFixture(t, root, 100, "net:[42]", 1000, 99)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := scanOwners(
		ctx,
		root,
		"net:[42]",
		"host",
		"boot",
		map[uint64]struct{}{99: {}},
		testOwnershipLimits(),
	); !errors.Is(
		err,
		context.Canceled,
	) {
		t.Fatalf("cancellation ignored: %v", err)
	}
}

func TestOwnerAttachmentRejectsInodeReuse(t *testing.T) {
	t.Parallel()
	owner := &v1.ProcessRef{HostId: "host", BootId: "boot", Namespace: "pid:[9]", Pid: 100, StartToken: 1000}
	owners := ownershipResult{owners: map[uint64][]*v1.ProcessRef{99: {owner}}, complete: true}
	socket := &v1.Socket{Namespace: "net:[42]", Cookie: 10, Inode: 99}
	if !attachOwners(socket, owners, map[uint64]uint64{10: 99}) || !socket.GetOwnershipComplete() ||
		len(socket.GetOwners()) != 1 {
		t.Fatal("revalidated lifetime lost its owner")
	}
	if attachOwners(socket, owners, map[uint64]uint64{11: 99}) || socket.GetOwnershipComplete() ||
		len(socket.GetOwners()) != 0 {
		t.Fatal("reused inode attached another socket's process")
	}
	if attachOwners(socket, owners, map[uint64]uint64{10: 100}) {
		t.Fatal("changed inode accepted for a cookie")
	}
	owners.complete = false
	if !attachOwners(socket, owners, map[uint64]uint64{10: 99}) || socket.GetOwnershipComplete() ||
		len(socket.GetOwners()) != 1 {
		t.Fatal("known partial ownership was not retained honestly")
	}
	socket.Inode = 0
	if attachOwners(socket, owners, map[uint64]uint64{10: 0}) {
		t.Fatal("inode-less socket claimed complete ownership")
	}
}

func TestProcIdentityParsing(t *testing.T) {
	t.Parallel()
	if token, err := parseStartToken(
		testStat(123, 987654321, "contains ) ( parens\nand space"),
		123,
	); err != nil ||
		token != 987654321 {
		t.Fatalf("comm handling: %d %v", token, err)
	}
	for _, data := range [][]byte{
		nil, []byte("123 (bad) S"), testStat(124, 1, "wrong pid"),
		[]byte("123 (bad) S " + strings.Repeat("0 ", 18) + "18446744073709551616"),
	} {
		if _, err := parseStartToken(data, 123); err == nil {
			t.Fatalf("invalid stable identity accepted: %q", data)
		}
	}
	for _, value := range []string{
		"socket:[]", "socket:[0]", "socket:[-1]", "socket:[1/2]", "socket:[18446744073709551616]",
		"pipe:[1]", "socket:[1]junk",
	} {
		if _, ok := parseSocketLink(value); ok {
			t.Fatalf("invalid socket link accepted: %q", value)
		}
	}
	if inode, ok := parseSocketLink("socket:[123456]"); !ok || inode != 123456 {
		t.Fatalf("valid socket link rejected: %d %t", inode, ok)
	}
	if !validNamespace("net:[42]", "net") || validNamespace("net:[0]", "net") || validNamespace("pid:[42]", "net") ||
		validNamespace("net:[../42]", "net") {
		t.Fatal("namespace identity validation is incorrect")
	}
}

func FuzzProcOwnershipInputs(f *testing.F) {
	f.Add(testStat(123, 123456, "spaces ) and ( parentheses"))
	f.Add([]byte("socket:[123456]"))
	f.Add([]byte("net:[42]"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = parseStartToken(data, 123)
		_, _ = parseSocketLink(string(data))
		_ = validNamespace(string(data), "net")
	})
}

func BenchmarkParseProcessStartToken(b *testing.B) {
	data := testStat(123, 123456, "realistic comm")
	b.ReportAllocs()
	for b.Loop() {
		if _, err := parseStartToken(data, 123); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkOwnershipScan(b *testing.B) {
	root := b.TempDir()
	for i := range 32 {
		createProcessFixture(b, root, uint32(100+i), "net:[42]", uint64(1000+i), 99, 100, 101, 102)
	}
	targets := map[uint64]struct{}{99: {}, 100: {}, 101: {}, 102: {}}
	limits := ownershipLimits{processes: maxRecords, tasks: maxRecords, fds: maxFDEntries, references: maxOwnerRefs}
	b.ReportAllocs()
	for b.Loop() {
		result, err := scanOwners(b.Context(), root, "net:[42]", "host", "boot", targets, limits)
		if err != nil || !result.complete || len(result.owners[99]) != 32 {
			b.Fatalf("ownership scan: %+v %v", result, err)
		}
	}
}
