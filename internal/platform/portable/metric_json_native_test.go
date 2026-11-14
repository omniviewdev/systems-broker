//go:build darwin || windows

package portable //nolint:testpackage // Shares assertions with private native ABI conversion fixtures.

import (
	"encoding/json"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func assertNativeProcessMetricJSON(t *testing.T, entry *v1.Process, want map[string]string) {
	t.Helper()
	encoded, err := protojson.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if decodeErr := json.Unmarshal(encoded, &fields); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	for _, name := range []string{"cpuUserNs", "cpuSystemNs", "rssBytes", "virtualBytes", "threads"} {
		expected, wantPresent := want[name]
		actual, gotPresent := fields[name]
		if gotPresent != wantPresent || gotPresent && string(actual) != expected {
			t.Fatalf("metric %s: got %s (present=%v), want %s (present=%v): %s",
				name, actual, gotPresent, expected, wantPresent, encoded)
		}
	}
}
