//go:build integration

package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func listAll(ctx context.Context, broker *client.Client, request *v1.Request) ([]*v1.Record, []*v1.Metadata, error) {
	query := proto.Clone(request).(*v1.Request)
	query.Limit = 1024
	records := make([]*v1.Record, 0)
	metadata := make([]*v1.Metadata, 0)
	seen := make(map[string]bool)
	for range 64 {
		batch, err := broker.Call(ctx, query)
		if err != nil {
			return nil, nil, err
		}
		if batch == nil {
			return nil, nil, fmt.Errorf("nil list batch")
		}
		records = append(records, batch.Records...)
		metadata = append(metadata, batch.Metadata)
		if batch.NextCursor == "" {
			return records, metadata, nil
		}
		if seen[batch.NextCursor] {
			return nil, nil, fmt.Errorf("pagination repeated cursor")
		}
		seen[batch.NextCursor] = true
		query.Cursor = batch.NextCursor
	}
	return nil, nil, fmt.Errorf("list exceeds bounded integration pagination limit")
}

func TestSSHHighSocketAndProcessChurn(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	broker, _ := remoteClient(t, ctx, env)
	work := startWorkload(t, ctx, env, 256, 64, true)
	for round := range 5 {
		records, metadata, err := listAll(
			ctx,
			broker,
			&v1.Request{
				Probe:     "network.sockets",
				Operation: v1.Operation_LIST,
				Filter:    &v1.Filter{Port: uint32(work.info.Port), Protocol: "tcp"},
			},
		)
		if err != nil {
			t.Fatalf("socket round %d: %v", round, err)
		}
		matched := 0
		listenerOwned := false
		for _, record := range records {
			socket := record.GetSocket()
			if socket == nil {
				t.Fatalf("socket probe returned non-socket: %v", record)
			}
			if socket.LocalPort != uint32(work.info.Port) {
				continue
			}
			matched++
			for _, owner := range socket.Owners {
				if owner.Pid == uint32(work.info.PID) && owner.StartToken != 0 {
					listenerOwned = true
				}
			}
			if !socket.OwnershipComplete {
				explicit := false
				for _, info := range metadata {
					if info != nil && info.Partial && len(info.Limitations) != 0 {
						explicit = true
					}
				}
				if !explicit {
					t.Fatal("socket ownership silently incomplete")
				}
			}
		}
		if matched < 257 {
			t.Fatalf("high-socket snapshot lost retained native sockets: got %d, want >=257", matched)
		}
		if !listenerOwned {
			t.Fatal("native socket snapshot failed to resolve same-user owner identity")
		}
		processes, _, err := listAll(ctx, broker, &v1.Request{Probe: "processes", Operation: v1.Operation_LIST})
		if err != nil {
			t.Fatal(err)
		}
		live := make(map[uint32]bool)
		for _, record := range processes {
			if process := record.GetProcess(); process != nil && process.Ref != nil {
				live[process.Ref.Pid] = true
			}
		}
		if !live[uint32(work.info.PID)] {
			t.Fatal("process churn lost stable workload process")
		}
		for _, pid := range work.info.Children {
			if !live[uint32(pid)] {
				t.Fatalf("process churn lost stable retained child %d", pid)
			}
		}
	}
	if err := work.stop(); err != nil {
		t.Fatalf("native churn failed: %v; stderr: %s", err, work.log.String())
	}
}

// requireStreamLimit opens streams until the byte budget of the connection refuses
// one, and closes them again. The refusal must be typed, and the open subscribers
// must not notice.
func requireStreamLimit(t *testing.T, ctx context.Context, broker *client.Client) {
	t.Helper()
	// Six subscribers are open, and eight streams are more than the budget admits.
	const extraStreams = 2
	for range extraStreams {
		stream, err := broker.Watch(
			ctx,
			&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
		)
		if err != nil {
			var refused *client.Error
			if !errors.As(err, &refused) || refused.Code != v1.Code_RESOURCE_EXHAUSTED {
				t.Fatalf("a stream above the limit failed with %v, want RESOURCE_EXHAUSTED", err)
			}
			return
		}
		defer func() { _ = stream.Close() }()
	}
	t.Fatalf("the connection admitted %d more streams than its byte budget", extraStreams)
}

func TestSSHConcurrentSubscribers(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	broker, _ := remoteClient(t, ctx, env)
	// Each stream reserves its complete receive window, so the byte budget of a
	// connection admits fewer streams than MaxStreams. Six leave room for a call.
	const subscribers = 6
	streams := make([]*client.Subscription, subscribers)
	for i := range streams {
		stream, err := broker.Watch(
			ctx,
			&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
		)
		if err != nil {
			t.Fatal(err)
		}
		streams[i] = stream
		t.Cleanup(func() { _ = stream.Close() })
		readSnapshot(t, ctx, stream)
	}
	requireStreamLimit(t, ctx, broker)
	work := startWorkload(t, ctx, env, 0, 0, false)
	var workers sync.WaitGroup
	failures := make(chan error, subscribers)
	for _, stream := range streams {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				batch, err := stream.Recv(ctx)
				if err != nil {
					failures <- err
					return
				}
				if batch.Kind == v1.EventKind_GAP || batch.Kind == v1.EventKind_RESET || batch.Lost != 0 {
					failures <- fmt.Errorf("subscriber lost data: %v", batch.Kind)
					return
				}
				if batch.Kind != v1.EventKind_CREATE {
					continue
				}
				for _, record := range batch.Records {
					if process := record.GetProcess(); process != nil && process.Ref != nil &&
						process.Ref.Pid == uint32(work.info.PID) {
						failures <- nil
						return
					}
				}
			}
		}()
	}
	workers.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, stream := range streams {
		if err := stream.Close(); err != nil {
			t.Error(err)
		}
	}
	if _, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST}); err != nil {
		t.Fatalf("subscriber teardown broke connection: %v", err)
	}
}

func TestSSHServiceCapability(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	broker, _ := remoteClient(t, ctx, env)
	records, _, err := listAll(ctx, broker, &v1.Request{Probe: "capabilities", Operation: v1.Operation_LIST})
	if err != nil {
		t.Fatal(err)
	}
	var services *v1.Capability
	for _, record := range records {
		capability := record.GetCapability()
		if capability != nil && capability.GetDescriptor_().GetId() == "services" {
			services = capability
		}
	}
	if services == nil {
		t.Fatal("service capability omitted")
	}
	if os.Getenv("BROKER_TEST_SYSTEMD") == "1" {
		if services.Status != v1.CapabilityStatus_AVAILABLE && services.Status != v1.CapabilityStatus_DEGRADED {
			t.Fatalf("systemd-enabled target cannot query native service manager: %v", services)
		}
		records, _, err := listAll(ctx, broker, &v1.Request{Probe: "services", Operation: v1.Operation_LIST})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			if service := record.GetService(); service != nil &&
				(service.Name == "ssh.service" || service.Name == "sshd.service") {
				if service.ActiveState != "active" || service.Manager != "systemd" {
					t.Fatalf("unexpected native SSH service state: %v", service)
				}
				return
			}
		}
		t.Fatal("native systemd service snapshot omitted running SSH service")
	}
	if services.Status == v1.CapabilityStatus_AVAILABLE {
		t.Fatal("non-systemd target claims an available systemd service manager")
	}
	if services.Reason == "" {
		t.Fatal("restricted service capability omitted reason")
	}
}

func TestSSHRepeatedLifecycle(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	instances := make(map[string]bool)
	for range 12 {
		broker, transport := remoteClient(t, ctx, env)
		instance := broker.InstanceID()
		if instance == "" || instances[instance] {
			t.Fatal("repeated broker launch reused instance identity")
		}
		instances[instance] = true
		batch, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST})
		if err != nil {
			t.Fatal(err)
		}
		requireHost(t, batch, "linux")
		pid := remoteBrokerPID(t, ctx, broker, env.broker)
		subscription, err := broker.Watch(
			ctx,
			&v1.Request{Probe: "processes", Operation: v1.Operation_WATCH, IntervalMs: watchIntervalMS},
		)
		if err != nil {
			t.Fatal(err)
		}
		readSnapshot(t, ctx, subscription)
		if err := subscription.Close(); err != nil {
			t.Fatal(err)
		}
		_ = broker.Close()
		_ = transport.Close()
		assertRemoteGone(t, ctx, env, pid)
	}
	// Bound total lifecycle time using the same context, rather than sleeping
	// and inferring broker cleanup from the host's unrelated process counts.
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
}
