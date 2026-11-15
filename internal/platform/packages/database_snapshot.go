package packages

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

type installedDatabaseRead struct {
	records              []*v1.Record
	bytes                int64
	descriptionTruncated bool
}

func (p *Probe) completeInstalledDatabase(
	ctx context.Context, database *openedDatabase, read installedDatabaseRead,
	enrichment packageEnrichment, start time.Time,
) (*v1.Batch, error) {
	evidence, err := p.inspectEvidence(ctx, database)
	if err != nil {
		return nil, err
	}
	observed := time.Now()
	var batch *v1.Batch
	if p.provider == apkProvider {
		batch = p.newAPKBatch(read.records, start, observed)
	} else {
		batch = p.newBatch(read.records, start, observed)
	}
	if !enrichment.description {
		batch.GetMetadata().Limitations = append(batch.GetMetadata().GetLimitations(),
			"Descriptions are omitted unless selected with fields=description")
	}
	if !enrichment.metadata {
		batch.GetMetadata().Limitations = append(batch.GetMetadata().GetLimitations(),
			"Package metadata is omitted unless selected with fields=metadata")
	}
	if read.descriptionTruncated {
		markPartial(batch, "One or more descriptions were truncated at the 16 KiB enrichment bound", false)
	}
	evidence.reconcile(batch, read.bytes)
	providerRevision := evidence.providerRevision()
	for _, record := range read.records {
		record.GetInstalledPackage().ProviderRevision = providerRevision[:]
	}
	return batch, nil
}
