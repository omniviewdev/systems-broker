//go:build darwin

package packages_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

func TestHomebrewProvidersKeepPrefixIdentityWithoutReadingInstalledEntries(t *testing.T) {
	t.Parallel()
	first, second := homebrewPrefix(t), homebrewPrefix(t)
	writeHomebrewMetadata(t, first, "Cellar/hidden/7.0.13/INSTALL_RECEIPT.json", "not valid JSON")
	writeHomebrewMetadata(
		t,
		second,
		"Caskroom/hidden/.metadata/latest/20260101000000/Casks/hidden.rb",
		"raise 'must never evaluate'",
	)
	batch, err := packages.CollectHomebrewProvidersForTest(t.Context(), []string{first, second})
	if err != nil || len(batch.GetRecords()) != 2 || batch.GetMetadata().GetPartial() {
		t.Fatalf("discovery scanned damaged installed entries or collapsed prefixes: %v, %v", batch, err)
	}
	for index, prefix := range []string{first, second} {
		provider := batch.GetRecords()[index].GetPackageProvider()
		if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE ||
			provider.GetProviderFamily() != "homebrew" || provider.EngineVersion != nil || provider.GetEngineVersionSource() != "" ||
			provider.GetScope() != packages.HomebrewProviderScope(prefix) ||
			provider.GetProviderInstanceId() != packages.PackageProviderInstanceID(
				"homebrew",
				packages.HomebrewProviderScope(prefix),
			) {
			t.Fatalf("per-prefix native access or opaque identity changed: %v", provider)
		}
		requireProviderField(t, provider, "desired_state", v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED)
		homepage := requireProviderField(
			t,
			provider,
			"metadata.homepage",
			v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
		)
		if !strings.Contains(homepage.GetLimitation(), "cask") {
			t.Fatal("Homebrew advertised formula homepage enrichment")
		}
		receiptVersion := requireProviderField(
			t,
			provider,
			"metadata.package_manager_version",
			v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
		)
		if !strings.Contains(receiptVersion.GetLimitation(), "not the current") {
			t.Fatal("receipt version contract implied current native engine version")
		}
	}
	if batch.GetRecords()[0].GetId() == batch.GetRecords()[1].GetId() {
		t.Fatal("separate Homebrew prefixes share a fabricated provider instance")
	}
	encoded, marshalErr := protojson.Marshal(batch)
	if marshalErr != nil || strings.Contains(string(encoded), first) || strings.Contains(string(encoded), second) ||
		strings.Contains(string(encoded), "hidden") || strings.Contains(string(encoded), "7.0.13") {
		t.Fatalf("provider evidence disclosed native paths, entries, or receipt version: %s, %v", encoded, marshalErr)
	}
}

func TestHomebrewProviderDiscoveryNeverExecutesBrew(t *testing.T) {
	t.Parallel()
	prefix := homebrewPrefix(t)
	if err := os.Mkdir(filepath.Join(prefix, "Cellar"), 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(prefix, "must-not-exist")
	executable := writeHomebrewMetadata(t, prefix, "bin/brew", "#!/bin/sh\ntouch '"+sentinel+"'\n")
	if err := os.Chmod(executable, 0o700); err != nil {
		t.Fatal(err)
	}
	batch, err := packages.DiscoverHomebrewProvidersForTest(t.Context(), prefix, filepath.Join(prefix, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, record := range batch.GetRecords() {
		if record.GetId() == packages.PackageProviderInstanceID("homebrew", packages.HomebrewProviderScope(prefix)) {
			found++
		}
	}
	if found != 1 {
		t.Fatalf("safe prefix discovery did not deduplicate explicit and PATH evidence: %v", batch)
	}
	if _, statErr := os.Lstat(sentinel); !os.IsNotExist(statErr) {
		t.Fatalf("native provider discovery executed brew: %v", statErr)
	}
}

func TestHomebrewProviderMissingAndUnsafeDirectoriesRemainDistinct(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"missing", "regular file", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			prefix := homebrewPrefix(t)
			want := v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING
			switch mode {
			case "regular file":
				writeHomebrewMetadata(t, prefix, "Cellar", "not a directory")
				want = v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED
			case "symlink":
				if err := os.Symlink(homebrewPrefix(t), filepath.Join(prefix, "Cellar")); err != nil {
					t.Fatal(err)
				}
				want = v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED
			case "missing":
			}
			batch, err := packages.CollectHomebrewProvidersForTest(t.Context(), []string{prefix})
			if err != nil || len(batch.GetRecords()) != 1 ||
				batch.GetRecords()[0].GetPackageProvider().GetReadStatus() != want {
				t.Fatalf("native directory observation became inventory availability: %v, %v", batch, err)
			}
		})
	}
}

func TestHomebrewProviderDenialDoesNotFallThroughToReadableCaskroom(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("native mode-bit denial requires a non-root caller")
	}
	prefix := homebrewPrefix(t)
	cellar := filepath.Join(prefix, "Cellar")
	if err := os.Mkdir(cellar, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cellar, 0o700) })
	if err := os.Mkdir(filepath.Join(prefix, "Caskroom"), 0o700); err != nil {
		t.Fatal(err)
	}
	batch, err := packages.CollectHomebrewProvidersForTest(t.Context(), []string{prefix})
	if err != nil || len(batch.GetRecords()) != 1 {
		t.Fatalf("native denial lost selected scope: %v, %v", batch, err)
	}
	provider := batch.GetRecords()[0].GetPackageProvider()
	if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_DENIED ||
		provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED {
		t.Fatalf("denied Cellar became readable or unsupported via Caskroom: %v", provider)
	}
}

func TestHomebrewProviderDiscoveryBoundsAndCancellation(t *testing.T) {
	t.Parallel()
	prefixes := make([]string, 17)
	for index := range prefixes {
		prefixes[index] = homebrewPrefix(t)
	}
	_, err := packages.CollectHomebrewProvidersForTest(t.Context(), prefixes)
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	_, err = packages.DiscoverHomebrewProvidersForTest(t.Context(), "", strings.Repeat("x", (64<<10)+1))
	requireCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	_, err = packages.DiscoverHomebrewProvidersForTest(t.Context(), "relative-private-prefix", "")
	requireCode(t, err, v1.Code_DATA_GAP)
	if strings.Contains(err.Error(), "relative-private-prefix") {
		t.Fatal("invalid prefix discovery disclosed operator configuration")
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = packages.CollectHomebrewProvidersForTest(canceled, prefixes[:1])
	requireCode(t, err, v1.Code_CANCELLED)
}

func TestHomebrewPrefixDiscoveryDenialDoesNotFallbackOrDisclosePaths(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("native mode-bit denial requires a non-root caller")
	}
	locked := homebrewPrefix(t)
	prefix := filepath.Join(locked, "private-prefix")
	if err := os.MkdirAll(filepath.Join(prefix, "Cellar"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(locked, 0o700); err != nil {
			t.Error(err)
		}
	})
	batch, err := packages.DiscoverHomebrewProvidersForTest(t.Context(), prefix, "")
	requireCode(t, err, v1.Code_PERMISSION_DENIED)
	if batch != nil || strings.Contains(err.Error(), prefix) || strings.Contains(err.Error(), locked) {
		t.Fatalf("denied prefix fell back to another prefix or disclosed a native path: %v, %v", batch, err)
	}
}

func TestHomebrewCapabilityIgnoresAbsentCandidatesButKeepsNativeEvidence(t *testing.T) {
	t.Parallel()
	missing, readable := homebrewPrefix(t), homebrewPrefix(t)
	if err := os.Mkdir(filepath.Join(readable, "Cellar"), 0o700); err != nil {
		t.Fatal(err)
	}
	batch, err := packages.CollectHomebrewProvidersForTest(t.Context(), []string{missing, readable})
	if err != nil || len(batch.GetRecords()) != 2 ||
		batch.GetRecords()[0].GetPackageProvider().
			GetReadStatus() !=
			v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING ||
		packages.ProviderBatchCapabilityForTest(batch) != v1.CapabilityStatus_AVAILABLE {
		t.Fatalf("absent conventional candidate hid a separate readable native prefix: %v, %v", batch, err)
	}
	absent, err := packages.CollectHomebrewProvidersForTest(t.Context(), []string{missing})
	if err != nil || packages.ProviderBatchCapabilityForTest(absent) != v1.CapabilityStatus_FAILED {
		t.Fatalf("absence became readable native inventory: %v, %v", absent, err)
	}
}
