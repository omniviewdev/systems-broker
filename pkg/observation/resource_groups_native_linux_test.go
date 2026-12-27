//go:build linux

package observation_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxcgroup"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

// nativeBroker serves only the resource-groups probe over an in-process pipe.
func nativeBroker(ctx context.Context, t *testing.T) *client.Client {
	t.Helper()
	engine, err := brokerruntime.New(ctx, &brokerruntime.Options{}, linuxcgroup.New())
	if err != nil {
		t.Fatal(err)
	}
	server, conn := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = protocol.Serve(ctx, server, protocol.Options{InstanceID: engine.InstanceID()}, engine.Handle)
	}()
	broker, err := client.Dial(ctx, conn, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = broker.Close()
		_ = server.Close()
		<-done
		_ = engine.Close()
	})
	return broker
}

// busyScope runs a CPU loop for four seconds in a transient user scope.
func busyScope(ctx context.Context, t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	if _, err := exec.LookPath("systemd-run"); err != nil {
		t.Skip("systemd-run is unavailable")
	}
	unit := "systems-broker-sdk-test-" + strconv.Itoa(os.Getpid())
	cmd := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "--quiet", "--collect", "--unit="+unit, "--",
		"sh", "-c", "end=$(($(date +%s)+4)); while [ $(date +%s) -lt $end ]; do :; done")
	if err := cmd.Start(); err != nil {
		t.Skipf("systemd-run --user --scope: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for range 250 {
		data, err := os.ReadFile("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/cgroup")
		if err != nil {
			t.Fatal(err)
		}
		if path, found := bytes.CutPrefix(bytes.TrimSpace(data), []byte("0::/")); found &&
			bytes.HasSuffix(path, []byte(unit+".scope")) {
			return cmd, string(path)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Skip("the user manager did not move the process into its scope")
	return nil, ""
}

// TestNativeResourceGroupSDK reads, rates and watches a scope that starts, uses CPU and exits.
func TestNativeResourceGroupSDK(t *testing.T) {
	t.Parallel()
	if os.Getenv("SYSTEMS_BROKER_CGROUP_NATIVE") != "1" {
		t.Skip("set SYSTEMS_BROKER_CGROUP_NATIVE=1 on a cgroup v2 host")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	broker := nativeBroker(ctx, t)
	cmd, scope := busyScope(ctx, t)
	selection := &v1.ResourceGroupSelection{Roots: []string{filepath.Dir(scope)}, Depth: 1, MaxGroups: 4096}
	watch, err := broker.Watch(ctx, &v1.Request{
		Probe: observation.ResourceGroupsProbe, Operation: v1.Operation_WATCH, IntervalMs: 250,
		Fields: []string{observation.ResourceGroupCPU}, Filter: &v1.Filter{ResourceGroups: selection},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	type outcome struct {
		created, deleted bool
		err              error
	}
	watched := make(chan outcome, 1)
	go func() {
		var result outcome
		result.created, result.deleted, result.err = watchScope(ctx, watch, scope)
		watched <- result
	}()

	first, err := observation.ReadResourceGroups(ctx, broker, selection, observation.ResourceGroupCPU,
		observation.ResourceGroupPids, observation.ResourceGroupPressure)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Second)
	second, err := observation.ReadResourceGroups(ctx, broker, selection, observation.ResourceGroupCPU,
		observation.ResourceGroupPids, observation.ResourceGroupPressure)
	if err != nil {
		t.Fatal(err)
	}
	firstCapture := first.CaptureEndNs - first.CaptureStartNs
	secondCapture := second.CaptureEndNs - second.CaptureStartNs
	t.Logf("captures %v and %v", time.Duration(firstCapture), time.Duration(secondCapture))
	var scopeRate *observation.ResourceGroupRate
	rates := observation.ResourceGroupRates(first, second, 2*time.Second)
	for i := range rates {
		if rates[i].Path == scope {
			scopeRate = &rates[i]
		}
	}
	// Capture length no longer matters: each group is dated by its own read window.
	if scopeRate == nil || scopeRate.CPUCores == nil || *scopeRate.CPUCores < 0.2 || scopeRate.CPUSomeStall == nil ||
		scopeRate.ElapsedError*10 > scopeRate.Elapsed {
		t.Fatalf("busy scope rate: %+v", scopeRate)
	}
	t.Logf("scope %s: %.2f CPU cores, %.4f CPU stall, interval %v ± %v", scope, *scopeRate.CPUCores,
		*scopeRate.CPUSomeStall, scopeRate.Elapsed, scopeRate.ElapsedError)

	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	result := <-watched
	if result.err != nil || !result.created || !result.deleted {
		t.Fatalf("watch saw the scope created=%t deleted=%t: %v", result.created, result.deleted, result.err)
	}
}

// watchScope applies watch batches until the scope's record is deleted.
func watchScope(ctx context.Context, watch *client.Subscription, scope string) (bool, bool, error) {
	view := &client.View{}
	var recordID string
	for {
		batch, err := watch.Recv(ctx)
		if err != nil {
			return recordID != "", false, err
		}
		if err = view.Apply(batch); err != nil {
			return recordID != "", false, err
		}
		records, _, _, _ := view.Snapshot()
		present := false
		for _, record := range records {
			if record.GetResourceGroup().GetRef().GetPath() == scope {
				recordID, present = record.GetId(), true
			}
		}
		if recordID != "" && !present {
			return true, batch.GetKind() == v1.EventKind_DELETE, nil
		}
	}
}
