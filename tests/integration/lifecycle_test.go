//go:build integration

package integration

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

// watchIntervalMS matches the server's minimum polling interval.
const watchIntervalMS uint32 = 250

func testContext(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func requireHost(t testing.TB, batch *v1.Batch, operatingSystem string) {
	t.Helper()
	if batch == nil || batch.Metadata == nil || batch.Metadata.Source == "" {
		t.Fatal("host snapshot lacks native source metadata")
	}
	for _, record := range batch.Records {
		if host := record.GetHost(); host != nil {
			if host.Os != operatingSystem || host.LogicalCpus == 0 || host.MemoryTotalBytes == 0 ||
				len(host.Cpus) == 0 {
				t.Fatalf("invalid native host snapshot: %v", host)
			}
			return
		}
	}
	t.Fatal("host snapshot contains no typed host record")
}

func TestLocalSDKLifecycle(t *testing.T) {
	path := os.Getenv("BROKER_TEST_LOCAL_BINARY")
	if path == "" {
		t.Skip("set BROKER_TEST_LOCAL_BINARY to a native broker executable")
	}
	ctx := testContext(t)
	broker, err := client.Local(ctx, path, &client.LocalOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	if broker.InstanceID() == "" {
		t.Fatal("handshake omitted broker instance identity")
	}
	batch, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	requireHost(t, batch, runtime.GOOS)
	watchContext, cancel := context.WithCancel(ctx)
	subscription, err := broker.Watch(
		watchContext,
		&v1.Request{Probe: "host.metrics", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
	)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	readSnapshot(t, ctx, subscription)
	cancel()
	receiveContext, receiveCancel := context.WithTimeout(ctx, 2*time.Second)
	defer receiveCancel()
	requireStreamEnd(t, receiveContext, subscription)
	_ = subscription.Close()
	if _, err := broker.Call(ctx, &v1.Request{Probe: "capabilities", Operation: v1.Operation_LIST}); err != nil {
		t.Fatalf("subscription cancellation broke independent RPC: %v", err)
	}
	if err := broker.Close(); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	if _, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST}); err == nil {
		t.Fatal("closed client accepted another request")
	}
}

// readSnapshot exercises the actual SDK stream and enforces the atomic snapshot
// boundary contract before tests start making native state changes.
func readSnapshot(t testing.TB, ctx context.Context, subscription *client.Subscription) *client.View {
	t.Helper()
	records := make(map[string]*v1.Record)
	view := new(client.View)
	started := false
	for range 1024 {
		batch, err := subscription.Recv(ctx)
		if err != nil {
			t.Fatalf("initial snapshot: %v", err)
		}
		if batch.InstanceId == "" {
			t.Fatal("watch batch omitted instance identity")
		}
		if batch.SourceGeneration == "" {
			t.Fatal("fresh watch batch omitted source generation")
		}
		if batch.Lost != 0 || batch.Kind == v1.EventKind_GAP || batch.SyncState == v1.SyncState_GAP_DETECTED ||
			batch.SyncState == v1.SyncState_SYNC_RESYNC_REQUIRED {
			t.Fatalf("initial snapshot reports loss: %v", batch)
		}
		if err := view.Apply(batch); err != nil {
			t.Fatalf("SDK view rejected real snapshot: %v", err)
		}
		if batch.Kind != v1.EventKind_SNAPSHOT_END {
			if visible, _, _, _ := view.Snapshot(); len(visible) != 0 {
				t.Fatal("SDK exposed incomplete initial snapshot")
			}
		}
		switch batch.Kind {
		case v1.EventKind_SNAPSHOT_START:
			if started {
				t.Fatal("duplicate initial snapshot start")
			}
			started = true
		case v1.EventKind_SNAPSHOT:
			if !started {
				t.Fatal("snapshot records arrived before snapshot start")
			}
			for _, record := range batch.Records {
				if record.Id == "" {
					t.Fatal("snapshot record has empty identity")
				}
				if _, exists := records[record.Id]; exists {
					t.Fatalf("duplicate snapshot identity %q", record.Id)
				}
				records[record.Id] = record
			}
		case v1.EventKind_SNAPSHOT_END:
			if !started {
				t.Fatal("snapshot ended before it started")
			}
			reconstructed, _, _, _ := view.Snapshot()
			if len(reconstructed) != len(records) {
				t.Fatal("SDK view lost snapshot records")
			}
			return view
		default:
			t.Fatalf("unexpected initial snapshot event: %v", batch.Kind)
		}
	}
	t.Fatal("initial snapshot exceeds bounded test batch limit")
	return nil
}

func waitProcessEvent(
	t testing.TB,
	ctx context.Context,
	subscription *client.Subscription,
	view *client.View,
	kind v1.EventKind,
	pid uint32,
	id string,
) *v1.Record {
	t.Helper()
	for {
		batch, err := subscription.Recv(ctx)
		if err != nil {
			t.Fatalf("waiting for %v pid=%d id=%q: %v", kind, pid, id, err)
		}
		if batch.Lost != 0 || batch.Kind == v1.EventKind_GAP || batch.Kind == v1.EventKind_RESET ||
			batch.SyncState == v1.SyncState_SYNC_RESYNC_REQUIRED {
			t.Fatalf("unexpected process-watch loss during bounded lifecycle: %v", batch)
		}
		if err := view.Apply(batch); err != nil {
			t.Fatalf("SDK view rejected real delta sequence: %v", err)
		}
		if batch.Kind != kind {
			continue
		}
		for _, record := range batch.Records {
			if kind == v1.EventKind_DELETE && record.Id == id {
				return record
			}
			if process := record.GetProcess(); process != nil && process.Ref != nil && process.Ref.Pid == pid {
				return record
			}
		}
	}
}

func TestSSHProcessSpawnReap(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	broker, _ := remoteClient(t, ctx, env)
	subscription, err := broker.Watch(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Close() })
	view := readSnapshot(t, ctx, subscription)
	work := startWorkload(t, ctx, env, 0, 32, false)
	created := waitProcessEvent(t, ctx, subscription, view, v1.EventKind_CREATE, uint32(work.info.PID), "")
	identity := created.GetProcess().Ref
	if identity.HostId == "" || identity.BootId == "" || identity.Namespace == "" || identity.StartToken == 0 {
		t.Fatalf("process identity is not reuse-safe: %v", identity)
	}
	_, actionErr := broker.Call(
		ctx,
		&v1.Request{
			Probe:     "processes",
			Operation: v1.Operation_EXECUTE,
			Id:        created.Id,
			Action:    &v1.Action{Process: identity, Signal: 15},
		},
	)
	var status *client.Error
	if !errors.As(actionErr, &status) || status.Code != v1.Code_POLICY_DENIED {
		t.Fatalf("default read-only policy did not deny process signal: %v", actionErr)
	}
	batch, err := broker.Call(ctx, &v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: created.Id})
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.Records) != 1 || batch.Records[0].GetProcess() == nil {
		t.Fatalf("GET returned wrong record: %v", batch)
	}
	if got := batch.Records[0].GetProcess().Ref; got == nil || got.Pid != identity.Pid ||
		got.StartToken != identity.StartToken ||
		got.BootId != identity.BootId {
		t.Fatalf("process identity changed while process lived: got %v, want %v", got, identity)
	}
	if err := work.stop(); err != nil {
		t.Fatalf("reaping workload: %v; stderr: %s", err, work.log.String())
	}
	waitProcessEvent(t, ctx, subscription, view, v1.EventKind_DELETE, identity.Pid, created.Id)
	if _, err := broker.Call(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_GET, Id: created.Id},
	); err == nil {
		t.Fatal("GET silently returned a dead process identity")
	}
}

func TestSSHDisconnectRecovery(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	broker, transport := remoteClient(t, ctx, env)
	before, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	requireHost(t, before, "linux")
	pid := remoteBrokerPID(t, ctx, broker, env.broker)
	subscription, err := broker.Watch(
		ctx,
		&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
	)
	if err != nil {
		t.Fatal(err)
	}
	readSnapshot(t, ctx, subscription)
	_ = transport.Close() // Drop the SSH transport, not a cooperative broker RPC.
	receiveContext, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	requireStreamEnd(t, receiveContext, subscription)
	if _, err := broker.Call(
		receiveContext,
		&v1.Request{Probe: "capabilities", Operation: v1.Operation_LIST},
	); err == nil {
		t.Fatal("disconnected SSH client accepted a request")
	}
	assertRemoteGone(t, ctx, env, pid)
	reconnected, _ := remoteClient(t, ctx, env)
	if broker.InstanceID() == reconnected.InstanceID() {
		t.Fatal("new broker reused prior instance identity")
	}
	after, err := reconnected.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	requireHost(t, after, "linux")
	if before.Metadata.BootId != after.Metadata.BootId {
		t.Fatal("reconnect changed live Linux boot identity")
	}
}

func requireStreamEnd(t testing.TB, ctx context.Context, subscription *client.Subscription) {
	t.Helper()
	for range 64 {
		_, err := subscription.Recv(ctx)
		if err == nil {
			continue
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stream failed to terminate before receive deadline: %v", err)
		}
		return
	}
	t.Fatal("terminated stream kept delivering more than bounded buffered batches")
}
