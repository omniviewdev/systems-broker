package bootstrap_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/omniviewdev/systems-broker/pkg/bootstrap"
)

func TestReadManifestIsBoundedBeforeParsing(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	oversized := filepath.Join(directory, "oversized.json")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Truncate((1 << 20) + 1); err != nil {
		t.Fatal(err)
	}
	if err = file.Close(); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(directory, "empty.json")
	if err = os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"oversized": oversized, "empty": empty, "directory": directory} {
		if _, readErr := bootstrap.ReadManifest(t.Context(), path, nil, nil); readErr == nil ||
			readErr.Error() != "bootstrap: manifest must be a nonempty regular file of at most one MiB" {
			t.Fatalf("%s manifest: %v", name, readErr)
		}
	}
	if _, err = bootstrap.ReadManifest(t.Context(), filepath.Join(directory, "absent"), nil, nil); !errors.Is(
		err, os.ErrNotExist,
	) {
		t.Fatalf("missing manifest: %v", err)
	}
}

func TestReadManifestAuthenticatesExactFile(t *testing.T) {
	t.Parallel()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, ed25519.SeedSize))
	public, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("unexpected Ed25519 public key type")
	}
	data, err := json.Marshal(bootstrap.Manifest{SchemaVersion: 1, Artifacts: []bootstrap.Artifact{
		{
			Name:     "systems-broker_1.0.0_linux_amd64",
			Platform: "linux",
			Arch:     "amd64",
			Version:  "1.0.0",
			SHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Size:     1,
			Protocol: bootstrap.ProtocolRange{Min: 1, Max: 1},
			Build: bootstrap.BuildMetadata{
				Commit:    "0123456789abcdef",
				Time:      "2026-11-13T00:00:00Z",
				GoVersion: "go1.27.4",
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := bootstrap.ReadManifest(t.Context(), path, public, ed25519.Sign(key, data))
	if err != nil || !manifest.SignatureVerified() {
		t.Fatalf("signed manifest: verified=%v %v", manifest.SignatureVerified(), err)
	}
	if _, err = bootstrap.ReadManifest(t.Context(), path, public, make([]byte, ed25519.SignatureSize)); err == nil {
		t.Fatal("forged signature accepted")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = bootstrap.ReadManifest(ctx, path, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}
