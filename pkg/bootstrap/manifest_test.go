//nolint:testpackage // Immutable manifest fixtures also exercise private artifact selection and filename validation.
package bootstrap

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func testManifest(data []byte) Manifest {
	digest := sha256.Sum256(data)
	return Manifest{SchemaVersion: 1, Artifacts: []Artifact{{
		Name: "systems-broker_1.0.0_linux_amd64", Platform: "linux", Arch: "amd64", Version: "1.0.0",
		SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data)), Protocol: ProtocolRange{Min: 1, Max: 2},
		Build: BuildMetadata{Commit: "0123456789abcdef", Time: "2026-11-13T00:00:00Z", GoVersion: "go1.26.0"},
	}}}
}

func TestManifestSignature(t *testing.T) {
	t.Parallel()
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{19}, ed25519.SeedSize))
	public, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("Ed25519 key returned an unexpected public key type")
	}
	data, err := json.Marshal(testManifest([]byte("verified executable")))
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(key, data)
	manifest, err := ParseManifest(data, public, signature)
	if err != nil {
		t.Fatal(err)
	}
	if !manifest.SignatureVerified() {
		t.Fatal("verified signature was not retained")
	}
	manifest.Artifacts[0].Version = "changed"
	if manifest.SignatureVerified() {
		t.Fatal("mutation retained authenticated status")
	}
	if validationErr := manifest.Validate(); validationErr == nil {
		t.Fatal("mutated signed manifest passed validation")
	}
	for name, mutate := range map[string]func([]byte, []byte) ([]byte, []byte){
		"manifest":  func(d, s []byte) ([]byte, []byte) { return append(d, ' '), s },
		"signature": func(d, s []byte) ([]byte, []byte) { s[0] ^= 1; return d, s },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, s := mutate(bytes.Clone(data), bytes.Clone(signature))
			if _, parseErr := ParseManifest(d, public, s); parseErr == nil {
				t.Fatal("tampered manifest signature accepted")
			}
		})
	}
	if _, missingKeyErr := ParseManifest(data, nil, signature); missingKeyErr == nil {
		t.Fatal("signature without a trust key accepted")
	}
	if _, missingSignatureErr := ParseManifest(data, public, nil); missingSignatureErr == nil {
		t.Fatal("trust key without a signature accepted")
	}
	unsigned, err := ParseManifest(data, nil, nil)
	if err != nil || unsigned.SignatureVerified() {
		t.Fatalf("unsigned parse: verified=%v err=%v", unsigned.SignatureVerified(), err)
	}
}

func TestManifestRejectsUnsafeInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{"traversal", func(m *Manifest) { m.Artifacts[0].Name = "../broker" }},
		{"absolute", func(m *Manifest) { m.Artifacts[0].Name = "/tmp/broker" }},
		{"backslash", func(m *Manifest) { m.Artifacts[0].Name = `..\broker.exe` }},
		{"shell", func(m *Manifest) { m.Artifacts[0].Name = "broker;id" }},
		{"hidden", func(m *Manifest) { m.Artifacts[0].Name = ".broker" }},
		{"unicode", func(m *Manifest) { m.Artifacts[0].Name = "brokér" }},
		{
			"duplicate-target",
			func(m *Manifest) { a := m.Artifacts[0]; a.Name = "other"; m.Artifacts = append(m.Artifacts, a) },
		},
		{
			"duplicate-name",
			func(m *Manifest) { a := m.Artifacts[0]; a.Arch = "arm64"; m.Artifacts = append(m.Artifacts, a) },
		},
		{"uppercase-digest", func(m *Manifest) { m.Artifacts[0].SHA256 = strings.Repeat("A", 64) }},
		{"invalid-digest", func(m *Manifest) { m.Artifacts[0].SHA256 = strings.Repeat("g", 64) }},
		{"zero-size", func(m *Manifest) { m.Artifacts[0].Size = 0 }},
		{"huge-size", func(m *Manifest) { m.Artifacts[0].Size = maxArtifactBytes + 1 }},
		{"protocol-order", func(m *Manifest) { m.Artifacts[0].Protocol = ProtocolRange{Min: 3, Max: 1} }},
		{"metadata-control", func(m *Manifest) { m.Artifacts[0].Build.Commit = "commit\ncommand" }},
		{"schema", func(m *Manifest) { m.SchemaVersion = 2 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := testManifest([]byte("artifact"))
			tc.mutate(&m)
			if err := m.Validate(); err == nil {
				t.Fatal("invalid manifest accepted")
			}
		})
	}
	for _, data := range []string{
		`{"schema_version":1,"schema_version":1,"artifacts":[]}`,
		`{"schema_version":1,"artifacts":[],"unknown":true}`,
		`null`, `{}`, `{} {}`, strings.Repeat("[", 14) + strings.Repeat("]", 14),
	} {
		if _, err := ParseManifest([]byte(data), nil, nil); err == nil {
			t.Fatalf("malformed input accepted: %q", data)
		}
	}
	if _, err := ParseManifest(bytes.Repeat([]byte{' '}, maxManifestBytes+1), nil, nil); err == nil {
		t.Fatal("oversized manifest accepted")
	}
}

func TestManifestSelection(t *testing.T) {
	t.Parallel()
	m := testManifest([]byte("artifact"))
	if _, err := m.selectArtifact("linux", "amd64", ProtocolRange{Min: 2, Max: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.selectArtifact("linux", "amd64", ProtocolRange{Min: 3, Max: 4}); err == nil {
		t.Fatal("incompatible protocol accepted")
	}
	if _, err := m.selectArtifact("linux", "arm64", ProtocolRange{Min: 1, Max: 1}); err == nil {
		t.Fatal("missing artifact accepted")
	}
}

func FuzzParseManifest(f *testing.F) {
	seed, err := json.Marshal(testManifest([]byte("artifact")))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(seed)
	f.Add([]byte(`{"schema_version":1,"schema_version":2}`))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, data []byte) {
		m, parseErr := ParseManifest(data, nil, nil)
		if parseErr != nil {
			return
		}
		if validationErr := m.Validate(); validationErr != nil {
			t.Fatalf("parser accepted invalid manifest: %v", validationErr)
		}
		if m.SignatureVerified() {
			t.Fatal("unsigned fuzz input authenticated")
		}
	})
}

func FuzzSafeArtifactName(f *testing.F) {
	for _, name := range []string{"broker", "../broker", `C:\broker.exe`, "broker;id", "systems-broker_1.0_linux_arm64"} {
		f.Add(name)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if safeName(name) && (strings.ContainsAny(name, "/\\\x00\n\r'\"; $`") || strings.Contains(name, "..")) {
			t.Fatalf("unsafe name accepted: %q", name)
		}
	})
}

func BenchmarkManifestParse(b *testing.B) {
	data, err := json.Marshal(testManifest([]byte("artifact")))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, parseErr := ParseManifest(data, nil, nil); parseErr != nil {
			b.Fatal(parseErr)
		}
	}
}
