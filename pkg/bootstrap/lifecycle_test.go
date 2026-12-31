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
	script, err := posixLifecycle(o, &manifest.Artifacts[0], token, gzipSize)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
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

// testFrame is the size of the frames that the script tests send.
const testFrame = 32 << 10

// framed is data as the node's script reads it: frames of an 8 byte header
// and the next testFrame bytes of data.
func framed(data []byte) []byte {
	var out []byte
	for len(data) > 0 {
		n := min(len(data), testFrame)
		out = append(append(out, frameHeader('D', n)...), data[:n]...)
		data = data[n:]
	}
	return out
}

func startLocalFixture(t *testing.T, o *normalizedOptions, token string, fixture []byte) *localDeployment {
	t.Helper()
	d := prepareLocalFixture(t, o, token, fixture)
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
		if _, err = d.stdin.Write(framed(fixture)); err != nil {
			t.Fatal(err)
		}
	}
	for {
		line, err = statusLine(d.stdout)
		if err == nil && strings.HasPrefix(line, "SB1 PROGRESS "+token+" ") {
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
	if err == nil || !strings.Contains(text, "no data from the client before the receive deadline") {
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
	if d.cached {
		t.Fatal("strict ephemeral mode reused cache")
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

func TestPOSIXCacheVerificationConcurrencyAndBudget(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	base := trustedTempDir(t)
	o := localOptions(t, base)
	o.Cache = CacheOptions{Enabled: true, Directory: filepath.Join(base, "cache"), MaxEntries: 1, MaxBytes: 4096}
	first := startLocal(t, o, strings.Repeat("1", 64))
	first.finish(t, []byte("first"))
	if first.cached {
		t.Fatal("empty cache reported hit")
	}
	second := startLocal(t, o, strings.Repeat("2", 64))
	second.finish(t, []byte("second"))
	if !second.cached {
		t.Fatal("verified identical artifact was retransferred")
	}
	slot := filepath.Join(o.Cache.Directory, "slot-0")
	corrupt := bytes.Repeat([]byte{'x'}, len(echoFixture))
	if err := os.WriteFile(slot, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	third := startLocal(t, o, strings.Repeat("3", 64))
	third.finish(t, []byte("verified"))
	if third.cached {
		t.Fatal("corrupt cache content was executed")
	}
	if err := os.WriteFile(slot, corrupt, 0600); err != nil {
		t.Fatal(err)
	}
	runConcurrentCacheWriters(t, o)
}

func TestPOSIXCacheRejectsSymlinks(t *testing.T) {
	t.Parallel()
	requirePOSIX(t)
	base := trustedTempDir(t)
	o := localOptions(t, base)
	o.Cache = CacheOptions{Enabled: true, Directory: filepath.Join(base, "cache"), MaxEntries: 1, MaxBytes: 4096}
	d := startLocal(t, o, strings.Repeat("4", 64))
	d.finish(t, nil)
	victim := filepath.Join(base, "unrelated")
	if err := os.WriteFile(victim, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	slot := filepath.Join(o.Cache.Directory, "slot-0")
	if err := os.Remove(slot); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, slot); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	manifest := testManifest([]byte(echoFixture))
	manifest.Artifacts[0].Platform = runtime.GOOS
	script, err := posixLifecycle(o, &manifest.Artifacts[0], strings.Repeat("5", 64), 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "sh", "-c", script)
	cmd.Stdin = strings.NewReader(echoFixture)
	if runErr := cmd.Run(); runErr == nil {
		t.Fatal("cache symlink accepted")
	}
	data, err := os.ReadFile(victim)
	if err != nil || string(data) != "keep" {
		t.Fatalf("unrelated target changed: %q %v", data, err)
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

func runConcurrentCacheWriters(t *testing.T, options *normalizedOptions) {
	t.Helper()
	// Cleanup checks the shared cache only after every parallel writer finishes.
	t.Run("concurrent-writers", func(t *testing.T) {
		t.Parallel()
		t.Cleanup(func() { assertCacheBudget(t, options) })
		for i := range 8 {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				deployment := startLocal(t, options, fmt.Sprintf("%064x", i+100))
				deployment.finish(t, []byte("concurrent binary transport\x00\xff"))
			})
		}
	})
}

func assertCacheBudget(t *testing.T, o *normalizedOptions) {
	t.Helper()
	entries, err := os.ReadDir(o.Cache.Directory)
	if err != nil {
		t.Fatal(err)
	}
	var payload int64
	slots := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "slot-") {
			info, infoErr := entry.Info()
			if infoErr != nil {
				t.Fatal(infoErr)
			}
			payload += info.Size()
			slots++
		}
	}
	if payload > o.Cache.MaxBytes || slots > o.Cache.MaxEntries {
		t.Fatalf("cache exceeded budget: %d bytes, %d slots", payload, slots)
	}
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
