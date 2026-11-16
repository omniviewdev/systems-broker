package packagecontrol

import (
	"context"
	"errors"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/packagecatalog"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// These are wire ceilings, independently checked before signed native counters
// are converted to unsigned protobuf fields.
const (
	maxCatalogueEntries         = 65536
	maxCatalogueDecodedBytes    = 96 << 20
	maxCatalogueProjectionBytes = 16 << 20
	maxCatalogueAggregateBytes  = 64 << 20
	maxCatalogueQueryBytes      = 256
	maxCatalogueQueryTerms      = 8
)

func (s *Service) handleCatalogue(
	ctx context.Context,
	request *v1.PackageManagementRequest,
	budget int,
) (*v1.PackageManagementResult, error) {
	if refresh := request.GetRefreshCatalogue(); refresh != nil {
		return s.refreshCatalogue(ctx, refresh)
	}

	var source v1.PackageCatalogueSource
	var text, cursor, snapshotID string
	var limit uint32
	if search := request.GetSearchCatalogue(); search != nil {
		source, text, limit = search.GetSource(), search.GetQuery(), search.GetPageSize()
	} else {
		page := request.GetPageCatalogue()
		source, text, limit = page.GetSource(), page.GetQuery(), page.GetPageSize()
		cursor, snapshotID = page.GetCursor(), page.GetSnapshotId()
	}
	kind, err := catalogueKind(source)
	if err != nil {
		return nil, err
	}
	page, err := s.catalogue.Page(ctx, s.catalogueQuery(kind, text, cursor, int(limit), budget))
	if err != nil {
		return nil, catalogueError(err)
	}
	if snapshotID != "" && page.Snapshot.Generation != snapshotID {
		return nil, extension.Status(
			v1.Code_RESOURCE_GONE,
			"public catalogue generation was replaced; start a new search",
		)
	}
	projection, err := cataloguePage(&page)
	if err != nil {
		return nil, err
	}
	result := &v1.PackageManagementResult{ContractVersion: contractVersion}
	if request.GetSearchCatalogue() != nil {
		result.Result = &v1.PackageManagementResult_SearchCatalogue{SearchCatalogue: projection}
	} else {
		result.Result = &v1.PackageManagementResult_PageCatalogue{PageCatalogue: projection}
	}
	return result, nil
}

func (s *Service) refreshCatalogue(
	ctx context.Context,
	request *v1.PackageCatalogueRefreshRequest,
) (*v1.PackageManagementResult, error) {
	kind, err := catalogueKind(request.GetSource())
	if err != nil {
		return nil, err
	}
	snapshot, err := s.catalogue.Refresh(ctx, kind)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			snapshot.LastAttemptAt.IsZero() || snapshot.LastError == "" {
			return nil, catalogueError(err)
		}
		// A failed explicit refresh is typed source evidence, not success:
		// preserve the native stale/complete/error facets and prior generation.
	}
	projected, err := catalogueSnapshot(&snapshot)
	if err != nil {
		return nil, err
	}
	return &v1.PackageManagementResult{
		ContractVersion: contractVersion,
		Result: &v1.PackageManagementResult_RefreshCatalogue{
			RefreshCatalogue: projected,
		},
	}, nil
}

func (s *Service) catalogueQuery(
	kind packagecatalog.Kind,
	text, cursor string,
	limit, budget int,
) *packagecatalog.Query {
	return &packagecatalog.Query{
		Kind: kind, Text: text, Cursor: cursor, Limit: limit,
		Authority: "broker:public-homebrew-catalogue:allowed:v1", Session: s.session,
		OutputBudget: budget - catalogueEnvelopeReserve,
	}
}

func (s *Service) catalogueSnapshots(ctx context.Context, budget int) ([]*v1.PackageCatalogueSnapshot, error) {
	if !s.policy.AllowCatalogue {
		return nil, nil
	}
	kinds := [...]packagecatalog.Kind{packagecatalog.KindFormula, packagecatalog.KindCask}
	snapshots := make([]*v1.PackageCatalogueSnapshot, 0, len(kinds))
	for _, kind := range kinds {
		// Page is cache-only. Its source metadata remains available without a
		// successful refresh or enough space for a selected entry.
		page, err := s.catalogue.Page(ctx, s.catalogueQuery(kind, "", "", 1, budget))
		if err != nil && !errors.Is(err, packagecatalog.ErrNoSnapshot) &&
			!errors.Is(err, packagecatalog.ErrOutputBudget) {
			return nil, catalogueError(err)
		}
		snapshot, mapErr := catalogueSnapshot(&page.Snapshot)
		if mapErr != nil {
			return nil, mapErr
		}
		snapshots = append(snapshots, snapshot)
	}
	return snapshots, nil
}

func catalogueKind(source v1.PackageCatalogueSource) (packagecatalog.Kind, error) {
	switch source {
	case v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA:
		return packagecatalog.KindFormula, nil
	case v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK:
		return packagecatalog.KindCask, nil
	case v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_UNSPECIFIED:
	}
	return "", extension.Status(v1.Code_INVALID_ARGUMENT, "unknown public package catalogue source")
}

func catalogueSource(kind packagecatalog.Kind) v1.PackageCatalogueSource {
	if kind == packagecatalog.KindFormula {
		return v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_FORMULA
	}
	return v1.PackageCatalogueSource_PACKAGE_CATALOGUE_SOURCE_HOMEBREW_CASK
}

func catalogueSnapshot(snapshot *packagecatalog.Snapshot) (*v1.PackageCatalogueSnapshot, error) {
	total, decoded, projection := snapshot.Total, snapshot.DecodedBytes, snapshot.ProjectionBytes
	if total < 0 || total > maxCatalogueEntries || decoded < 0 || decoded > maxCatalogueDecodedBytes ||
		projection < 0 || projection > maxCatalogueProjectionBytes {
		return nil, extension.Status(v1.Code_INTERNAL, "native catalogue snapshot exceeds wire bounds")
	}
	limits, err := catalogueLimits(&snapshot.Limits)
	if err != nil {
		return nil, err
	}
	out := &v1.PackageCatalogueSnapshot{
		Source: catalogueSource(snapshot.Kind), SnapshotId: snapshot.Generation,
		ContentDigest: snapshot.Digest, Generation: snapshot.GenerationNumber,
		RetrievedUnixNano: unixNano(snapshot.RetrievedAt), LastAttemptUnixNano: unixNano(snapshot.LastAttemptAt),
		LastError: snapshot.LastError, Stale: snapshot.Stale, Complete: snapshot.Complete,
		EntryCount: uint32(total), DecodedBytes: uint64(decoded), ProjectionBytes: uint64(projection),
		Limits: limits,
	}
	if snapshot.TransportOriginVerified {
		out.Verification = v1.PackageSourceVerification_PACKAGE_SOURCE_VERIFICATION_HTTPS_ORIGIN
	}
	return out, nil
}

func catalogueLimits(limits *packagecatalog.Limits) (*v1.PackageCatalogueLimits, error) {
	records, decoded, retained := limits.Records, limits.DecodedBytes, limits.RetainedBytes
	entries, pageBytes := limits.PageEntries, limits.PageBytes
	queryBytes, queryTerms := limits.QueryBytes, limits.QueryTerms
	if records < 1 || records > maxCatalogueEntries || decoded < 1 || decoded > maxCatalogueDecodedBytes ||
		retained < 1 || retained > maxCatalogueProjectionBytes || entries < 1 || entries > maxPageEntries ||
		pageBytes < 1 || pageBytes > maxResultBytes || queryBytes < 1 || queryBytes > maxCatalogueQueryBytes ||
		queryTerms < 1 || queryTerms > maxCatalogueQueryTerms {
		return nil, extension.Status(v1.Code_INTERNAL, "native catalogue limits exceed wire bounds")
	}
	return &v1.PackageCatalogueLimits{
		MaxEntries: uint32(records), MaxDecodedBytes: uint64(decoded),
		MaxProjectionBytes: uint64(retained), MaxPageEntries: uint32(entries),
		MaxPageBytes: uint32(pageBytes), MaxQueryBytes: uint32(queryBytes),
		MaxQueryTerms: uint32(queryTerms), MaxAggregateProjectionBytes: maxCatalogueAggregateBytes,
	}, nil
}

func cataloguePage(page *packagecatalog.Page) (*v1.PackageCataloguePage, error) {
	snapshot, err := catalogueSnapshot(&page.Snapshot)
	if err != nil {
		return nil, err
	}
	out := &v1.PackageCataloguePage{
		Snapshot: snapshot, NextCursor: page.NextCursor,
		Entries: make([]*v1.PackageCatalogueEntry, 0, len(page.Entries)),
	}
	for index := range page.Entries {
		entry := &page.Entries[index]
		kind := v1.PackageNativeKind_PACKAGE_NATIVE_KIND_FORMULA
		if entry.Kind == packagecatalog.KindCask {
			kind = v1.PackageNativeKind_PACKAGE_NATIVE_KIND_CASK
		}
		projected := &v1.PackageCatalogueEntry{
			Ref: &v1.PackageCatalogueRef{
				Source: out.GetSnapshot().GetSource(), SnapshotId: page.Snapshot.Generation,
				NativeKind: kind, CanonicalName: entry.Name,
			},
			FullName: entry.FullName, NativeVersion: entry.Version,
			Description: entry.Description, Homepage: entry.Homepage, License: entry.License,
			Deprecated: cloneBool(entry.Lifecycle.Deprecated), Disabled: cloneBool(entry.Lifecycle.Disabled),
			AutoUpdates: cloneBool(entry.AutoUpdates),
			Metadata: &v1.PackageCatalogueMetadata{
				Aliases: slices.Clone(entry.Aliases), OldNames: slices.Clone(entry.OldNames), Tap: entry.Tap,
				KegOnly: cloneBool(entry.KegOnly), BottleAvailable: cloneBool(entry.BottleAvailable),
				HasCaveats: cloneBool(entry.HasCaveats),
			},
		}
		if entry.RevisionPresent {
			revision := entry.Revision
			projected.Revision = &revision
		}
		out.Entries = append(out.Entries, projected)
	}
	return out, nil
}

func cloneBool(value *bool) *bool {
	if value == nil {
		return nil
	}
	owned := *value
	return &owned
}

func unixNano(value time.Time) int64 {
	if value.IsZero() {
		return 0
	}
	return value.UnixNano()
}

func catalogueError(err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, packagecatalog.ErrDenied):
		return extension.Status(v1.Code_POLICY_DENIED, "public package catalogue grant is absent")
	case errors.Is(err, packagecatalog.ErrClosed):
		return extension.Status(v1.Code_CANCELLED, "public package catalogue is closed")
	case errors.Is(err, packagecatalog.ErrNoSnapshot):
		return extension.Status(v1.Code_NOT_FOUND, "public package catalogue has not been explicitly refreshed")
	case errors.Is(err, packagecatalog.ErrCursor), errors.Is(err, packagecatalog.ErrStaleCursor):
		return extension.Status(v1.Code_RESOURCE_GONE, "public package catalogue page is stale or invalid")
	case errors.Is(err, packagecatalog.ErrOutputBudget), errors.Is(err, packagecatalog.ErrLimit):
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "public package catalogue exceeds its bounded capacity")
	case errors.Is(err, packagecatalog.ErrKind), errors.Is(err, packagecatalog.ErrQuery):
		return extension.Status(v1.Code_INVALID_ARGUMENT, "invalid public package catalogue selection")
	default:
		return extension.Status(v1.Code_TRANSPORT, "official public package catalogue refresh failed")
	}
}
