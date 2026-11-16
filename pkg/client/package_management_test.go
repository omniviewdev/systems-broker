package client_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/protocol"
	"github.com/omniviewdev/systems-broker/pkg/client"
)

const managementTestProvider = "provider/homebrew/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func managementTestOwner() *v1.PackageOwnerIdentity {
	return &v1.PackageOwnerIdentity{
		OwnerId: "owner", StoreEpoch: "store-epoch", PolicyRevision: "policy-revision",
		Authentication: v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID,
	}
}

func managementTestIdentity() *v1.PackageExecutionIdentity {
	return &v1.PackageExecutionIdentity{
		Owner: managementTestOwner(), ProviderInstanceId: managementTestProvider, EngineKind: "homebrew",
		ExecutionProfileId: "reviewed-native-profile", CodeDigest: strings.Repeat("b", 64),
		ConfigDigest: strings.Repeat("c", 64), ContextDigest: strings.Repeat("d", 64),
	}
}

func managementTestCatalogueLimits() *v1.PackageCatalogueLimits {
	return &v1.PackageCatalogueLimits{
		MaxEntries: 65536, MaxDecodedBytes: 96 << 20, MaxProjectionBytes: 16 << 20,
		MaxPageEntries: 128, MaxPageBytes: 512 << 10, MaxQueryBytes: 256, MaxQueryTerms: 8,
		MaxAggregateProjectionBytes: 64 << 20,
	}
}

func managementTestCatalogue() *v1.PackageCatalogueSnapshot {
	return &v1.PackageCatalogueSnapshot{
		Source:     v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
		SnapshotId: "catalogue-snapshot", ContentDigest: strings.Repeat("e", 64), Generation: 1,
		Verification:      v1.PackageSourceVerification_PACKAGE_SOURCE_VERIFICATION_HTTPS_ORIGIN,
		RetrievedUnixNano: 100, LastAttemptUnixNano: 100, Complete: true, EntryCount: 2,
		DecodedBytes: 2048, ProjectionBytes: 1024, Limits: managementTestCatalogueLimits(),
	}
}

func managementTestCataloguePage() *v1.PackageCataloguePage {
	return &v1.PackageCataloguePage{
		Snapshot: managementTestCatalogue(), NextCursor: "catalogue-cursor",
		Entries: []*v1.PackageCatalogueEntry{
			{
				Ref: &v1.PackageCatalogueRef{
					Source:     v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA,
					SnapshotId: "catalogue-snapshot", NativeKind: v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
					CanonicalName: "example",
				},
				FullName:      "homebrew/core/example",
				NativeVersion: "1:2026.0-beta+vendor",
				Revision:      new(uint32(0)),
				Description:   "A source description, not an installed fact",
				Homepage:      "https://example.invalid/",
				License:       "MIT",
				Disabled:      new(false),
				Metadata:      &v1.PackageCatalogueMetadata{Aliases: []string{"example-alias"}},
			},
		},
	}
}

func managementTestNativeSnapshot() *v1.PackageUpdateSnapshot {
	return &v1.PackageUpdateSnapshot{
		SnapshotId: "native-snapshot", Identity: managementTestIdentity(), CollectionStartUnixNano: 100,
		CollectionEndUnixNano: 200, Complete: true, EntryCount: new(uint32(2)), LastAttemptUnixNano: 200,
		Limits: &v1.PackageNativeQueryLimits{
			MaxOutputBytes: 64 << 20, MaxEntries: 65536, MaxInstalledVersions: 64,
			MaxPageEntries: 128, MaxPageBytes: 512 << 10, DeadlineMs: 120000,
		},
	}
}

func managementTestSelection() *v1.PackageUpdateRef {
	return &v1.PackageUpdateRef{
		ProviderInstanceId: managementTestProvider, SnapshotId: "native-snapshot",
		NativeKind: v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA, CanonicalName: "homebrew/core/example",
	}
}

func managementTestUpdates() *v1.PackageUpdatesPage {
	return &v1.PackageUpdatesPage{
		Snapshot: managementTestNativeSnapshot(),
		Entries: []*v1.PackageUpdateEntry{
			{
				Ref: managementTestSelection(), FullName: "homebrew/core/example", InstalledVersions: []string{"9.0_2"},
				CurrentVersion: "1:2026.0-beta+vendor", Pinned: new(false), Head: new(false),
				Eligibility:      v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_FORMULA_CANDIDATE,
				DefinitionDigest: strings.Repeat("f", 64),
			},
			{
				Ref: &v1.PackageUpdateRef{
					ProviderInstanceId: managementTestProvider, SnapshotId: "native-snapshot",
					NativeKind: v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK, CanonicalName: "example-cask",
				},
				FullName: "example-cask", InstalledVersions: []string{"latest"}, CurrentVersion: "2026,build-4",
				Eligibility:       v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INFORMATION_ONLY,
				UnsupportedReason: "cask upgrades are unsupported",
			},
		},
	}
}

func managementTestEnvelope() *v1.PackageEffectEnvelope {
	boundary := func(disclosure string) *v1.PackageEffectBoundary {
		return &v1.PackageEffectBoundary{
			Control:    v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED,
			Disclosure: disclosure,
		}
	}
	return &v1.PackageEffectEnvelope{
		Quality:       v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		Code:          boundary("Native reviewed code executes in the authenticated user's context."),
		Network:       boundary("Native code may download dependencies and execution support."),
		Cache:         boundary("Native cache writes are not a filesystem sandbox."),
		Dependencies:  boundary("Native dependencies are not a frozen solver changeset."),
		Scripts:       boundary("Native scripts can have effects outside the selected formula."),
		Cleanup:       boundary("Provider cleanup controls do not contain arbitrary scripts."),
		Elevation:     boundary("Owner never elevates; native scripts are not universally contained."),
		ExternalRaces: boundary("External administrator and script races remain possible."),
	}
}

func managementTestProposal() *v1.PackageUpgradeProposal {
	return &v1.PackageUpgradeProposal{
		ProposalId: "proposal", IntentDigest: strings.Repeat("1", 64), Identity: managementTestIdentity(),
		Selection: managementTestSelection(), ObservedInstalledVersions: []string{"9.0_2"},
		ObservedCurrentVersion: "1:2026.0-beta+vendor", DefinitionDigest: strings.Repeat("f", 64),
		CreatedUnixNano: 100, ExpiresUnixNano: 60000000100, EffectEnvelope: managementTestEnvelope(),
		RequiredConfirmationPhrase: "UPGRADE homebrew/core/example", AttemptToken: "owner-issued-attempt",
		AttemptTokenExpiresUnixNano: 60000000100, AuthenticatedActor: "native-uid:501",
	}
}

func managementTestSubmit() *v1.PackageUpgradeSubmitRequest {
	proposal := managementTestProposal()
	return &v1.PackageUpgradeSubmitRequest{
		ProposalId: proposal.GetProposalId(), IntentDigest: proposal.GetIntentDigest(),
		AttemptToken: proposal.GetAttemptToken(), ApprovalPhrase: proposal.GetRequiredConfirmationPhrase(),
	}
}

func managementTestReceipt() *v1.PackageJobReceipt {
	digest := sha256.Sum256([]byte(managementTestSubmit().GetAttemptToken()))
	return &v1.PackageJobReceipt{
		Ref:                &v1.PackageJobRef{OwnerId: "owner", StoreEpoch: "store-epoch", JobId: "job"},
		IntentDigest:       strings.Repeat("1", 64),
		AttemptTokenDigest: hex.EncodeToString(digest[:]),
		Identity:           managementTestIdentity(),
		Selection:          managementTestSelection(),
		Sequence:           7,
		CreatedUnixNano:    100,
		StartedUnixNano:    new(int64(200)),
		EndedUnixNano:      new(int64(300)),
		Phase:              v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED,
		Submission:         v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_SUBMITTED,
		NativeResult: &v1.PackageNativeResult{
			Outcome:  v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED,
			Started:  true,
			Exited:   true,
			ExitCode: new(int32(0)),
		},
		Verification: &v1.PackageTargetVerification{
			Status:                  v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_VERIFIED,
			BeforeInstalledVersions: []string{"9.0_2"}, AfterInstalledVersions: []string{"9.0_2"},
			ExpectedCurrentVersion: "1:2026.0-beta+vendor", CollectionStartUnixNano: 301, CollectionEndUnixNano: 302,
			Reason: "native success did not establish requested-target state",
		},
		Output: &v1.PackageJobOutput{
			StdoutBytes: 6, StderrBytes: 3, RetainedBytes: 2, DiscardedBytes: 7, Truncated: true, Complete: true,
		},
		Cancellation:                v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE,
		EffectEnvelopeQuality:       v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY,
		AttemptTokenExpiresUnixNano: 60000000100,
		AuthenticatedActor:          "native-uid:501",
		ContinuingEffectsUnknown:    true,
		ActiveBarrier:               true,
	}
}

func managementTestDiscovery() *v1.PackageManagementDiscoverResult {
	return &v1.PackageManagementDiscoverResult{
		Owner:                 managementTestOwner(),
		PublicCataloguePolicy: &v1.PackagePolicy{Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED},
		Limits: &v1.PackageManagementLimits{
			MaxAdmittedAttempts: 4, MaxNativeWorkers: 2, MaxRetainedJobs: 128, MaxPendingProposals: 16,
			MaxProposalBytes: 64 << 10, MaxPageEntries: 128, MaxPageBytes: 512 << 10,
		},
		Providers: []*v1.PackageManagedProvider{
			{
				ProviderInstanceId: managementTestProvider,
				Family:             "homebrew",
				DisplayScope:       "/owned/prefix",
				NativeKinds: []v1.PackageNativeKind{
					v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA,
					v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK,
				},
				Roles: []v1.PackageManagementRole{
					v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_NATIVE_QUERY,
					v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_FORMULA_UPGRADE,
				},
				Identity:    managementTestIdentity(),
				QueryPolicy: &v1.PackagePolicy{Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED},
				FormulaUpgradePolicy: &v1.PackagePolicy{
					Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED,
					Reason: "explicit upgrade grant absent",
				},
			},
		},
		Catalogues: []*v1.PackageCatalogueSnapshot{
			managementTestCatalogue(),
			{
				Source: v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK,
				Limits: managementTestCatalogueLimits(),
			},
		},
	}
}

type managementSDKCase struct {
	name    string
	request *v1.PackageManagementRequest
	result  *v1.PackageManagementResult
}

func managementSDKCases() []managementSDKCase {
	source := v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA
	search := &v1.PackageCatalogueSearchRequest{Source: source, Query: "example literal", PageSize: 128}
	cataloguePage := &v1.PackageCataloguePageRequest{
		Source:     source,
		SnapshotId: "catalogue-snapshot",
		Query:      "example",
		Cursor:     "catalogue-cursor",
		PageSize:   128,
	}
	updatesPage := &v1.PackageUpdatesPageRequest{
		ProviderInstanceId: managementTestProvider,
		SnapshotId:         "native-snapshot",
		PageSize:           128,
	}
	getRef := &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{Ref: managementTestReceipt().GetRef()}}
	getKey := &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Key{Key: &v1.PackageJobKey{
		AttemptToken: managementTestSubmit().GetAttemptToken(), IntentDigest: managementTestSubmit().GetIntentDigest(),
	}}}
	list := &v1.PackageJobsListRequest{
		OwnerId:            "owner",
		StoreEpoch:         "store-epoch",
		ProviderInstanceId: managementTestProvider,
		PageSize:           128,
	}
	jobs := &v1.PackageJobsPage{Owner: managementTestOwner(), Jobs: []*v1.PackageJobReceipt{managementTestReceipt()}}
	return []managementSDKCase{
		{
			name: "discover",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_Discover{
					Discover: &v1.PackageManagementDiscoverRequest{},
				},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_Discover{Discover: managementTestDiscovery()},
			},
		},
		{
			name: "refresh catalogue",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_RefreshCatalogue{
					RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{Source: source},
				},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result: &v1.PackageManagementResult_RefreshCatalogue{
					RefreshCatalogue: managementTestCatalogue(),
				},
			},
		},
		{
			name: "search catalogue",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_SearchCatalogue{SearchCatalogue: search},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result: &v1.PackageManagementResult_SearchCatalogue{
					SearchCatalogue: managementTestCataloguePage(),
				},
			},
		},
		{
			name: "page catalogue",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_PageCatalogue{PageCatalogue: cataloguePage},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result: &v1.PackageManagementResult_PageCatalogue{
					PageCatalogue: managementTestCataloguePage(),
				},
			},
		},
		{
			name: "refresh updates",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_RefreshUpdates{
					RefreshUpdates: &v1.PackageUpdatesRefreshRequest{ProviderInstanceId: managementTestProvider},
				},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result: &v1.PackageManagementResult_RefreshUpdates{
					RefreshUpdates: managementTestNativeSnapshot(),
				},
			},
		},
		{
			name: "page updates",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_PageUpdates{PageUpdates: updatesPage},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_PageUpdates{PageUpdates: managementTestUpdates()},
			},
		},
		{
			name: "propose",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_ProposeUpgrade{
					ProposeUpgrade: &v1.PackageUpgradeProposeRequest{Selection: managementTestSelection()},
				},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_ProposeUpgrade{ProposeUpgrade: managementTestProposal()},
			},
		},
		{
			name: "submit",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: managementTestSubmit()},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_SubmitUpgrade{SubmitUpgrade: managementTestReceipt()},
			},
		},
		{
			name: "get reference",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_GetJob{GetJob: getRef},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_GetJob{GetJob: managementTestReceipt()},
			},
		},
		{
			name: "get key",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_GetJob{GetJob: getKey},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_GetJob{GetJob: managementTestReceipt()},
			},
		},
		{
			name: "list jobs",
			request: &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action:          &v1.PackageManagementRequest_ListJobs{ListJobs: list},
			},
			result: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_ListJobs{ListJobs: jobs},
			},
		},
	}
}

func TestPackageManagementRejectsInvalidRequestsBeforeTransport(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.PackageManagementRequest)
	}{
		{"version absent", func(request *v1.PackageManagementRequest) { request.ContractVersion = 0 }},
		{"future version", func(request *v1.PackageManagementRequest) { request.ContractVersion = 2 }},
		{"unknown outer", func(request *v1.PackageManagementRequest) { request.ProtoReflect().SetUnknown([]byte{0xf8, 7, 1}) }},
		{"unknown nested", func(request *v1.PackageManagementRequest) {
			request.GetPageUpdates().ProtoReflect().SetUnknown([]byte{0xf8, 7, 1})
		}},
		{"missing union", func(request *v1.PackageManagementRequest) { request.Action = nil }},
		{"nil union", func(request *v1.PackageManagementRequest) {
			request.Action = (*v1.PackageManagementRequest_PageUpdates)(nil)
		}},
		{"nil branch", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_PageUpdates{}
		}},
		{"provider absent", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().ProviderInstanceId = "" }},
		{"snapshot absent", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().SnapshotId = "" }},
		{"large page", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().PageSize = 129 }},
		{"large query", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().Query = strings.Repeat("q", 257) }},
		{"many terms", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().Query = "a b c d e f g h i" }},
		{"invalid UTF8", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().Query = "\xff" }},
		{"unsafe query", func(request *v1.PackageManagementRequest) { request.GetPageUpdates().Query = "example\x1b" }},
		{"large cursor", func(request *v1.PackageManagementRequest) {
			request.GetPageUpdates().Cursor = strings.Repeat("c", 2049)
		}},
		{"unspecified source", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_RefreshCatalogue{RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{}}
		}},
		{"future source", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_RefreshCatalogue{RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{Source: 99}}
		}},
		{"cask proposal", func(request *v1.PackageManagementRequest) {
			selection := managementTestSelection()
			selection.NativeKind = v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
			request.Action = &v1.PackageManagementRequest_ProposeUpgrade{ProposeUpgrade: &v1.PackageUpgradeProposeRequest{Selection: selection}}
		}},
		{"unknown selection", func(request *v1.PackageManagementRequest) {
			selection := managementTestSelection()
			selection.ProtoReflect().SetUnknown([]byte{0xf8, 7, 1})
			request.Action = &v1.PackageManagementRequest_ProposeUpgrade{ProposeUpgrade: &v1.PackageUpgradeProposeRequest{Selection: selection}}
		}},
		{"invalid digest", func(request *v1.PackageManagementRequest) {
			submit := managementTestSubmit()
			submit.IntentDigest = strings.Repeat("Z", 64)
			request.Action = &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: submit}
		}},
		{"token absent", func(request *v1.PackageManagementRequest) {
			submit := managementTestSubmit()
			submit.AttemptToken = ""
			request.Action = &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: submit}
		}},
		{"approval absent", func(request *v1.PackageManagementRequest) {
			submit := managementTestSubmit()
			submit.ApprovalPhrase = ""
			request.Action = &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: submit}
		}},
		{"lookup absent", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_GetJob{GetJob: &v1.PackageJobGetRequest{}}
		}},
		{"nil lookup", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_GetJob{GetJob: &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{}}}
		}},
		{"owner absent", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_ListJobs{ListJobs: &v1.PackageJobsListRequest{StoreEpoch: "epoch"}}
		}},
		{"epoch absent", func(request *v1.PackageManagementRequest) {
			request.Action = &v1.PackageManagementRequest_ListJobs{ListJobs: &v1.PackageJobsListRequest{OwnerId: "owner"}}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request := &v1.PackageManagementRequest{
				ContractVersion: 1,
				Action: &v1.PackageManagementRequest_PageUpdates{PageUpdates: &v1.PackageUpdatesPageRequest{
					ProviderInstanceId: managementTestProvider, SnapshotId: "native-snapshot",
				}},
			}
			test.change(request)
			requireManagementCode(t, client.ValidatePackageManagementRequest(request), v1.Code_INVALID_ARGUMENT)
			var sdk client.Client
			_, err := sdk.PackageManagement(t.Context(), request)
			requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
	for _, test := range []struct {
		name    string
		ctx     context.Context
		request *v1.PackageManagementRequest
	}{
		{"missing request", t.Context(), nil},
		{"missing context", nil, managementSDKCases()[0].request},
	} {
		t.Run(test.name, func(t *testing.T) {
			var sdk client.Client
			_, err := sdk.PackageManagement(test.ctx, test.request)
			requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
		})
	}
}

func managementCaseByName(name string) managementSDKCase {
	for _, test := range managementSDKCases() {
		if test.name == name {
			return test
		}
	}
	panic("unknown management test case")
}

func TestPackageManagementRejectsWrongBindingsFacetsAndBudgets(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		branch string
		change func(*v1.Batch)
	}{
		{"mixed records", "discover", func(batch *v1.Batch) { batch.Records = []*v1.Record{{Id: "unrelated"}} }},
		{"mixed filesystem", "discover", func(batch *v1.Batch) { batch.Filesystem = &v1.FilesystemResult{} }},
		{"mixed service", "discover", func(batch *v1.Batch) { batch.ServiceControl = &v1.ServiceControlResult{} }},
		{"mixed observation", "discover", func(batch *v1.Batch) { batch.FilesystemObservation = &v1.FilesystemObservation{} }},
		{"mixed metadata", "discover", func(batch *v1.Batch) { batch.Metadata = &v1.Metadata{} }},
		{"unknown envelope", "discover", func(batch *v1.Batch) { batch.ProtoReflect().SetUnknown([]byte{0xf8, 7, 1}) }},
		{"unknown result", "discover", func(batch *v1.Batch) { batch.GetPackageManagement().ProtoReflect().SetUnknown([]byte{0xf8, 7, 1}) }},
		{"unknown nested", "discover", func(batch *v1.Batch) {
			batch.GetPackageManagement().GetDiscover().GetLimits().ProtoReflect().SetUnknown([]byte{0xf8, 7, 1})
		}},
		{"future version", "discover", func(batch *v1.Batch) { batch.PackageManagement.ContractVersion = 2 }},
		{"wrong branch", "discover", func(batch *v1.Batch) {
			batch.PackageManagement.Result = &v1.PackageManagementResult_RefreshUpdates{RefreshUpdates: managementTestNativeSnapshot()}
		}},
		{"nil branch", "discover", func(batch *v1.Batch) { batch.PackageManagement.Result = &v1.PackageManagementResult_Discover{} }},
		{"owner mismatch", "discover", func(batch *v1.Batch) {
			batch.PackageManagement.GetDiscover().Providers[0].Identity.Owner.StoreEpoch = "different-epoch"
		}},
		{"provider policy mismatch", "discover", func(batch *v1.Batch) {
			batch.PackageManagement.GetDiscover().Providers[0].Identity.Owner.PolicyRevision = "different-policy"
		}},
		{"provider mismatch", "discover", func(batch *v1.Batch) {
			batch.PackageManagement.GetDiscover().Providers[0].Identity.ProviderInstanceId = "different-provider"
		}},
		{"duplicate providers", "discover", func(batch *v1.Batch) {
			result := batch.GetPackageManagement().GetDiscover()
			result.Providers = append(result.GetProviders(), proto.CloneOf(result.GetProviders()[0]))
		}},
		{"worker limit", "discover", func(batch *v1.Batch) { batch.PackageManagement.GetDiscover().Limits.MaxNativeWorkers = 3 }},
		{"unknown policy", "discover", func(batch *v1.Batch) { batch.PackageManagement.GetDiscover().PublicCataloguePolicy.Status = 99 }},
		{"absent version evidence", "discover", func(batch *v1.Batch) {
			batch.PackageManagement.GetDiscover().Providers[0].Identity.EngineVersion = new("5.0")
		}},
		{"duplicate sources", "discover", func(batch *v1.Batch) {
			result := batch.GetPackageManagement().GetDiscover()
			result.Catalogues[1] = proto.CloneOf(result.GetCatalogues()[0])
		}},
		{"catalogue source mismatch", "refresh catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetRefreshCatalogue().Source = v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK
		}},
		{"catalogue verification absent", "refresh catalogue", func(batch *v1.Batch) { batch.PackageManagement.GetRefreshCatalogue().Verification = 0 }},
		{"catalogue decoded limit", "refresh catalogue", func(batch *v1.Batch) { batch.PackageManagement.GetRefreshCatalogue().DecodedBytes = 96<<20 + 1 }},
		{"catalogue snapshot mismatch", "page catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageCatalogue().Snapshot.SnapshotId = "different-snapshot"
		}},
		{"catalogue entry mismatch", "page catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageCatalogue().Entries[0].Ref.SnapshotId = "different-snapshot"
		}},
		{"catalogue kind mismatch", "page catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageCatalogue().Entries[0].Ref.NativeKind = v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
		}},
		{"catalogue duplicate", "page catalogue", func(batch *v1.Batch) {
			page := batch.GetPackageManagement().GetPageCatalogue()
			page.Entries = append(page.GetEntries(), proto.CloneOf(page.GetEntries()[0]))
		}},
		{"catalogue aliases limit", "page catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageCatalogue().Entries[0].Metadata.Aliases = make([]string, 33)
		}},
		{"catalogue description limit", "page catalogue", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageCatalogue().Entries[0].Description = strings.Repeat("d", 4097)
		}},
		{"native provider mismatch", "refresh updates", func(batch *v1.Batch) {
			batch.PackageManagement.GetRefreshUpdates().Identity.ProviderInstanceId = "different-provider"
		}},
		{"native count presence", "refresh updates", func(batch *v1.Batch) { batch.PackageManagement.GetRefreshUpdates().EntryCount = nil }},
		{"partial invented count", "refresh updates", func(batch *v1.Batch) { batch.PackageManagement.GetRefreshUpdates().Complete = false }},
		{"native snapshot mismatch", "page updates", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageUpdates().Snapshot.SnapshotId = "different-snapshot"
		}},
		{"native entry provider mismatch", "page updates", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageUpdates().Entries[0].Ref.ProviderInstanceId = "different-provider"
		}},
		{"pin presence", "page updates", func(batch *v1.Batch) { batch.PackageManagement.GetPageUpdates().Entries[0].Pinned = nil }},
		{"HEAD presence", "page updates", func(batch *v1.Batch) { batch.PackageManagement.GetPageUpdates().Entries[0].Head = nil }},
		{"pinned candidate", "page updates", func(batch *v1.Batch) { batch.PackageManagement.GetPageUpdates().Entries[0].Pinned = new(true) }},
		{"HEAD candidate", "page updates", func(batch *v1.Batch) { batch.PackageManagement.GetPageUpdates().Entries[0].Head = new(true) }},
		{"cask candidate", "page updates", func(batch *v1.Batch) {
			batch.PackageManagement.GetPageUpdates().Entries[1].Eligibility = v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_FORMULA_CANDIDATE
		}},
		{"native duplicate", "page updates", func(batch *v1.Batch) {
			page := batch.GetPackageManagement().GetPageUpdates()
			page.Snapshot.EntryCount = new(uint32(3))
			page.Entries = append(page.GetEntries(), proto.CloneOf(page.GetEntries()[0]))
		}},
		{"proposal snapshot mismatch", "propose", func(batch *v1.Batch) {
			batch.PackageManagement.GetProposeUpgrade().Selection.SnapshotId = "different-snapshot"
		}},
		{"proposal provider mismatch", "propose", func(batch *v1.Batch) {
			batch.PackageManagement.GetProposeUpgrade().Identity.ProviderInstanceId = "different-provider"
		}},
		{"effect disclosure absent", "propose", func(batch *v1.Batch) { batch.PackageManagement.GetProposeUpgrade().EffectEnvelope.Scripts = nil }},
		{"effect disclosure limit", "propose", func(batch *v1.Batch) {
			batch.PackageManagement.GetProposeUpgrade().EffectEnvelope.Network.Disclosure = strings.Repeat("n", 2049)
		}},
		{"proposal lifetime", "propose", func(batch *v1.Batch) { batch.PackageManagement.GetProposeUpgrade().ExpiresUnixNano = 400000000100 }},
		{"attempt token limit", "propose", func(batch *v1.Batch) {
			batch.PackageManagement.GetProposeUpgrade().AttemptToken = strings.Repeat("t", 2049)
		}},
		{"submit intent mismatch", "submit", func(batch *v1.Batch) {
			batch.PackageManagement.GetSubmitUpgrade().IntentDigest = strings.Repeat("2", 64)
		}},
		{"submit key mismatch", "submit", func(batch *v1.Batch) {
			batch.PackageManagement.GetSubmitUpgrade().AttemptTokenDigest = strings.Repeat("2", 64)
		}},
		{"job reference mismatch", "get reference", func(batch *v1.Batch) { batch.PackageManagement.GetGetJob().Ref.JobId = "different-job" }},
		{"job owner mismatch", "get reference", func(batch *v1.Batch) {
			batch.PackageManagement.GetGetJob().Identity.Owner.StoreEpoch = "different-epoch"
		}},
		{"job key mismatch", "get key", func(batch *v1.Batch) {
			batch.PackageManagement.GetGetJob().AttemptTokenDigest = strings.Repeat("2", 64)
		}},
		{"native success missing exit", "get key", func(batch *v1.Batch) { batch.PackageManagement.GetGetJob().NativeResult.ExitCode = nil }},
		{"verification false proof", "get key", func(batch *v1.Batch) {
			batch.PackageManagement.GetGetJob().Verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED
		}},
		{"output overflow", "get key", func(batch *v1.Batch) { batch.PackageManagement.GetGetJob().Output.StdoutBytes = ^uint64(0) }},
		{"output over-accounting", "get key", func(batch *v1.Batch) { batch.PackageManagement.GetGetJob().Output.DiscardedBytes = 100 }},
		{"unknown phase", "get key", func(batch *v1.Batch) { batch.PackageManagement.GetGetJob().Phase = 99 }},
		{"list owner mismatch", "list jobs", func(batch *v1.Batch) { batch.PackageManagement.GetListJobs().Owner.OwnerId = "different-owner" }},
		{"list duplicate", "list jobs", func(batch *v1.Batch) {
			page := batch.GetPackageManagement().GetListJobs()
			page.Jobs = append(page.GetJobs(), proto.CloneOf(page.GetJobs()[0]))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := managementCaseByName(test.branch)
			batch := &v1.Batch{PackageManagement: fixture.result}
			test.change(batch)
			var calls atomic.Int32
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					calls.Add(1)
					return emit(batch)
				},
			)
			_, err := sdk.PackageManagement(ctx, fixture.request)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			if test.branch == "submit" {
				var possible *client.PackageSubmissionError
				if !errors.As(err, &possible) || !possible.PossibleSubmission {
					t.Fatalf("invalid submission acknowledgement lost ambiguity: %v", err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("invalid result triggered %d RPCs", calls.Load())
			}
		})
	}
}

func TestPackageManagementPreservesOptionalAndIndependentFacts(t *testing.T) {
	t.Parallel()
	for _, fixture := range []managementSDKCase{
		managementCaseByName("page updates"), managementCaseByName("get reference"), managementCaseByName("discover"),
		managementCaseByName("list jobs"),
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			switch fixture.name {
			case "page updates":
				entry := fixture.result.GetPageUpdates().GetEntries()[0]
				entry.Pinned, entry.Head = nil, nil
				entry.Eligibility = v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INELIGIBLE
				entry.UnsupportedReason = "native pin or HEAD evidence unavailable"
			case "get reference":
				receipt := fixture.result.GetGetJob()
				receipt.Identity.Owner.PolicyRevision = "policy-at-admission"
				receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
				receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
				receipt.AmbiguityReason = "worker continuity lost; fresh target observations do not clear the barrier"
				verification := receipt.GetVerification()
				verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED
				verification.AfterInstalledVersions = []string{verification.GetExpectedCurrentVersion()}
			case "list jobs":
				fixture.result.GetListJobs().Jobs[0].Identity.Owner.PolicyRevision = "policy-at-admission"
			case "discover":
				identity := fixture.result.GetDiscover().GetProviders()[0].GetIdentity()
				identity.EngineVersion = new("diagnostic-only native string")
				identity.EngineVersionEvidence = v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_DIAGNOSTIC
			}
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(&v1.Batch{PackageManagement: fixture.result})
			})
			got, err := sdk.PackageManagement(ctx, fixture.request)
			if err != nil || !proto.Equal(got, fixture.result) {
				t.Fatalf("independent or optional evidence changed: %v, %v", got, err)
			}
		})
	}
}

func TestPackageSubmissionLossRequiresExplicitReadOnlyLookup(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	sdk, ctx := pipeClient(t, func(_ context.Context, request *v1.Request, emit func(*v1.Batch) error) error {
		calls.Add(1)
		if request.GetPackageManagement().GetSubmitUpgrade() != nil {
			return &protocol.Error{Code: v1.Code_TRANSPORT, Message: "owner acknowledgement lost"}
		}
		key := request.GetPackageManagement().GetGetJob().GetKey()
		if key.GetAttemptToken() != managementTestSubmit().GetAttemptToken() ||
			key.GetIntentDigest() != managementTestSubmit().GetIntentDigest() {
			t.Errorf("read-only owner lookup lost original key: %v", key)
		}
		return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
			ContractVersion: 1, Result: &v1.PackageManagementResult_GetJob{GetJob: managementTestReceipt()},
		}})
	})
	request := managementTestSubmit()
	_, err := sdk.SubmitPackageUpgrade(ctx, request)
	var possible *client.PackageSubmissionError
	if !errors.As(err, &possible) || !possible.PossibleSubmission {
		t.Fatalf("transport loss did not report possible_submission: %v", err)
	}
	requireManagementCode(t, err, v1.Code_TRANSPORT)
	if calls.Load() != 1 || strings.Contains(err.Error(), request.GetAttemptToken()) {
		t.Fatal("submission loss retried, queried automatically, or exposed attempt token")
	}
	request.AttemptToken, request.IntentDigest = "caller-mutated", strings.Repeat("2", 64)
	_, err = sdk.GetPackageJob(ctx, &v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Key{Key: possible.Key}})
	if err != nil || calls.Load() != 2 {
		t.Fatalf("explicit key lookup = %v, calls %d", err, calls.Load())
	}
}

func TestPackageSubmissionDisconnectRemainsAmbiguous(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var sdk *client.Client
	var ctx context.Context
	sdk, ctx = pipeClient(t, func(_ context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
		calls.Add(1)
		_ = sdk.Close()
		return nil
	})
	_, err := sdk.SubmitPackageUpgrade(ctx, managementTestSubmit())
	var possible *client.PackageSubmissionError
	if !errors.As(err, &possible) || !possible.PossibleSubmission || calls.Load() != 1 {
		t.Fatalf("disconnect result = %v, calls %d", err, calls.Load())
	}
}

func TestPackageManagementRejectionsNeverRetryOrFallback(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		code    v1.Code
		message string
		want    v1.Code
	}{
		{v1.Code_INVALID_ARGUMENT, "unknown operation", v1.Code_UNSUPPORTED},
		{v1.Code_UNSUPPORTED, "unsupported execution profile", v1.Code_UNSUPPORTED},
		{v1.Code_POLICY_DENIED, "explicit upgrade grant absent", v1.Code_POLICY_DENIED},
		{v1.Code_STALE_IDENTITY, "native identity changed", v1.Code_STALE_IDENTITY},
		{v1.Code_NOT_FOUND, "attempt record not retained", v1.Code_NOT_FOUND},
		{v1.Code_RESOURCE_EXHAUSTED, "owner has no admission capacity", v1.Code_RESOURCE_EXHAUSTED},
	} {
		t.Run(test.message, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, _ func(*v1.Batch) error) error {
				calls.Add(1)
				return &protocol.Error{Code: test.code, Message: test.message}
			})
			_, err := sdk.SubmitPackageUpgrade(ctx, managementTestSubmit())
			requireManagementCode(t, err, test.want)
			var possible *client.PackageSubmissionError
			if errors.As(err, &possible) || calls.Load() != 1 {
				t.Fatalf("known rejection retried or fabricated transport ambiguity: %v, calls %d", err, calls.Load())
			}
		})
	}
}

func TestPackageManagementStaysOutsideGenericCallsAndTelemetryViews(t *testing.T) {
	t.Parallel()
	request := &v1.Request{
		Probe: "packages.management", Operation: v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		PackageManagement: managementCaseByName("discover").request,
	}
	var sdk client.Client
	_, err := sdk.Call(t.Context(), request)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	_, err = sdk.Watch(t.Context(), request)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	request.Operation = v1.Operation_LIST
	request.Probe = "packages"
	_, err = sdk.Call(t.Context(), request)
	requireManagementCode(t, err, v1.Code_INVALID_ARGUMENT)
	var view client.View
	err = view.Apply(&v1.Batch{
		InstanceId: testInstance, Kind: v1.EventKind_SNAPSHOT_START, SyncState: v1.SyncState_SYNCHRONIZED,
		PackageManagement: managementCaseByName("discover").result,
	})
	if !errors.Is(err, client.ErrResync) {
		t.Fatalf("telemetry view retained management payload: %v", err)
	}
}

func TestExistingSDKDomainsRejectPackageManagementResults(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		call func(context.Context, *client.Client) error
	}{
		{"processes", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.Processes(ctx); return err }},
		{"host", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.HostMetrics(ctx); return err }},
		{"sockets", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.Sockets(ctx); return err }},
		{"packages", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.Packages(ctx); return err }},
		{"providers", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.PackageProviders(ctx); return err }},
		{"filesystem", func(ctx context.Context, sdk *client.Client) error { _, err := sdk.FilesystemRoots(ctx); return err }},
		{"service", func(ctx context.Context, sdk *client.Client) error {
			_, err := sdk.ServiceInspect(ctx, serviceControlTestInspectRequest())
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{PackageManagement: managementCaseByName("discover").result})
				},
			)
			requireManagementCode(t, test.call(ctx, sdk), v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestPackageManagementOwnerlessDiscoveryReportsNoNativeCapacity(t *testing.T) {
	t.Parallel()
	result := &v1.PackageManagementDiscoverResult{
		PublicCataloguePolicy: &v1.PackagePolicy{
			Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_DENIED,
			Reason: "public catalogue grant absent",
		},
		Limits: &v1.PackageManagementLimits{MaxPageEntries: 128, MaxPageBytes: 512 << 10},
	}
	sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
		return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
			ContractVersion: 1, Result: &v1.PackageManagementResult_Discover{Discover: result},
		}})
	})
	got, err := sdk.DiscoverPackageManagement(ctx)
	if err != nil || !proto.Equal(got, result) || got.GetOwner() != nil {
		t.Fatalf("ownerless discovery fabricated native authority: %v, %v", got, err)
	}
}

func TestPackageManagementBindsResponseToOwnedOriginalRequest(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	request := managementCaseByName("propose").request
	original := proto.CloneOf(request)
	sdk, ctx := pipeClient(
		t,
		func(serverContext context.Context, received *v1.Request, emit func(*v1.Batch) error) error {
			if !proto.Equal(received.GetPackageManagement(), original) {
				t.Errorf("request changed before owner received it: %v", received)
			}
			close(entered)
			select {
			case <-release:
			case <-serverContext.Done():
				return serverContext.Err()
			}
			return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
				ContractVersion: 1,
				Result:          &v1.PackageManagementResult_ProposeUpgrade{ProposeUpgrade: managementTestProposal()},
			}})
		},
	)
	done := make(chan error, 1)
	go func() {
		_, err := sdk.PackageManagement(ctx, request)
		done <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	request.GetProposeUpgrade().Selection.SnapshotId = "caller-mutated"
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("caller mutation changed in-flight response binding: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestPackageManagementRejectsPageAndProjectionBudgetViolations(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		branch string
		change func(*v1.PackageManagementRequest, *v1.PackageManagementResult)
	}{
		{"catalogue page count", "page catalogue", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			page := result.GetPageCatalogue()
			template := page.GetEntries()[0]
			page.Entries = make([]*v1.PackageCatalogueEntry, 129)
			page.Snapshot.EntryCount = 129
			for index := range page.GetEntries() {
				page.Entries[index] = proto.CloneOf(template)
				page.Entries[index].Ref.CanonicalName = strings.Repeat("x", index+1)
			}
		}},
		{"catalogue default page", "page catalogue", func(request *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			request.GetPageCatalogue().PageSize = 0
			page := result.GetPageCatalogue()
			template := page.GetEntries()[0]
			page.Entries = make([]*v1.PackageCatalogueEntry, 51)
			page.Snapshot.EntryCount = 51
			for index := range page.GetEntries() {
				page.Entries[index] = proto.CloneOf(template)
				page.Entries[index].Ref.CanonicalName = strings.Repeat("x", index+1)
			}
		}},
		{"catalogue lowered byte budget", "page catalogue", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			page := result.GetPageCatalogue()
			page.Snapshot.Limits.MaxPageBytes = 32
		}},
		{"native lowered entry budget", "page updates", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			result.GetPageUpdates().Snapshot.Limits.MaxPageEntries = 1
		}},
		{"native lowered byte budget", "page updates", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			result.GetPageUpdates().Snapshot.Limits.MaxPageBytes = 32
		}},
		{"proposal serialized budget", "propose", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			proposal := result.GetProposeUpgrade()
			proposal.ObservedInstalledVersions = make([]string, 64)
			for index := range proposal.GetObservedInstalledVersions() {
				proposal.ObservedInstalledVersions[index] = strings.Repeat("v", 1024)
			}
		}},
		{"ownerless false capacity", "discover", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			result.GetDiscover().Owner = nil
			result.GetDiscover().Providers = nil
		}},
		{"jobs page count", "list jobs", func(_ *v1.PackageManagementRequest, result *v1.PackageManagementResult) {
			page := result.GetListJobs()
			page.Jobs = make([]*v1.PackageJobReceipt, 129)
			for index := range page.GetJobs() {
				page.Jobs[index] = managementTestReceipt()
				page.Jobs[index].Ref.JobId = strings.Repeat("j", index+1)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := managementCaseByName(test.branch)
			test.change(fixture.request, fixture.result)
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{PackageManagement: fixture.result})
				},
			)
			_, err := sdk.PackageManagement(ctx, fixture.request)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestGenericWatchAndHistoryRejectPackageManagementResults(t *testing.T) {
	t.Parallel()
	for _, operation := range []v1.Operation{v1.Operation_WATCH, v1.Operation_HISTORY} {
		t.Run(operation.String(), func(t *testing.T) {
			t.Parallel()
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{PackageManagement: managementCaseByName("discover").result})
				},
			)
			subscription, err := sdk.Watch(ctx, &v1.Request{Probe: "processes", Operation: operation})
			if err == nil {
				defer func() { _ = subscription.Close() }()
				if operation == v1.Operation_HISTORY {
					_, err = subscription.RecvBatch(ctx)
				} else {
					_, err = subscription.Recv(ctx)
				}
			}
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}

func TestPackageSubmissionCanceledBeforeCallDoesNotReachTransport(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var sdk client.Client
	_, err := sdk.SubmitPackageUpgrade(ctx, managementTestSubmit())
	var possible *client.PackageSubmissionError
	if !errors.Is(err, context.Canceled) || errors.As(err, &possible) {
		t.Fatalf("pre-call cancellation reached transport or fabricated submission: %v", err)
	}
}

func TestPackageManagementUnavailableProviderPreservesOnlyConfiguredIdentity(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.PackageManagedProvider)
		valid  bool
	}{
		{"unavailable configured provider", func(_ *v1.PackageManagedProvider) {}, true},
		{"query authority without code", func(provider *v1.PackageManagedProvider) {
			provider.QueryPolicy.Status = v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED
		}, false},
		{"upgrade authority without code", func(provider *v1.PackageManagedProvider) {
			provider.FormulaUpgradePolicy.Status = v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED
		}, false},
		{"query role without code", func(provider *v1.PackageManagedProvider) {
			provider.Roles = []v1.PackageManagementRole{v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_NATIVE_QUERY}
		}, false},
		{"upgrade role without code", func(provider *v1.PackageManagedProvider) {
			provider.Roles = []v1.PackageManagementRole{v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_FORMULA_UPGRADE}
		}, false},
		{"partially known code", func(provider *v1.PackageManagedProvider) { provider.Identity.CodeDigest = strings.Repeat("a", 64) }, false},
		{"partially known configuration", func(provider *v1.PackageManagedProvider) { provider.Identity.ConfigDigest = strings.Repeat("a", 64) }, false},
		{"partially known profile", func(provider *v1.PackageManagedProvider) {
			provider.Identity.ExecutionProfileId = "unavailable-profile"
		}, false},
		{"missing context", func(provider *v1.PackageManagedProvider) { provider.Identity.ContextDigest = "" }, false},
		{"missing owner epoch", func(provider *v1.PackageManagedProvider) { provider.Identity.Owner.StoreEpoch = "" }, false},
		{"invented current version", func(provider *v1.PackageManagedProvider) {
			provider.Identity.EngineVersion = new("receipt-derived-version")
			provider.Identity.EngineVersionEvidence = v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_REVIEWED_PROFILE
		}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			result := managementTestDiscovery()
			provider := result.GetProviders()[0]
			provider.Identity.CodeDigest = ""
			provider.Identity.ConfigDigest = ""
			provider.Identity.ExecutionProfileId = ""
			provider.Roles = nil
			provider.QueryPolicy = &v1.PackagePolicy{
				Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNAVAILABLE,
				Reason: "configured native profile changed",
			}
			provider.FormulaUpgradePolicy = &v1.PackagePolicy{
				Status: v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNAVAILABLE,
				Reason: "configured native profile changed",
			}
			test.change(provider)
			peerClient := malformedPeerClient
			if test.valid {
				peerClient = pipeClient
			}
			sdk, ctx := peerClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
				return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
					ContractVersion: 1, Result: &v1.PackageManagementResult_Discover{Discover: result},
				}})
			})
			got, err := sdk.DiscoverPackageManagement(ctx)
			if !test.valid {
				requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
			} else if err != nil || !proto.Equal(got, result) {
				t.Fatalf("configured identity or unknown native evidence changed: %v, %v", got, err)
			}
		})
	}
}

func managementTestQuarantinedReceipt() *v1.PackageJobReceipt {
	receipt := managementTestReceipt()
	receipt.StorageQuarantined = true
	owner := managementTestOwner()
	owner.PolicyRevision = ""
	receipt.Identity = &v1.PackageExecutionIdentity{Owner: owner, ProviderInstanceId: managementTestProvider}
	receipt.Selection = nil
	receipt.CreatedUnixNano = 0
	receipt.StartedUnixNano, receipt.EndedUnixNano = nil, nil
	receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE
	receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED
	receipt.NativeResult = &v1.PackageNativeResult{
		Outcome: v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE,
	}
	receipt.Verification = &v1.PackageTargetVerification{
		Status: v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE,
	}
	receipt.Output = &v1.PackageJobOutput{}
	receipt.Cancellation = v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED
	receipt.EffectEnvelopeQuality = v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_UNSPECIFIED
	receipt.AmbiguityReason = "Private intent cores were lost; native effects remain indeterminate."
	receipt.RecoveryReason = "Storage quarantine retains the durable attempt binding and never authorizes replay."
	return receipt
}

func TestPackageManagementQuarantinedBindingIsObservationalOnly(t *testing.T) {
	t.Parallel()
	for _, retained := range []bool{false, true} {
		for _, branch := range []string{"get reference", "get key", "list jobs"} {
			evidence := "registry-only"
			if retained {
				evidence = "retained-core"
			}
			t.Run(branch+"/"+evidence, func(t *testing.T) {
				t.Parallel()
				fixture := managementCaseByName(branch)
				receipt := managementTestQuarantinedReceipt()
				if retained {
					receipt.Identity = managementTestIdentity()
					receipt.Selection = managementTestSelection()
					receipt.CreatedUnixNano = 100
					receipt.EffectEnvelopeQuality = v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY
				}
				switch branch {
				case "get reference", "get key":
					fixture.result.Result = &v1.PackageManagementResult_GetJob{GetJob: receipt}
				case "list jobs":
					fixture.result.GetListJobs().Jobs = []*v1.PackageJobReceipt{receipt}
				}
				sdk, ctx := pipeClient(t, func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{PackageManagement: fixture.result})
				})
				got, err := sdk.PackageManagement(ctx, fixture.request)
				if err != nil || !proto.Equal(got, fixture.result) {
					t.Fatalf("quarantine invented missing evidence or rejected durable ambiguity: %v, %v", got, err)
				}
			})
		}
	}
}

func TestPackageManagementRejectsQuarantineAuthorityOrSettlementClaims(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		change func(*v1.PackageJobReceipt)
	}{
		{"normal partial receipt", func(receipt *v1.PackageJobReceipt) { receipt.StorageQuarantined = false }},
		{"missing active barrier", func(receipt *v1.PackageJobReceipt) { receipt.ActiveBarrier = false }},
		{"retained core claiming native success", func(receipt *v1.PackageJobReceipt) {
			receipt.Identity = managementTestIdentity()
			receipt.Selection = managementTestSelection()
			receipt.CreatedUnixNano = 100
			receipt.EffectEnvelopeQuality = v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY
			receipt.NativeResult = managementTestReceipt().GetNativeResult()
		}},
		{"completed phase", func(receipt *v1.PackageJobReceipt) { receipt.Phase = v1.PackageJobPhase_PACKAGE_JOB_PHASE_COMPLETED }},
		{"safe non-submission", func(receipt *v1.PackageJobReceipt) {
			receipt.Submission = v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED
		}},
		{"known native success", func(receipt *v1.PackageJobReceipt) {
			receipt.NativeResult.Outcome = v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED
		}},
		{"known native start", func(receipt *v1.PackageJobReceipt) { receipt.NativeResult.Started = true }},
		{"verified target", func(receipt *v1.PackageJobReceipt) {
			receipt.Verification.Status = v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED
		}},
		{"unbound native target", func(receipt *v1.PackageJobReceipt) { receipt.Verification.ExpectedCurrentVersion = "invented" }},
		{"settled effects", func(receipt *v1.PackageJobReceipt) { receipt.ContinuingEffectsUnknown = false }},
		{"complete output", func(receipt *v1.PackageJobReceipt) { receipt.Output.Complete = true }},
		{"invented envelope", func(receipt *v1.PackageJobReceipt) {
			receipt.EffectEnvelopeQuality = v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY
		}},
		{"partial native identity", func(receipt *v1.PackageJobReceipt) { receipt.Identity.CodeDigest = strings.Repeat("a", 64) }},
		{"unbound selection", func(receipt *v1.PackageJobReceipt) { receipt.Selection = managementTestSelection() }},
		{"invented admission time", func(receipt *v1.PackageJobReceipt) { receipt.CreatedUnixNano = 100 }},
		{"missing provider", func(receipt *v1.PackageJobReceipt) { receipt.Identity.ProviderInstanceId = "" }},
		{"missing intent", func(receipt *v1.PackageJobReceipt) { receipt.IntentDigest = "" }},
		{"missing attempt digest", func(receipt *v1.PackageJobReceipt) { receipt.AttemptTokenDigest = "" }},
		{"missing actor", func(receipt *v1.PackageJobReceipt) { receipt.AuthenticatedActor = "" }},
		{"missing sequence", func(receipt *v1.PackageJobReceipt) { receipt.Sequence = 0 }},
		{"missing ambiguity", func(receipt *v1.PackageJobReceipt) { receipt.AmbiguityReason = "" }},
		{"missing recovery", func(receipt *v1.PackageJobReceipt) { receipt.RecoveryReason = "" }},
		{"owner epoch mismatch", func(receipt *v1.PackageJobReceipt) { receipt.Identity.Owner.StoreEpoch = "different-epoch" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			receipt := managementTestQuarantinedReceipt()
			test.change(receipt)
			sdk, ctx := malformedPeerClient(
				t,
				func(_ context.Context, _ *v1.Request, emit func(*v1.Batch) error) error {
					return emit(&v1.Batch{PackageManagement: &v1.PackageManagementResult{
						ContractVersion: 1, Result: &v1.PackageManagementResult_GetJob{GetJob: receipt},
					}})
				},
			)
			_, err := sdk.GetPackageJob(
				ctx,
				&v1.PackageJobGetRequest{Lookup: &v1.PackageJobGetRequest_Ref{Ref: managementTestReceipt().GetRef()}},
			)
			requireManagementCode(t, err, v1.Code_INCOMPATIBLE_VERSION)
		})
	}
}
