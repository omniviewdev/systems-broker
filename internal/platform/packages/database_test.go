package packages_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func openedFixture(t *testing.T, p *packages.Probe) *packages.HeldDatabaseForTest {
	t.Helper()
	database, err := packages.HoldDatabaseForTest(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := database.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return database
}

func collectOpenedFixture(t *testing.T, database *packages.HeldDatabaseForTest) *v1.Batch {
	t.Helper()
	batch, err := database.Collect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetSyncState() != v1.SyncState_PARTIAL {
		t.Fatalf("revision uncertainty asserted a complete replacement: %v", batch.GetMetadata())
	}
	return batch
}

func TestPathReplacementKeepsHeldFileAsPartialEvidence(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, "Package: old-package\nStatus: deinstall ok config-files\nArchitecture: amd64\n\n")
	before := collectFixture(t, p, nil)
	database := openedFixture(t, p)
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(
		replacement,
		[]byte("Package: new-package\nStatus: install ok installed\nArchitecture: amd64\n\n"),
		0600,
	); err != nil {
		t.Fatal(err)
	}
	// Keep modification time equal so identity, not just time, must detect the
	// replaced pathname. The held old file remains a genuine disk observation.
	if err := os.Chtimes(replacement, database.ModTime(), database.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	batch := collectOpenedFixture(t, database)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "old-package" {
		t.Fatal("path replacement discarded held native evidence or read the replacement")
	}
	limitations := strings.Join(batch.GetMetadata().GetLimitations(), " ")
	if !strings.Contains(limitations, "pathname changed") || !strings.Contains(limitations, "before=") ||
		!strings.Contains(limitations, "after=") {
		t.Fatal("before/after pathname revision evidence disappeared")
	}
	if bytes.Equal(
		before.GetRecords()[0].GetInstalledPackage().GetProviderRevision(),
		batch.GetRecords()[0].GetInstalledPackage().GetProviderRevision(),
	) {
		t.Fatal("raced observation reused a stable complete-observation revision")
	}
}

func TestHeldFileChangeKeepsObservedNativeRecordsAsPartialEvidence(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, "Package: before-change\nStatus: install ok installed\n\n")
	database := openedFixture(t, p)
	if err := os.WriteFile(
		path,
		[]byte("Package: after-change-with-longer-name\nStatus: install reinstreq half-installed\n\n"),
		0600,
	); err != nil {
		t.Fatal(err)
	}
	batch := collectOpenedFixture(t, database)
	if len(batch.GetRecords()) != 1 ||
		batch.GetRecords()[0].GetInstalledPackage().GetName() != "after-change-with-longer-name" ||
		batch.GetRecords()[0].GetInstalledPackage().GetState() != "half-installed" {
		t.Fatal("changed held file lost its actual parsed records")
	}
	if !strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), " "), "held dpkg status file changed") {
		t.Fatal("held-file change was not disclosed")
	}
}

func TestPathRemovalDoesNotFabricatePackageRemovals(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, nativeFixture)
	database := openedFixture(t, p)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	batch := collectOpenedFixture(t, database)
	if len(batch.GetRecords()) != 3 ||
		!strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), " "), "pathname became unavailable") {
		t.Fatal("removed pathname erased held records or lost uncertainty")
	}
}

func TestValidPrefixAfterTruncationCannotProveEnumeration(t *testing.T) {
	t.Parallel()
	first := "Package: preserved\nStatus: install ok installed\n\n"
	p, path := fixtureProbe(t, first+"Package: formerly-present\nStatus: install ok installed\n\n")
	database := openedFixture(t, p)
	if err := os.Truncate(path, int64(len(first))); err != nil {
		t.Fatal(err)
	}
	batch := collectOpenedFixture(t, database)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "preserved" {
		t.Fatal("valid held-file prefix was discarded or replaced with invented records")
	}
	if !strings.Contains(strings.Join(batch.GetMetadata().GetLimitations(), " "), "Bytes read differ") {
		t.Fatal("truncated read lost its size evidence")
	}
}

func TestMalformedPrefixAfterTruncationIsNotEmptySuccess(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, nativeFixture)
	database := openedFixture(t, p)
	if err := os.Truncate(path, int64(len("Package: libsample\n"))); err != nil {
		t.Fatal(err)
	}
	batch, err := database.Collect(t.Context())
	requireCode(t, err, v1.Code_DATA_GAP)
	if batch != nil {
		t.Fatal("malformed truncated input became an empty replacement")
	}
}

func TestDatabaseScopeStaysStableAcrossFileReplacement(t *testing.T) {
	t.Parallel()
	p, path := fixtureProbe(t, nativeFixture)
	before := collectFixture(t, p, nil)
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err := os.WriteFile(replacement, []byte(nativeFixture), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	after := collectFixture(
		t,
		packages.New(packages.Options{DatabasePath: filepath.Join(filepath.Dir(path), ".", "status")}),
		nil,
	)
	if before.GetRecords()[0].GetId() != after.GetRecords()[0].GetId() ||
		before.GetRecords()[0].GetInstalledPackage().
			GetScope() !=
			after.GetRecords()[0].GetInstalledPackage().
				GetScope() {
		t.Fatal("package identity incorrectly followed weak file revisions")
	}
	other, _ := fixtureProbe(t, nativeFixture)
	otherBatch := collectFixture(t, other, nil)
	if otherBatch.GetRecords()[0].GetId() == before.GetRecords()[0].GetId() {
		t.Fatal("different operator databases shared a package scope")
	}
}
