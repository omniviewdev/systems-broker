package client_test

import (
	"context"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
)

func TestPackagesKeepsNativeStatesPresenceAndOnePage(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 8)
	want := &v1.Batch{
		Metadata:   &v1.Metadata{Partial: true, Limitations: []string{"database changed during collection"}},
		NextCursor: "next-native-page",
		Records: []*v1.Record{{Id: "dpkg/system/example:arm64", Value: &v1.Record_InstalledPackage{
			InstalledPackage: &v1.InstalledPackage{
				Provider:         "dpkg",
				Scope:            "system",
				NativeId:         "example:arm64",
				Name:             "example",
				Version:          new("1:2.0~rc1-3"),
				Architecture:     new("arm64"),
				State:            "half-configured",
				DesiredState:     "hold",
				ErrorState:       "reinstreq",
				ProviderRevision: []byte{0, 255, 1},
			},
		}}},
	}
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		return emit(want)
	})
	got, err := sdk.Packages(ctx)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("package inventory changed native evidence or page: %v, %v", got, err)
	}
	if len(requests) != 1 {
		t.Fatalf("one package page made %d requests", len(requests))
	}
	request := <-requests
	if !proto.Equal(
		request,
		&v1.Request{Probe: "packages", Operation: v1.Operation_LIST, TimeoutMs: request.GetTimeoutMs()},
	) {
		t.Fatalf("packages requested enrichment, probed capabilities, or broadened selectors: %v", request)
	}
}

func TestPackagesAcceptsEmptyInventory(t *testing.T) {
	t.Parallel()
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(&v1.Batch{})
	})
	batch, err := sdk.Packages(ctx)
	if err != nil || batch == nil || len(batch.GetRecords()) != 0 {
		t.Fatalf("empty inventory = %v, %v", batch, err)
	}
}

func TestPackagesRejectsUnrelatedAndIncompleteRecords(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"filesystem", "service control", "telemetry", "missing identity", "missing provider"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					entry := &v1.InstalledPackage{
						Provider: "dpkg",
						Scope:    "system",
						NativeId: "example",
						Name:     "example",
					}
					record := &v1.Record{Id: "package", Value: &v1.Record_InstalledPackage{InstalledPackage: entry}}
					batch := &v1.Batch{Records: []*v1.Record{record}}
					switch mode {
					case "filesystem":
						batch.Filesystem = &v1.FilesystemResult{}
					case "service control":
						batch.ServiceControl = &v1.ServiceControlResult{}
					case "telemetry":
						record.Value = &v1.Record_Process{Process: &v1.Process{}}
					case "missing identity":
						record.Id = ""
					case "missing provider":
						entry.Provider = ""
					}
					return emit(batch)
				},
			)
			_, err := sdk.Packages(ctx)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestPackagesOldPeerUnsupportedWithoutCapabilityProbe(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		code    v1.Code
		message string
		want    v1.Code
	}{
		{"old peer", v1.Code_NOT_FOUND, "unknown probe", v1.Code_UNSUPPORTED},
		{"no native provider", v1.Code_UNSUPPORTED, "package database unavailable", v1.Code_UNSUPPORTED},
		{"native denial", v1.Code_PERMISSION_DENIED, "package database permission denied", v1.Code_PERMISSION_DENIED},
		{"not found", v1.Code_NOT_FOUND, "database not found", v1.Code_NOT_FOUND},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, _ func(*v1.Batch) error) error {
				requests <- request
				return &protocol.Error{Code: test.code, Message: test.message}
			})
			_, err := sdk.Packages(ctx)
			requireManagementCode(t, err, test.want)
			if len(requests) != 1 || (<-requests).GetProbe() != "packages" {
				t.Fatal("package error triggered a capability probe or retry")
			}
		})
	}
}

func TestInspectPackageSelectsOneIdentityAndPreservesOptionalEvidence(t *testing.T) {
	t.Parallel()
	const recordID = "future/native/scope/key"
	requests := make(chan *v1.Request, 8)
	want := &v1.Batch{Records: []*v1.Record{{
		Id: recordID,
		Value: &v1.Record_InstalledPackage{InstalledPackage: &v1.InstalledPackage{
			Provider: "future", Scope: "native/scope", NativeId: "key", Name: "native name",
			NativeKind: "future-native-kind", Version: new("2:1.0~rc1-3+b1"),
			Description: new("Selected native description"),
			Metadata: &v1.PackageMetadata{
				Homepage: new("https://example.test/native"), SourceName: new("source"),
				InstalledOnRequest: new(false), InstalledAsDependency: new(true),
				InstalledAtUnixSeconds: new(int64(0)), InstalledSizeBytes: new(uint64(0)),
				PackageManagerVersion: new("recorded-native-version"),
			},
		}},
	}}}
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		return emit(want)
	})
	got, err := sdk.InspectPackage(ctx, recordID)
	if err != nil || !proto.Equal(got, want) {
		t.Fatalf("inspection changed optional or unknown native evidence: %v, %v", got, err)
	}
	if len(requests) != 1 {
		t.Fatalf("one inspection made %d requests", len(requests))
	}
	request := <-requests
	if !proto.Equal(request, &v1.Request{
		Probe: "packages", Operation: v1.Operation_GET, Id: recordID,
		Fields: []string{"description", "metadata"}, TimeoutMs: request.GetTimeoutMs(),
	}) {
		t.Fatalf("inspection retried, discovered, broadened, or omitted selectors: %v", request)
	}
}

func TestInspectPackageRejectsUnrelatedIncompleteOrWrongIdentityResults(t *testing.T) {
	t.Parallel()
	const recordID = "dpkg/system/example"
	for _, mode := range []string{
		"filesystem", "service control", "telemetry", "missing identity", "missing provider",
		"missing scope", "missing native ID", "missing name", "empty result", "multiple results",
		"wrong identity", "continuation",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					entry := &v1.InstalledPackage{
						Provider: "dpkg",
						Scope:    "system",
						NativeId: "example",
						Name:     "example",
					}
					record := &v1.Record{Id: recordID, Value: &v1.Record_InstalledPackage{InstalledPackage: entry}}
					batch := &v1.Batch{Records: []*v1.Record{record}}
					switch mode {
					case "filesystem":
						batch.Filesystem = &v1.FilesystemResult{}
					case "service control":
						batch.ServiceControl = &v1.ServiceControlResult{}
					case "telemetry":
						record.Value = &v1.Record_Process{Process: &v1.Process{}}
					case "missing identity":
						record.Id = ""
					case "missing provider":
						entry.Provider = ""
					case "missing scope":
						entry.Scope = ""
					case "missing native ID":
						entry.NativeId = ""
					case "missing name":
						entry.Name = ""
					case "empty result":
						batch.Records = nil
					case "multiple results":
						batch.Records = append(batch.GetRecords(), proto.CloneOf(record))
					case "wrong identity":
						record.Id = "dpkg/system/another"
					case "continuation":
						batch.NextCursor = "unexpected-next-page"
					}
					return emit(batch)
				},
			)
			_, err := sdk.InspectPackage(ctx, recordID)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestInspectPackageRejectsEmptyIdentityWithoutRPC(t *testing.T) {
	t.Parallel()
	requests := make(chan *v1.Request, 8)
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		requests <- request
		return emit(&v1.Batch{})
	})
	_, err := sdk.InspectPackage(ctx, "")
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	if len(requests) != 0 {
		t.Fatal("empty inspection identity issued a request")
	}
}

func TestInspectPackageSelectorFailureIsExplicitWithoutFallback(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		code    v1.Code
		message string
		want    v1.Code
	}{
		{"old probe", v1.Code_NOT_FOUND, "unknown probe", v1.Code_UNSUPPORTED},
		{"old selector", v1.Code_INVALID_ARGUMENT, "unsupported package field selector", v1.Code_INVALID_ARGUMENT},
		{"gone entry", v1.Code_NOT_FOUND, "record not found", v1.Code_NOT_FOUND},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requests := make(chan *v1.Request, 8)
			sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, _ func(*v1.Batch) error) error {
				requests <- request
				return &protocol.Error{Code: test.code, Message: test.message}
			})
			_, err := sdk.InspectPackage(ctx, "dpkg/system/example")
			requireManagementCode(t, err, test.want)
			if len(requests) != 1 {
				t.Fatal("inspection failure triggered fallback, discovery, or retry")
			}
			request := <-requests
			if request.GetOperation() != v1.Operation_GET || len(request.GetFields()) != 2 {
				t.Fatalf("inspection failure dropped selected evidence: %v", request)
			}
		})
	}
}
