package packages

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// collectAPK leaves the held file open. The caller owns its lifetime, including
// failed reads and pathname replacement, just as for the dpkg database reader.
func (p *Probe) collectAPK(
	ctx context.Context,
	database *openedDatabase,
	enrichment packageEnrichment,
	start time.Time,
) (*v1.Batch, error) {
	decoder := newAPKDecoder(p.scope, enrichment)
	records, readBytes, err := decoder.decode(ctx, database.file)
	if err != nil {
		return nil, databaseError(err, "read", p.explicit)
	}
	return p.completeInstalledDatabase(ctx, database, installedDatabaseRead{
		records: records, bytes: readBytes, descriptionTruncated: decoder.descriptionTruncated,
	}, enrichment, start)
}

func (p *Probe) newAPKBatch(records []*v1.Record, start, observed time.Time) *v1.Batch {
	return &v1.Batch{
		Records: records,
		Metadata: &v1.Metadata{
			Namespace: p.scope, Source: p.source, ObservedUnixNano: observed.UnixNano(),
			EnumerationComplete: new(true),
			Limitations: []string{
				"Coverage is limited to this APK installed text file and its declared scope; additional database layers, other package providers, repositories, containers, unmanaged software, and payload integrity are not inventoried",
				"The text layout is source-checked against apk-tools 2.14.13 and 3.0.9; engine, package, and repository-index versions are not inferred",
				"An installed-database entry is reported as installed; native f/s/x broken markers are error evidence, not a payload integrity check; S is a hash feature, not a broken marker",
				"Missing or empty native version and architecture remain unavailable; no host-derived defaults are substituted",
				"World constraints, install reasons, scripts, triggers, dependencies, repository tags, file contents, and package hashes are not collected or resolved",
				"File metadata revisions are weak evidence, not a transactionally locked snapshot; polling cannot report every transition",
				nativeCancellationLimitation,
			},
		},
		Kind: v1.EventKind_SNAPSHOT, SyncState: v1.SyncState_SYNCHRONIZED,
		CollectionStartUnixNano: start.UnixNano(), CollectionEndUnixNano: observed.UnixNano(),
		SourceType: nativeSnapshotSource,
	}
}
