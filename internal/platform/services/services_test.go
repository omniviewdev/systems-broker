package services //nolint:testpackage // Fixtures inspect private D-Bus conversions, bounds, and copy isolation.

import (
	"reflect"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestRelationshipsCopiesSortsAndDeduplicates(t *testing.T) {
	t.Parallel()
	input := []string{"network.target", "db.service", "db.service", "a.socket"}
	got, limited, err := relationships(input)
	if err != nil || limited {
		t.Fatalf("relationships=%v limited=%v err=%v", got, limited, err)
	}
	if !reflect.DeepEqual(got, []string{"a.socket", "db.service", "network.target"}) {
		t.Fatalf("relationships = %v", got)
	}
	got[0] = "changed.service"
	if input[3] != "a.socket" {
		t.Fatal("conversion modified D-Bus data")
	}
	if _, _, signatureErr := relationships([]any{"a.service"}); signatureErr == nil {
		t.Fatal("accepted wrong native signature")
	}
	for _, input := range [][]string{{"unit-without-suffix"}, {"bad\x00.service"}, {strings.Repeat("x", maxTextBytes) + ".service"}, {string([]byte{255}) + ".service"}} {
		if _, _, conversionErr := relationships(input); conversionErr == nil {
			t.Fatalf("accepted invalid relationships %q", input)
		}
	}
}

func TestRelationshipsAndPIDBounds(t *testing.T) {
	t.Parallel()
	input := make([]string, maxRelationships+1)
	for index := range input {
		input[index] = "same.service"
	}
	got, limited, err := relationships(input)
	if err != nil || !limited || !reflect.DeepEqual(got, []string{"same.service"}) {
		t.Fatalf("bound: got=%v limited=%v err=%v", got, limited, err)
	}
	if pid, pidErr := mainPID(uint32(4294967295)); pidErr != nil || pid != 4294967295 {
		t.Fatalf("MainPID=%d err=%v", pid, pidErr)
	}
	for _, input := range []any{int32(-1), uint64(1), "1", nil} {
		if _, pidErr := mainPID(input); pidErr == nil {
			t.Fatalf("accepted MainPID type %T", input)
		}
	}
}

func TestPartialMetadataDeduplicatesReasons(t *testing.T) {
	t.Parallel()
	batch := &v1.Batch{Metadata: &v1.Metadata{}}
	partial(batch, "native gap")
	partial(batch, "native gap")
	if !batch.GetMetadata().GetPartial() || batch.GetSyncState() != v1.SyncState_PARTIAL ||
		len(batch.GetMetadata().GetLimitations()) != 1 {
		t.Fatalf("batch = %v", batch)
	}
}

func FuzzRelationshipConversion(f *testing.F) {
	f.Add("network.target\ndb.service\ndb.service")
	f.Add("\x00bad.service")
	f.Fuzz(func(t *testing.T, input string) {
		values := strings.Split(input, "\n")
		result, _, err := relationships(values)
		if err != nil {
			return
		}
		if len(result) > maxRelationships {
			t.Fatal("relationship count exceeds bound")
		}
		for index, value := range result {
			if len(value) > maxTextBytes || strings.IndexByte(value, 0) >= 0 {
				t.Fatal("invalid converted value")
			}
			if index > 0 && result[index-1] >= value {
				t.Fatal("result is not sorted and unique")
			}
		}
	})
}

func BenchmarkRelationshipConversion(b *testing.B) {
	input := []string{"network-online.target", "db.service", "db.service", "local-fs.target", "a.socket"}
	b.ReportAllocs()
	for b.Loop() {
		if _, _, err := relationships(input); err != nil {
			b.Fatal(err)
		}
	}
}
