package packages

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const selectionDPKGFixture = `Package: shared-native
Status: install ok installed
Architecture: amd64
Version: 1:2.0~rc1-3+b1

Package: shared-native
Status: deinstall ok config-files
Architecture: i386
Version: 1:2.0~rc1-3+b1

`

const selectionAPKFixture = `C:Q1AAAAAAAAAAAAAAAAAAAAAAAAAAA=
P:shared-native
V:2.0_rc1-r3
A:x86_64

`

func writeSelectionFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func requireSelectionCode(t *testing.T, err error, code v1.Code) {
	t.Helper()
	native, ok := errors.AsType[*extension.Error](err)
	if !ok || native.Code != code {
		t.Fatalf("wanted %s, got %v", code, err)
	}
}

func collectSelectedFixture(t *testing.T, selected *Probe) *v1.Batch {
	t.Helper()
	// Exercise the selected native reader on every test host without changing
	// its default scope or making Collect rediscover host-native database paths.
	database, err := selected.openDatabase(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := database.file.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	batch, err := selected.collectInstalled(t.Context(), database, packageEnrichment{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func requireSelectedInventory(t *testing.T, batch *v1.Batch, family, scope string) {
	t.Helper()
	if len(batch.GetRecords()) == 0 || batch.GetMetadata().GetNamespace() != scope ||
		!batch.GetMetadata().GetEnumerationComplete() || batch.GetMetadata().GetPartial() {
		t.Fatalf("selected database did not yield a complete scoped snapshot: %v", batch)
	}
	providerID := batch.GetRecords()[0].GetInstalledPackage().GetProviderInstanceId()
	if providerID == "" {
		t.Fatal("selected inventory cannot join provider discovery")
	}
	for _, record := range batch.GetRecords() {
		entry := record.GetInstalledPackage()
		if entry.GetProvider() != family || entry.GetScope() != scope ||
			entry.GetProviderInstanceId() != providerID {
			t.Fatalf("selected snapshot mixed providers or scopes: %v", record)
		}
	}
}

func TestLinuxSelectionUsesDpkgUntilAbsentWithoutMutatingSharedProbe(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	dpkgPath, apkPath := filepath.Join(directory, "status"), filepath.Join(directory, "installed")
	writeSelectionFixture(t, apkPath, selectionAPKFixture)
	original := New(Options{Provider: dpkgProvider})
	original.path, original.auto = dpkgPath, true
	before := *original
	selectedSnapshots := make([]*Probe, 0, 3)
	var firstDpkgID string
	for _, family := range []string{dpkgProvider, apkProvider, dpkgProvider} {
		if family == dpkgProvider {
			writeSelectionFixture(t, dpkgPath, selectionDPKGFixture)
		} else if err := os.Remove(dpkgPath); err != nil {
			t.Fatal(err)
		}
		selected, err := selectLinuxDatabase(t.Context(), original, dpkgPath, apkPath)
		if err != nil {
			t.Fatal(err)
		}
		if selected == original || *original != before || selected.auto || selected.provider != family {
			t.Fatalf(
				"selection changed shared state or reused a resolved snapshot: original=%+v selected=%+v",
				original,
				selected,
			)
		}
		scope := "system"
		if family == apkProvider {
			scope = "system:layer:0"
		}
		batch := collectSelectedFixture(t, selected)
		requireSelectedInventory(t, batch, family, scope)
		if family == dpkgProvider {
			if firstDpkgID != "" && batch.GetRecords()[0].GetId() != firstDpkgID {
				t.Fatal("dpkg identity changed after an intervening APK selection")
			}
			firstDpkgID = batch.GetRecords()[0].GetId()
		}
		selectedSnapshots = append(selectedSnapshots, selected)
	}
	if selectedSnapshots[0].provider != dpkgProvider || selectedSnapshots[0].path != dpkgPath ||
		selectedSnapshots[1].provider != apkProvider || selectedSnapshots[1].path != apkPath {
		t.Fatal("later selection rewrote an earlier provider snapshot")
	}
}

func TestLinuxSelectionDoesNotReplaceDpkgErrorsWithReadableAPK(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		path  func(*testing.T) string
		cause error
		code  v1.Code
	}{
		{
			name: "directory",
			path: func(t *testing.T) string { return t.TempDir() },
			code: v1.Code_INVALID_ARGUMENT,
		},
		{
			name: "malformed-dpkg",
			path: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "status")
				writeSelectionFixture(t, path, "Package: unfinished\n")
				return path
			},
			code: v1.Code_DATA_GAP,
		},
		{
			name: "symlink",
			path: func(t *testing.T) string {
				directory := t.TempDir()
				target, link := filepath.Join(directory, "target"), filepath.Join(directory, "status")
				writeSelectionFixture(t, target, selectionDPKGFixture)
				if err := os.Symlink(target, link); err != nil {
					t.Skipf("native symlink fixture unavailable: %v", err)
				}
				return link
			},
			code: v1.Code_INVALID_ARGUMENT,
		},
		{
			name: "not-a-directory",
			path: func(t *testing.T) string {
				if runtime.GOOS == "windows" {
					t.Skip("ENOTDIR classification requires a POSIX filesystem")
				}
				parent := filepath.Join(t.TempDir(), "regular-parent")
				writeSelectionFixture(t, parent, selectionDPKGFixture)
				return filepath.Join(parent, "status")
			},
			cause: syscall.ENOTDIR,
			code:  v1.Code_INTERNAL,
		},
		{
			name:  "permission-denied",
			path:  deniedSelectionDatabase,
			cause: os.ErrPermission,
			code:  v1.Code_PERMISSION_DENIED,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dpkgPath := test.path(t)
			apkPath := filepath.Join(t.TempDir(), "installed")
			writeSelectionFixture(t, apkPath, selectionAPKFixture)
			original := New(Options{DatabasePath: dpkgPath})
			selected, err := selectLinuxDatabase(t.Context(), original, dpkgPath, apkPath)
			if test.cause != nil {
				if !errors.Is(err, test.cause) {
					t.Fatalf("selection lost the native failure: want %v, got %v", test.cause, err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if selected == nil || selected.provider != dpkgProvider || selected.path != dpkgPath {
				t.Fatalf("dpkg failure selected a different provider: %+v", selected)
			}
			batch, collectErr := selected.Collect(t.Context(), nil)
			requireSelectionCode(t, collectErr, test.code)
			if batch != nil {
				t.Fatal("readable APK masked a failed dpkg snapshot")
			}
		})
	}
}

func deniedSelectionDatabase(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("mode-bit denial requires a non-root POSIX caller; ENOTDIR remains covered")
	}
	directory := filepath.Join(t.TempDir(), "denied")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "status")
	writeSelectionFixture(t, path, selectionDPKGFixture)
	t.Cleanup(func() {
		if err := os.Chmod(directory, 0700); err != nil {
			t.Error(err)
		}
	})
	if err := os.Chmod(directory, 0); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAbsentLinuxDatabasesKeepSelectedAPKFailureEvidence(t *testing.T) {
	t.Parallel()
	directory := t.TempDir()
	dpkgPath, apkPath := filepath.Join(directory, "missing-status"), filepath.Join(directory, "missing-installed")
	original := New(Options{Provider: dpkgProvider})
	original.path, original.auto = dpkgPath, true
	before := *original
	selected, err := selectLinuxDatabase(t.Context(), original, dpkgPath, apkPath)
	if !errors.Is(err, os.ErrNotExist) || selected == nil {
		t.Fatalf("absent databases lost the selected provider or native cause: selected=%+v error=%v", selected, err)
	}
	if selected == original || *original != before || selected.provider != apkProvider ||
		selected.path != apkPath || selected.scope != "system:layer:0" {
		t.Fatalf("missing APK evidence changed shared dpkg selection: original=%+v selected=%+v", original, selected)
	}
	writeSelectionFixture(t, apkPath, selectionAPKFixture)
	requireSelectedInventory(t, collectSelectedFixture(t, selected), apkProvider, "system:layer:0")
}

func TestConfiguredAPKSelectsNativeInstalledFormatAndScope(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, fixture, nativeID, version, architecture string
	}{
		{"v2", "apk-v2-installed", "Lib_sample+native", "1.2.3_rc1-r7", "x86_64"},
		{"v3", "apk-v3-installed", "vendor-docs", "2.0_git20261101~abcdef-r12", "noarch"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(filepath.Join("testdata", test.fixture))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "installed")
			writeSelectionFixture(t, path, string(content))
			probe := New(Options{Provider: apkProvider, DatabasePath: path})
			batch, err := probe.Collect(t.Context(), &v1.Request{Fields: []string{"provider_instance_id"}})
			if err != nil {
				t.Fatal(err)
			}
			scope := databaseScope(path)
			requireSelectedInventory(t, batch, apkProvider, scope)
			if len(batch.GetRecords()) != 1 {
				t.Fatalf("APK fixture lost its native record: %v", batch.GetRecords())
			}
			record := batch.GetRecords()[0]
			entry := record.GetInstalledPackage()
			if entry.GetNativeId() != test.nativeID || entry.GetVersion() != test.version ||
				entry.GetArchitecture() != test.architecture || entry.GetNativeKind() != apkProvider ||
				record.GetId() != "apk/"+scope+"/"+test.nativeID {
				t.Fatalf("configured APK used the wrong native adapter or identity: %v", record)
			}
		})
	}
}

func TestNativeAPKConstructorKeepsLayerScopeWithControlledInstalledFile(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "installed")
	writeSelectionFixture(t, path, selectionAPKFixture)
	probe := New(Options{Provider: apkProvider})
	// Replace only the native pathname; preserve constructor-selected context.
	probe.path = path
	batch := collectSelectedFixture(t, probe)
	requireSelectedInventory(t, batch, apkProvider, "system:layer:0")
	if batch.GetRecords()[0].GetId() != "apk/system:layer:0/shared-native" {
		t.Fatal("native APK constructor used an offline database identity")
	}
}

func TestInvalidConfiguredProvidersFailBeforeMissingFileAccess(t *testing.T) {
	t.Parallel()
	for _, family := range []string{"APK", "apk ", "apt", "homebrew"} {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			probe := New(Options{Provider: family, DatabasePath: filepath.Join(t.TempDir(), "missing")})
			before := *probe
			selected, err := probe.resolveDatabase(t.Context())
			if err == nil || selected == nil || selected == probe || *probe != before {
				t.Fatal("invalid configuration lost the selected clone or changed shared state")
			}
			batch, err := probe.Collect(t.Context(), nil)
			requireSelectionCode(t, err, v1.Code_INVALID_ARGUMENT)
			if batch != nil {
				t.Fatal("invalid provider published an installed snapshot")
			}
		})
	}
}

func requireDiscoveredProviderJoin(t *testing.T, probe *Probe, installed *v1.Batch) string {
	t.Helper()
	batch, err := NewProviderProbe(probe).Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || len(installed.GetRecords()) == 0 {
		t.Fatalf("installed and provider snapshots cannot join: providers=%v installed=%v", batch, installed)
	}
	record := batch.GetRecords()[0]
	provider := record.GetPackageProvider()
	if provider.GetProviderInstanceId() == "" || record.GetId() != provider.GetProviderInstanceId() ||
		provider.GetProviderFamily() != installed.GetRecords()[0].GetInstalledPackage().GetProvider() ||
		provider.GetScope() != installed.GetRecords()[0].GetInstalledPackage().GetScope() {
		t.Fatalf("provider discovery changed the installed context: %v", record)
	}
	for _, installedRecord := range installed.GetRecords() {
		if installedRecord.GetInstalledPackage().GetProviderInstanceId() != provider.GetProviderInstanceId() {
			t.Fatalf("installed record does not join observed provider: %v", installedRecord)
		}
	}
	return provider.GetProviderInstanceId()
}

func TestProviderJoinsDistinguishFamiliesWithoutChangingNativeIdentities(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "installed")
	writeSelectionFixture(t, path, selectionDPKGFixture)
	// An explicit path with no provider must retain its offline dpkg meaning.
	dpkg := New(Options{DatabasePath: path})
	first, err := dpkg.Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := databaseScope(path)
	requireSelectedInventory(t, first, dpkgProvider, scope)
	dpkgID := requireDiscoveredProviderJoin(t, dpkg, first)
	for index, architecture := range []string{"amd64", "i386"} {
		record := first.GetRecords()[index]
		nativeID := "shared-native:" + architecture
		if record.GetId() != "dpkg/"+scope+"/"+nativeID || record.GetInstalledPackage().GetNativeId() != nativeID {
			t.Fatalf("provider qualification rewrote a native multiarch identity: %v", record)
		}
	}
	writeSelectionFixture(t, path, strings.ReplaceAll(selectionDPKGFixture, "1:2.0~rc1-3+b1", "2:3.1-12"))
	again, err := dpkg.Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if requireDiscoveredProviderJoin(t, dpkg, again) != dpkgID {
		t.Fatal("installed version change churned provider identity")
	}
	for index, record := range again.GetRecords() {
		if record.GetId() != first.GetRecords()[index].GetId() {
			t.Fatal("installed version change churned a dpkg record identity")
		}
	}
	writeSelectionFixture(t, path, selectionAPKFixture)
	wrongProvider, err := dpkg.Collect(t.Context(), nil)
	requireSelectionCode(t, err, v1.Code_DATA_GAP)
	if wrongProvider != nil {
		t.Fatal("empty-provider explicit path silently changed from dpkg to APK")
	}
	apk := New(Options{Provider: apkProvider, DatabasePath: path})
	apkBatch, err := apk.Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	requireSelectedInventory(t, apkBatch, apkProvider, scope)
	apkID := requireDiscoveredProviderJoin(t, apk, apkBatch)
	if apkID == dpkgID {
		t.Fatal("dpkg and APK at the same database scope share a provider identity")
	}
	// Real parser output also guards the per-snapshot cache key: identical
	// opaque scopes from different families must not collapse during joining.
	combined := &v1.Batch{Records: append(first.GetRecords(), apkBatch.GetRecords()...)}
	for _, record := range combined.GetRecords() {
		record.GetInstalledPackage().ProviderInstanceId = ""
	}
	joined, err := qualifyPackageProviders(combined)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range joined.GetRecords() {
		expected := dpkgID
		if record.GetInstalledPackage().GetProvider() == apkProvider {
			expected = apkID
		}
		if record.GetInstalledPackage().GetProviderInstanceId() != expected {
			t.Fatalf("per-snapshot provider cache confused families: %v", record)
		}
	}
}

func TestHomebrewProviderJoinsPreserveLegacyScopeAndNativeIDs(t *testing.T) {
	t.Parallel()
	prefixes := []string{
		filepath.Join(t.TempDir(), "private-prefix-a"),
		filepath.Join(t.TempDir(), "private-prefix-b"),
	}
	batch := &v1.Batch{}
	for _, item := range []struct {
		prefix, kind, nativeID string
	}{
		{prefixes[0], "formula", "formula/demo/1.0"},
		{prefixes[0], "cask", "cask/demo"},
		{prefixes[1], "formula", "formula/demo/1.0"},
	} {
		scope := "prefix:" + item.prefix
		batch.Records = append(batch.GetRecords(), &v1.Record{
			Id: "homebrew/" + scope + "/" + item.nativeID,
			Value: &v1.Record_InstalledPackage{InstalledPackage: &v1.InstalledPackage{
				Provider: "homebrew", Scope: scope, NativeId: item.nativeID,
				Name: "demo", Version: new("1.0"), NativeKind: item.kind, State: "installed",
			}},
		})
	}
	before := proto.Clone(batch).(*v1.Batch)
	joined, err := qualifyPackageProviders(batch)
	if err != nil {
		t.Fatal(err)
	}
	for index, record := range joined.GetRecords() {
		entry := record.GetInstalledPackage()
		prefix := strings.TrimPrefix(before.GetRecords()[index].GetInstalledPackage().GetScope(), "prefix:")
		expectedID := PackageProviderInstanceID("homebrew", HomebrewProviderScope(prefix))
		if entry.GetProviderInstanceId() != expectedID || strings.Contains(entry.GetProviderInstanceId(), prefix) {
			t.Fatalf("Homebrew installation does not join its opaque provider scope: %v", record)
		}
		unjoined := proto.Clone(record).(*v1.Record)
		unjoined.GetInstalledPackage().ProviderInstanceId = ""
		if !proto.Equal(unjoined, before.GetRecords()[index]) {
			t.Fatalf("provider join changed legacy Homebrew installation evidence: %v", record)
		}
	}
	first := joined.GetRecords()[0].GetInstalledPackage().GetProviderInstanceId()
	if first != joined.GetRecords()[1].GetInstalledPackage().GetProviderInstanceId() ||
		first == joined.GetRecords()[2].GetInstalledPackage().GetProviderInstanceId() {
		t.Fatal("Homebrew formula/cask joins collapsed prefixes or split the same provider")
	}
}

func TestCompleteSnapshotOutputBoundIncludesProviderJoinIDs(t *testing.T) {
	t.Parallel()
	const (
		paragraph   = "Package: bounded-%05d\nStatus: install ok installed\n\n"
		rawHeadroom = 64 << 10
	)
	path := filepath.Join(t.TempDir(), "status")
	sampleContent := fmt.Sprintf(paragraph, 0)
	writeSelectionFixture(t, path, sampleContent)
	probe := New(Options{DatabasePath: path})
	sample, err := probe.Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	record := sample.GetRecords()[0]
	providerID := record.GetInstalledPackage().GetProviderInstanceId()
	if providerID == "" {
		t.Fatal("bounded inventory omitted its provider join")
	}
	record.GetInstalledPackage().ProviderInstanceId = ""
	recordBytes := proto.Size(record)
	wireBytes := protowire.SizeTag(1) + protowire.SizeVarint(uint64(recordBytes)) + recordBytes
	recordCount := (maxOutputBytes - rawHeadroom) / wireBytes
	if recordCount >= maxPackages {
		t.Fatal("output-bound fixture would reach the independent record bound first")
	}
	var content strings.Builder
	content.Grow(recordCount * len(sampleContent))
	for index := range recordCount {
		fmt.Fprintf(&content, paragraph, index)
	}
	writeSelectionFixture(t, path, content.String())
	database, err := probe.openDatabase(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer database.file.Close()
	raw, err := probe.collectDatabase(t.Context(), database, packageEnrichment{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if len(raw.GetRecords()) != recordCount || proto.Size(raw) >= maxSnapshotBytes {
		t.Fatal("fixture did not fit before provider qualification")
	}
	for _, rawRecord := range raw.GetRecords() {
		rawRecord.GetInstalledPackage().ProviderInstanceId = providerID
	}
	if proto.Size(raw) < maxSnapshotBytes {
		t.Fatal("fixture no longer crosses the full encoded bound after provider qualification")
	}
	published, err := probe.Collect(t.Context(), nil)
	requireSelectionCode(t, err, v1.Code_RESOURCE_EXHAUSTED)
	if published != nil {
		t.Fatal("provider join IDs escaped the complete snapshot output bound")
	}
}
