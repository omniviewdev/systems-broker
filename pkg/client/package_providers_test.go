package client_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
)

func packageProviderResult(family, scope string) *v1.Record {
	digest := sha256.Sum256([]byte(scope))
	identity := "provider/" + family + "/" + hex.EncodeToString(digest[:])
	return &v1.Record{
		Id: identity,
		Value: &v1.Record_PackageProvider{PackageProvider: &v1.PackageProvider{
			ProviderInstanceId: identity, ProviderFamily: family, Scope: scope,
			InventoryBackend: "apk-installed-file", InstalledFormat: "apk-installed-text",
			Support:    v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_SUPPORTED,
			ReadStatus: v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_READABLE,
			FieldCapabilities: []*v1.PackageFieldCapability{
				{Field: "name", Support: v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED},
				{Field: "version", Support: v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED},
				{
					Field:     "metadata.license",
					Support:   v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_CONDITIONALLY_RECORDED,
					Selectors: []string{"metadata", "installed_package.metadata"},
				},
				{
					Field:   "metadata.installed_on_request",
					Support: v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSUPPORTED,
				},
			},
			Limits: &v1.PackageProviderLimits{
				DiscoveryReadBytes: 4096, MaxProviderInstances: 16,
				InventoryInputBytes: 64 << 20, InventoryRecords: 65536,
				InventoryResultBytes: (8 << 20) - 4096, CollectionTimeoutMs: 5000,
			},
			Limitations: []string{"Installed text is not native engine-version or mutation-authority evidence"},
		}},
	}
}

func TestPackageProvidersPreservesIndependentSupportReadabilityAndOnePage(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 8)
	denied := packageProviderResult("apk", "system:layer:0")
	denied.GetPackageProvider().ReadStatus = v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_DENIED
	unknown := packageProviderResult("future", "opaque:scope")
	unknown.GetPackageProvider().Support = v1.PackageProviderSupport_PACKAGE_PROVIDER_SUPPORT_UNSPECIFIED
	unknown.GetPackageProvider().ReadStatus = v1.PackageProviderReadStatus_PACKAGE_PROVIDER_READ_STATUS_UNSPECIFIED
	unknown.GetPackageProvider().FieldCapabilities[0].Support = v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_UNSPECIFIED
	want := &v1.Batch{
		Metadata: &v1.Metadata{Partial: true, EnumerationComplete: new(false)},
		Records:  []*v1.Record{denied, unknown}, NextCursor: "next-provider-page",
	}
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		return emit(want)
	})
	got, err := sdk.PackageProviders(ctx)
	if err != nil || !proto.Equal(got, want) || got.GetRecords()[0].GetPackageProvider().EngineVersion != nil {
		t.Fatalf("provider SDK changed evidence, inferred engine version, or assembled pages: %v, %v", got, err)
	}
	if len(requests) != 1 {
		t.Fatalf("one provider page made %d RPCs", len(requests))
	}
	request := <-requests
	if !proto.Equal(request, &v1.Request{
		Probe: "packages.providers", Operation: v1.Operation_LIST, TimeoutMs: request.GetTimeoutMs(),
	}) {
		t.Fatalf("provider SDK requested inventory, enrichment, or capability discovery: %v", request)
	}
}

func TestPackageProvidersAcceptsEmptyNativeDiscovery(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(&v1.Batch{})
	})
	batch, err := sdk.PackageProviders(ctx)
	if err != nil || batch == nil || len(batch.GetRecords()) != 0 {
		t.Fatalf("empty provider discovery = %v, %v", batch, err)
	}
}

func TestPackageProvidersPreservesDirectOptionalEngineEvidence(t *testing.T) {
	t.Parallel()
	record := packageProviderResult("apk", "system:layer:0")
	record.GetPackageProvider().EngineVersion = new("3.0.9")
	record.GetPackageProvider().EngineVersionSource = "direct-native-version-file"
	want := &v1.Batch{Records: []*v1.Record{record}}
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(want)
	})
	got, err := sdk.PackageProviders(ctx)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("SDK confused directly supplied version evidence with installed format: %v, %v", got, err)
	}
}

func TestPackageProvidersRejectsInvalidIdentityDomainAndEvidence(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.Batch, *v1.PackageProvider)
	}{
		{"filesystem result", func(batch *v1.Batch, _ *v1.PackageProvider) { batch.Filesystem = &v1.FilesystemResult{} }},
		{"service result", func(batch *v1.Batch, _ *v1.PackageProvider) { batch.ServiceControl = &v1.ServiceControlResult{} }},
		{"unrelated record", func(batch *v1.Batch, _ *v1.PackageProvider) {
			batch.Records[0].Value = &v1.Record_InstalledPackage{InstalledPackage: &v1.InstalledPackage{Provider: "apk"}}
		}},
		{"nil record", func(batch *v1.Batch, _ *v1.PackageProvider) { batch.Records[0] = nil }},
		{"empty record identity", func(batch *v1.Batch, _ *v1.PackageProvider) { batch.Records[0].Id = "" }},
		{"wrong record identity", func(batch *v1.Batch, _ *v1.PackageProvider) { batch.Records[0].Id += "other" }},
		{"empty provider identity", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.ProviderInstanceId = "" }},
		{"wrong opaque identity", func(batch *v1.Batch, provider *v1.PackageProvider) {
			provider.ProviderInstanceId = "provider/apk/" + strings.Repeat("a", 64)
			batch.Records[0].Id = provider.GetProviderInstanceId()
		}},
		{"missing family", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.ProviderFamily = "" }},
		{"missing scope", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Scope = "" }},
		{"native path scope", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Scope = "prefix:/private/native" }},
		{"native path backend", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.InventoryBackend = "/private/native" }},
		{"missing format", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.InstalledFormat = "" }},
		{"missing backend", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.InventoryBackend = "" }},
		{"unknown support enum", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Support = 999 }},
		{"unknown read enum", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.ReadStatus = 999 }},
		{"source without version", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.EngineVersionSource = "receipt" }},
		{"version without source", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.EngineVersion = new("3.0.9") }},
		{"empty optional version", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.EngineVersion, provider.EngineVersionSource = new(""), "direct-native-version-file"
		}},
		{"version control byte", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.EngineVersion, provider.EngineVersionSource = new("3.0\n9"), "direct-native-version-file"
		}},
		{"version source path", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.EngineVersion, provider.EngineVersionSource = new("3.0.9"), "/private/version"
		}},
		{"duplicate provider", func(batch *v1.Batch, _ *v1.PackageProvider) {
			batch.Records = append(batch.GetRecords(), proto.CloneOf(batch.GetRecords()[0]))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			batch := &v1.Batch{Records: []*v1.Record{packageProviderResult("apk", "system:layer:0")}}
			test.change(batch, batch.GetRecords()[0].GetPackageProvider())
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error { return emit(batch) },
			)
			_, err := sdk.PackageProviders(ctx)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestPackageProvidersRejectsFieldAndBoundViolations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.Batch, *v1.PackageProvider)
	}{
		{"missing limits", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits = nil }},
		{"zero discovery bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.DiscoveryReadBytes = 0 }},
		{"discovery bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.DiscoveryReadBytes++ }},
		{"provider instance bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.MaxProviderInstances++ }},
		{"declared page instance bound", func(batch *v1.Batch, provider *v1.PackageProvider) {
			provider.Limits.MaxProviderInstances = 1
			batch.Records = append(batch.Records, packageProviderResult("apk", "scope:1"))
		}},
		{"inventory input bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.InventoryInputBytes++ }},
		{"inventory record bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.InventoryRecords++ }},
		{"inventory result bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.InventoryResultBytes = 8 << 20 }},
		{"deadline bound", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.Limits.CollectionTimeoutMs++ }},
		{"missing enrichment selectors", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[2].Selectors = nil
		}},
		{"missing fields", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.FieldCapabilities = nil }},
		{"nil field", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.FieldCapabilities[0] = nil }},
		{"missing field name", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.FieldCapabilities[0].Field = "" }},
		{"unknown field status", func(_ *v1.Batch, provider *v1.PackageProvider) { provider.FieldCapabilities[0].Support = 999 }},
		{"duplicate field", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities = append(provider.GetFieldCapabilities(), proto.CloneOf(provider.GetFieldCapabilities()[0]))
		}},
		{"unsupported field selectors", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[3].Selectors = []string{"metadata"}
		}},
		{"unsupported nested selector", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[2].Selectors = []string{"metadata.license"}
		}},
		{"duplicate selectors", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[2].Selectors = []string{"metadata", "metadata"}
		}},
		{"selector count", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[2].Selectors = []string{"metadata", "installed_package.metadata", "metadata"}
		}},
		{"base field selector", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.FieldCapabilities[0].Selectors = []string{"metadata"}
		}},
		{"field count", func(_ *v1.Batch, provider *v1.PackageProvider) {
			for index := range 33 {
				provider.FieldCapabilities = append(provider.FieldCapabilities, &v1.PackageFieldCapability{
					Field: "field_" + strconv.Itoa(index), Support: v1.PackageFieldSupport_PACKAGE_FIELD_SUPPORT_SUPPORTED,
				})
			}
		}},
		{"record count", func(batch *v1.Batch, _ *v1.PackageProvider) {
			for index := range 16 {
				batch.Records = append(batch.Records, packageProviderResult("apk", "scope:"+strconv.Itoa(index)))
			}
		}},
		{"encoded output", func(_ *v1.Batch, provider *v1.PackageProvider) {
			provider.Limitations = []string{strings.Repeat("x", 256<<10)}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			batch := &v1.Batch{Records: []*v1.Record{packageProviderResult("apk", "system:layer:0")}}
			test.change(batch, batch.GetRecords()[0].GetPackageProvider())
			sdk, ctx := pipeClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error { return emit(batch) },
			)
			_, err := sdk.PackageProviders(ctx)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestPackageProvidersErrorsNeverTriggerInventoryOrFallback(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		code    v1.Code
		message string
		want    v1.Code
	}{
		{"old peer", v1.Code_NOT_FOUND, "unknown probe", v1.Code_UNSUPPORTED},
		{"native denial", v1.Code_PERMISSION_DENIED, "native provider denied", v1.Code_PERMISSION_DENIED},
		{"policy denial", v1.Code_POLICY_DENIED, "provider discovery denied", v1.Code_POLICY_DENIED},
		{"missing target", v1.Code_NOT_FOUND, "selected metadata absent", v1.Code_NOT_FOUND},
		{"unsupported backend", v1.Code_UNSUPPORTED, "native backend unsupported", v1.Code_UNSUPPORTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, _ func(*v1.Batch) error) error {
				requests <- request
				return &protocol.Error{Code: test.code, Message: test.message}
			})
			_, err := sdk.PackageProviders(ctx)
			requireManagementCode(t, err, test.want)
			if len(requests) != 1 || (<-requests).GetProbe() != "packages.providers" {
				t.Fatal("provider error caused capability, installed-inventory, local discovery, or retry RPC")
			}
		})
	}
}

func TestPackageProvidersAcceptsExactProviderPageBound(t *testing.T) {
	t.Parallel()
	records := make([]*v1.Record, 16)
	for index := range records {
		records[index] = packageProviderResult("apk", "scope:"+strconv.Itoa(index))
	}
	want := &v1.Batch{Records: records}
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(want)
	})
	got, err := sdk.PackageProviders(ctx)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("exact bounded provider page rejected: %v, %v", got, err)
	}
}
