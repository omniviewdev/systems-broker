//go:build linux

package linuxcgroup_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
)

// Set SYSTEMS_BROKER_CGROUP_NATIVE=1 on a cgroup v2 host to compare the probe
// with the raw kernel files. These tests start only user-manager scopes.
const nativeGate = "SYSTEMS_BROKER_CGROUP_NATIVE"

const ok = v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_OK

func requireNative(t *testing.T) {
	t.Helper()
	if os.Getenv(nativeGate) != "1" {
		t.Skip("set " + nativeGate + "=1 to read this host's cgroup2 hierarchy")
	}
}

func rawFile(path, name string) (string, bool) {
	data, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", path, name))
	return strings.TrimSpace(string(data)), err == nil
}

func rawUsage(path string) uint64 {
	data, _ := rawFile(path, "cpu.stat")
	stat, _ := linuxcgroup.ParseCPUStat([]byte(data))
	return stat.UsageUsec.Value
}

func collectNative(ctx context.Context, t *testing.T, depth, maxGroups uint32, roots ...string) *v1.Batch {
	t.Helper()
	batch, err := linuxcgroup.New().Collect(ctx, &v1.Request{
		Probe: linuxcgroup.Probe,
		Fields: []string{
			linuxcgroup.FieldCPU, linuxcgroup.FieldMemory, linuxcgroup.FieldMemoryStat, linuxcgroup.FieldMemoryEvents,
			linuxcgroup.FieldSwap, linuxcgroup.FieldPids, linuxcgroup.FieldIO, linuxcgroup.FieldPressure,
		},
		Filter: &v1.Filter{
			ResourceGroups: &v1.ResourceGroupSelection{Roots: roots, Depth: depth, MaxGroups: maxGroups},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

// TestNativeResourceGroupsMatchRawFiles compares every visible group with its raw files.
func TestNativeResourceGroupsMatchRawFiles(t *testing.T) {
	t.Parallel()
	requireNative(t)
	before := make(map[string]uint64)
	_ = filepath.WalkDir("/sys/fs/cgroup", func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			relative, _ := filepath.Rel("/sys/fs/cgroup", path)
			before[relative] = rawUsage(relative)
		}
		return nil
	})
	batch := collectNative(t.Context(), t, linuxcgroup.MaxDepth, linuxcgroup.MaxGroups, ".")
	if !batch.GetMetadata().GetEnumerationComplete() || len(batch.GetRecords()) == 0 {
		t.Fatalf("host hierarchy: %v", batch.GetMetadata())
	}
	compared := 0
	for _, record := range batch.GetRecords() {
		group := record.GetResourceGroup()
		path := group.GetRef().GetPath()
		info, err := os.Stat(filepath.Join("/sys/fs/cgroup", path))
		if err != nil {
			continue // Removed after the sample.
		}
		if ino := info.Sys().(*syscall.Stat_t).Ino; ino != group.GetRef().GetObjectId() {
			t.Fatalf("%s: object ID %d, directory inode %d", path, group.GetRef().GetObjectId(), ino)
		}
		after := rawUsage(path)
		if usage := group.GetCpu().GetUsageUsec(); group.GetCpu().GetStatStatus() != ok ||
			usage < before[path] || usage > after {
			t.Fatalf("%s: usage %d outside raw [%d, %d]", path, usage, before[path], after)
		}
		compareLimit(t, path, "memory.max", group.GetMemory().GetMax())
		compareLimit(t, path, "pids.max", group.GetPids().GetMax())
		compareLimit(t, path, "memory.swap.max", group.GetMemory().GetSwapMax())
		compareControllers(t, path, group)
		compared++
	}
	t.Logf("compared %d groups with raw files", compared)
}

func compareLimit(t *testing.T, path, name string, limit *v1.ResourceGroupLimit) {
	t.Helper()
	raw, present := rawFile(path, name)
	switch {
	case !present && limit.GetStatus() != ok:
	case present && raw == "max" && limit.GetStatus() == ok && limit.GetUnlimited() && limit.Value == nil:
	case present && limit.GetStatus() == ok && limit.Value != nil && strconv.FormatUint(limit.GetValue(), 10) == raw:
	default:
		t.Fatalf("%s/%s: raw %q present=%t, probe %v", path, name, raw, present, limit)
	}
}

func compareControllers(t *testing.T, path string, group *v1.ResourceGroup) {
	t.Helper()
	controllers, _ := rawFile(path, "cgroup.controllers")
	enabled := strings.Contains(" "+controllers+" ", " memory ")
	status := group.GetMemory().GetStatStatus()
	disabled := v1.ResourceGroupFieldStatus_RESOURCE_GROUP_FIELD_STATUS_CONTROLLER_DISABLED
	if enabled != (status == ok) || !enabled && status != disabled {
		t.Fatalf("%s: controllers %q, memory.stat %s", path, controllers, status)
	}
}

// TestNativeResourceGroupSample100 measures one live sample of 100 groups.
// Short-lived user scopes raise a small hierarchy to 100 real groups.
func TestNativeResourceGroupSample100(t *testing.T) {
	t.Parallel()
	requireNative(t)
	const groups = 100
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for i := 0; len(collectNative(ctx, t, linuxcgroup.MaxDepth, groups+1, ".").GetRecords()) <= groups; i++ {
		if i == groups {
			t.Fatal("could not reach 100 groups")
		}
		startScope(ctx, t, "sleep", "60")
	}
	request := &v1.Request{
		Probe: linuxcgroup.Probe,
		Fields: []string{
			linuxcgroup.FieldCPU, linuxcgroup.FieldMemory, linuxcgroup.FieldMemoryStat, linuxcgroup.FieldMemoryEvents,
			linuxcgroup.FieldSwap, linuxcgroup.FieldPids, linuxcgroup.FieldIO, linuxcgroup.FieldPressure,
		},
		Filter: &v1.Filter{ResourceGroups: &v1.ResourceGroupSelection{
			Roots: []string{"."}, Depth: linuxcgroup.MaxDepth, MaxGroups: groups,
		}},
	}
	probe := linuxcgroup.New()
	result := testing.Benchmark(func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			batch, err := probe.Collect(ctx, request)
			if err != nil || len(batch.GetRecords()) != groups {
				b.Fatalf("sample: %v %d", err, len(batch.GetRecords()))
			}
		}
	})
	t.Logf("one sample of %d groups, all fields: %s %s", groups, result.String(), result.MemString())
}

// startScope runs argv in a transient user scope and returns its cgroup path.
func startScope(ctx context.Context, t *testing.T, argv ...string) (*exec.Cmd, string) {
	t.Helper()
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("systemd-run is unavailable")
	}
	unit := "systems-broker-cgroup-test-" + strconv.Itoa(
		os.Getpid(),
	) + "-" + strconv.FormatInt(
		time.Now().UnixNano(),
		36,
	)
	args := append([]string{"--user", "--scope", "--quiet", "--collect", "--unit=" + unit, "--"}, argv...)
	cmd := exec.CommandContext(ctx, "systemd-run", args...)
	if err := cmd.Start(); err != nil {
		t.Skipf("systemd-run --user --scope: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	// systemd-run execs the command in place once the scope owns this PID.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cgroup")
		if err != nil {
			t.Fatal(err)
		}
		path, found := bytes.CutPrefix(bytes.TrimSpace(data), []byte("0::/"))
		if found && bytes.HasSuffix(path, []byte(unit+".scope")) {
			return cmd, string(path)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Skip("the user manager did not move the process into its scope")
	return nil, ""
}

// TestNativeTransientScopeLifetime watches a scope that starts, uses CPU and exits.
func TestNativeTransientScopeLifetime(t *testing.T) {
	t.Parallel()
	requireNative(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd, scope := startScope(ctx, t, "sh", "-c", "end=$(($(date +%s)+3)); while [ $(date +%s) -lt $end ]; do :; done")
	parent := filepath.Dir(scope)
	find := func() *v1.ResourceGroup {
		for _, record := range collectNative(ctx, t, 1, linuxcgroup.MaxGroups, parent).GetRecords() {
			if record.GetResourceGroup().GetRef().GetPath() == scope {
				return record.GetResourceGroup()
			}
		}
		return nil
	}
	first := find()
	time.Sleep(500 * time.Millisecond)
	second := find()
	if first == nil || second == nil || !first.GetPopulated() ||
		first.GetRef().GetObjectId() != second.GetRef().GetObjectId() ||
		second.GetCpu().GetUsageUsec() <= first.GetCpu().GetUsageUsec() || second.GetPids().GetCurrent() == 0 {
		t.Fatalf("running scope: first=%v second=%v", first, second)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("scope command: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for find() != nil {
		if time.Now().After(deadline) {
			t.Fatal("exited scope was never removed")
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("scope %s id=%d used %d us CPU in 500 ms", scope, first.GetRef().GetObjectId(),
		second.GetCpu().GetUsageUsec()-first.GetCpu().GetUsageUsec())
}
