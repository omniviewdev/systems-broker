package bootstrap_test

// The kept broker, run through the real POSIX scripts against local processes
// (see hostile_linux_test.go for the node model and the hostile cases).
//
//	go test ./pkg/bootstrap/ -run Kept -v

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

func keptNames(t *testing.T, e *hostileEnv) []string {
	t.Helper()
	entries, err := os.ReadDir(e.cacheDir())
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func startKept(t *testing.T, e *hostileEnv, a *hostileArtifact) *bootstrap.Connection {
	t.Helper()
	conn, err := e.start(e.t.Context(), e.transport(), a)
	if err != nil {
		t.Fatal(err)
	}
	e.expectTag(conn, a)
	e.closeConnection(conn)
	return conn
}

// A start that moves to a newer broker moves its reference, and the version
// that no reference names goes in the same start.
func TestKeptOldVersionGoesWhenTheReferenceMoves(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	first := startKept(t, e, e.good)
	if first.Kept.Outcome != bootstrap.KeptStored || !first.Kept.ThisVersion {
		t.Fatalf("first start: %+v", first.Kept)
	}
	newer := e.artifact("newer", hostileSmallPayload)
	second := startKept(t, e, newer)
	if second.Kept.Outcome != bootstrap.KeptStored || second.Kept.OtherVersions != 0 {
		t.Fatalf("second start: %+v", second.Kept)
	}
	want := []string{".marker", "bin-" + newer.digest, "ref-" + hostileReference}
	if got := keptNames(t, e); !slices.Equal(got, want) {
		t.Fatalf("kept directory %v, want %v", got, want)
	}
	if again := startKept(
		t,
		e,
		newer,
	); again.Kept.Outcome != bootstrap.KeptReused || !again.Cached ||
		again.Uploaded != 0 {
		t.Fatalf("third start: %+v cached %v uploaded %d", again.Kept, again.Cached, again.Uploaded)
	}
	e.check()
}

// A copy that another installation's reference names stays; one that no live
// reference names goes. A reference expires only when the node's file time and
// the time the client wrote both say 30 days.
func TestKeptCopyOfAnotherReferenceStaysUntilBothClocksSayItIsOld(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	other := e.artifact("other", hostileSmallPayload)
	copyPath := filepath.Join(e.cacheDir(), "bin-"+other.digest)
	refPath := filepath.Join(e.cacheDir(), "ref-ffeeddccbbaa99887766554433221100")
	e.must(os.WriteFile(copyPath, other.data, 0o700))
	age := func(clientStamp int64, fileAge time.Duration) {
		e.must(
			os.WriteFile(refPath, []byte("SB_REF_V1 "+other.digest+" "+strconv.FormatInt(clientStamp, 10)+"\n"), 0o600),
		)
		old := time.Now().Add(-fileAge)
		e.must(os.Chtimes(refPath, old, old))
	}
	exists := func(path string) bool { _, err := os.Lstat(path); return err == nil }
	day := 24 * time.Hour
	// The client's time says long ago, the node's file time says now: it stays.
	age(1, 0)
	startKept(t, e, e.good)
	if !exists(copyPath) || !exists(refPath) {
		t.Fatal("a reference that only the client's clock called old was dropped")
	}
	// The node's file time says long ago, the client's time says now: it stays.
	age(time.Now().Unix(), 40*day)
	startKept(t, e, e.good)
	if !exists(copyPath) || !exists(refPath) {
		t.Fatal("a reference that only the node's clock called old was dropped")
	}
	// A written time far in the future cannot keep a reference alive for ever:
	// the node's file time alone judges it.
	age(time.Now().Unix()+10*365*int64(day/time.Second), 40*day)
	startKept(t, e, e.good)
	if exists(copyPath) || exists(refPath) {
		t.Fatal("a reference that claimed the far future kept its copy for ever")
	}
	// Both clocks say 30 days: gone, and so is the copy that it named.
	e.must(os.WriteFile(copyPath, other.data, 0o700))
	age(time.Now().Unix()-40*int64(day/time.Second), 40*day)
	startKept(t, e, e.good)
	if exists(copyPath) || exists(refPath) {
		t.Fatal("an old reference and its copy stayed")
	}
	e.check()
}

// A home without room keeps nothing and says why; the broker still runs.
func TestKeptNoRoomRunsFromTheSessionDirectory(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, &hostileChroot{size: "1m"})
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptNoSpace {
		t.Fatalf("kept %+v, want not stored for lack of space", conn.Kept)
	}
	e.check()
}

// With the option off a start does not touch the home: a copy that is still
// there is neither used, listed nor changed. CheckKept finds it, and RemoveKept
// removes it.
func TestKeptStartWithTheOptionOffLeavesTheHomeAlone(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	snapshot := func() string {
		var out strings.Builder
		entries, _ := os.ReadDir(e.cacheDir())
		for _, entry := range entries {
			info, _ := entry.Info()
			out.WriteString(entry.Name() + info.ModTime().String() + "|")
		}
		return out.String()
	}
	before := snapshot()
	e.options = func(o *bootstrap.ExecOptions) { o.Keep = bootstrap.KeepOptions{} }
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptOff || conn.Cached {
		t.Fatalf("kept %+v cached %v", conn.Kept, conn.Cached)
	}
	if snapshot() != before {
		t.Fatalf("the option off changed the directory: %v", keptNames(t, e))
	}
	listing, err := bootstrap.CheckKept(
		context.Background(),
		e.transport(),
		bootstrap.KeptQuery{Reference: hostileReference},
	)
	if err != nil || listing.Dir != bootstrap.KeptDirOK || len(listing.Copies) != 1 ||
		listing.Copies[0].SHA256 != e.good.digest || listing.Copies[0].Size != e.good.size {
		t.Fatalf("listing %+v, %v", listing, err)
	}
	removal, err := bootstrap.RemoveKept(context.Background(), e.transport(), bootstrap.KeptScopeAll,
		bootstrap.KeptQuery{Reference: hostileReference})
	if err != nil || removal.CopiesRemoved != 1 || removal.Left != 0 {
		t.Fatalf("removal %+v, %v", removal, err)
	}
	if _, err = os.Lstat(e.cacheDir()); err == nil {
		t.Fatal("the kept directory is still there")
	}
	e.check()
}

// A directory that is not ours is neither listed nor removed.
func TestKeptRemovalRefusesADirectoryWithoutOurMarker(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(os.Mkdir(e.cacheDir(), 0o700))
	precious := filepath.Join(e.cacheDir(), "precious")
	e.must(os.WriteFile(precious, []byte("not ours"), 0o600))
	removal, err := bootstrap.RemoveKept(context.Background(), e.transport(), bootstrap.KeptScopeAll,
		bootstrap.KeptQuery{Reference: hostileReference})
	if err != nil || removal.Dir != bootstrap.KeptDirUnsafe {
		t.Fatalf("removal %+v, %v", removal, err)
	}
	if _, err = os.Stat(precious); err != nil {
		t.Fatal("a file of a directory without our marker was removed")
	}
}

// shimDir is a node PATH in which the named tools run a script first. The
// script gets the real tool as $REAL.
func shimPath(t *testing.T, shims map[string]string) string {
	t.Helper()
	text := map[string]string{}
	for tool, script := range shims {
		found, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("no %s", tool)
		}
		text[tool] = "#!/bin/sh\nREAL=" + shellWord(found) + "\n" + script + "\nexec \"$REAL\" \"$@\"\n"
	}
	return nodePathWithout(t, text)
}

const keptOtherReference = "ffeeddccbbaa99887766554433221100"

func (e *hostileEnv) keptFile(name, data string, mode os.FileMode) string {
	path := filepath.Join(e.cacheDir(), name)
	e.must(os.WriteFile(path, []byte(data), mode))
	return path
}

func refText(digest string, stamp int64) string {
	return "SB_REF_V1 " + digest + " " + strconv.FormatInt(stamp, 10) + "\n"
}

// A start that was cut before it wrote the marker, or a removal that raced a
// start, leaves a directory without one. It is ours when every entry is a
// file of ours with an exact name form, and the marker is written again; with
// anything else in it, it stays untouched.
func TestKeptDirectoryWithoutAMarkerIsRepairedOnlyWhenAllOurs(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(os.Mkdir(e.cacheDir(), 0o700))
	e.keptFile("bin-"+e.good.digest, string(e.good.data), 0o700)
	e.keptFile("ref-"+keptOtherReference, refText(e.good.digest, time.Now().Unix()), 0o600)
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptReused {
		t.Fatalf("a directory of ours without a marker: %+v", conn.Kept)
	}
	if data, err := os.ReadFile(filepath.Join(e.cacheDir(), ".marker")); err != nil || string(data) != "SB_KEPT_V1\n" {
		t.Fatalf("marker %q: %v", data, err)
	}
	// A foreign file, a directory or a symlink among the entries: not ours.
	for name, build := range map[string]func(string) error{
		"notes":                         func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"ref-zzz":                       func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"bin-" + e.good.digest + ".bak": func(p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"subdir":                        func(p string) error { return os.Mkdir(p, 0o700) },
		"link":                          func(p string) error { return os.Symlink("/etc", p) },
	} {
		e2 := newUploadEnv(t, nil)
		e2.must(os.Mkdir(e2.cacheDir(), 0o700))
		e2.keptFile("bin-"+e2.good.digest, string(e2.good.data), 0o700)
		e2.must(build(filepath.Join(e2.cacheDir(), name)))
		conn = startKept(t, e2, e2.good)
		if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptUnsafe || conn.Cached {
			t.Errorf("%s: %+v cached %v", name, conn.Kept, conn.Cached)
		}
		if _, err := os.Lstat(filepath.Join(e2.cacheDir(), ".marker")); err == nil {
			t.Errorf("%s: a marker was written into a directory that is not ours", name)
		}
		if _, err := os.Lstat(filepath.Join(e2.cacheDir(), name)); err != nil {
			t.Errorf("%s: removed", name)
		}
	}
	e.check()
}

// A reference that cannot be written does not stop a copy that passes every
// check, and the report says that the copy is there. Nothing is pruned then.
func TestKeptValidCopyIsUsedWhenTheReferenceCannotBeWritten(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	other := e.artifact("other", hostileSmallPayload)
	otherBin := e.keptFile("bin-"+other.digest, string(other.data), 0o700)
	// No reference names the other version, so a prune would remove it.
	e.nodePath = shimPath(
		t,
		map[string]string{"mv": `case "$*" in *ref-*) echo "mv: No space left on device" >&2; exit 1;; esac`},
	)
	conn := startKept(t, e, e.good)
	if !conn.Cached || conn.Kept.Outcome != bootstrap.KeptReused || !conn.Kept.ThisVersion {
		t.Fatalf("cached %v kept %+v", conn.Cached, conn.Kept)
	}
	if _, err := os.Lstat(otherBin); err != nil {
		t.Fatal("a copy was pruned although this start's reference was not written")
	}
	// And a copy that is not there is uploaded, with the true reason and count.
	e2 := newUploadEnv(t, nil)
	e2.nodePath = shimPath(
		t,
		map[string]string{"mv": `case "$*" in *ref-*) echo "mv: No space left on device" >&2; exit 1;; esac`},
	)
	conn = startKept(t, e2, e2.good)
	if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptNoSpace ||
		conn.Kept.ThisVersion {
		t.Fatalf("kept %+v", conn.Kept)
	}
	e.check()
	e2.check()
}

// Reuse refreshes this installation's reference: a copy in daily use must not
// expire after 30 days.
func TestKeptReuseRefreshesTheLastUse(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	ref := e.keptFile("ref-"+hostileReference, refText(e.good.digest, 1), 0o600)
	old := time.Now().Add(-90 * 24 * time.Hour)
	e.must(os.Chtimes(ref, old, old))
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptReused {
		t.Fatalf("kept %+v", conn.Kept)
	}
	data, err := os.ReadFile(ref)
	info, _ := os.Stat(ref)
	if err != nil || string(data) == refText(e.good.digest, 1) || time.Since(info.ModTime()) > time.Minute {
		t.Fatalf("the reference was not refreshed: %q %v", data, err)
	}
	e.check()
}

// A reference exists as soon as a start sees a copy, also when the start is
// cut at the cache answer: the copy is never seen without its reference.
func TestKeptReferenceIsWrittenBeforeTheCopyIsUsed(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	tr := e.transport()
	tr.onLine = onceAt("SB1 CACHE", tr.drop)
	// Whether the cut reaches the client before the start is done is a race;
	// the reference is there either way.
	e.runOnce(tr, e.good)
	data, err := os.ReadFile(filepath.Join(e.cacheDir(), "ref-"+hostileReference))
	if err != nil || string(data[:len("SB_REF_V1 "+e.good.digest)]) != "SB_REF_V1 "+e.good.digest {
		t.Fatalf("reference %q: %v", data, err)
	}
	e.check()
}

// The prune lists the copies before the references. A start that publishes a
// copy and its reference between the two lists must not lose its copy.
func TestKeptPruneListsCopiesBeforeReferences(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	other := e.artifact("other", hostileSmallPayload)
	flag := filepath.Join(e.root, "published")
	// After the listing of references (not the list of old ones), another start publishes its copy and
	// its reference.
	script := `case "$*" in *-mtime*) ;; *ref-*)
    out=$("$REAL" "$@"); status=$?
    if [ ! -e ` + shellWord(flag) + ` ]; then
        : > ` + shellWord(flag) + `
        printf '%s' ` + shellWord(string(other.data)) + ` > bin-` + other.digest + `
        chmod 700 bin-` + other.digest + `
        printf 'SB_REF_V1 ` + other.digest + ` %s\n' "$(date +%s)" > ref-` + keptOtherReference + `
    fi
    [ -z "$out" ] || printf '%s\n' "$out"
    exit $status;;
esac`
	e.nodePath = shimPath(t, map[string]string{"find": script})
	startKept(t, e, e.good)
	if _, err := os.Lstat(filepath.Join(e.cacheDir(), "bin-"+other.digest)); err != nil {
		t.Fatal("a copy that another start had just published was pruned")
	}
	e.check()
}

// A reference of a format that this program does not know is never judged:
// it stays, and no copy is removed while it does.
func TestKeptNewerReferenceFormatBlocksPruning(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	other := e.artifact("other", hostileSmallPayload)
	otherBin := e.keptFile("bin-"+other.digest, string(other.data), 0o700)
	newer := e.keptFile("ref-"+keptOtherReference, "SB_REF_V2 something new\n", 0o600)
	old := time.Now().Add(-400 * 24 * time.Hour)
	e.must(os.Chtimes(newer, old, old))
	startKept(t, e, e.good)
	for _, p := range []string{otherBin, newer} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("%s was removed", filepath.Base(p))
		}
	}
	e.check()
}

// With hundreds of references the old versions still go, and fast.
func TestKeptManyReferencesStillPruneOldVersions(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	other := e.artifact("other", hostileSmallPayload)
	otherBin := e.keptFile("bin-"+other.digest, string(other.data), 0o700)
	old := time.Now().Add(-90 * 24 * time.Hour)
	for i := range 600 {
		ref := e.keptFile(fmt.Sprintf("ref-%032x", i+1), refText(other.digest, 1), 0o600)
		e.must(os.Chtimes(ref, old, old))
	}
	began := time.Now()
	startKept(t, e, e.good)
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("a start with 600 references took %s", took)
	}
	if _, err := os.Lstat(otherBin); err == nil {
		t.Error("an old version stayed because there were many references")
	}
	names := keptNames(t, e)
	if len(names) != 3 {
		t.Errorf("expired references stayed: %d names", len(names))
	}
	e.check()
}

// A reference name that is a symlink is replaced, not followed.
func TestKeptReferenceSymlinkIsNotFollowed(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	target := e.outsideDir("ref-target")
	e.must(os.Symlink(target, filepath.Join(e.cacheDir(), "ref-"+hostileReference)))
	startKept(t, e, e.good)
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatalf("the reference symlink was followed: %v", entries)
	}
	if info, err := os.Lstat(
		filepath.Join(e.cacheDir(), "ref-"+hostileReference),
	); err != nil ||
		!info.Mode().IsRegular() {
		t.Fatalf("the reference is %v: %v", info, err)
	}
	e.check()
}

// A step that dies without a word is not kept; it is never "option off".
func TestKeptCrashedStepIsNotReportedAsOff(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	e.nodePath = shimPath(t, map[string]string{"head": `case "$*" in *bin-*) kill -9 $PPID;; esac`})
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptNotStored {
		t.Fatalf("kept %+v", conn.Kept)
	}
	e.check()
}

// HOME unset, empty or relative keeps nothing, creates nothing and still runs
// the broker.
func TestKeptNeedsAnAbsoluteHome(t *testing.T) {
	t.Parallel()
	for _, home := range []string{"", "relative/home", "/"} {
		e := newUploadEnv(t, nil)
		e.homeEnv = &home
		conn := startKept(t, e, e.good)
		if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptNoHome {
			t.Errorf("HOME %q: %+v", home, conn.Kept)
		}
		if entries, _ := os.ReadDir(e.home); len(entries) != 0 {
			t.Errorf("HOME %q: the temporary home got %v", home, entries)
		}
		e.check()
	}
}

// A removal of everything never enters a directory: files and symlinks go by
// name, and a directory that is in the way (a mount point, or a directory that
// is not ours) stays and is counted.
func TestKeptRemovalOfAllNeverEntersADirectory(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.seedEntry(e.good.data, 0o700)
	foreign := filepath.Join(e.cacheDir(), "foreign")
	e.must(os.Mkdir(foreign, 0o700))
	inside := filepath.Join(foreign, "inside")
	e.must(os.WriteFile(inside, []byte("not ours"), 0o600))
	removal, err := bootstrap.RemoveKept(context.Background(), e.transport(), bootstrap.KeptScopeAll,
		bootstrap.KeptQuery{Reference: hostileReference})
	if err != nil || removal.Left != 1 || removal.CopiesRemoved != 1 {
		t.Fatalf("removal %+v, %v", removal, err)
	}
	if _, err = os.Stat(inside); err != nil {
		t.Fatal("a file inside a directory was removed")
	}
	if _, err = os.Lstat(filepath.Join(e.cacheDir(), "bin-"+e.good.digest)); err == nil {
		t.Fatal("the copy stayed")
	}
}

// A reference over 200 bytes is never read: a 100 MB one does not slow a
// start, and the node's file time alone expires it.
func TestKeptHugeReferenceIsNeverRead(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	huge := filepath.Join(e.cacheDir(), "ref-"+keptOtherReference)
	e.must(os.WriteFile(huge, nil, 0o600))
	e.must(os.Truncate(huge, 100<<20)) // sparse: 100 MB with no newline
	old := filepath.Join(e.cacheDir(), "ref-00000000000000000000000000000002")
	e.must(os.WriteFile(old, nil, 0o600))
	e.must(os.Truncate(old, 100<<20))
	past := time.Now().Add(-90 * 24 * time.Hour)
	e.must(os.Chtimes(old, past, past))
	began := time.Now()
	startKept(t, e, e.good)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("a start with a 100 MB reference took %s", took)
	}
	if _, err := os.Lstat(old); err == nil {
		t.Error("an old oversize reference stayed")
	}
	if _, err := os.Lstat(huge); err != nil {
		t.Error("a fresh oversize reference was removed")
	}
	e.check()
}

// Above 1000 references nothing is judged or removed, the start does not fail,
// and it says so.
func TestKeptTooManyReferencesAreReportedAndNothingGoes(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	other := e.artifact("other", hostileSmallPayload)
	otherBin := e.keptFile("bin-"+other.digest, string(other.data), 0o700)
	for i := range 1100 { // in use: written now
		e.keptFile(fmt.Sprintf("ref-%032x", i+1), refText(other.digest, time.Now().Unix()), 0o600)
	}
	began := time.Now()
	conn := startKept(t, e, e.good)
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("a start with 1100 references took %s", took)
	}
	if conn.Kept.Outcome != bootstrap.KeptStored || !conn.Kept.TooManyRefs {
		t.Errorf("kept %+v", conn.Kept)
	}
	if _, err := os.Lstat(otherBin); err != nil {
		t.Error("a copy was removed although the references were not read")
	}
	e.check()
}

// A reference file of valid name and a bin file of valid name but of the wrong
// type are not ours; names of the wrong length are not either.
func TestKeptAdoptionChecksLengthAndType(t *testing.T) {
	t.Parallel()
	for name, build := range map[string]func(e *hostileEnv, p string) error{
		"ref-" + strings.Repeat("a", 31):         func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"ref-" + strings.Repeat("a", 33):         func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"bin-" + strings.Repeat("b", 63):         func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"bin-" + strings.Repeat("b", 65):         func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		"bin-" + strings.Repeat("c", 64):         func(_ *hostileEnv, p string) error { return os.Mkdir(p, 0o700) },
		"ref-" + strings.Repeat("d", 32):         func(e *hostileEnv, p string) error { return os.Symlink(e.outside, p) },
		".marker." + strings.Repeat("e", 63):     func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
		".new." + strings.Repeat("f", 64) + ".x": func(_ *hostileEnv, p string) error { return os.WriteFile(p, []byte("x"), 0o600) },
	} {
		e := newUploadEnv(t, nil)
		e.must(os.Mkdir(e.cacheDir(), 0o700))
		e.must(build(e, filepath.Join(e.cacheDir(), name)))
		conn := startKept(t, e, e.good)
		if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptUnsafe {
			t.Errorf("%s was adopted: %+v", name, conn.Kept)
		}
	}
}

// Short write in the store step: the start does not say stored, and keeps nothing.
func TestKeptShortWriteIsNotReportedAsStored(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = shimPath(t, map[string]string{"head": `case "$*" in *"/broker") exec "$REAL" -c 10 "$3";; esac`})
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptWrite {
		t.Fatalf("kept %+v", conn.Kept)
	}
	if _, err := os.Lstat(filepath.Join(e.cacheDir(), "bin-"+e.good.digest)); err == nil {
		t.Fatal("a short copy was kept")
	}
	// A start that kept nothing leaves nothing: no reference, no directory.
	if _, err := os.Lstat(e.cacheDir()); err == nil {
		entries, _ := os.ReadDir(e.cacheDir())
		t.Fatalf("a start that kept nothing left the kept directory: %v", entries)
	}
	e.check()
}

// A relative HOME that exists, or an empty one, is no home.
func TestKeptRefusesARelativeHomeThatExists(t *testing.T) {
	t.Parallel()
	for _, home := range []string{"sub", ""} {
		e := newUploadEnv(t, nil)
		e.must(os.Mkdir(filepath.Join(e.root, "sub"), 0o700))
		e.homeEnv = &home
		conn := startKept(t, e, e.good)
		if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptNoHome {
			t.Errorf("HOME %q: %+v", home, conn.Kept)
		}
		if entries, _ := os.ReadDir(filepath.Join(e.root, "sub")); len(entries) != 0 {
			t.Errorf("HOME %q: the relative directory got %v", home, entries)
		}
		e.check()
	}
}

// A connection that dies while the start waits for its place is found at once,
// by the failed sign of life, as a lost connection.
func TestUploadConnectionLostWhileWaitingForAPlaceIsFoundAtOnce(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	tr := e.transport()
	e.options = func(o *bootstrap.ExecOptions) {
		o.UploadIdleTimeout = time.Second // a sign of life every 500 ms
		o.BeforeUpload = func(ctx context.Context) (func(), error) {
			go func() { time.Sleep(300 * time.Millisecond); tr.drop() }()
			select {
			case <-ctx.Done():
				return nil, context.Cause(ctx)
			case <-time.After(20 * time.Second):
				return func() {}, nil
			}
		}
	}
	began := time.Now()
	if got := e.runOnce(tr, e.large()); got != outcomeRefused {
		t.Fatalf("outcome %s", got)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("a lost connection was found after %s", took)
	}
	if failure := uploadFailure(t, e.lastErr); failure.Kind != bootstrap.FailConnectionLost {
		t.Errorf("failure %+v", failure)
	}
	e.check()
}

// The cap holds only for references still in use: expired ones are judged
// first, up to 1000 per start, and removed by one rm, not one process each.
func TestKeptExpiredReferencesAreRemovedBeforeTheCapAndInOneCall(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	logPath := filepath.Join(t.TempDir(), "rm.log")
	e.nodePath = shimPath(t, map[string]string{"rm": "echo x >> " + logPath + "\nexec \"$REAL\" \"$@\"\n"})
	other := e.artifact("other", hostileSmallPayload)
	e.keptFile("bin-"+other.digest, string(other.data), 0o700)
	old := time.Now().Add(-90 * 24 * time.Hour)
	for i := range 1100 {
		ref := e.keptFile(fmt.Sprintf("ref-%032x", i+1), refText(other.digest, 1), 0o600)
		e.must(os.Chtimes(ref, old, old))
	}
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptStored {
		t.Fatalf("kept %+v", conn.Kept)
	}
	entries, _ := filepath.Glob(filepath.Join(e.cacheDir(), "ref-*"))
	// Our own reference and the 100 that this start did not judge: the cap
	// holds only for references still in use, and the rest goes at the next start.
	if len(entries) != 101 || conn.Kept.TooManyRefs {
		t.Errorf("%d references stayed, too many %v", len(entries), conn.Kept.TooManyRefs)
	}
	startKept(t, e, e.good)
	if entries, _ = filepath.Glob(filepath.Join(e.cacheDir(), "ref-*")); len(entries) != 1 {
		t.Errorf("%d references stayed after the next start, want 1", len(entries))
	}
	if calls, _ := os.ReadFile(logPath); strings.Count(string(calls), "x") > 30 {
		t.Errorf("rm ran %d times for 1000 expired references", strings.Count(string(calls), "x"))
	}
	e.check()
}

// A directory under the name of the copy or of the reference is not one to move
// a file into: nothing is kept, and what is in it stays.
func TestKeptNeverMovesAFileIntoADirectoryOfThatName(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]func(e *hostileEnv) string{
		"bin": func(e *hostileEnv) string { return "bin-" + e.good.digest },
		"ref": func(*hostileEnv) string { return "ref-" + hostileReference },
	} {
		e := newUploadEnv(t, nil)
		e.must(e.layout.seed(e.cacheDir()))
		dir := filepath.Join(e.cacheDir(), tc(e))
		e.must(os.Mkdir(dir, 0o700))
		inside := filepath.Join(dir, "inside")
		e.must(os.WriteFile(inside, []byte("not ours"), 0o600))
		conn := startKept(t, e, e.good)
		// A directory of the copy's name is no copy: the start does not count it.
		if conn.Kept.Outcome != bootstrap.KeptNotStored || conn.Kept.Reason != bootstrap.KeptUnsafe ||
			conn.Kept.ThisVersion {
			t.Errorf("%s: kept %+v", name, conn.Kept)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 1 {
			t.Errorf("%s: the directory now holds %v", name, entries)
		}
	}
}

// A removal of this installation's own files that finds a directory under its
// reference's name leaves it alone and says so, not "removed".
func TestKeptRemovalOfOwnLeavesADirectoryOfThatNameAndCountsIt(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.must(e.layout.seed(e.cacheDir()))
	dir := filepath.Join(e.cacheDir(), "ref-"+hostileReference)
	e.must(os.Mkdir(dir, 0o700))
	e.must(os.WriteFile(filepath.Join(dir, "inside"), []byte("not ours"), 0o600))
	removal, err := bootstrap.RemoveKept(context.Background(), e.transport(), bootstrap.KeptScopeOwn,
		bootstrap.KeptQuery{Reference: hostileReference})
	if err != nil || removal.Left != 1 {
		t.Fatalf("removal %+v, %v", removal, err)
	}
	if _, err = os.Stat(filepath.Join(dir, "inside")); err != nil {
		t.Error("a file inside the directory was removed")
	}
}

// A start that fails before the copy is stored (here the link is cut) leaves
// no reference and no directory: the reference is written once the copy is
// whole.
func TestKeptFailedUploadLeavesNothing(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	tr := e.transport()
	tr.through = 20 << 10
	e.options = func(o *bootstrap.ExecOptions) { o.UploadIdleTimeout = time.Second }
	got := e.runOnce(tr, e.large())
	if got != outcomeRefused {
		t.Fatalf("outcome %s", got)
	}
	if _, err := os.Lstat(e.cacheDir()); err == nil {
		entries, _ := os.ReadDir(e.cacheDir())
		t.Fatalf("a failed start left the kept directory with %v", entries)
	}
	e.check()
}

// A reference exists only with its copy, and a copy that was just stored has
// its reference: after a start that stored, both are there.
func TestKeptReferenceAndCopyArriveTogether(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	conn := startKept(t, e, e.good)
	if conn.Kept.Outcome != bootstrap.KeptStored {
		t.Fatalf("kept %+v", conn.Kept)
	}
	for _, name := range []string{"bin-" + e.good.digest, "ref-" + hostileReference} {
		if _, err := os.Lstat(filepath.Join(e.cacheDir(), name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	e.check()
}

// A copy that others can write, by the group or by anyone, is not reused:
// either bit alone is enough.
func TestKeptCopyWritableByGroupOrOthersIsNotReused(t *testing.T) {
	t.Parallel()
	for _, mode := range []os.FileMode{0o720, 0o702, 0o770, 0o707, 0o722} {
		e := newUploadEnv(t, nil)
		e.seedEntry(e.good.data, 0o700)
		path := filepath.Join(e.cacheDir(), "bin-"+e.good.digest)
		e.must(os.Chmod(path, mode))
		conn := startKept(t, e, e.good)
		if conn.Cached || conn.Kept.Outcome != bootstrap.KeptStored || !conn.Kept.Replaced {
			t.Errorf("mode %o: cached %v, kept %+v", mode, conn.Cached, conn.Kept)
		}
	}
}

// A copy of this version's name that cannot be removed or replaced (a mount
// that is in use) with another size is no copy of this version, as a check
// says; a removal of own files counts it as left.
func TestKeptFileThatCannotBeRemovedIsNotCountedAsACopy(t *testing.T) {
	t.Parallel()
	e := newUploadEnv(t, nil)
	e.nodePath = shimPath(t, map[string]string{
		"rm": `case "$*" in *bin-*) exit 1;; esac`,
		"mv": `case "$*" in *bin-*) exit 1;; esac`,
	})
	e.must(e.layout.seed(e.cacheDir()))
	e.keptFile("bin-"+e.good.digest, "not the broker", 0o700)
	conn := startKept(t, e, e.good)
	if conn.Kept.ThisVersion || conn.Kept.OtherVersions != 1 {
		t.Errorf("start: kept %+v", conn.Kept)
	}
	listing, err := bootstrap.CheckKept(
		context.Background(),
		e.transport(),
		bootstrap.KeptQuery{Reference: hostileReference},
	)
	if err != nil || len(listing.Copies) != 1 || listing.Copies[0].Size == int64(len(e.good.data)) {
		t.Fatalf("check %+v, %v", listing, err)
	}
	e.keptFile("ref-"+hostileReference, refText(e.good.digest, time.Now().Unix()), 0o600)
	removal, err := bootstrap.RemoveKept(context.Background(), e.transport(), bootstrap.KeptScopeOwn,
		bootstrap.KeptQuery{Reference: hostileReference})
	if err != nil || removal.Left != 1 {
		t.Fatalf("removal %+v, %v", removal, err)
	}
}
