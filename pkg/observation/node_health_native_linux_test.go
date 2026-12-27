//go:build linux

package observation_test

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/omniviewdev/systems-broker/internal/platform/host"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxsensors"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxzfs"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	brokerruntime "github.com/omniviewdev/systems-broker/internal/runtime"
	"github.com/omniviewdev/systems-broker/pkg/client"
	"github.com/omniviewdev/systems-broker/pkg/extension"
	"github.com/omniviewdev/systems-broker/pkg/observation"
)

func nodeHealthBroker(ctx context.Context, t *testing.T) *client.Client {
	t.Helper()
	probes := slices.Concat(host.New(), linuxnetwork.New(), []extension.Probe{linuxzfs.New(), linuxsensors.New()})
	engine, err := brokerruntime.New(ctx, &brokerruntime.Options{}, probes...)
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

func TestReadNodeHealthOnThisHost(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	broker := nodeHealthBroker(ctx, t)
	first, err := observation.ReadNodeHealth(ctx, broker)
	if err != nil {
		t.Fatal(err)
	}
	// Rates need collection windows under 10% of the interval; a race build under
	// parallel load can take tens of milliseconds per collection.
	time.Sleep(time.Second)
	second, err := observation.ReadNodeHealth(ctx, broker)
	if err != nil {
		t.Fatal(err)
	}
	h := second.Host.HostRecord()
	if h.GetMemoryDetail().CachedBytes == nil || h.GetVmstat() == nil || second.Disks == nil ||
		second.Interfaces == nil {
		t.Fatalf("host, disks and interfaces are always readable on Linux: %v %v", h, second.Unavailable)
	}
	for _, probe := range []string{observation.ZFSProbe, observation.SensorsProbe} {
		_, missing := second.Unavailable[probe]
		present := probe == observation.ZFSProbe && second.ZFS != nil ||
			probe == observation.SensorsProbe && second.Sensors != nil
		if missing == present {
			t.Fatalf("%s must be either a cut or unavailable: %v", probe, second.Unavailable)
		}
	}
	rates := observation.NodeHealthDelta(first, second)
	if rates.HostElapsed < time.Second || rates.MajorFaultsPerSecond == nil || len(rates.Disks) == 0 ||
		len(rates.Interfaces) == 0 {
		t.Fatalf("rates between two cuts: %+v", rates)
	}
	if h.GetMemoryPressure() != nil && rates.MemorySomeStall == nil {
		t.Fatal("PSI totals present but no stall rate")
	}
}
