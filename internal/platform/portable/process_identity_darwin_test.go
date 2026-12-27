//go:build darwin

//nolint:testpackage // Native process snapshots require private Darwin ABI fixtures.
package portable

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const darwinTestPrefix = "ActivityIdentity"

func TestDarwinProcessNamesUseVerifiedBasenames(t *testing.T) {
	t.Parallel()
	fixture := newDarwinIdentityFixture(
		"ActivityIdentityShared-Reader", "ActivityIdentityShared-Writer",
		darwinTestPrefix, "abcdefghijklmnoé-worker", "short", "abcdefghijklmnoñ-denied",
		"ActivityIdentityUnverified",
	)
	denied := fixture.rows[5].Proc.P_pid
	fixture.paths[denied] = ""
	unverified := fixture.rows[6].Proc.P_pid
	fixture.images[unverified].uniqueID = 0

	for range 2 {
		rows := fixture.collect(t, nil)
		want := []string{
			"ActivityIdentityShared-Reader", "ActivityIdentityShared-Writer",
			darwinTestPrefix, "abcdefghijklmnoé-worker", "short", "abcdefghijklmno\uFFFD",
			darwinTestPrefix,
		}
		for i, name := range want {
			entry := rows[fixture.rows[i].Proc.P_pid]
			if entry.GetName() != name || entry.Executable != nil {
				t.Fatalf("row %d: name %q, executable %q; want %q and no path",
					i, entry.GetName(), entry.GetExecutable(), name)
			}
		}
	}
	short := fixture.rows[4].Proc.P_pid
	if fixture.pathReads[short] != 0 || fixture.imageReads[short] != 0 {
		t.Fatal("short, unrequested name required executable inspection")
	}
	if fixture.pathReads[unverified] != 0 {
		t.Fatal("read an executable path without native image proof")
	}
	for _, i := range []int{0, 1, 2, 3, 5} {
		if reads := fixture.pathReads[fixture.rows[i].Proc.P_pid]; reads != 1 {
			t.Fatalf("row %d: path read %d times, want once across unchanged snapshots", i, reads)
		}
	}

	// An explicit path read still reports the current path, not the path cached for a name.
	reader := fixture.rows[0].Proc.P_pid
	fixture.paths[reader] = "/moved/ActivityIdentityShared-Reader"
	rows := fixture.collect(t, &v1.Request{Fields: []string{"executable"}})
	if rows[reader].GetName() != "ActivityIdentityShared-Reader" ||
		rows[reader].GetExecutable() != fixture.paths[reader] {
		t.Fatalf("explicit executable changed name or reused stale path: %v", rows[reader])
	}
	if rows[denied].Executable != nil {
		t.Fatal("an explicitly requested but denied path was emitted")
	}
}

func TestDarwinProcessNameTracksImageAndLifetime(t *testing.T) {
	t.Parallel()
	fixture := newDarwinIdentityFixture("ActivityIdentityShared-Reader")
	pid := fixture.rows[0].Proc.P_pid
	first := fixture.collect(t, nil)[pid]
	fixture.images[pid].version++
	fixture.paths[pid] = "/private/ActivityIdentityShared-Writer"
	second := fixture.collect(t, nil)[pid]
	if second.GetName() != "ActivityIdentityShared-Writer" ||
		second.GetRef().GetStartToken() != first.GetRef().GetStartToken() {
		t.Fatalf("exec changed lifetime or kept old image name: %v", second)
	}

	// The PID is reused after enumeration, before executable enrichment.
	fixture.current[pid].Proc.P_starttime.Sec++
	fixture.images[pid].uniqueID++
	fixture.paths[pid] = "/private/ActivityIdentityReplacement"
	if rows := fixture.collect(t, nil); rows[pid] != nil {
		t.Fatalf("replacement path was attached to the old lifetime: %v", rows[pid])
	}
	fixture.rows[0] = *fixture.current[pid]
	third := fixture.collect(t, nil)[pid]
	if third.GetName() != "ActivityIdentityReplacement" ||
		third.GetRef().GetStartToken() == first.GetRef().GetStartToken() {
		t.Fatalf("PID reuse kept old name or lifetime: %v", third)
	}
}

func TestDarwinProcessNameRejectsPathReadAcrossExec(t *testing.T) {
	t.Parallel()
	fixture := newDarwinIdentityFixture("ActivityIdentityShared-Reader")
	pid := fixture.rows[0].Proc.P_pid
	nativePath := fixture.api.pidpath
	fixture.api.pidpath = func(pid int32, out unsafe.Pointer, size uint32) int32 {
		read := nativePath(pid, out, size)
		fixture.images[pid].version++
		return read
	}
	if got := fixture.collect(t, nil)[pid].GetName(); got != darwinTestPrefix {
		t.Fatalf("path read across exec produced an unverified name: %q", got)
	}
	fixture.api.pidpath = nativePath
	fixture.paths[pid] = "/private/ActivityIdentityShared-Writer"
	if got := fixture.collect(t, nil)[pid].GetName(); got != "ActivityIdentityShared-Writer" {
		t.Fatalf("exec race poisoned next image lookup: %q", got)
	}
}

func TestDarwinProcessImageChangesOnNativeExec(t *testing.T) {
	t.Parallel()
	api, err := loadDarwin()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c",
		`printf 'before\n'; read -r line; exec /bin/sh -c 'printf "after\n"; read -r line'`)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = input.Close()
		_ = cmd.Wait()
	}()
	stream := bufio.NewScanner(output)
	if !stream.Scan() || stream.Text() != "before" {
		t.Fatalf("child did not reach first image: %q (%v)", stream.Text(), stream.Err())
	}
	pid := int32(cmd.Process.Pid)
	firstToken, err := api.processToken(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	first := api.darwinProcessImage(pid)
	if _, writeErr := fmt.Fprintln(input, "exec"); writeErr != nil {
		t.Fatal(writeErr)
	}
	if !stream.Scan() || stream.Text() != "after" {
		t.Fatalf("child did not reach second image: %q (%v)", stream.Text(), stream.Err())
	}
	secondToken, err := api.processToken(ctx, pid)
	if err != nil {
		t.Fatal(err)
	}
	second := api.darwinProcessImage(pid)
	if first == (darwinProcessImage{}) || second.uniqueID != first.uniqueID ||
		second.version == first.version || firstToken != secondToken {
		t.Fatalf("exec of same binary: images %v and %v, lifetime tokens %d and %d",
			first, second, firstToken, secondToken)
	}
}

func TestDarwinProcessNameCacheKeepsLiveEntriesAtCapacity(t *testing.T) {
	t.Parallel()
	fixture := newDarwinIdentityFixture("ActivityIdentityShared-Reader", "ActivityIdentityShared-Writer")
	reader, writer := fixture.rows[0].Proc.P_pid, fixture.rows[1].Proc.P_pid
	fixture.api.resolveDarwinExecutable(reader, *fixture.images[reader])
	for pid := range int32(maxDarwinExecutableIdentities - 1) {
		fixture.api.executables.entries[pid+writer+1] = darwinCachedExecutable{}
	}
	if got := fixture.api.resolveDarwinExecutable(writer, *fixture.images[writer]); got.path != "" {
		t.Fatal("a new executable displaced a live entry at capacity")
	}
	cached := fixture.api.resolveDarwinExecutable(reader, *fixture.images[reader])
	if cached.name != "ActivityIdentityShared-Reader" {
		t.Fatalf("existing executable was lost at capacity: %q", cached.name)
	}
	rows := fixture.collect(t, nil)
	if rows[writer].GetName() != "ActivityIdentityShared-Writer" || fixture.pathReads[reader] != 1 {
		t.Fatalf("dead entries blocked admission or forced a fresh read of the live entry: %v", rows[writer])
	}
}

func TestDarwinProcessNameCacheSharesConcurrentLookup(t *testing.T) {
	t.Parallel()
	const name = "ActivityIdentityShared-Reader"
	fixture := newDarwinIdentityFixture(name)
	pid := fixture.rows[0].Proc.P_pid
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			if got := fixture.api.resolveDarwinExecutable(pid, fixture.api.darwinProcessImage(pid)); got.name != name {
				t.Errorf("concurrent name %q, want %q", got.name, name)
			}
		})
	}
	readers.Wait()
	if reads := fixture.pathReads[pid]; reads != 1 {
		t.Fatalf("concurrent readers made %d path reads, want 1", reads)
	}
}

func BenchmarkDarwinProcessNameWarm(b *testing.B) {
	api, err := loadDarwin()
	if err != nil {
		b.Fatal(err)
	}
	pid := int32(os.Getpid())
	if got := api.resolveDarwinExecutable(pid, api.darwinProcessImage(pid)); got.name == "" {
		b.Fatal("could not prime native process name cache")
	}
	b.ReportAllocs()
	for b.Loop() {
		api.resolveDarwinExecutable(pid, api.darwinProcessImage(pid))
	}
}

type darwinIdentityFixture struct {
	api        *darwinAPI
	rows       []unix.KinfoProc
	current    map[int32]*unix.KinfoProc
	images     map[int32]*darwinProcessImage
	paths      map[int32]string
	pathReads  map[int32]int
	imageReads map[int32]int
}

func newDarwinIdentityFixture(names ...string) *darwinIdentityFixture {
	fixture := &darwinIdentityFixture{
		rows: make([]unix.KinfoProc, len(names)), current: make(map[int32]*unix.KinfoProc, len(names)),
		images: make(map[int32]*darwinProcessImage, len(names)), paths: make(map[int32]string, len(names)),
		pathReads: make(map[int32]int), imageReads: make(map[int32]int),
	}
	const firstPID = 100
	for i, name := range names {
		info := &fixture.rows[i]
		pid := int32(firstPID + i)
		info.Proc.P_pid = pid
		info.Proc.P_starttime.Sec = int64(pid)
		copy(info.Proc.P_comm[:darwinCommLimit], name)
		current := *info
		fixture.current[pid] = &current
		fixture.images[pid] = &darwinProcessImage{uniqueID: uint64(pid), version: pid}
		fixture.paths[pid] = "/private/" + name
	}
	var errno int32
	fixture.api = &darwinAPI{
		errno:  func() *int32 { return &errno },
		sysctl: fixture.sysctl,
		sysctlbyname: func(_ string, out unsafe.Pointer, _ *uintptr, _ unsafe.Pointer, _ uintptr) int32 {
			*(*uint64)(out) = 24000000
			return 0
		},
		pidinfo: func(pid int32, flavor int32, _ uint64, out unsafe.Pointer, size int32) int32 {
			if flavor == darwinPIDUniqueIdentifierInfo {
				fixture.imageReads[pid]++
				info := (*darwinUniqueIdentifierInfo)(out)
				info.uniqueID, info.version = fixture.images[pid].uniqueID, fixture.images[pid].version
			}
			return size
		},
		pidpath: func(pid int32, out unsafe.Pointer, size uint32) int32 {
			fixture.pathReads[pid]++
			path := fixture.paths[pid]
			if path == "" {
				errno = int32(unix.EACCES)
				return 0
			}
			return int32(copy(unsafe.Slice((*byte)(out), size), path))
		},
	}
	return fixture
}

func (f *darwinIdentityFixture) sysctl(mib *int32, count uint32, out unsafe.Pointer, size *uintptr, _ unsafe.Pointer,
	_ uintptr,
) int32 {
	const pidMIBLength = 4
	if count == pidMIBLength {
		pid := unsafe.Slice(mib, count)[pidMIBLength-1]
		*(*unix.KinfoProc)(out) = *f.current[pid]
		return 0
	}
	*size = uintptr(len(f.rows)) * unsafe.Sizeof(unix.KinfoProc{})
	if out != nil {
		copy(unsafe.Slice((*unix.KinfoProc)(out), len(f.rows)), f.rows)
	}
	return 0
}

func (f *darwinIdentityFixture) collect(t *testing.T, request *v1.Request) map[int32]*v1.Process {
	t.Helper()
	var notes limitations
	records, err := f.api.processes(t.Context(), nativeIdentity{}, request, &notes, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[int32]*v1.Process, len(records))
	for _, record := range records {
		entry := record.GetProcess()
		rows[int32(entry.GetRef().GetPid())] = entry
	}
	return rows
}
