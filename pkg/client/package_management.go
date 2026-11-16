package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	packageManagementVersion                                           = 1
	packageManagementProbe                                             = "packages.management"
	packageManagementMaxRequestBytes                                   = 64 << 10
	packageManagementMaxResultBytes                                    = 512 << 10
	packageManagementMaxProviders                                      = 16
	packageManagementMaxPageEntries                                    = 128
	packageManagementDefaultPageSize                                   = 50
	packageManagementMaxTokenBytes                                     = 2048
	packageManagementMaxOpaqueBytes                                    = 256
	packageManagementMaxReasonBytes                                    = 4096
	packageManagementMaxQueryBytes                                     = 256
	packageManagementMaxQueryTerms                                     = 8
	packageManagementMaxVersions                                       = 64
	packageManagementMaxVersionBytes                                   = 1024
	packageManagementMaxNativeEntries                                  = 65536
	packageManagementMaxNativeBytes                                    = 64 << 20
	packageManagementMaxCatalogue                                      = 65536
	packageManagementMaxDecodedBytes                                   = 96 << 20
	packageManagementMaxProjection                                     = 16 << 20
	packageManagementMaxAggregate                                      = 64 << 20
	packageManagementMaxProposalBytes                                  = 64 << 10
	packageManagementMaxProposalAge                                    = int64(5 * 60 * 1e9)
	packageManagementMaxQueryDeadline                                  = 120000
	packageManagementBatchField               protoreflect.FieldNumber = 17
	packageManagementMaxLabelBytes                                     = 128
	packageManagementMaxScopeBytes                                     = 4096
	packageManagementMaxNameBytes                                      = 256
	packageManagementMaxFullNameBytes                                  = 512
	packageManagementMaxCatalogueVersionBytes                          = 256
	packageManagementMaxDescriptionBytes                               = 4096
	packageManagementMaxHomepageBytes                                  = 2048
	packageManagementMaxLicenseBytes                                   = 1024
	packageManagementMaxDisclosureBytes                                = 2048
)

// PackageSubmissionError means an upgrade may have reached its durable owner.
// Query Key against the same authenticated owner. Never automatically resubmit,
// replace an expired token, or infer safe replay from an absent job record.
// Cause retains the transport or acknowledgement error without logging the token.
// Key is an owned copy of the original read-only lookup key.
type PackageSubmissionError struct {
	Cause              error
	PossibleSubmission bool
	Key                *v1.PackageJobKey
}

func (err *PackageSubmissionError) Error() string {
	return "package upgrade possible_submission; query the same owner with the original attempt token and intent digest"
}

func (err *PackageSubmissionError) Unwrap() error { return err.Cause }

// ValidatePackageManagementRequest checks one exact versioned operation without
// transport, native queries, network access, owner startup, or allocation of indexes.
func ValidatePackageManagementRequest(request *v1.PackageManagementRequest) error {
	if !validPackageManagementRequest(request) {
		return invalidPackageManagementRequest("invalid package-management request, identity, or limits")
	}
	return nil
}

// PackageManagement performs one explicit management operation. It never starts
// an owner, retries writes, falls back to another domain, or collects job state.
// Native completion and requested-target verification remain independent evidence.
func (c *Client) PackageManagement(
	ctx context.Context, request *v1.PackageManagementRequest,
) (*v1.PackageManagementResult, error) {
	if ctx == nil {
		return nil, invalidPackageManagementRequest("package management requires a context")
	}
	if err := ValidatePackageManagementRequest(request); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query := proto.CloneOf(request)
	batch, err := c.wire.Call(ctx, &v1.Request{
		Probe: packageManagementProbe, Operation: v1.Operation_OPERATION_PACKAGE_MANAGEMENT,
		PackageManagement: query,
	})
	if err != nil {
		err = classifyResponseError(err)
		var status *Error
		if errors.As(err, &status) && status.Code == v1.Code_INVALID_ARGUMENT &&
			status.Message == unknownOperationMessage {
			return nil, &Error{Code: v1.Code_UNSUPPORTED, Message: "broker does not support package management"}
		}
		if query.GetSubmitUpgrade() != nil && possiblePackageSubmission(err) {
			return nil, packageSubmissionError(query.GetSubmitUpgrade(), err)
		}
		return nil, err
	}
	if !validPackageManagementBatch(batch, query) {
		err = invalidPackageManagementResult("invalid package-management result, identity, or limits")
		if query.GetSubmitUpgrade() != nil {
			return nil, packageSubmissionError(query.GetSubmitUpgrade(), err)
		}
		return nil, err
	}
	return batch.GetPackageManagement(), nil
}

// DiscoverPackageManagement reads independently granted facilities and existing
// cache slots. It never refreshes catalogues, executes native queries, or starts an owner.
func (c *Client) DiscoverPackageManagement(ctx context.Context) (*v1.PackageManagementDiscoverResult, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_Discover{Discover: &v1.PackageManagementDiscoverRequest{}},
	})
	if err != nil {
		return nil, err
	}
	return result.GetDiscover(), nil
}

// RefreshPackageCatalogue explicitly refreshes one fixed official public source.
// A catalogue entry establishes neither installation nor upgrade authority.
func (c *Client) RefreshPackageCatalogue(
	ctx context.Context, source v1.PackageCatalogueSource,
) (*v1.PackageCatalogueSnapshot, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action: &v1.PackageManagementRequest_RefreshCatalogue{
			RefreshCatalogue: &v1.PackageCatalogueRefreshRequest{Source: source},
		},
	})
	if err != nil {
		return nil, err
	}
	return result.GetRefreshCatalogue(), nil
}

// SearchPackageCatalogue starts one cache-only literal query, without refresh.
func (c *Client) SearchPackageCatalogue(
	ctx context.Context, request *v1.PackageCatalogueSearchRequest,
) (*v1.PackageCataloguePage, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_SearchCatalogue{SearchCatalogue: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetSearchCatalogue(), nil
}

// PagePackageCatalogue reads only the requested cached source and generation.
func (c *Client) PagePackageCatalogue(
	ctx context.Context, request *v1.PackageCataloguePageRequest,
) (*v1.PackageCataloguePage, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_PageCatalogue{PageCatalogue: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetPageCatalogue(), nil
}

// RefreshPackageUpdates explicitly collects one bounded full-prefix native query.
// Raw native versions are not ordered or compared by this SDK.
func (c *Client) RefreshPackageUpdates(ctx context.Context, providerID string) (*v1.PackageUpdateSnapshot, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action: &v1.PackageManagementRequest_RefreshUpdates{
			RefreshUpdates: &v1.PackageUpdatesRefreshRequest{ProviderInstanceId: providerID},
		},
	})
	if err != nil {
		return nil, err
	}
	return result.GetRefreshUpdates(), nil
}

// PagePackageUpdates reads one immutable native query snapshot without executing a query.
func (c *Client) PagePackageUpdates(
	ctx context.Context, request *v1.PackageUpdatesPageRequest,
) (*v1.PackageUpdatesPage, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_PageUpdates{PageUpdates: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetPageUpdates(), nil
}

// ProposePackageUpgrade requests an exact native formula proposal, not a frozen
// solver plan. Catalogue references cannot be used as native update references.
func (c *Client) ProposePackageUpgrade(
	ctx context.Context, selection *v1.PackageUpdateRef,
) (*v1.PackageUpgradeProposal, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action: &v1.PackageManagementRequest_ProposeUpgrade{
			ProposeUpgrade: &v1.PackageUpgradeProposeRequest{Selection: selection},
		},
	})
	if err != nil {
		return nil, err
	}
	return result.GetProposeUpgrade(), nil
}

// SubmitPackageUpgrade submits one explicitly approved owner-issued attempt.
// A lost acknowledgement returns PackageSubmissionError; caller may perform a
// read-only key lookup. No error triggers a retry, token renewal, or fallback.
func (c *Client) SubmitPackageUpgrade(
	ctx context.Context, request *v1.PackageUpgradeSubmitRequest,
) (*v1.PackageJobReceipt, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_SubmitUpgrade{SubmitUpgrade: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetSubmitUpgrade(), nil
}

// GetPackageJob reads retained owner evidence by exact reference or original key.
// Missing records do not establish non-submission or permit replay.
func (c *Client) GetPackageJob(
	ctx context.Context, request *v1.PackageJobGetRequest,
) (*v1.PackageJobReceipt, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_GetJob{GetJob: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetGetJob(), nil
}

// ListPackageJobs reads one bounded retained page from an exact owner store.
func (c *Client) ListPackageJobs(
	ctx context.Context, request *v1.PackageJobsListRequest,
) (*v1.PackageJobsPage, error) {
	result, err := c.PackageManagement(ctx, &v1.PackageManagementRequest{
		ContractVersion: packageManagementVersion,
		Action:          &v1.PackageManagementRequest_ListJobs{ListJobs: request},
	})
	if err != nil {
		return nil, err
	}
	return result.GetListJobs(), nil
}

func invalidPackageManagementRequest(message string) error {
	return &Error{Code: v1.Code_INVALID_ARGUMENT, Message: message}
}

func invalidPackageManagementResult(message string) error {
	return &Error{Code: v1.Code_INCOMPATIBLE_VERSION, Message: message}
}

func possiblePackageSubmission(err error) bool {
	var status *Error
	if !errors.As(err, &status) {
		return true
	}
	switch status.Code {
	case v1.Code_INVALID_ARGUMENT, v1.Code_UNSUPPORTED, v1.Code_PERMISSION_DENIED,
		v1.Code_POLICY_DENIED, v1.Code_NOT_FOUND, v1.Code_RESOURCE_GONE,
		v1.Code_STALE_IDENTITY, v1.Code_RESOURCE_EXHAUSTED:
		return false
	case v1.Code_OK, v1.Code_CANCELLED, v1.Code_DEADLINE_EXCEEDED, v1.Code_INTERNAL,
		v1.Code_TRANSPORT, v1.Code_DATA_GAP, v1.Code_RESYNC_REQUIRED, v1.Code_INCOMPATIBLE_VERSION:
		return true
	}
	return true
}

func packageSubmissionError(request *v1.PackageUpgradeSubmitRequest, cause error) error {
	return &PackageSubmissionError{
		Cause: cause, PossibleSubmission: true,
		Key: &v1.PackageJobKey{AttemptToken: request.GetAttemptToken(), IntentDigest: request.GetIntentDigest()},
	}
}

func validPackageManagementRequest(request *v1.PackageManagementRequest) bool {
	if request == nil || request.GetContractVersion() != packageManagementVersion ||
		proto.Size(
			request,
		) > packageManagementMaxRequestBytes || !knownPackageManagementMessage(request.ProtoReflect()) {
		return false
	}
	switch action := request.GetAction().(type) {
	case *v1.PackageManagementRequest_Discover:
		return action != nil && action.Discover != nil
	case *v1.PackageManagementRequest_SearchCatalogue:
		return validPackageCatalogueSearchRequest(request.GetSearchCatalogue())
	case *v1.PackageManagementRequest_PageCatalogue:
		return validPackageCataloguePageRequest(request.GetPageCatalogue())
	case *v1.PackageManagementRequest_RefreshCatalogue:
		return action != nil && action.RefreshCatalogue != nil &&
			validPackageCatalogueSource(action.RefreshCatalogue.GetSource())
	case *v1.PackageManagementRequest_RefreshUpdates:
		return action != nil && action.RefreshUpdates != nil &&
			packageManagementText(action.RefreshUpdates.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false)
	case *v1.PackageManagementRequest_PageUpdates:
		return validPackageUpdatesPageRequest(request.GetPageUpdates())
	case *v1.PackageManagementRequest_ProposeUpgrade:
		return action != nil && action.ProposeUpgrade != nil &&
			validPackageUpdateRef(action.ProposeUpgrade.GetSelection()) &&
			action.ProposeUpgrade.GetSelection().GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA
	case *v1.PackageManagementRequest_SubmitUpgrade:
		return validPackageUpgradeSubmitRequest(request.GetSubmitUpgrade())
	case *v1.PackageManagementRequest_GetJob:
		return validPackageJobGetRequest(request.GetGetJob())
	case *v1.PackageManagementRequest_ListJobs:
		return validPackageJobsListRequest(request.GetListJobs())
	default:
		return false
	}
}

func validPackageCatalogueSearchRequest(query *v1.PackageCatalogueSearchRequest) bool {
	return query != nil && validPackageCatalogueSource(query.GetSource()) &&
		validPackageManagementQuery(query.GetQuery()) && validPackageManagementPageSize(query.GetPageSize())
}

func validPackageCataloguePageRequest(query *v1.PackageCataloguePageRequest) bool {
	return query != nil && validPackageCatalogueSource(query.GetSource()) &&
		packageManagementText(query.GetSnapshotId(), packageManagementMaxOpaqueBytes, false) &&
		validPackageManagementQuery(query.GetQuery()) &&
		packageManagementText(query.GetCursor(), packageManagementMaxTokenBytes, true) &&
		validPackageManagementPageSize(query.GetPageSize())
}

func validPackageUpdatesPageRequest(query *v1.PackageUpdatesPageRequest) bool {
	return query != nil &&
		packageManagementText(query.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(query.GetSnapshotId(), packageManagementMaxOpaqueBytes, false) &&
		validPackageManagementQuery(query.GetQuery()) &&
		packageManagementText(query.GetCursor(), packageManagementMaxTokenBytes, true) &&
		validPackageManagementPageSize(query.GetPageSize())
}

func validPackageUpgradeSubmitRequest(query *v1.PackageUpgradeSubmitRequest) bool {
	return query != nil && packageManagementText(query.GetProposalId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(query.GetAttemptToken(), packageManagementMaxTokenBytes, false) &&
		packageManagementDigest(query.GetIntentDigest()) &&
		packageManagementText(query.GetApprovalPhrase(), packageManagementMaxTokenBytes, false)
}

func validPackageJobGetRequest(query *v1.PackageJobGetRequest) bool {
	if query == nil {
		return false
	}
	switch lookup := query.GetLookup().(type) {
	case *v1.PackageJobGetRequest_Ref:
		return lookup != nil && validPackageJobRef(lookup.Ref)
	case *v1.PackageJobGetRequest_Key:
		return lookup != nil && validPackageJobKey(lookup.Key)
	default:
		return false
	}
}

func validPackageJobsListRequest(query *v1.PackageJobsListRequest) bool {
	return query != nil && packageManagementText(query.GetOwnerId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(query.GetStoreEpoch(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(query.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, true) &&
		packageManagementText(query.GetCursor(), packageManagementMaxTokenBytes, true) &&
		validPackageManagementPageSize(query.GetPageSize())
}

func validPackageManagementBatch(batch *v1.Batch, request *v1.PackageManagementRequest) bool {
	if batch == nil || batch.GetPackageManagement() == nil || proto.Size(batch) > packageManagementMaxResultBytes {
		return false
	}
	valid := true
	batch.ProtoReflect().Range(func(field protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
		valid = field.Number() == packageManagementBatchField
		return valid
	})
	result := batch.GetPackageManagement()
	if !valid || result.GetContractVersion() != packageManagementVersion ||
		!knownPackageManagementMessage(batch.ProtoReflect()) {
		return false
	}
	action := request.ProtoReflect().WhichOneof(request.ProtoReflect().Descriptor().Oneofs().ByName("action"))
	branch := result.ProtoReflect().WhichOneof(result.ProtoReflect().Descriptor().Oneofs().ByName("result"))
	if action == nil || branch == nil || action.Number() != branch.Number() {
		return false
	}
	switch query := request.GetAction().(type) {
	case *v1.PackageManagementRequest_Discover:
		return validPackageManagementDiscovery(result.GetDiscover())
	case *v1.PackageManagementRequest_SearchCatalogue:
		return validPackageCataloguePage(
			result.GetSearchCatalogue(),
			query.SearchCatalogue.GetSource(),
			"",
			query.SearchCatalogue.GetPageSize(),
		)
	case *v1.PackageManagementRequest_PageCatalogue:
		return validPackageCataloguePage(result.GetPageCatalogue(), query.PageCatalogue.GetSource(),
			query.PageCatalogue.GetSnapshotId(), query.PageCatalogue.GetPageSize())
	case *v1.PackageManagementRequest_RefreshCatalogue:
		snapshot := result.GetRefreshCatalogue()
		return validPackageCatalogueSnapshot(snapshot) && snapshot.GetSource() == query.RefreshCatalogue.GetSource()
	case *v1.PackageManagementRequest_RefreshUpdates:
		snapshot := result.GetRefreshUpdates()
		return validPackageUpdateSnapshot(snapshot) &&
			snapshot.GetIdentity().GetProviderInstanceId() == query.RefreshUpdates.GetProviderInstanceId()
	case *v1.PackageManagementRequest_PageUpdates:
		return validPackageUpdatesPage(result.GetPageUpdates(), query.PageUpdates)
	case *v1.PackageManagementRequest_ProposeUpgrade:
		proposal := result.GetProposeUpgrade()
		return validPackageUpgradeProposal(proposal) &&
			proto.Equal(proposal.GetSelection(), query.ProposeUpgrade.GetSelection())
	case *v1.PackageManagementRequest_SubmitUpgrade:
		receipt := result.GetSubmitUpgrade()
		return validPackageJobReceipt(receipt) && receipt.GetIntentDigest() == query.SubmitUpgrade.GetIntentDigest() &&
			receipt.GetAttemptTokenDigest() == packageAttemptTokenDigest(query.SubmitUpgrade.GetAttemptToken())
	case *v1.PackageManagementRequest_GetJob:
		receipt := result.GetGetJob()
		if !validPackageJobReceipt(receipt) {
			return false
		}
		if ref := query.GetJob.GetRef(); ref != nil {
			return proto.Equal(receipt.GetRef(), ref)
		}
		key := query.GetJob.GetKey()
		return receipt.GetIntentDigest() == key.GetIntentDigest() &&
			receipt.GetAttemptTokenDigest() == packageAttemptTokenDigest(key.GetAttemptToken())
	case *v1.PackageManagementRequest_ListJobs:
		return validPackageJobsPage(result.GetListJobs(), query.ListJobs)
	default:
		return false
	}
}

// The schema has no recursive message types. Visit only existing values; reject
// unknown fields, enums, absent/nil unions, and invalid UTF-8 without cloning.
func knownPackageManagementMessage(message protoreflect.Message) bool {
	if !message.IsValid() || len(message.GetUnknown()) != 0 {
		return false
	}
	oneofs := message.Descriptor().Oneofs()
	for index := range oneofs.Len() {
		oneof := oneofs.Get(index)
		if !oneof.IsSynthetic() && message.WhichOneof(oneof) == nil {
			return false
		}
	}
	valid := true
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case field.IsMap():
			valid = false
		case field.IsList():
			list := value.List()
			for index := 0; index < list.Len() && valid; index++ {
				valid = knownPackageManagementValue(field, list.Get(index))
			}
		default:
			valid = knownPackageManagementValue(field, value)
		}
		return valid
	})
	return valid
}

func knownPackageManagementValue(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return knownPackageManagementMessage(value.Message())
	case protoreflect.EnumKind:
		return field.Enum().Values().ByNumber(value.Enum()) != nil
	case protoreflect.StringKind:
		return utf8.ValidString(value.String())
	case protoreflect.BoolKind, protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Uint32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Uint64Kind,
		protoreflect.Sfixed32Kind, protoreflect.Fixed32Kind, protoreflect.FloatKind,
		protoreflect.Sfixed64Kind, protoreflect.Fixed64Kind, protoreflect.DoubleKind, protoreflect.BytesKind:
		return true
	default:
		return false
	}
}

func packageManagementText(value string, maximum int, empty bool) bool {
	return (empty || value != "") && len(value) <= maximum && utf8.ValidString(value) &&
		!strings.ContainsFunc(value, unicode.IsControl)
}

func packageManagementDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func packageAttemptTokenDigest(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:])
}

func validPackageManagementQuery(query string) bool {
	if !packageManagementText(query, packageManagementMaxQueryBytes, true) {
		return false
	}
	terms, inTerm := 0, false
	for _, character := range query {
		if unicode.IsSpace(character) {
			inTerm = false
		} else if !inTerm {
			terms++
			inTerm = true
			if terms > packageManagementMaxQueryTerms {
				return false
			}
		}
	}
	return true
}

func validPackageManagementPageSize(size uint32) bool {
	return size <= packageManagementMaxPageEntries
}

func packageManagementPageSize(size uint32) int {
	if size == 0 {
		return packageManagementDefaultPageSize
	}
	return int(size)
}

func validPackageCatalogueSource(source v1.PackageCatalogueSource) bool {
	return source == v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA ||
		source == v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK
}

func validPackageNativeKind(kind v1.PackageNativeKind) bool {
	return kind == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA ||
		kind == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
}

func validPackageOwner(owner *v1.PackageOwnerIdentity) bool {
	return owner != nil && packageManagementText(owner.GetOwnerId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(owner.GetStoreEpoch(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(owner.GetPolicyRevision(), packageManagementMaxOpaqueBytes, false) &&
		owner.GetAuthentication() == v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID
}

func samePackageOwner(left, right *v1.PackageOwnerIdentity) bool {
	return left != nil && right != nil && left.GetOwnerId() == right.GetOwnerId() &&
		left.GetStoreEpoch() == right.GetStoreEpoch() &&
		left.GetAuthentication() == right.GetAuthentication()
}

func validPackageExecutionIdentity(identity *v1.PackageExecutionIdentity) bool {
	if identity == nil || !validPackageOwner(identity.GetOwner()) ||
		!packageManagementText(identity.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false) ||
		!packageManagementText(identity.GetEngineKind(), packageManagementMaxLabelBytes, false) ||
		!packageManagementText(identity.GetExecutionProfileId(), packageManagementMaxOpaqueBytes, false) ||
		!packageManagementDigest(identity.GetCodeDigest()) || !packageManagementDigest(identity.GetConfigDigest()) ||
		!packageManagementDigest(identity.GetContextDigest()) {
		return false
	}
	if identity.EngineVersion == nil {
		return identity.GetEngineVersionEvidence() == v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_UNSPECIFIED
	}
	return packageManagementText(identity.GetEngineVersion(), packageManagementMaxVersionBytes, false) &&
		(identity.GetEngineVersionEvidence() == v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_REVIEWED_PROFILE ||
			identity.GetEngineVersionEvidence() == v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_DIAGNOSTIC)
}

func validPackageUnavailableIdentity(identity *v1.PackageExecutionIdentity) bool {
	return identity != nil && validPackageOwner(identity.GetOwner()) &&
		packageManagementText(identity.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(
			identity.GetEngineKind(),
			packageManagementMaxLabelBytes,
			false,
		) && packageManagementDigest(identity.GetContextDigest()) &&
		identity.GetExecutionProfileId() == "" && identity.GetCodeDigest() == "" && identity.GetConfigDigest() == "" &&
		identity.EngineVersion == nil &&
		identity.GetEngineVersionEvidence() == v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_UNSPECIFIED
}

func validPackagePolicy(policy *v1.PackagePolicy) bool {
	return policy != nil && policy.GetStatus() >= v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED &&
		policy.GetStatus() <= v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_UNAVAILABLE &&
		packageManagementText(policy.GetReason(), packageManagementMaxReasonBytes,
			policy.GetStatus() == v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED)
}

func validPackageManagementLimits(limits *v1.PackageManagementLimits, ownerAvailable bool) bool {
	if limits == nil || limits.GetMaxPageEntries() == 0 ||
		limits.GetMaxPageEntries() > packageManagementMaxPageEntries ||
		limits.GetMaxPageBytes() == 0 || limits.GetMaxPageBytes() > packageManagementMaxResultBytes {
		return false
	}
	if !ownerAvailable {
		return limits.GetMaxAdmittedAttempts() == 0 && limits.GetMaxNativeWorkers() == 0 &&
			limits.GetMaxRetainedJobs() == 0 && limits.GetMaxPendingProposals() == 0 && limits.GetMaxProposalBytes() == 0
	}
	return limits.GetMaxAdmittedAttempts() > 0 && limits.GetMaxAdmittedAttempts() <= 4 &&
		limits.GetMaxNativeWorkers() > 0 && limits.GetMaxNativeWorkers() <= 2 &&
		limits.GetMaxNativeWorkers() <= limits.GetMaxAdmittedAttempts() &&
		limits.GetMaxRetainedJobs() > 0 && limits.GetMaxRetainedJobs() <= 128 &&
		limits.GetMaxPendingProposals() > 0 && limits.GetMaxPendingProposals() <= 16 &&
		limits.GetMaxProposalBytes() > 0 && limits.GetMaxProposalBytes() <= packageManagementMaxProposalBytes
}

func validPackageManagementDiscovery(result *v1.PackageManagementDiscoverResult) bool {
	if result == nil || len(result.GetProviders()) > packageManagementMaxProviders || len(result.GetCatalogues()) > 2 ||
		!validPackagePolicy(
			result.GetPublicCataloguePolicy(),
		) || !validPackageManagementLimits(result.GetLimits(), result.GetOwner() != nil) ||
		(result.GetOwner() != nil && !validPackageOwner(result.GetOwner())) ||
		(len(result.GetProviders()) != 0 && result.GetOwner() == nil) {
		return false
	}
	providers := make(map[string]struct{}, len(result.GetProviders()))
	for _, provider := range result.GetProviders() {
		if !validPackageManagedProvider(provider) ||
			!samePackageOwner(provider.GetIdentity().GetOwner(), result.GetOwner()) ||
			provider.GetIdentity().GetOwner().GetPolicyRevision() != result.GetOwner().GetPolicyRevision() {
			return false
		}
		if _, duplicate := providers[provider.GetProviderInstanceId()]; duplicate {
			return false
		}
		providers[provider.GetProviderInstanceId()] = struct{}{}
	}
	var previousSource v1.PackageCatalogueSource
	for _, snapshot := range result.GetCatalogues() {
		if !validPackageCatalogueSnapshot(snapshot) {
			return false
		}
		if snapshot.GetSource() == previousSource {
			return false
		}
		previousSource = snapshot.GetSource()
	}
	return true
}

func validPackageManagedProvider(provider *v1.PackageManagedProvider) bool {
	providerID := provider.GetProviderInstanceId()
	if provider == nil || !packageManagementText(providerID, packageManagementMaxOpaqueBytes, false) ||
		!packageManagementText(provider.GetFamily(), packageManagementMaxLabelBytes, false) ||
		!packageManagementText(provider.GetDisplayScope(), packageManagementMaxScopeBytes, false) ||
		provider.GetIdentity() == nil ||
		provider.GetIdentity().GetProviderInstanceId() != providerID ||
		!validPackagePolicy(provider.GetQueryPolicy()) ||
		!validPackagePolicy(provider.GetFormulaUpgradePolicy()) ||
		len(provider.GetNativeKinds()) == 0 ||
		len(provider.GetNativeKinds()) > 2 ||
		len(provider.GetRoles()) > 2 {
		return false
	}
	var previousKind v1.PackageNativeKind
	for _, kind := range provider.GetNativeKinds() {
		if !validPackageNativeKind(kind) || kind == previousKind {
			return false
		}
		previousKind = kind
	}
	var previousRole v1.PackageManagementRole
	for _, role := range provider.GetRoles() {
		if role < v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_NATIVE_QUERY ||
			role > v1.PackageManagementRole_PACKAGE_MANAGEMENT_ROLE_FORMULA_UPGRADE || role == previousRole {
			return false
		}
		previousRole = role
	}
	return validPackageExecutionIdentity(provider.GetIdentity()) ||
		(len(provider.GetRoles()) == 0 &&
			provider.GetQueryPolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED &&
			provider.GetFormulaUpgradePolicy().GetStatus() != v1.PackagePolicyStatus_PACKAGE_POLICY_STATUS_ALLOWED &&
			validPackageUnavailableIdentity(provider.GetIdentity()))
}

func validPackageCatalogueLimits(limits *v1.PackageCatalogueLimits) bool {
	return limits != nil && limits.GetMaxEntries() > 0 && limits.GetMaxEntries() <= packageManagementMaxCatalogue &&
		limits.GetMaxDecodedBytes() > 0 && limits.GetMaxDecodedBytes() <= packageManagementMaxDecodedBytes &&
		limits.GetMaxProjectionBytes() > 0 && limits.GetMaxProjectionBytes() <= packageManagementMaxProjection &&
		limits.GetMaxPageEntries() > 0 && limits.GetMaxPageEntries() <= packageManagementMaxPageEntries &&
		limits.GetMaxPageBytes() > 0 && limits.GetMaxPageBytes() <= packageManagementMaxResultBytes &&
		limits.GetMaxQueryBytes() > 0 && limits.GetMaxQueryBytes() <= packageManagementMaxQueryBytes &&
		limits.GetMaxQueryTerms() > 0 && limits.GetMaxQueryTerms() <= packageManagementMaxQueryTerms &&
		limits.GetMaxAggregateProjectionBytes() > 0 && limits.GetMaxAggregateProjectionBytes() <= packageManagementMaxAggregate &&
		limits.GetMaxProjectionBytes() <= limits.GetMaxAggregateProjectionBytes()
}

func validPackageCatalogueSnapshot(snapshot *v1.PackageCatalogueSnapshot) bool {
	if snapshot == nil || !validPackageCatalogueSource(snapshot.GetSource()) ||
		!validPackageCatalogueLimits(snapshot.GetLimits()) ||
		!packageManagementText(snapshot.GetLastError(), packageManagementMaxReasonBytes, true) ||
		snapshot.GetEntryCount() > snapshot.GetLimits().GetMaxEntries() ||
		snapshot.GetDecodedBytes() > snapshot.GetLimits().GetMaxDecodedBytes() ||
		snapshot.GetProjectionBytes() > snapshot.GetLimits().GetMaxProjectionBytes() ||
		snapshot.GetRetrievedUnixNano() < 0 ||
		snapshot.GetLastAttemptUnixNano() < 0 {
		return false
	}
	if !snapshot.GetComplete() {
		return snapshot.GetSnapshotId() == "" && snapshot.GetContentDigest() == "" && snapshot.GetGeneration() == 0 &&
			snapshot.GetEntryCount() == 0 && snapshot.GetDecodedBytes() == 0 && snapshot.GetProjectionBytes() == 0 &&
			snapshot.GetRetrievedUnixNano() == 0 &&
			snapshot.GetVerification() == v1.PackageSourceVerification_PACKAGE_SOURCE_VERIFICATION_UNSPECIFIED
	}
	return packageManagementText(snapshot.GetSnapshotId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementDigest(
			snapshot.GetContentDigest(),
		) && snapshot.GetGeneration() > 0 && snapshot.GetRetrievedUnixNano() > 0 &&
		snapshot.GetVerification() == v1.PackageSourceVerification_PACKAGE_SOURCE_VERIFICATION_HTTPS_ORIGIN
}

func validPackageCataloguePage(
	page *v1.PackageCataloguePage,
	source v1.PackageCatalogueSource,
	snapshotID string,
	size uint32,
) bool {
	if page == nil || !validPackageCatalogueSnapshot(page.GetSnapshot()) || !page.GetSnapshot().GetComplete() ||
		page.GetSnapshot().
			GetSource() !=
			source || (snapshotID != "" && page.GetSnapshot().GetSnapshotId() != snapshotID) ||
		len(page.GetEntries()) > packageManagementPageSize(size) ||
		len(page.GetEntries()) > int(page.GetSnapshot().GetLimits().GetMaxPageEntries()) ||
		len(page.GetEntries()) > int(page.GetSnapshot().GetEntryCount()) ||
		proto.Size(page) > int(page.GetSnapshot().GetLimits().GetMaxPageBytes()) ||
		!packageManagementText(page.GetNextCursor(), packageManagementMaxTokenBytes, true) {
		return false
	}
	entries := make(map[string]struct{}, len(page.GetEntries()))
	for _, entry := range page.GetEntries() {
		if !validPackageCatalogueEntry(entry, page.GetSnapshot()) {
			return false
		}
		name := entry.GetRef().GetCanonicalName()
		if _, duplicate := entries[name]; duplicate {
			return false
		}
		entries[name] = struct{}{}
	}
	return len(page.GetEntries()) != 0 || page.GetNextCursor() == ""
}

func validPackageCatalogueEntry(entry *v1.PackageCatalogueEntry, snapshot *v1.PackageCatalogueSnapshot) bool {
	if entry == nil || entry.GetRef() == nil || entry.GetRef().GetSource() != snapshot.GetSource() ||
		entry.GetRef().GetSnapshotId() != snapshot.GetSnapshotId() ||
		!packageManagementText(entry.GetRef().GetCanonicalName(), packageManagementMaxNameBytes, false) ||
		!packageManagementText(entry.GetFullName(), packageManagementMaxFullNameBytes, false) ||
		!packageManagementText(entry.GetNativeVersion(), packageManagementMaxCatalogueVersionBytes, false) ||
		!packageManagementText(entry.GetDescription(), packageManagementMaxDescriptionBytes, true) ||
		!packageManagementText(entry.GetHomepage(), packageManagementMaxHomepageBytes, true) ||
		!packageManagementText(entry.GetLicense(), packageManagementMaxLicenseBytes, true) {
		return false
	}
	kind := v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA
	if snapshot.GetSource() == v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK {
		kind = v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
	}
	if entry.GetRef().GetNativeKind() != kind {
		return false
	}
	metadata := entry.GetMetadata()
	if metadata == nil {
		return true
	}
	if len(metadata.GetAliases()) > 32 || len(metadata.GetOldNames()) > 32 ||
		!packageManagementText(metadata.GetTap(), packageManagementMaxNameBytes, true) {
		return false
	}
	for _, alias := range metadata.GetAliases() {
		if !packageManagementText(alias, packageManagementMaxNameBytes, false) {
			return false
		}
	}
	for _, oldName := range metadata.GetOldNames() {
		if !packageManagementText(oldName, packageManagementMaxNameBytes, false) {
			return false
		}
	}
	return true
}

func validPackageUpdateRef(reference *v1.PackageUpdateRef) bool {
	return reference != nil &&
		packageManagementText(reference.GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(reference.GetSnapshotId(), packageManagementMaxOpaqueBytes, false) &&
		validPackageNativeKind(reference.GetNativeKind()) &&
		packageManagementText(reference.GetCanonicalName(), packageManagementMaxNameBytes, false)
}

func validPackageNativeLimits(limits *v1.PackageNativeQueryLimits) bool {
	output := limits.GetMaxOutputBytes()
	entries := limits.GetMaxEntries()
	versions := limits.GetMaxInstalledVersions()
	pageEntries := limits.GetMaxPageEntries()
	pageBytes := limits.GetMaxPageBytes()
	deadline := limits.GetDeadlineMs()
	return limits != nil &&
		output > 0 && output <= packageManagementMaxNativeBytes &&
		entries > 0 && entries <= packageManagementMaxNativeEntries &&
		versions > 0 && versions <= packageManagementMaxVersions &&
		pageEntries > 0 && pageEntries <= packageManagementMaxPageEntries &&
		pageBytes > 0 && pageBytes <= packageManagementMaxResultBytes &&
		deadline > 0 && deadline <= packageManagementMaxQueryDeadline
}

func validPackageUpdateSnapshot(snapshot *v1.PackageUpdateSnapshot) bool {
	if snapshot == nil || !validPackageExecutionIdentity(snapshot.GetIdentity()) ||
		!validPackageNativeLimits(snapshot.GetLimits()) ||
		!packageManagementText(snapshot.GetSnapshotId(), packageManagementMaxOpaqueBytes, false) ||
		!packageManagementText(snapshot.GetLastError(), packageManagementMaxReasonBytes, true) ||
		snapshot.GetCollectionStartUnixNano() <= 0 ||
		snapshot.GetCollectionEndUnixNano() < snapshot.GetCollectionStartUnixNano() ||
		snapshot.GetLastAttemptUnixNano() < 0 {
		return false
	}
	if snapshot.GetComplete() {
		return snapshot.EntryCount != nil && snapshot.GetEntryCount() <= snapshot.GetLimits().GetMaxEntries()
	}
	return snapshot.EntryCount == nil
}

func validPackageUpdatesPage(page *v1.PackageUpdatesPage, query *v1.PackageUpdatesPageRequest) bool {
	if page == nil || !validPackageUpdateSnapshot(page.GetSnapshot()) || !page.GetSnapshot().GetComplete() ||
		page.GetSnapshot().GetIdentity().GetProviderInstanceId() != query.GetProviderInstanceId() ||
		page.GetSnapshot().GetSnapshotId() != query.GetSnapshotId() ||
		len(page.GetEntries()) > packageManagementPageSize(query.GetPageSize()) ||
		len(page.GetEntries()) > int(page.GetSnapshot().GetLimits().GetMaxPageEntries()) ||
		len(page.GetEntries()) > int(page.GetSnapshot().GetEntryCount()) ||
		proto.Size(page) > int(page.GetSnapshot().GetLimits().GetMaxPageBytes()) ||
		!packageManagementText(page.GetNextCursor(), packageManagementMaxTokenBytes, true) {
		return false
	}
	type nativeKey struct {
		kind v1.PackageNativeKind
		name string
	}
	entries := make(map[nativeKey]struct{}, len(page.GetEntries()))
	for _, entry := range page.GetEntries() {
		if !validPackageUpdateEntry(entry, page.GetSnapshot()) {
			return false
		}
		key := nativeKey{kind: entry.GetRef().GetNativeKind(), name: entry.GetRef().GetCanonicalName()}
		if _, duplicate := entries[key]; duplicate {
			return false
		}
		entries[key] = struct{}{}
	}
	return len(page.GetEntries()) != 0 || page.GetNextCursor() == ""
}

func validPackageVersions(versions []string, empty bool) bool {
	if (!empty && len(versions) == 0) || len(versions) > packageManagementMaxVersions {
		return false
	}
	for _, version := range versions {
		if !packageManagementText(version, packageManagementMaxVersionBytes, false) {
			return false
		}
	}
	return true
}

func validPackageUpdateEntry(entry *v1.PackageUpdateEntry, snapshot *v1.PackageUpdateSnapshot) bool {
	if entry == nil || !validPackageUpdateRef(entry.GetRef()) ||
		entry.GetRef().GetProviderInstanceId() != snapshot.GetIdentity().GetProviderInstanceId() ||
		entry.GetRef().GetSnapshotId() != snapshot.GetSnapshotId() ||
		!packageManagementText(entry.GetFullName(), packageManagementMaxFullNameBytes, false) ||
		!validPackageVersions(entry.GetInstalledVersions(), false) ||
		len(entry.GetInstalledVersions()) > int(snapshot.GetLimits().GetMaxInstalledVersions()) ||
		!packageManagementText(entry.GetCurrentVersion(), packageManagementMaxVersionBytes, false) ||
		!packageManagementText(entry.GetUnsupportedReason(), packageManagementMaxReasonBytes, true) ||
		(entry.GetDefinitionDigest() != "" && !packageManagementDigest(entry.GetDefinitionDigest())) {
		return false
	}
	switch entry.GetEligibility() {
	case v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_FORMULA_CANDIDATE:
		return entry.GetRef().GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA &&
			entry.Pinned != nil && !entry.GetPinned() && entry.Head != nil && !entry.GetHead() &&
			packageManagementDigest(entry.GetDefinitionDigest()) && entry.GetUnsupportedReason() == ""
	case v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INELIGIBLE:
		return entry.GetUnsupportedReason() != ""
	case v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_INFORMATION_ONLY:
		return entry.GetRef().GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK &&
			entry.GetUnsupportedReason() != ""
	case v1.PackageUpdateEligibility_PACKAGE_UPDATE_ELIGIBILITY_UNSPECIFIED:
		return false
	}
	return false
}

func validPackageEffectEnvelope(envelope *v1.PackageEffectEnvelope) bool {
	if envelope == nil ||
		envelope.GetQuality() != v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY {
		return false
	}
	for _, boundary := range [...]*v1.PackageEffectBoundary{
		envelope.GetCode(), envelope.GetNetwork(), envelope.GetCache(), envelope.GetDependencies(),
		envelope.GetScripts(), envelope.GetCleanup(), envelope.GetElevation(), envelope.GetExternalRaces(),
	} {
		if boundary == nil || boundary.GetControl() < v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_OWNER_ENFORCED ||
			boundary.GetControl() > v1.PackageEffectControl_PACKAGE_EFFECT_CONTROL_NOT_CONTAINED ||
			!packageManagementText(boundary.GetDisclosure(), packageManagementMaxDisclosureBytes, false) {
			return false
		}
	}
	return true
}

func validPackageUpgradeProposal(proposal *v1.PackageUpgradeProposal) bool {
	return proposal != nil && proto.Size(proposal) <= packageManagementMaxProposalBytes &&
		packageManagementText(proposal.GetProposalId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementDigest(proposal.GetIntentDigest()) && validPackageExecutionIdentity(proposal.GetIdentity()) &&
		validPackageUpdateRef(proposal.GetSelection()) &&
		proposal.GetSelection().GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA &&
		proposal.GetSelection().GetProviderInstanceId() == proposal.GetIdentity().GetProviderInstanceId() &&
		validPackageVersions(proposal.GetObservedInstalledVersions(), false) &&
		packageManagementText(proposal.GetObservedCurrentVersion(), packageManagementMaxVersionBytes, false) &&
		packageManagementDigest(proposal.GetDefinitionDigest()) && proposal.GetCreatedUnixNano() > 0 &&
		proposal.GetExpiresUnixNano() > proposal.GetCreatedUnixNano() &&
		proposal.GetExpiresUnixNano()-proposal.GetCreatedUnixNano() <= packageManagementMaxProposalAge &&
		validPackageEffectEnvelope(proposal.GetEffectEnvelope()) &&
		packageManagementText(proposal.GetRequiredConfirmationPhrase(), packageManagementMaxTokenBytes, false) &&
		packageManagementText(proposal.GetAttemptToken(), packageManagementMaxTokenBytes, false) &&
		proposal.GetAttemptTokenExpiresUnixNano() >= proposal.GetExpiresUnixNano() &&
		packageManagementText(proposal.GetAuthenticatedActor(), packageManagementMaxOpaqueBytes, false)
}

func validPackageJobRef(reference *v1.PackageJobRef) bool {
	return reference != nil && packageManagementText(reference.GetOwnerId(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(reference.GetStoreEpoch(), packageManagementMaxOpaqueBytes, false) &&
		packageManagementText(reference.GetJobId(), packageManagementMaxOpaqueBytes, false)
}

func validPackageJobKey(key *v1.PackageJobKey) bool {
	return key != nil && packageManagementText(key.GetAttemptToken(), packageManagementMaxTokenBytes, false) &&
		packageManagementDigest(key.GetIntentDigest())
}

func validPackageNativeResult(result *v1.PackageNativeResult) bool {
	if result == nil ||
		(result.Signal != nil && !packageManagementText(result.GetSignal(), packageManagementMaxLabelBytes, false)) ||
		(result.GetExited() && !result.GetStarted()) ||
		(!result.GetExited() && (result.ExitCode != nil || result.Signal != nil)) {
		return false
	}
	switch result.GetOutcome() {
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_NOT_STARTED:
		return !result.GetStarted() && !result.GetExited()
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_RUNNING:
		return result.GetStarted() && !result.GetExited()
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_SUCCEEDED:
		return result.GetStarted() && result.GetExited() && result.ExitCode != nil && result.GetExitCode() == 0 &&
			result.Signal == nil
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_FAILED:
		return result.GetStarted() && result.GetExited() &&
			((result.ExitCode != nil && result.GetExitCode() != 0) || result.Signal != nil)
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE:
		return true
	case v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_UNSPECIFIED:
		return false
	}
	return false
}

func validPackageTargetVerification(verification *v1.PackageTargetVerification) bool {
	if verification == nil || !validPackageVersions(verification.GetBeforeInstalledVersions(), true) ||
		!validPackageVersions(verification.GetAfterInstalledVersions(), true) ||
		!packageManagementText(verification.GetExpectedCurrentVersion(), packageManagementMaxVersionBytes, true) ||
		!packageManagementText(verification.GetReason(), packageManagementMaxReasonBytes, true) ||
		verification.GetCollectionStartUnixNano() < 0 ||
		verification.GetCollectionEndUnixNano() < verification.GetCollectionStartUnixNano() {
		return false
	}
	if verification.GetStatus() == v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_VERIFIED {
		if verification.GetCollectionStartUnixNano() == 0 || verification.GetExpectedCurrentVersion() == "" {
			return false
		}
		for _, version := range verification.GetAfterInstalledVersions() {
			if version == verification.GetExpectedCurrentVersion() {
				return true
			}
		}
		return false
	}
	return verification.GetStatus() >= v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_NOT_RUN &&
		verification.GetStatus() <= v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE
}

func validPackageJobOutput(output *v1.PackageJobOutput) bool {
	if output == nil || output.GetStdoutBytes() > ^uint64(0)-output.GetStderrBytes() {
		return false
	}
	total := output.GetStdoutBytes() + output.GetStderrBytes()
	return output.GetRetainedBytes() <= total && output.GetDiscardedBytes() <= total-output.GetRetainedBytes()
}

func validPackageJobBinding(receipt *v1.PackageJobReceipt) bool {
	return receipt != nil && validPackageJobRef(receipt.GetRef()) &&
		packageManagementDigest(receipt.GetIntentDigest()) &&
		packageManagementDigest(receipt.GetAttemptTokenDigest()) && receipt.GetIdentity() != nil &&
		receipt.GetRef().GetOwnerId() == receipt.GetIdentity().GetOwner().GetOwnerId() &&
		receipt.GetRef().GetStoreEpoch() == receipt.GetIdentity().GetOwner().GetStoreEpoch() &&
		packageManagementText(receipt.GetIdentity().GetProviderInstanceId(), packageManagementMaxOpaqueBytes, false) &&
		receipt.GetSequence() > 0 && receipt.GetAttemptTokenExpiresUnixNano() > 0 &&
		packageManagementText(receipt.GetAuthenticatedActor(), packageManagementMaxOpaqueBytes, false)
}

func validPackageJobIntent(receipt *v1.PackageJobReceipt) bool {
	return validPackageExecutionIdentity(receipt.GetIdentity()) && validPackageUpdateRef(receipt.GetSelection()) &&
		receipt.GetSelection().GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA &&
		receipt.GetSelection().GetProviderInstanceId() == receipt.GetIdentity().GetProviderInstanceId() &&
		receipt.GetCreatedUnixNano() > 0 &&
		receipt.GetEffectEnvelopeQuality() ==
			v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_NATIVE_CURRENT_POLICY
}

func validPackageQuarantineState(receipt *v1.PackageJobReceipt) bool {
	return receipt.GetStorageQuarantined() && receipt.GetActiveBarrier() && receipt.GetContinuingEffectsUnknown() &&
		receipt.StartedUnixNano == nil && receipt.EndedUnixNano == nil &&
		receipt.GetPhase() == v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE &&
		receipt.GetSubmission() == v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED &&
		receipt.GetCancellation() == v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED &&
		packageManagementText(receipt.GetAmbiguityReason(), packageManagementMaxReasonBytes, false) &&
		packageManagementText(receipt.GetRecoveryReason(), packageManagementMaxReasonBytes, false) &&
		validPackageJobOutput(receipt.GetOutput()) && !receipt.GetOutput().GetComplete()
}

func validPackageQuarantineResults(receipt *v1.PackageJobReceipt) bool {
	native := receipt.GetNativeResult()
	verification := receipt.GetVerification()
	return validPackageNativeResult(native) &&
		native.GetOutcome() == v1.PackageNativeOutcome_PACKAGE_NATIVE_OUTCOME_INDETERMINATE &&
		!native.GetStarted() && !native.GetExited() && validPackageTargetVerification(verification) &&
		verification.GetStatus() == v1.PackageVerificationStatus_PACKAGE_VERIFICATION_STATUS_INDETERMINATE &&
		len(verification.GetBeforeInstalledVersions()) == 0 && len(verification.GetAfterInstalledVersions()) == 0 &&
		verification.GetExpectedCurrentVersion() == "" &&
		verification.GetCollectionStartUnixNano() == 0 && verification.GetCollectionEndUnixNano() == 0
}

// A storage quarantine retains only observational ambiguity, never execution
// authority or settlement proof. Unknown native intent facts stay absent.
func validPackageQuarantinedReceipt(receipt *v1.PackageJobReceipt) bool {
	if !validPackageJobBinding(receipt) || !validPackageQuarantineState(receipt) ||
		!validPackageQuarantineResults(receipt) {
		return false
	}
	identity := receipt.GetIdentity()
	if identity.GetOwner().GetAuthentication() !=
		v1.PackageOwnerAuthentication_PACKAGE_OWNER_AUTHENTICATION_SAME_NATIVE_UID ||
		!packageManagementText(identity.GetOwner().GetPolicyRevision(), packageManagementMaxOpaqueBytes, true) {
		return false
	}
	// A surviving authenticated core may preserve its complete intent evidence.
	if validPackageJobIntent(receipt) {
		return true
	}
	return receipt.GetSelection() == nil && receipt.GetCreatedUnixNano() == 0 &&
		receipt.GetEffectEnvelopeQuality() == v1.PackageEffectEnvelopeQuality_PACKAGE_EFFECT_ENVELOPE_QUALITY_UNSPECIFIED &&
		identity.GetEngineKind() == "" && identity.EngineVersion == nil &&
		identity.GetEngineVersionEvidence() == v1.PackageEngineVersionEvidence_PACKAGE_ENGINE_VERSION_EVIDENCE_UNSPECIFIED &&
		identity.GetExecutionProfileId() == "" && identity.GetCodeDigest() == "" &&
		identity.GetConfigDigest() == "" && identity.GetContextDigest() == ""
}

func validPackageJobReceipt(receipt *v1.PackageJobReceipt) bool {
	if receipt.GetStorageQuarantined() {
		return validPackageQuarantinedReceipt(receipt)
	}
	if !validPackageJobBinding(receipt) || !validPackageJobIntent(receipt) ||
		!validPackageNativeResult(receipt.GetNativeResult()) ||
		!validPackageTargetVerification(receipt.GetVerification()) ||
		!validPackageJobOutput(receipt.GetOutput()) ||
		!packageManagementText(receipt.GetAmbiguityReason(), packageManagementMaxReasonBytes, true) ||
		!packageManagementText(receipt.GetRecoveryReason(), packageManagementMaxReasonBytes, true) {
		return false
	}
	if receipt.StartedUnixNano != nil && receipt.GetStartedUnixNano() < receipt.GetCreatedUnixNano() {
		return false
	}
	if receipt.EndedUnixNano != nil && (receipt.GetEndedUnixNano() < receipt.GetCreatedUnixNano() ||
		(receipt.StartedUnixNano != nil && receipt.GetEndedUnixNano() < receipt.GetStartedUnixNano())) {
		return false
	}
	return receipt.GetPhase() >= v1.PackageJobPhase_PACKAGE_JOB_PHASE_ADMITTED &&
		receipt.GetPhase() <= v1.PackageJobPhase_PACKAGE_JOB_PHASE_INDETERMINATE &&
		receipt.GetSubmission() >= v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_NOT_SUBMITTED &&
		receipt.GetSubmission() <= v1.PackageJobSubmission_PACKAGE_JOB_SUBMISSION_MAY_HAVE_SUBMITTED &&
		(receipt.GetCancellation() == v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_UNSUPPORTED ||
			receipt.GetCancellation() == v1.PackageCancellationSupport_PACKAGE_CANCELLATION_SUPPORT_TOO_LATE)
}

func validPackageJobsPage(page *v1.PackageJobsPage, query *v1.PackageJobsListRequest) bool {
	if page == nil || !validPackageOwner(page.GetOwner()) || page.GetOwner().GetOwnerId() != query.GetOwnerId() ||
		page.GetOwner().
			GetStoreEpoch() !=
			query.GetStoreEpoch() || len(page.GetJobs()) > packageManagementPageSize(query.GetPageSize()) ||
		!packageManagementText(page.GetNextCursor(), packageManagementMaxTokenBytes, true) {
		return false
	}
	jobs := make(map[string]struct{}, len(page.GetJobs()))
	for _, receipt := range page.GetJobs() {
		if !validPackageJobReceipt(receipt) || !samePackageOwner(receipt.GetIdentity().GetOwner(), page.GetOwner()) ||
			(query.GetProviderInstanceId() != "" && receipt.GetIdentity().GetProviderInstanceId() != query.GetProviderInstanceId()) {
			return false
		}
		if _, duplicate := jobs[receipt.GetRef().GetJobId()]; duplicate {
			return false
		}
		jobs[receipt.GetRef().GetJobId()] = struct{}{}
	}
	return len(page.GetJobs()) != 0 || page.GetNextCursor() == ""
}
