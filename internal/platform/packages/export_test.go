package packages

import (
	"context"
	"os"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// HeldDatabaseForTest keeps the real checked file open across deterministic
// pathname and held-file revisions. It does not replace native filesystem I/O.
type HeldDatabaseForTest struct {
	probe    *Probe
	database *openedDatabase
}

// HoldDatabaseForTest captures the same before-evidence as production collection.
func HoldDatabaseForTest(ctx context.Context, probe *Probe) (*HeldDatabaseForTest, error) {
	database, err := probe.openDatabase(ctx)
	if err != nil {
		return nil, err
	}
	return &HeldDatabaseForTest{probe: probe, database: database}, nil
}

// Collect reads the held native file and records both after-revisions.
func (h *HeldDatabaseForTest) Collect(ctx context.Context) (*v1.Batch, error) {
	return h.probe.collectDatabase(ctx, h.database, packageEnrichment{}, time.Now())
}

// Close releases the native held file.
func (h *HeldDatabaseForTest) Close() error { return h.database.file.Close() }

// ModTime returns the original pathname's modification-time evidence.
func (h *HeldDatabaseForTest) ModTime() time.Time { return h.database.pathBefore.ModTime() }

// DecoderStatsForTest preserves the existing bounded-allocation and record-ceiling
// assertions without exposing mutable decoder internals.
type DecoderStatsForTest struct {
	RecordCount          int
	DescriptionCapacity  int
	DescriptionTruncated bool
}

// DecodeDatabaseForTest parses a real native fixture and reports bounded state,
// including records retained privately when a resource ceiling returns an error.
func DecodeDatabaseForTest(
	ctx context.Context,
	file *os.File,
	scope string,
	description bool,
) ([]*v1.Record, DecoderStatsForTest, error) {
	decoder := newDecoder(scope, packageEnrichment{description: description})
	records, _, err := decoder.decode(ctx, file)
	stats := DecoderStatsForTest{
		RecordCount: len(decoder.records), DescriptionCapacity: cap(decoder.description),
		DescriptionTruncated: decoder.descriptionTruncated,
	}
	return records, stats, err
}

// HoldAdmissionForTest occupies the actual bounded collection gate until released.
func HoldAdmissionForTest(ctx context.Context, probe *Probe) (func(), error) {
	select {
	case probe.gate <- struct{}{}:
		return func() { <-probe.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
