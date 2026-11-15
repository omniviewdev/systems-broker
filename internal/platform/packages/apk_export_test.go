package packages

import (
	"context"
	"io"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// APKDecoderStatsForTest exposes retained bounds without replacing native data.
type APKDecoderStatsForTest struct {
	RecordCount          int
	OutputBytes          int
	DescriptionTruncated bool
}

// DecodeAPKForTest parses native installed-text evidence through the real decoder.
func DecodeAPKForTest(
	ctx context.Context,
	input io.Reader,
	scope string,
	description, metadata bool,
) ([]*v1.Record, int64, APKDecoderStatsForTest, error) {
	decoder := newAPKDecoder(scope, packageEnrichment{description: description, metadata: metadata})
	records, readBytes, err := decoder.decode(ctx, input)
	stats := APKDecoderStatsForTest{
		RecordCount: len(decoder.records), OutputBytes: decoder.outputBytes,
		DescriptionTruncated: decoder.descriptionTruncated,
	}
	return records, readBytes, stats, err
}

// HoldAPKDatabaseForTest opens real checked evidence, without invoking dispatch.
func HoldAPKDatabaseForTest(ctx context.Context, path string) (*HeldDatabaseForTest, error) {
	probe := &Probe{
		path: path, scope: databaseScope(path), source: "apk:configured-installed-file", explicit: true,
		provider: "apk",
	}
	return HoldDatabaseForTest(ctx, probe)
}

// CollectAPK records the held APK file and both after-observations.
func (h *HeldDatabaseForTest) CollectAPK(ctx context.Context, description, metadata bool) (*v1.Batch, error) {
	return h.probe.collectAPK(
		ctx, h.database, packageEnrichment{description: description, metadata: metadata}, time.Now(),
	)
}
