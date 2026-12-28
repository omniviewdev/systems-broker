package packages_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func holdAPKPath(t *testing.T, path string) *packages.HeldDatabaseForTest {
	t.Helper()
	held, err := packages.HoldAPKDatabaseForTest(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := held.Close(); closeErr != nil && !errors.Is(closeErr, os.ErrClosed) {
			t.Errorf("close held APK fixture: %v", closeErr)
		}
	})
	return held
}

func holdAPKFixture(t *testing.T, content string) (*packages.HeldDatabaseForTest, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "installed")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return holdAPKPath(t, path), path
}

func collectAPKOpenedFixture(
	t *testing.T,
	held *packages.HeldDatabaseForTest,
	description, metadata bool,
) *v1.Batch {
	t.Helper()
	batch, err := held.CollectAPK(t.Context(), description, metadata)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func requireAPKPartialEnumeration(t *testing.T, batch *v1.Batch) {
	t.Helper()
	if !batch.GetMetadata().GetPartial() || batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetSyncState() != v1.SyncState_PARTIAL {
		t.Fatalf("uncertain held-file evidence asserted a complete replacement: %v", batch.GetMetadata())
	}
}

func TestAPKCollectorStableRevisionsAndScopedNativeEvidence(t *testing.T) {
	t.Parallel()
	held, path := holdAPKFixture(t, apkSourceFixture(t, "apk-v2-installed"))
	batch := collectAPKOpenedFixture(t, held, true, true)
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetSyncState() != v1.SyncState_SYNCHRONIZED || len(batch.GetRecords()) != 1 {
		t.Fatalf("stable native file was not complete in its declared scope: %v", batch)
	}
	native := batch.GetRecords()[0].GetInstalledPackage()
	if native.GetProvider() != "apk" || native.GetNativeKind() != "apk" ||
		!strings.HasPrefix(native.GetScope(), "database:") ||
		batch.GetRecords()[0].GetId() != "apk/"+native.GetScope()+"/Lib_sample+native" ||
		batch.GetMetadata().GetNamespace() != native.GetScope() ||
		batch.GetMetadata().GetSource() != "apk:configured-installed-file" || len(native.GetProviderRevision()) != 32 {
		t.Fatalf("collector lost qualified identity, source or revision: %v", batch)
	}
	limits := strings.Join(batch.GetMetadata().GetLimitations(), " ")
	for _, fragment := range []string{"additional database layers", "2.14.13", "3.0.9", "not inferred", "World constraints"} {
		if !strings.Contains(limits, fragment) {
			t.Fatalf("APK native coverage omitted %q: %s", fragment, limits)
		}
	}
	if strings.Contains(limits, "dpkg") || strings.Contains(limits, path) ||
		batch.GetCollectionStartUnixNano() > batch.GetCollectionEndUnixNano() {
		t.Fatalf("APK collector leaked a path, claimed dpkg evidence, or reversed observation time: %v", batch)
	}
	again := collectAPKOpenedFixture(t, holdAPKPath(t, path), true, true)
	if again.GetRecords()[0].GetId() != batch.GetRecords()[0].GetId() ||
		!bytes.Equal(again.GetRecords()[0].GetInstalledPackage().GetProviderRevision(), native.GetProviderRevision()) {
		t.Fatal("unchanged held file changed native identity or weak revision")
	}
	if err := held.Close(); err != nil {
		t.Fatalf("collector closed caller-owned descriptor: %v", err)
	}
}

func TestAPKEmptyNativeDatabaseIsCompleteOnlyWithinHeldScope(t *testing.T) {
	t.Parallel()
	held, _ := holdAPKFixture(t, "")
	batch := collectAPKOpenedFixture(t, held, false, false)
	if len(batch.GetRecords()) != 0 || batch.GetMetadata().GetPartial() ||
		!batch.GetMetadata().GetEnumerationComplete() || batch.GetSyncState() != v1.SyncState_SYNCHRONIZED ||
		!strings.HasPrefix(batch.GetMetadata().GetNamespace(), "database:") {
		t.Fatalf("valid empty native installed file fabricated records or global coverage: %v", batch)
	}
}

func TestAPKPathReplacementPreservesHeldPackageEvidence(t *testing.T) {
	t.Parallel()
	skipHeldReplacementOnWindows(t)
	held, path := holdAPKFixture(t, apkParagraph("held-package", "1-r0", ""))
	replacement := filepath.Join(filepath.Dir(path), "installed.new")
	if err := os.WriteFile(replacement, []byte(apkParagraph("replacement-package", "2-r0", "")), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	batch := collectAPKOpenedFixture(t, held, false, false)
	requireAPKPartialEnumeration(t, batch)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "held-package" {
		t.Fatalf("pathname replacement discarded held evidence or reopened replacement: %v", batch.GetRecords())
	}
	replacementBatch := collectAPKOpenedFixture(t, holdAPKPath(t, path), false, false)
	old := batch.GetRecords()[0].GetInstalledPackage()
	current := replacementBatch.GetRecords()[0].GetInstalledPackage()
	if current.GetName() != "replacement-package" || current.GetScope() != old.GetScope() ||
		bytes.Equal(current.GetProviderRevision(), old.GetProviderRevision()) {
		t.Fatalf("scope was inode-derived or pathname replacement vanished from revision: %v / %v", old, current)
	}
}

func TestAPKPathRemovalCannotFabricatePackageRemovals(t *testing.T) {
	t.Parallel()
	held, path := holdAPKFixture(t, apkParagraph("held-package", "1-r0", ""))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	batch := collectAPKOpenedFixture(t, held, false, false)
	requireAPKPartialEnumeration(t, batch)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "held-package" ||
		len(batch.GetRecords()[0].GetInstalledPackage().GetProviderRevision()) != 32 {
		t.Fatalf("missing pathname erased held native evidence: %v", batch)
	}
}

func TestAPKChangedHeldFileReturnsObservedRecordsAsPartial(t *testing.T) {
	t.Parallel()
	held, path := holdAPKFixture(t, apkParagraph("changed-package", "1-r0", ""))
	if err := os.WriteFile(path, []byte(apkParagraph("changed-package", "2-r0", "")), 0600); err != nil {
		t.Fatal(err)
	}
	changedTime := held.ModTime().Add(time.Hour)
	if err := os.Chtimes(path, changedTime, changedTime); err != nil {
		t.Fatal(err)
	}
	batch := collectAPKOpenedFixture(t, held, false, false)
	requireAPKPartialEnumeration(t, batch)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetVersion() != "2-r0" {
		t.Fatalf("native held-file change lost observed record: %v", batch.GetRecords())
	}
}

func TestAPKTruncatedCompletePrefixDoesNotProveEnumeration(t *testing.T) {
	t.Parallel()
	first := apkParagraph("first", "1-r0", "")
	held, path := holdAPKFixture(t, first+apkParagraph("second", "2-r0", ""))
	if err := os.Truncate(path, int64(len(first))); err != nil {
		t.Fatal(err)
	}
	batch := collectAPKOpenedFixture(t, held, false, false)
	requireAPKPartialEnumeration(t, batch)
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetInstalledPackage().GetName() != "first" {
		t.Fatalf("complete held prefix was not retained as partial evidence: %v", batch.GetRecords())
	}
}

func TestAPKDescriptionTruncationDoesNotClaimAnEnumerationGap(t *testing.T) {
	t.Parallel()
	content := apkParagraph("description", "1-r0", "T:"+strings.Repeat("x", maxDescriptionBytes+1)+"\n")
	held, _ := holdAPKFixture(t, content)
	batch := collectAPKOpenedFixture(t, held, true, false)
	if !batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() ||
		batch.GetSyncState() != v1.SyncState_PARTIAL || len(batch.GetRecords()) != 1 ||
		len(batch.GetRecords()[0].GetInstalledPackage().GetDescription()) != maxDescriptionBytes ||
		batch.GetRecords()[0].GetInstalledPackage().GetMetadata() != nil {
		t.Fatalf("bounded enrichment loss became a false removal signal or eager metadata: %v", batch)
	}
}

func TestAPKFailedReadsLeaveDescriptorCleanupToCaller(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, content   string
		cancel, expired bool
		code            v1.Code
	}{
		{name: "malformed", content: "P:native\nV:1-r0\n", code: v1.Code_DATA_GAP},
		{name: "unsupported", content: "ADB.\x00\x00\x00\x00", code: v1.Code_UNSUPPORTED},
		{name: "canceled", content: apkParagraph("native", "1-r0", ""), cancel: true, code: v1.Code_CANCELLED},
		{
			name: "expired", content: apkParagraph("native", "1-r0", ""),
			expired: true, code: v1.Code_DEADLINE_EXCEEDED,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			held, _ := holdAPKFixture(t, test.content)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if test.expired {
				expired, cancelDeadline := context.WithDeadline(ctx, time.Unix(0, 0))
				defer cancelDeadline()
				ctx = expired
			}
			if test.cancel {
				cancel()
			}
			batch, err := held.CollectAPK(ctx, false, false)
			requireCode(t, err, test.code)
			if batch != nil {
				t.Fatal("failed native read published a replacement inventory")
			}
			if closeErr := held.Close(); closeErr != nil {
				t.Fatalf("failed read lost caller-owned descriptor: %v", closeErr)
			}
		})
	}
}
