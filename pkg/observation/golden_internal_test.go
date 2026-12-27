package observation

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// updateGolden is set by UPDATE_GOLDEN=1 to rewrite the goldens that a deliberate behavior change affects.
func updateGolden() bool { return os.Getenv("UPDATE_GOLDEN") != "" }

// requireGolden compares the complete JSON form of got with testdata/<name>.golden.
// Characterization sequences use it to pin every observable result of a refactored projection.
func requireGolden(t *testing.T, name string, got any) {
	t.Helper()
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if updateGolden() {
		if mkdirErr := os.MkdirAll("testdata", 0o750); mkdirErr != nil {
			t.Fatal(mkdirErr)
		}
	}
	root, err := os.OpenRoot("testdata")
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if updateGolden() {
		if writeErr := root.WriteFile(name+".golden", encoded, 0o600); writeErr != nil {
			t.Fatal(writeErr)
		}
		return
	}
	want, err := root.ReadFile(name + ".golden")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, encoded) {
		t.Fatalf("%s differs from its golden file; run with UPDATE_GOLDEN=1 to inspect the change:\n%s", name, encoded)
	}
}
