//nolint:testpackage // Native script fixtures inspect private lifecycle markers, cache slots, and binary status boundaries.
package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/filesystem"
	"github.com/omniviewdev/systems-broker/pkg/packagecontrol"
	"github.com/omniviewdev/systems-broker/pkg/servicecontrol"
)

// This fixture exercises byte transport and lifecycle, not system telemetry.
const echoFixture = "#!/bin/sh\n[ \"$1\" = --stdio ] || exit 99\nexec cat\n"

type localDeployment struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	stderr *boundedBuffer
	cancel context.CancelFunc
	waited bool
	cached bool
	// kept is the node's KEPT line without its token.
	kept string
}

func requirePOSIX(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX script requires POSIX host")
	}
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh unavailable")
	}
	if _, a := exec.LookPath("sha256sum"); a != nil {
		if _, b := exec.LookPath("shasum"); b != nil {
			t.Skip("remote SHA256 utility unavailable")
		}
	}
}

// trustedTempDir returns a test directory that the deployment chain check
// trusts under any umask: t.TempDir is group writable under umask 0002.
func trustedTempDir(t *testing.T) string {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	return directory
}

func localOptions(t *testing.T, base string) *normalizedOptions {
	t.Helper()
	o := testOptions()
	o.RemoteDirs = []string{base}
	o.OwnerID = "bootstrap-test-owner"
	n, err := normalize(o)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func startLocal(t *testing.T, o *normalizedOptions, token string) *localDeployment {
	t.Helper()
	return startLocalFixture(t, o, token, []byte(echoFixture))
}

func prepareLocalFixture(t *testing.T, o *normalizedOptions, token string, fixture []byte) *localDeployment {
	t.Helper()
	return prepareLocalScript(t, o, token, fixture, 0, "")
}

// prepareLocalScript runs the deployment script for fixture with a gzip form
// of gzipSize bytes on offer. A non-empty prefix runs before the script in the
// same shell, for instance to set a ulimit.
func prepareLocalScript(
	t *testing.T, o *normalizedOptions, token string, fixture []byte, gzipSize int64, prefix string,
) *localDeployment {
	t.Helper()
	requirePOSIX(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	manifest := testManifest(fixture)
	manifest.Artifacts[0].Platform = runtime.GOOS
	script := posixLifecycle(o, &manifest.Artifacts[0], token, gzipSize)
	command := exec.CommandContext(ctx, "sh", "-c", prefix+script)
	stderr := newBoundedBuffer(stderrLimit)
	command.Stderr = stderr
	stdin, err := command.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err = command.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	d := &localDeployment{cmd: command, stdin: stdin, stdout: bufio.NewReader(stdout), stderr: stderr, cancel: cancel}
	t.Cleanup(func() {
		if !d.waited {
			_ = d.stdin.Close()
			_ = d.cmd.Process.Kill()
			_ = d.cmd.Wait()
		}
		d.cancel()
	})
	return d
}

func startLocalFixture(t *testing.T, o *normalizedOptions, token string, fixture []byte) *localDeployment {
	t.Helper()
	return startLocalHome(t, o, token, fixture, keptHome(t))
}

// startLocalHome runs the deployment with HOME set to home: the real home of
// whoever runs the tests is never read or written.
func startLocalHome(t *testing.T, o *normalizedOptions, token string, fixture []byte, home string) *localDeployment {
	t.Helper()
	return startLocalWith(t, o, token, fixture, "HOME="+shellQuote(home)+"\nexport HOME\n")
}

func startLocalWith(t *testing.T, o *normalizedOptions, token string, fixture []byte, prefix string) *localDeployment {
	t.Helper()
	d := prepareLocalScript(t, o, token, fixture, 0, prefix)
	line, err := statusLine(d.stdout)
	if err != nil {
		text, _ := d.stderr.snapshot()
		t.Fatalf("prepare: %v; %s", err, text)
	}
	d.cached = line == "SB1 CACHE "+token
	if !d.cached {
		if line != "SB1 UPLOAD "+token+" raw "+strconv.Itoa(len(fixture)) {
			t.Fatalf("unexpected prepare status: %q", line)
		}
		if _, err = d.stdin.Write(fixture); err != nil {
			t.Fatal(err)
		}
	}
	for {
		line, err = statusLine(d.stdout)
		if err == nil && strings.HasPrefix(line, "SB1 PROGRESS "+token+" ") {
			continue
		}
		if err == nil && strings.HasPrefix(line, "SB1 KEPT "+token+" ") {
			d.kept = strings.TrimPrefix(line, "SB1 KEPT "+token+" ")
			continue
		}
		break
	}
	if err != nil || line != "SB1 RUN "+token {
		text, _ := d.stderr.snapshot()
		t.Fatalf("start: %q %v; %s", line, err, text)
	}
	return d
}

func TestLinuxUploadDeadlineWithOpenInput(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "linux" {
		t.Skip("target-side upload deadline uses Linux timeout")
	}
	base := trustedTempDir(t)
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	o := localOptions(t, base)
	o.UploadIdleTimeout = time.Second
	// The node waits this long for the first chunk, which may wait for a place among uploads.
	o.UploadTimeout = 2 * time.Second
	token := strings.Repeat("d", 64)
	d := prepareLocalFixture(t, o, token, []byte(echoFixture))
	if status, err := statusLine(d.stdout); err != nil ||
		status != "SB1 UPLOAD "+token+" raw "+strconv.Itoa(len(echoFixture)) {
		t.Fatalf("expected ready upload before deadline: %q %v", status, err)
	}
	// Keep stdin open without sending data, as on a stalled stream behind a proxy.
	err := d.cmd.Wait()
	d.waited = true
	text, _ := d.stderr.snapshot()
	if err == nil || !strings.Contains(text, "no data from the client before the upload limit") {
		t.Fatalf("target did not abort the stalled upload: %v, %s", err, text)
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 0 {
		t.Fatalf("stalled upload left an owned stage: %v, %v", entries, err)
	}
}

func (d *localDeployment) finish(t *testing.T, payload []byte) {
	t.Helper()
	if _, err := d.stdin.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := d.stdin.Close(); err != nil {
		t.Fatal(err)
	}
	output, readErr := io.ReadAll(d.stdout)
	waitErr := d.cmd.Wait()
	d.waited = true
	d.cancel()
	if readErr != nil || waitErr != nil {
		text, _ := d.stderr.snapshot()
		t.Fatalf("fixture exit: %v %v; %s", readErr, waitErr, text)
	}
	if !bytes.Equal(output, payload) {
		t.Fatalf("binary stdio changed: got %x, want %x", output, payload)
	}
}

func TestPOSIXEphemeralLifecycleAndDirectoryFallback(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	base := filepath.Join(trustedTempDir(t), "dir'with $shell; syntax")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	o := localOptions(t, base)
	o.RemoteDirs = []string{filepath.Join(base, "missing"), base}
	token := strings.Repeat("1", 64)
	d := startLocal(t, o, token)
	dir := filepath.Join(base, ".systems-broker-"+o.OwnerID+"-"+token)
	for _, path := range []string{dir, filepath.Join(dir, "broker")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0700 {
			t.Fatalf("private mode: %s %o", path, info.Mode().Perm())
		}
	}
	if d.cached || d.kept != "" {
		t.Fatalf("with the option off: cached %v, kept %q", d.cached, d.kept)
	}
	d.finish(t, []byte{0, 255, 10, 0, 42, 13})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("normal EOF left session directory: %v", err)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("ephemeral deployment left %d entries", len(entries))
	}
}

func TestPOSIXReconcileSkipsLiveUnrelatedAndIndeterminate(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	base := trustedTempDir(t)
	o := localOptions(t, base)
	const deadPID = 2147483647
	cases := []struct {
		name, phase   string
		parent, child int
		owner         string
		remove        bool
	}{
		{"dead-staging", "staging", deadPID, 0, o.OwnerID, true},
		{"dead-running", "running", deadPID, deadPID, o.OwnerID, true},
		{"live-parent", "staging", os.Getpid(), 0, o.OwnerID, false},
		{"live-child", "running", deadPID, os.Getpid(), o.OwnerID, false},
		{"launch-window", "launching", deadPID, 0, o.OwnerID, false},
		{"launch-window-long-ago", "launching", deadPID, 0, o.OwnerID, true},
		{"unrelated-owner", "staging", deadPID, 0, "some-other-owner", false},
	}
	paths := make([]string, len(cases))
	for i, tc := range cases {
		token := fmt.Sprintf("%064x", i+10)
		paths[i] = filepath.Join(base, ".systems-broker-"+o.OwnerID+"-"+token)
		if err := os.Mkdir(paths[i], 0700); err != nil {
			t.Fatal(err)
		}
		marker := fmt.Sprintf("SB_SESSION_V1 %s %s %d %d %s\n", tc.owner, tc.phase, tc.parent, tc.child, token)
		if err := os.WriteFile(filepath.Join(paths[i], ".owner"), []byte(marker), 0600); err != nil {
			t.Fatal(err)
		}
		if tc.name == "launch-window-long-ago" {
			longAgo := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(filepath.Join(paths[i], ".owner"), longAgo, longAgo); err != nil {
				t.Fatal(err)
			}
		}
	}
	unrelated := trustedTempDir(t)
	link := filepath.Join(base, ".systems-broker-"+o.OwnerID+"-"+strings.Repeat("a", 64))
	if err := os.Symlink(unrelated, link); err != nil {
		t.Fatal(err)
	}
	d := startLocal(t, o, strings.Repeat("f", 64))
	d.finish(t, nil)
	for i, tc := range cases {
		_, err := os.Stat(paths[i])
		if tc.remove && !os.IsNotExist(err) {
			t.Errorf("%s not reconciled: %v", tc.name, err)
		}
		if !tc.remove && err != nil {
			t.Errorf("%s was removed: %v", tc.name, err)
		}
	}
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("unrelated symlink removed: %v", err)
	}
}

// plantLaunching makes a session directory in phase "launching", as a
// supervisor that was killed just after it started the broker leaves it, and
// sets the age of its marker. With linked the marker is a symbolic link.
func plantLaunching(t *testing.T, base, owner string, index, parent int, age time.Duration, linked bool) string {
	t.Helper()
	token := fmt.Sprintf("%064x", index)
	dir := filepath.Join(base, ".systems-broker-"+owner+"-"+token)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("SB_SESSION_V1 %s launching %d 0 %s\n", owner, parent, token)
	markerFile := filepath.Join(dir, ".owner")
	if linked {
		markerFile = filepath.Join(dir, ".owner-markerFile")
	}
	if err := os.WriteFile(markerFile, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	if linked {
		if err := os.Symlink(markerFile, filepath.Join(dir, ".owner")); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-age)
	if err := os.Chtimes(markerFile, old, old); err != nil {
		t.Fatal(err)
	}
	return dir
}

// An old "launching" directory is removed only when nothing says that it may
// still be in use: a live supervisor, a marker that is a link, and a find that
// cannot tell the age all leave it.
func TestPOSIXReconcileLeavesAnOldLaunchingDirectoryItCannotBeSureOf(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	const deadPID = 2147483647
	const longAgo = 2 * time.Hour
	base := trustedTempDir(t)
	o := localOptions(t, base)
	liveParent := plantLaunching(t, base, o.OwnerID, 20, os.Getpid(), longAgo, false)
	linkedMarker := plantLaunching(t, base, o.OwnerID, 21, deadPID, longAgo, true)
	d := startLocal(t, o, strings.Repeat("e", 64))
	d.finish(t, nil)
	for name, dir := range map[string]string{"a live supervisor": liveParent, "a marker that is a link": linkedMarker} {
		if _, err := os.Lstat(dir); err != nil {
			t.Errorf("an old launching directory with %s was removed: %v", name, err)
		}
	}

	// A find that has no -mmin cannot tell the age: the directory stays.
	find, err := exec.LookPath("find")
	if err != nil {
		t.Skip("no find")
	}
	shims := t.TempDir()
	shim := "#!/bin/sh\nfor argument; do [ \"$argument\" = -mmin ] && exit 1; done\nexec " + find + " \"$@\"\n"
	if err = os.WriteFile(filepath.Join(shims, "find"), []byte(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	other := trustedTempDir(t)
	o = localOptions(t, other)
	dead := plantLaunching(t, other, o.OwnerID, 22, deadPID, longAgo, false)
	prefix := "HOME=" + shellQuote(keptHome(t)) + "\nexport HOME\nPATH=" + shellQuote(shims) + ":$PATH\nexport PATH\n"
	d = startLocalWith(t, o, strings.Repeat("d", 64), []byte(echoFixture), prefix)
	d.finish(t, nil)
	if _, err = os.Lstat(dead); err != nil {
		t.Errorf("an old launching directory was removed by a find that cannot tell the age: %v", err)
	}
}

// requireKeptSystem skips on a system that keeps no copy: only Linux nodes do.
func requireKeptSystem(t *testing.T) {
	t.Helper()
	requirePOSIX(t)
	if runtime.GOOS != "linux" {
		t.Skip("only Linux nodes keep a copy; TestPOSIXKeptIsLinuxOnly covers the answer elsewhere")
	}
}

const keptReference = "00112233445566778899aabbccddeeff"

// keptHome is a node home that the account owns and nobody else can write.
func keptHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(trustedTempDir(t), "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func keptOptions(t *testing.T, base string) *normalizedOptions {
	t.Helper()
	o := localOptions(t, base)
	o.Keep = KeepOptions{Enabled: true, Reference: keptReference}
	return o
}

func keptDigest() string { return testManifest([]byte(echoFixture)).Artifacts[0].SHA256 }

func TestPOSIXKeptCopyIsStoredReusedAndReplacedWhenCorrupt(t *testing.T) {
	t.Parallel()
	requireKeptSystem(t)
	home := keptHome(t)
	o := keptOptions(t, trustedTempDir(t))
	first := startLocalHome(t, o, strings.Repeat("1", 64), []byte(echoFixture), home)
	first.finish(t, []byte("first"))
	if first.cached || !strings.HasPrefix(first.kept, "stored - 1 0") {
		t.Fatalf("first start: cached %v, kept %q", first.cached, first.kept)
	}
	copyPath := filepath.Join(home, ".systems-broker-kept-v1", "bin-"+keptDigest())
	if info, err := os.Stat(
		copyPath,
	); err != nil || info.Mode().Perm() != 0o700 ||
		info.Size() != int64(len(echoFixture)) {
		t.Fatalf("kept copy: %v %v", info, err)
	}
	second := startLocalHome(t, o, strings.Repeat("2", 64), []byte(echoFixture), home)
	second.finish(t, []byte("second"))
	if !second.cached || !strings.HasPrefix(second.kept, "reused - 1 0") {
		t.Fatalf("second start: cached %v, kept %q", second.cached, second.kept)
	}
	corrupt := bytes.Repeat([]byte{'x'}, len(echoFixture))
	if err := os.WriteFile(copyPath, corrupt, 0o700); err != nil {
		t.Fatal(err)
	}
	third := startLocalHome(t, o, strings.Repeat("3", 64), []byte(echoFixture), home)
	third.finish(t, []byte("verified"))
	if third.cached || !strings.HasPrefix(third.kept, "stored BADCOPY 1 0") {
		t.Fatalf("a corrupt copy: cached %v, kept %q", third.cached, third.kept)
	}
	if data, err := os.ReadFile(copyPath); err != nil || string(data) != echoFixture {
		t.Fatalf("the corrupt copy was not replaced: %q %v", data, err)
	}
}

// The kept directory is never followed when it is a symlink, and a symlink
// in place of the copy is removed, not followed.
func TestPOSIXKeptRejectsSymlinks(t *testing.T) {
	t.Parallel()
	requireKeptSystem(t)
	home := keptHome(t)
	o := keptOptions(t, trustedTempDir(t))
	victim := filepath.Join(home, "unrelated")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".systems-broker-kept-v1")
	if err := os.Symlink(victim, dir); err != nil {
		t.Fatal(err)
	}
	d := startLocalHome(t, o, strings.Repeat("4", 64), []byte(echoFixture), home)
	d.finish(t, nil)
	if !strings.HasPrefix(d.kept, "notstored UNSAFE") {
		t.Fatalf("a symlinked directory: kept %q", d.kept)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	d = startLocalHome(t, o, strings.Repeat("5", 64), []byte(echoFixture), home)
	d.finish(t, nil)
	copyPath := filepath.Join(dir, "bin-"+keptDigest())
	if err := os.Remove(copyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, copyPath); err != nil {
		t.Fatal(err)
	}
	d = startLocalHome(t, o, strings.Repeat("6", 64), []byte(echoFixture), home)
	d.finish(t, nil)
	if d.cached || !strings.HasPrefix(d.kept, "stored BADCOPY") {
		t.Fatalf("a symlinked copy: cached %v, kept %q", d.cached, d.kept)
	}
	if data, err := os.ReadFile(victim); err != nil || string(data) != "keep" {
		t.Fatalf("unrelated target changed: %q %v", data, err)
	}
}

// A home that others can write is not trusted: the broker runs from its
// session directory and the node's home gets nothing.
func TestPOSIXKeptRefusesAMutableHome(t *testing.T) {
	t.Parallel()
	requireKeptSystem(t)
	home := keptHome(t)
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	d := startLocalHome(t, keptOptions(t, trustedTempDir(t)), strings.Repeat("7", 64), []byte(echoFixture), home)
	d.finish(t, nil)
	if !strings.HasPrefix(d.kept, "notstored UNSAFE") {
		t.Fatalf("kept %q", d.kept)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("a mutable home got %v (%v)", entries, err)
	}
}

func TestPOSIXQuotingRoundTrip(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	for _, input := range []string{"", "plain", "a'b", "$HOME;$(exit 9)`id`", "line\nnext", "space and \\\""} {
		output, err := exec.Command("sh", "-c", "printf '%s' "+shellQuote(input)).Output()
		if err != nil || string(output) != input {
			t.Fatalf("quote round trip: %q => %q %v", input, output, err)
		}
	}
}

func TestPOSIXKeptConcurrentStartsKeepOneCopy(t *testing.T) {
	t.Parallel()
	requireKeptSystem(t)
	home := keptHome(t)
	o := keptOptions(t, trustedTempDir(t))
	for i := range 8 {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Parallel()
			deployment := startLocalHome(t, o, fmt.Sprintf("%064x", i+100), []byte(echoFixture), home)
			deployment.finish(t, []byte("concurrent binary transport\x00\xff"))
		})
	}
	t.Cleanup(func() {
		entries, err := os.ReadDir(filepath.Join(home, ".systems-broker-kept-v1"))
		if err != nil {
			t.Error(err)
			return
		}
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		want := []string{".marker", "bin-" + keptDigest(), "ref-" + keptReference}
		slices.Sort(names)
		slices.Sort(want)
		if !slices.Equal(names, want) {
			t.Errorf("the kept directory holds %v, want %v", names, want)
		}
	})
}

func TestPOSIXManagementLaunchArgumentsStayNativeData(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	for _, test := range []struct {
		name             string
		filesystem       bool
		service          bool
		process          bool
		deviceDetails    bool
		driveTopology    bool
		enclosureQueries bool
		processDetail    bool
		processInventory bool
		processIcons     bool
		serviceProcesses bool
		logs             bool
		packagePolicy    packagecontrol.Policy
	}{
		{name: "empty-stdio-only"},
		{name: "services-only", service: true},
		{name: "process-only", process: true},
		{name: "device-details-only", deviceDetails: true},
		{name: "drive-topology-only", driveTopology: true},
		{name: "enclosure-queries", driveTopology: true, enclosureQueries: true},
		{name: "process-detail-only", processDetail: true},
		{name: "process-inventory-only", processInventory: true},
		{name: "process-icons-only", processIcons: true},
		{name: "selected-service-processes-only", serviceProcesses: true},
		{name: "logs-only", logs: true},
		{name: "catalogue-only", packagePolicy: packagecontrol.Policy{AllowCatalogue: true}},
		{name: "owner-lookup-only", packagePolicy: packagecontrol.Policy{OwnerSocket: "/private/package-owner.sock"}},
		{
			name: "all-authorities", filesystem: true, service: true, process: true,
			packagePolicy: packagecontrol.Policy{
				OwnerSocket:    "/tmp/owner '\";$(exit 88);${HOME};`exit 89`.sock",
				AllowCatalogue: true, AllowQueries: true, AllowUpgrades: true,
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			base := trustedTempDir(t)
			options := testOptions()
			options.RemoteDirs = []string{base}
			options.AllowProcessControl = test.process
			options.AllowDeviceDetails = test.deviceDetails
			options.AllowDriveTopology = test.driveTopology
			options.AllowEnclosureQueries = test.enclosureQueries
			options.AllowProcessDetail = test.processDetail
			options.AllowProcessInventory = test.processInventory
			options.AllowProcessIcons = test.processIcons
			options.AllowServiceProcesses = test.serviceProcesses
			options.AllowLogs = test.logs
			options.PackageManagement = test.packagePolicy
			if test.filesystem {
				options.FilesystemRoots = []filesystem.RootGrant{{
					ID: "selected", Path: "/tmp/root '\";$(exit 88);${HOME};\n`exit 89`", ReadContent: true,
				}}
			}
			if test.service {
				options.ServiceGrants = []servicecontrol.Grant{{
					Manager: "systemd", Scope: "system", Units: []string{"example.service"},
					Actions: []v1.ServiceControlAction{v1.ServiceControlAction_SERVICE_CONTROL_ACTION_RESTART},
				}}
			}
			normalized, fixture := posixManagementLaunchFixture(t, options)
			deployment := startLocalFixture(t, normalized, strings.Repeat("6", 64), fixture)
			deployment.finish(t, []byte{0, 255, 10, 13, 42})
			entries, err := os.ReadDir(base)
			if err != nil || len(entries) != 0 {
				t.Fatalf("launch argument fixture left deployment state: %v, %v", entries, err)
			}
		})
	}
}

func posixManagementLaunchFixture(t *testing.T, options *Options) (*normalizedOptions, []byte) {
	t.Helper()
	normalized, err := normalize(options)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--stdio"}
	if len(options.FilesystemRoots) != 0 {
		args = append(args, "--filesystem-policy", normalized.FilesystemPolicy)
	}
	if len(options.ServiceGrants) != 0 {
		args = append(args, "--service-control-policy", normalized.ServicePolicy)
		options.ServiceGrants[0].Units[0] = "changed.service"
		options.ServiceGrants[0].Actions[0] = v1.ServiceControlAction_SERVICE_CONTROL_ACTION_STOP
	}
	if normalized.PackagePolicy != "" {
		args = append(args, "--package-policy", normalized.PackagePolicy)
	}
	options.PackageManagement = packagecontrol.Policy{AllowCatalogue: true}
	if options.AllowProcessControl {
		args = append(args, "--allow-process-control")
	}
	options.AllowProcessControl = !options.AllowProcessControl
	if options.AllowProcessDetail {
		args = append(args, "--allow-process-detail")
	}
	options.AllowProcessDetail = !options.AllowProcessDetail
	if options.AllowProcessIcons {
		args = append(args, "--allow-process-icons")
	}
	options.AllowProcessIcons = !options.AllowProcessIcons
	if options.AllowProcessInventory {
		args = append(args, "--allow-process-inventory")
	}
	options.AllowProcessInventory = !options.AllowProcessInventory
	if options.AllowServiceProcesses {
		args = append(args, "--allow-service-processes")
	}
	options.AllowServiceProcesses = !options.AllowServiceProcesses
	if options.AllowLogs {
		args = append(args, "--allow-logs")
	}
	options.AllowLogs = !options.AllowLogs
	if options.AllowDeviceDetails {
		args = append(args, "--allow-device-details")
	}
	options.AllowDeviceDetails = !options.AllowDeviceDetails
	if options.AllowDriveTopology {
		args = append(args, "--allow-drive-topology")
	}
	options.AllowDriveTopology = !options.AllowDriveTopology
	if options.AllowEnclosureQueries {
		args = append(args, "--allow-enclosure-queries")
	}
	options.AllowEnclosureQueries = !options.AllowEnclosureQueries
	var fixture strings.Builder
	fixture.WriteString("#!/bin/sh\nset -eu\n[ \"$#\" = " + strconv.Itoa(len(args)) + " ] || exit 90\n")
	for _, arg := range args {
		fixture.WriteString("[ \"$1\" = " + shellQuote(arg) + " ] || exit 91\nshift\n")
	}
	fixture.WriteString("exec cat\n")
	return normalized, []byte(fixture.String())
}

// With the option off the deployment script has no word about the kept
// directory: a start touches nothing of it, and nothing of the home that the
// start before the kept broker did not touch.
func TestScriptWithTheOptionOffMentionsNoKeptDirectory(t *testing.T) {
	t.Parallel()
	o := localOptions(t, trustedTempDir(t))
	manifest := testManifest([]byte(echoFixture))
	off := posixLifecycle(o, &manifest.Artifacts[0], strings.Repeat("a", 64), 0)
	for _, word := range []string{"kept", ".systems-broker-kept", "SB_KEPT", "SB_REF"} {
		if strings.Contains(off, word) {
			t.Errorf("the script with the option off contains %q", word)
		}
	}
	o.Keep = KeepOptions{Enabled: true, Reference: keptReference}
	on := posixLifecycle(o, &manifest.Artifacts[0], strings.Repeat("a", 64), 0)
	if !strings.Contains(on, ".systems-broker-kept-v1") {
		t.Fatal("the script with the option on has no kept directory")
	}
}

// A node that is not Linux (macOS) keeps nothing, says so, touches nothing in
// the home and still starts the broker. The node's uname is a function here, so
// that every system runs the same case.
func TestPOSIXKeptIsLinuxOnly(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	home := keptHome(t)
	prefix := "HOME=" + shellQuote(home) + "\nexport HOME\nuname() { echo Darwin; }\n"
	d := startLocalWith(t, keptOptions(t, trustedTempDir(t)), strings.Repeat("9", 64), []byte(echoFixture), prefix)
	d.finish(t, []byte("runs"))
	if d.cached || !strings.HasPrefix(d.kept, "notstored PLATFORM 0 0") {
		t.Fatalf("cached %v, kept %q", d.cached, d.kept)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("the home holds %v (%v)", entries, err)
	}
}
