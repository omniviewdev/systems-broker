package packages_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func TestEveryNativeInstallationStateRemainsDistinct(t *testing.T) {
	t.Parallel()
	states := []string{
		"not-installed",
		"config-files",
		"half-installed",
		"unpacked",
		"half-configured",
		"triggers-awaited",
		"triggers-pending",
		"installed",
	}
	var content strings.Builder
	for index, state := range states {
		fmt.Fprintf(&content, "Package: native-state-%d\nStatus: unknown reinstreq %s\n\n", index, state)
	}
	p, _ := fixtureProbe(t, content.String())
	batch := collectFixture(t, p, nil)
	for index, state := range states {
		native := batch.GetRecords()[index].GetInstalledPackage()
		if native.GetState() != state || native.GetDesiredState() != "unknown" ||
			native.GetErrorState() != "reinstreq" {
			t.Fatalf("native state %q was normalized: %v", state, native)
		}
	}
}

func TestRecordLimitUsesRealNativeFile(t *testing.T) {
	t.Parallel()
	var content strings.Builder
	for index := range maxPackages + 1 {
		fmt.Fprintf(&content, "Package: p%d\nStatus: install ok installed\n\n", index)
	}
	_, path := fixtureProbe(t, content.String())
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	// The default system scope allows the record ceiling to be reached before
	// the independent encoded-output ceiling. The bytes still come from disk.
	_, stats, err := packages.DecodeDatabaseForTest(t.Context(), file, "system", false)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if stats.RecordCount != maxPackages || !strings.Contains(err.Error(), "65536-entry") {
		t.Fatalf("record ceiling was not enforced at the native boundary: count=%d err=%v", stats.RecordCount, err)
	}
}

func TestFailedCollectionReleasesAdmissionAndFile(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, "Package: incomplete\n")
	_, err := p.Collect(t.Context(), nil)
	requireCode(t, err, v1.Code_DATA_GAP)
	if writeErr := os.WriteFile(path, []byte(nativeFixture), 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	batch := collectFixture(t, p, nil)
	if len(batch.GetRecords()) != 3 {
		t.Fatal("failed collection retained admission or stale parsed state")
	}
}

func TestTooManySelectorsAndNonASCIIStatusFail(t *testing.T) {
	t.Parallel()
	p, _ := fixtureProbe(t, nativeFixture)
	_, err := p.Collect(t.Context(), &v1.Request{Fields: strings.Fields(strings.Repeat("description ", 17))})
	requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	_, err = p.Collect(t.Context(), &v1.Request{Operation: v1.Operation(1000)})
	requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	malformedProbe, _ := fixtureProbe(t, "Package: unicode-state\nStatus: install\u00a0ok installed\n")
	_, err = malformedProbe.Collect(t.Context(), nil)
	requireCode(t, err, v1.Code_DATA_GAP)
}

func TestLegacyRawVersionIsNotNormalizedOrCompared(t *testing.T) {
	t.Parallel()
	const version = "1:2.0_legacy~rc1-3+b1"
	p, _ := fixtureProbe(t, "Package: legacy-version\nStatus: install ok installed\nVersion: "+version+"\n")
	batch := collectFixture(t, p, nil)
	if batch.GetRecords()[0].GetInstalledPackage().GetVersion() != version {
		t.Fatal("native version policy or normalization changed raw evidence")
	}
}
