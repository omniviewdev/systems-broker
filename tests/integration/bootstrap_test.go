//go:build integration

package integration

import (
	"os"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

func TestSSHSDKBootstrap(t *testing.T) {
	env := remoteEnvironment(t)
	ctx := testContext(t)
	manifestPath, artifactDir := os.Getenv("BROKER_TEST_MANIFEST"), os.Getenv("BROKER_TEST_ARTIFACTS")
	if manifestPath == "" || artifactDir == "" {
		t.Fatal("SSH bootstrap test requires BROKER_TEST_MANIFEST and BROKER_TEST_ARTIFACTS")
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	// The harness creates this manifest from its own freshly built executable.
	// This deliberately tests transfer integrity, not release signer trust.
	manifest, err := bootstrap.ParseManifest(data, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		broker, err := client.Remote(
			ctx,
			&bootstrap.Options{
				Address:     env.address,
				SSHConfig:   env.config(t),
				Manifest:    manifest,
				ArtifactDir: artifactDir,
			},
		)
		if err != nil {
			t.Fatalf("authenticated SSH deploy and SDK handshake: %v", err)
		}
		t.Cleanup(func() { _ = broker.Close() })
		batch, err := broker.Call(ctx, &v1.Request{Probe: "host.metrics", Operation: v1.Operation_LIST})
		if err != nil {
			t.Fatal(err)
		}
		requireHost(t, batch, "linux")
		if broker.InstanceID() == "" {
			t.Fatal("deployed broker omitted instance identity")
		}
		if err := broker.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
