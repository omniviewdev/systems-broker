//go:build integration

package integration

import (
	"context"
	"os"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func BenchmarkSSHBootstrap(b *testing.B) {
	env := remoteEnvironment(b)
	manifestPath, artifactDir := os.Getenv("BROKER_TEST_MANIFEST"), os.Getenv("BROKER_TEST_ARTIFACTS")
	if manifestPath == "" || artifactDir == "" {
		b.Fatal("bootstrap benchmark requires manifest and artifact directory")
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		b.Fatal(err)
	}
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	options := bootstrap.Options{
		Address:     env.address,
		SSHConfig:   env.config(b),
		Manifest:    manifest,
		ArtifactDir: artifactDir,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	b.Cleanup(cancel)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		// Cache stays disabled. Every iteration authenticates, probes the target,
		// verifies and uploads the executable, starts it, then handshakes.
		broker, err := client.Remote(ctx, &options)
		if err != nil {
			b.Fatal(err)
		}
		if err := broker.Close(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSSHNativeHostRoundTrip(b *testing.B) {
	env := remoteEnvironment(b)
	ctx := testContext(b)
	broker, _ := remoteClient(b, ctx, env)
	query := &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST}
	initial, err := broker.Call(ctx, query)
	if err != nil {
		b.Fatal(err)
	}
	requireHost(b, initial, "linux")
	b.ReportAllocs()
	b.SetBytes(int64(proto.Size(initial)))
	b.ResetTimer()
	for b.Loop() {
		if _, err := broker.Call(ctx, query); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSSHNativeProcessEnumeration(b *testing.B) {
	env := remoteEnvironment(b)
	ctx := testContext(b)
	broker, _ := remoteClient(b, ctx, env)
	startWorkload(b, ctx, env, 0, 64, false)
	query := &v1.Request{Probe: "processes", Operation: v1.Operation_LIST}
	initial, _, err := listAll(ctx, broker, query)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := listAll(ctx, broker, query); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(initial)), "initial-processes")
}

func BenchmarkSSHNativeSocketEnumeration(b *testing.B) {
	env := remoteEnvironment(b)
	ctx := testContext(b)
	broker, _ := remoteClient(b, ctx, env)
	work := startWorkload(b, ctx, env, 256, 0, false)
	query := &v1.Request{
		Probe:     "network.sockets",
		Operation: v1.Operation_LIST,
		Filter:    &v1.Filter{Port: uint32(work.info.Port), Protocol: "tcp"},
	}
	initial, _, err := listAll(ctx, broker, query)
	if err != nil {
		b.Fatal(err)
	}
	if len(initial) < 257 {
		b.Fatalf("kernel workload missing retained sockets: %d", len(initial))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := listAll(ctx, broker, query); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(initial)), "initial-sockets")
}
