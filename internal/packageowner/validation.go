package packageowner

import (
	"crypto/sha256"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const ownerInvalidEnvelope = "package management requires one known version-one action without unknown fields"

func validateOwnerRequest(request *v1.PackageManagementRequest) error {
	if request == nil || request.GetContractVersion() != ownerContractVersion {
		return extension.Status(v1.Code_INVALID_ARGUMENT, ownerInvalidEnvelope)
	}
	// Validate payload pointers before reflection or sizing: a typed nil oneof
	// wrapper is not a valid protobuf message and must never reach its getters.
	if !validOwnerAction(request) {
		return extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"package management action has missing, malformed, or over-budget fields",
		)
	}
	if proto.Size(request) > ownerMaxRequestBytes || !strictOwnerMessage(request.ProtoReflect()) {
		return extension.Status(v1.Code_INVALID_ARGUMENT, ownerInvalidEnvelope)
	}
	return nil
}

func validOwnerAction(request *v1.PackageManagementRequest) bool {
	switch action := request.GetAction().(type) {
	case *v1.PackageManagementRequest_Discover:
		return action != nil && action.Discover != nil
	case *v1.PackageManagementRequest_RefreshUpdates:
		return action != nil && validOwnerRefresh(action.RefreshUpdates)
	case *v1.PackageManagementRequest_PageUpdates:
		return action != nil && validOwnerUpdatesPage(action.PageUpdates)
	case *v1.PackageManagementRequest_ProposeUpgrade:
		return action != nil && action.ProposeUpgrade != nil &&
			validOwnerSelection(action.ProposeUpgrade.GetSelection())
	case *v1.PackageManagementRequest_SubmitUpgrade:
		return action != nil && validOwnerSubmission(action.SubmitUpgrade)
	case *v1.PackageManagementRequest_GetJob:
		return action != nil && validOwnerJobLookup(action.GetJob)
	case *v1.PackageManagementRequest_ListJobs:
		return action != nil && validOwnerJobsPage(action.ListJobs)
	case *v1.PackageManagementRequest_SearchCatalogue:
		return action != nil && action.SearchCatalogue != nil
	case *v1.PackageManagementRequest_PageCatalogue:
		return action != nil && action.PageCatalogue != nil
	case *v1.PackageManagementRequest_RefreshCatalogue:
		return action != nil && action.RefreshCatalogue != nil
	}
	return false
}

func validOwnerRefresh(request *v1.PackageUpdatesRefreshRequest) bool {
	return request != nil && ownerText(request.GetProviderInstanceId(), ownerMaxReferenceBytes, false)
}

func validOwnerUpdatesPage(request *v1.PackageUpdatesPageRequest) bool {
	if request == nil {
		return false
	}
	_, err := ownerQueryTerms(request.GetQuery())
	return err == nil && ownerText(request.GetProviderInstanceId(), ownerMaxReferenceBytes, false) &&
		ownerText(request.GetSnapshotId(), ownerMaxReferenceBytes, false) &&
		ownerText(request.GetCursor(), ownerMaxCursorBytes, true) && request.GetPageSize() <= ownerMaxPageEntries
}

func validOwnerSelection(ref *v1.PackageUpdateRef) bool {
	return ref != nil && ownerText(ref.GetProviderInstanceId(), ownerMaxReferenceBytes, false) &&
		ownerText(ref.GetSnapshotId(), ownerMaxReferenceBytes, false) &&
		ownerText(ref.GetCanonicalName(), ownerMaxCanonicalBytes, false) &&
		(ref.GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA ||
			ref.GetNativeKind() == v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK)
}

func validOwnerSubmission(request *v1.PackageUpgradeSubmitRequest) bool {
	return request != nil && ownerText(request.GetProposalId(), ownerMaxReferenceBytes, false) &&
		validOwnerDigest(
			request.GetIntentDigest(),
		) && ownerText(request.GetAttemptToken(), ownerMaxAttemptTokenBytes, false) &&
		ownerText(request.GetApprovalPhrase(), ownerMaxApprovalPhraseBytes, false)
}

func validOwnerJobLookup(request *v1.PackageJobGetRequest) bool {
	if request == nil {
		return false
	}
	switch lookup := request.GetLookup().(type) {
	case *v1.PackageJobGetRequest_Ref:
		return lookup != nil && validOwnerJobRef(lookup.Ref)
	case *v1.PackageJobGetRequest_Key:
		return lookup != nil && lookup.Key != nil &&
			ownerText(
				lookup.Key.GetAttemptToken(),
				ownerMaxAttemptTokenBytes,
				false,
			) && validOwnerDigest(lookup.Key.GetIntentDigest())
	}
	return false
}

func validOwnerJobRef(ref *v1.PackageJobRef) bool {
	return ref != nil && ownerText(ref.GetOwnerId(), ownerMaxReferenceBytes, false) &&
		ownerText(
			ref.GetStoreEpoch(),
			ownerMaxReferenceBytes,
			false,
		) && ownerText(ref.GetJobId(), ownerMaxReferenceBytes, false)
}

func validOwnerJobsPage(request *v1.PackageJobsListRequest) bool {
	return request != nil && ownerText(request.GetOwnerId(), ownerMaxReferenceBytes, false) &&
		ownerText(request.GetStoreEpoch(), ownerMaxReferenceBytes, false) &&
		ownerText(request.GetProviderInstanceId(), ownerMaxReferenceBytes, true) &&
		ownerText(request.GetCursor(), ownerMaxCursorBytes, true) && request.GetPageSize() <= ownerMaxPageEntries
}

func strictOwnerMessage(message protoreflect.Message) bool {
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
		if field.IsMap() {
			valid = false
			return false
		}
		if field.IsList() {
			list := value.List()
			for index := range list.Len() {
				if !strictOwnerValue(field, list.Get(index)) {
					valid = false
					break
				}
			}
		} else {
			valid = strictOwnerValue(field, value)
		}
		return valid
	})
	return valid
}

func strictOwnerValue(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
	switch field.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return strictOwnerMessage(value.Message())
	case protoreflect.EnumKind:
		return field.Enum().Values().ByNumber(value.Enum()) != nil
	case protoreflect.StringKind:
		return utf8.ValidString(value.String())
	case protoreflect.BoolKind, protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Uint32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Uint64Kind,
		protoreflect.Sfixed32Kind, protoreflect.Fixed32Kind, protoreflect.FloatKind,
		protoreflect.Sfixed64Kind, protoreflect.Fixed64Kind, protoreflect.DoubleKind, protoreflect.BytesKind:
		return true
	}
	return false
}

func validOwnerDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func ownerText(value string, maximum int, empty bool) bool {
	if len(value) > maximum || !utf8.ValidString(value) || !empty && value == "" {
		return false
	}
	for _, char := range value {
		if unicode.IsControl(char) {
			return false
		}
	}
	return true
}

func ownerQueryTerms(query string) ([]string, error) {
	if !ownerText(query, ownerMaxQueryBytes, true) {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "literal native update query exceeds its text bound")
	}
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) > ownerMaxQueryTerms {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "literal native update query exceeds eight terms")
	}
	return terms, nil
}

func ownerPageSize(size uint32) uint32 {
	if size == 0 {
		return ownerDefaultPageEntries
	}
	return size
}
