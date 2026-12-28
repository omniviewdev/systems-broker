package packages_test

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/packages"
)

const providerReadBound = 4096

func collectProviderFixture(t *testing.T, inventory *packages.Probe) (*v1.Batch, *v1.PackageProvider) {
	t.Helper()
	batch, err := packages.NewProviderProbe(inventory).Collect(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(batch.GetRecords()) != 1 || batch.GetRecords()[0].GetPackageProvider() == nil {
		t.Fatalf("selected provider evidence missing: %v", batch)
	}
	provider := batch.GetRecords()[0].GetPackageProvider()
	if batch.GetRecords()[0].GetId() != provider.GetProviderInstanceId() {
		t.Fatal("provider payload and record identities differ")
	}
	return batch, provider
}

func requireProviderField(
	t *testing.T,
	provider *v1.PackageProvider,
	field string,
	support v1.PackageFieldSupport,
) *v1.PackageFieldCapability {
	t.Helper()
	for _, capability := range provider.GetFieldCapabilities() {
		if capability.GetField() == field {
			if capability.GetSupport() != support {
				t.Fatalf("field %s support = %s, want %s", field, capability.GetSupport(), support)
			}
			return capability
		}
	}
	t.Fatalf("field contract %s missing", field)
	return nil
}

func TestProviderDiscoveryDoesNotScanInventoryOrEnrichment(t *testing.T) {
	t.Parallel()
	content := "Package: sample\nStatus: install ok installed\nVersion: 2:1.0-3\nX-Padding: " +
		strings.Repeat("x", providerReadBound) + "\n\nnot a native package record\n"
	inventory, path := fixtureProbe(t, content)
	batch, provider := collectProviderFixture(t, inventory)
	if provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED ||
		provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE ||
		provider.GetInventoryBackend() != "dpkg-status-file" || provider.GetInstalledFormat() != "dpkg-status-deb822" ||
		provider.EngineVersion != nil || provider.GetEngineVersionSource() != "" {
		t.Fatalf("bounded discovery conflated supported format, native version, and access: %v", provider)
	}
	if batch.GetMetadata().GetPartial() || !batch.GetMetadata().GetEnumerationComplete() ||
		provider.GetLimits().GetDiscoveryReadBytes() != providerReadBound {
		t.Fatalf("bounded provider evidence changed: %v", batch)
	}
	if capability := packages.NewProviderProbe(inventory).
		Capability(t.Context()); capability.GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatalf("capability scanned invalid installed entries: %v", capability)
	}
	if capability := inventory.Capability(t.Context()); capability.GetStatus() != v1.CapabilityStatus_AVAILABLE {
		t.Fatalf("inventory capability scanned invalid installed entries instead of cheap discovery: %v", capability)
	}
	if _, err := inventory.Collect(t.Context(), nil); err == nil {
		t.Fatal("fixture no longer distinguishes cheap discovery from a full inventory parse")
	}
	encoded, err := protojson.Marshal(batch)
	if err != nil || strings.Contains(string(encoded), path) || strings.Contains(string(encoded), "sample") {
		t.Fatalf("provider discovery exposed native path or installed entries: %s, %v", encoded, err)
	}
	description := requireProviderField(
		t,
		provider,
		"description",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
	)
	if !slices.Equal(description.GetSelectors(), []string{"description", "installed_package.description"}) {
		t.Fatalf("description selectors differ from accepted inventory selectors: %v", description)
	}
	homepage := requireProviderField(
		t,
		provider,
		"metadata.homepage",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
	)
	if !slices.Equal(homepage.GetSelectors(), []string{"metadata", "installed_package.metadata"}) {
		t.Fatalf("metadata capability advertised unimplemented nested selectors: %v", homepage)
	}
	requireProviderField(t, provider, "version", v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED)
	unsupported := requireProviderField(
		t,
		provider,
		"metadata.package_manager_version",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED,
	)
	if len(unsupported.GetSelectors()) != 0 {
		t.Fatal("unsupported field advertised a request selector")
	}
}

func TestProviderIdentityJoinsInventoryAndIgnoresFileRevision(t *testing.T) {
	t.Parallel()
	inventory, path := fixtureProbe(t, "Package: sample\nStatus: install ok installed\nVersion: 1\n")
	_, before := collectProviderFixture(t, inventory)
	native := collectFixture(t, inventory, nil).GetRecords()[0].GetInstalledPackage()
	if before.GetScope() != native.GetScope() || before.GetProviderInstanceId() != native.GetProviderInstanceId() {
		t.Fatalf("installed evidence cannot join its exact selected provider: %v / %v", before, native)
	}
	if err := os.WriteFile(
		path,
		[]byte("Package: changed\nStatus: hold ok installed\nVersion: 2\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	_, after := collectProviderFixture(t, inventory)
	other, _ := fixtureProbe(t, "Package: changed\nStatus: hold ok installed\nVersion: 2\n")
	_, distinct := collectProviderFixture(t, other)
	if before.GetProviderInstanceId() != after.GetProviderInstanceId() ||
		before.GetProviderInstanceId() == distinct.GetProviderInstanceId() ||
		before.GetProviderInstanceId() != packages.PackageProviderInstanceID("dpkg", before.GetScope()) {
		t.Fatal("provider identity followed file revision or collapsed separate configured scopes")
	}
}

func TestProviderNativeMissingMalformedAndFormatEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		content  string
		provider string
		read     v1.PackageProviderReadStatus
	}{
		{"empty readable", "", "dpkg", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE},
		{"bad framing", "not deb822\n", "dpkg", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED},
		{"invalid UTF8", "Package: \xff\n", "dpkg", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED},
		{"orphan continuation", " no previous header\n", "dpkg", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED},
		{"APK text", "C:Q1native\nP:sample\nV:1-r0\n\n", "apk", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE},
		{"ADB format unsupported", "ADB.\x00\x01", "apk", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSUPPORTED},
		{"APK bad framing", "Package: sample\n", "apk", v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, path := fixtureProbe(t, test.content)
			inventory := packages.New(packages.Options{DatabasePath: path, Provider: test.provider})
			_, provider := collectProviderFixture(t, inventory)
			if provider.GetReadStatus() != test.read ||
				provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED ||
				provider.EngineVersion != nil ||
				provider.GetEngineVersionSource() != "" {
				t.Fatalf("native access, support, and engine evidence conflated: %v", provider)
			}
		})
	}
	missingPath := filepath.Join(t.TempDir(), "private-missing-status")
	_, missing := collectProviderFixture(t, packages.New(packages.Options{DatabasePath: missingPath}))
	if missing.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MISSING ||
		missing.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED {
		t.Fatalf("absence claimed unsupported collector or readable database: %v", missing)
	}
}

func TestProviderRejectsUnsafeNativeObjectsAndInputBound(t *testing.T) {
	t.Parallel()
	t.Run("directory", func(t *testing.T) {
		t.Parallel()
		_, provider := collectProviderFixture(t, packages.New(packages.Options{DatabasePath: t.TempDir()}))
		if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED {
			t.Fatalf("directory became readable installed database: %v", provider)
		}
	})
	t.Run("symlink", func(t *testing.T) {
		t.Parallel()
		_, target := fixtureProbe(t, "Package: sample\nStatus: install ok installed\n")
		link := filepath.Join(t.TempDir(), "status-link")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("native symlink fixture unavailable: %v", err)
		}
		_, provider := collectProviderFixture(t, packages.New(packages.Options{DatabasePath: link}))
		if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_MALFORMED {
			t.Fatalf("symlink followed during discovery: %v", provider)
		}
	})
	t.Run("sparse input bound", func(t *testing.T) {
		t.Parallel()
		inventory, path := fixtureProbe(t, "")
		if err := os.Truncate(path, maxInputBytes+1); err != nil {
			t.Fatal(err)
		}
		_, provider := collectProviderFixture(t, inventory)
		if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_RESOURCE_LIMIT {
			t.Fatalf("oversized database bypassed discovery bound: %v", provider)
		}
	})
}

func TestProviderNativeDenialNeverClaimsUnsupportedOrReadable(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("mode-bit denial requires a non-root POSIX caller")
	}
	inventory, path := fixtureProbe(t, "Package: sample\nStatus: install ok installed\n")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(path, 0o600); err != nil {
			t.Error(err)
		}
	})
	batch, provider := collectProviderFixture(t, inventory)
	if provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_DENIED ||
		provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED ||
		packages.NewProviderProbe(inventory).
			Capability(t.Context()).
			GetStatus() !=
			v1.CapabilityStatus_CAP_PERMISSION_DENIED {
		t.Fatalf("denial became a missing, unsupported, or readable provider: %v", batch)
	}
	encoded, err := protojson.Marshal(batch)
	if err != nil || strings.Contains(string(encoded), path) {
		t.Fatalf("native denial exposed a private path: %s, %v", encoded, err)
	}
}

func TestProviderHeldPathReplacementRemainsUnknown(t *testing.T) {
	t.Parallel()
	skipHeldReplacementOnWindows(t)
	inventory, path := fixtureProbe(t, "Package: original\nStatus: install ok installed\n")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	if err = os.WriteFile(replacement, []byte("Package: replaced\nStatus: install ok installed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	provider, err := packages.InspectHeldProviderForTest(t.Context(), inventory, file, before)
	if err != nil ||
		provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED ||
		provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED {
		t.Fatalf("raced pathname asserted current access or changed implementation support: %v, %v", provider, err)
	}
}

func TestAPKProviderFieldContractsDoNotInferSelectionOrEngine(t *testing.T) {
	t.Parallel()
	_, path := fixtureProbe(t, "C:Q1native\nP:sample\nV:3.0.9-r1\nf:fsx\n\n")
	_, provider := collectProviderFixture(t, packages.New(packages.Options{DatabasePath: path, Provider: "apk"}))
	if provider.GetInstalledFormat() != "apk-installed-text" || provider.GetProviderFamily() != "apk" ||
		provider.EngineVersion != nil {
		t.Fatalf("APK package version became engine or format-generation evidence: %v", provider)
	}
	requireProviderField(t, provider, "desired_state", v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED)
	requireProviderField(
		t,
		provider,
		"error_state",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
	)
	requireProviderField(
		t,
		provider,
		"metadata.source_version",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED,
	)
	requireProviderField(
		t,
		provider,
		"metadata.installed_on_request",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED,
	)
	requireProviderField(
		t,
		provider,
		"metadata.license",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
	)
	broken := requireProviderField(
		t,
		provider,
		"metadata.broken_files",
		v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED,
	)
	if !slices.Equal(broken.GetSelectors(), []string{"metadata", "installed_package.metadata"}) ||
		!strings.Contains(broken.GetLimitation(), "no native broken bit") {
		t.Fatalf("APK false broken flag implied verified integrity or eager enrichment: %v", broken)
	}
}

func TestProviderProbeOperationsAndSelectorsStayReadOnly(t *testing.T) {
	t.Parallel()
	inventory, _ := fixtureProbe(t, "")
	probe := packages.NewProviderProbe(inventory)
	if !slices.Equal(
		probe.Descriptor().GetOperations(),
		[]v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH},
	) {
		t.Fatalf("provider probe advertised unimplemented operations: %v", probe.Descriptor())
	}
	for _, request := range []*v1.Request{
		{Probe: "packages"}, {Operation: v1.Operation_EXECUTE}, {Operation: v1.Operation_HISTORY},
		{Operation: v1.Operation_OPERATION_FILESYSTEM}, {Operation: v1.Operation_OPERATION_SERVICE_CONTROL},
		{Action: &v1.Action{}}, {Filesystem: &v1.FilesystemRequest{}}, {ServiceControl: &v1.ServiceControlRequest{}},
		{Filter: &v1.Filter{Namespace: "other"}}, {Fields: []string{"metadata"}},
	} {
		_, err := probe.Collect(t.Context(), request)
		requireCode(t, err, v1.Code_INVALID_ARGUMENT)
	}
	for _, operation := range []v1.Operation{v1.Operation_LIST, v1.Operation_GET, v1.Operation_WATCH} {
		request := &v1.Request{Probe: "packages.providers", Operation: operation, Id: "runtime-owned-id", Limit: 1}
		before := proto.CloneOf(request)
		if _, err := probe.Collect(t.Context(), request); err != nil || !proto.Equal(before, request) {
			t.Fatalf("read-only operation failed or changed selectors: %v, %v", request, err)
		}
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := probe.Collect(canceled, nil)
	requireCode(t, err, v1.Code_CANCELLED)
	release, err := packages.HoldAdmissionForTest(t.Context(), inventory)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = probe.Collect(canceled, nil)
	requireCode(t, err, v1.Code_CANCELLED)
}

func TestProviderUnsupportedNativeDefaultIsNotReadableMissing(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		t.Skip("native default providers require integration-owned host scenarios")
	}
	_, provider := collectProviderFixture(t, packages.New(packages.Options{}))
	if provider.GetSupport() != v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSUPPORTED ||
		provider.GetReadStatus() != v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSUPPORTED {
		t.Fatalf("unsupported default backend advertised installed inventory: %v", provider)
	}
}
