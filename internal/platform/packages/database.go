package packages

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type openedDatabase struct {
	file       *os.File
	fileBefore os.FileInfo
	pathBefore os.FileInfo
}

type databaseEvidence struct {
	beforeFile, beforePath, afterFile, afterPath os.FileInfo
	beforeFileRevision, beforePathRevision       [sha256.Size]byte
	afterFileRevision, afterPathRevision         [sha256.Size]byte
	fileErr, pathErr                             error
}

type nativeFileStamp struct {
	device                     uint64
	signedDevice               int64
	inode                      uint64
	changeSeconds, changeNanos int64
	creationHigh, creationLow  uint32
}

const (
	beforeFileSlot = iota
	beforePathSlot
	afterFileSlot
	afterPathSlot
	revisionSlots
)

const (
	evidenceFileFlag = revisionSlots * sha256.Size
	evidencePathFlag = evidenceFileFlag + 1
	evidenceBytes    = evidencePathFlag + 1
	revisionFields   = 11
)

func databaseScope(path string) string {
	digest := sha256.Sum256([]byte(path))
	return "database:" + hex.EncodeToString(digest[:])
}

func (p *Probe) openDatabase(ctx context.Context) (*openedDatabase, error) {
	if err := ctx.Err(); err != nil {
		return nil, databaseError(err, "open", p.explicit)
	}
	pathBefore, err := os.Lstat(p.path)
	if err != nil {
		return nil, databaseError(err, "pathname inspection", p.explicit)
	}
	if !pathBefore.Mode().IsRegular() {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"dpkg status database must be a regular file, not a directory, symlink, or device",
		)
	}
	file, err := openNative(p.path)
	if err != nil {
		return nil, databaseError(err, "open", p.explicit)
	}
	fileBefore, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, databaseError(err, "held-file inspection", p.explicit)
	}
	if !fileBefore.Mode().IsRegular() {
		_ = file.Close()
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "opened dpkg status database is not a regular file")
	}
	if fileBefore.Size() > maxInputBytes {
		_ = file.Close()
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "dpkg status database exceeds the 64 MiB input bound")
	}
	return &openedDatabase{file: file, fileBefore: fileBefore, pathBefore: pathBefore}, nil
}

// collectDatabase does not close the held file. Its caller owns that lifetime,
// including failed parses. Path replacement must not discard held-file evidence.
func (p *Probe) collectDatabase(
	ctx context.Context,
	database *openedDatabase,
	enrichment packageEnrichment,
	start time.Time,
) (*v1.Batch, error) {
	decoder := newDecoder(p.scope, enrichment)
	records, readBytes, readErr := decoder.decode(ctx, database.file)
	if readErr != nil {
		return nil, databaseError(readErr, "read", p.explicit)
	}
	evidence, evidenceErr := p.inspectEvidence(ctx, database)
	if evidenceErr != nil {
		return nil, evidenceErr
	}
	batch := p.newBatch(records, start, time.Now())
	if !enrichment.description {
		batch.GetMetadata().Limitations = append(
			batch.GetMetadata().GetLimitations(),
			"Descriptions are omitted unless selected with fields=description",
		)
	}
	if !enrichment.metadata {
		batch.GetMetadata().Limitations = append(
			batch.GetMetadata().GetLimitations(),
			"Package metadata is omitted unless selected with fields=metadata",
		)
	}
	if decoder.descriptionTruncated {
		markPartial(batch, "One or more descriptions were truncated at the 16 KiB enrichment bound", false)
	}
	evidence.reconcile(batch, readBytes)
	providerRevision := evidence.providerRevision()
	for _, record := range records {
		record.GetInstalledPackage().ProviderRevision = providerRevision[:]
	}
	return batch, nil
}

func (p *Probe) newBatch(records []*v1.Record, start, observed time.Time) *v1.Batch {
	return &v1.Batch{
		Records: records,
		Metadata: &v1.Metadata{
			Namespace: p.scope, Source: p.source, ObservedUnixNano: observed.UnixNano(),
			EnumerationComplete: new(true),
			Limitations: []string{
				"Coverage is limited to this dpkg status database; other package providers, repositories, containers, unmanaged software, and payload integrity are not inventoried",
				"Native desired, error, and installation states include residual and broken entries; database presence does not prove installed payload",
				"Only the status file is read; pending dpkg update fragments are not merged",
				"File metadata revisions are weak evidence, not a transactionally locked snapshot; polling cannot report every transition",
				"Cancellation is checked between bounded reads and native metadata calls; a blocking filesystem call cannot be preempted",
			},
		},
		Kind: v1.EventKind_SNAPSHOT, SyncState: v1.SyncState_SYNCHRONIZED,
		CollectionStartUnixNano: start.UnixNano(), CollectionEndUnixNano: observed.UnixNano(),
		SourceType: "native-snapshot",
	}
}

func (p *Probe) inspectEvidence(ctx context.Context, database *openedDatabase) (*databaseEvidence, error) {
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, databaseError(contextErr, "revision inspection", p.explicit)
	}
	fileAfter, fileErr := database.file.Stat()
	pathAfter, pathErr := os.Lstat(p.path)
	if contextErr := ctx.Err(); contextErr != nil {
		return nil, databaseError(contextErr, "revision inspection", p.explicit)
	}
	evidence := &databaseEvidence{
		beforeFile: database.fileBefore, beforePath: database.pathBefore,
		afterFile: fileAfter, afterPath: pathAfter, fileErr: fileErr, pathErr: pathErr,
		beforeFileRevision: revision(database.fileBefore, p.scope),
		beforePathRevision: revision(database.pathBefore, p.scope),
	}
	if fileErr == nil {
		evidence.afterFileRevision = revision(fileAfter, p.scope)
	}
	if pathErr == nil {
		evidence.afterPathRevision = revision(pathAfter, p.scope)
	}
	return evidence, nil
}

func (e *databaseEvidence) reconcile(batch *v1.Batch, readBytes int64) {
	if !sameRevision(e.beforeFile, e.beforePath, e.beforeFileRevision, e.beforePathRevision) {
		markPartial(batch, fmt.Sprintf(
			"The dpkg status pathname and held file differed before reading (held=%x, pathname=%x); enumeration is not proven complete",
			e.beforeFileRevision,
			e.beforePathRevision,
		), true)
	}
	e.heldFileChanges(batch)
	e.pathnameChanges(batch)
	if readBytes != e.beforeFile.Size() || (e.fileErr == nil && readBytes != e.afterFile.Size()) {
		markPartial(batch,
			"Bytes read differ from the held dpkg status file size evidence; enumeration is not proven complete",
			true,
		)
	}
}

func (e *databaseEvidence) heldFileChanges(batch *v1.Batch) {
	if e.fileErr != nil {
		markPartial(batch,
			"The held dpkg status file revision became unavailable after reading; enumeration is not proven complete",
			true,
		)
		return
	}
	if !sameRevision(e.beforeFile, e.afterFile, e.beforeFileRevision, e.afterFileRevision) {
		markPartial(batch, fmt.Sprintf(
			"The held dpkg status file changed during reading (before=%x, after=%x); records are partial evidence, not a complete replacement",
			e.beforeFileRevision,
			e.afterFileRevision,
		), true)
	}
}

func (e *databaseEvidence) pathnameChanges(batch *v1.Batch) {
	if e.pathErr != nil {
		markPartial(
			batch,
			"The dpkg status pathname became unavailable after reading; held-file records are partial evidence, not a complete replacement",
			true,
		)
		return
	}
	if !e.afterPath.Mode().IsRegular() ||
		!sameRevision(e.beforePath, e.afterPath, e.beforePathRevision, e.afterPathRevision) ||
		!sameRevision(e.afterFile, e.afterPath, e.afterFileRevision, e.afterPathRevision) {
		markPartial(batch, fmt.Sprintf(
			"The dpkg status pathname changed during reading (before=%x, after=%x); held-file records are partial evidence, not a complete replacement",
			e.beforePathRevision,
			e.afterPathRevision,
		), true)
	}
}

func (e *databaseEvidence) providerRevision() [sha256.Size]byte {
	// Keep all four observations, including missing after-observations, in
	// the opaque weak revision. Records share this immutable batch value.
	var encoded [evidenceBytes]byte
	copy(encoded[beforeFileSlot*sha256.Size:], e.beforeFileRevision[:])
	copy(encoded[beforePathSlot*sha256.Size:], e.beforePathRevision[:])
	copy(encoded[afterFileSlot*sha256.Size:], e.afterFileRevision[:])
	copy(encoded[afterPathSlot*sha256.Size:], e.afterPathRevision[:])
	if e.fileErr == nil {
		encoded[evidenceFileFlag] = 1
	}
	if e.pathErr == nil {
		encoded[evidencePathFlag] = 1
	}
	return sha256.Sum256(encoded[:])
}

func markPartial(batch *v1.Batch, limitation string, enumerationGap bool) {
	metadata := batch.GetMetadata()
	metadata.Partial = true
	batch.SyncState = v1.SyncState_PARTIAL
	if enumerationGap {
		metadata.EnumerationComplete = new(false)
	}
	if !slices.Contains(metadata.GetLimitations(), limitation) {
		metadata.Limitations = append(metadata.GetLimitations(), limitation)
	}
}

func sameRevision(before, after os.FileInfo, beforeRevision, afterRevision [sha256.Size]byte) bool {
	return before != nil && after != nil && os.SameFile(before, after) && beforeRevision == afterRevision
}

func revision(info os.FileInfo, scope string) [sha256.Size]byte {
	// Signed native fields keep their sign through varint encoding, including
	// negative device IDs, pre-epoch times, and every representable int64 size.
	// These metadata observations still cannot prove immutable contents.
	native := nativeStamp(info)
	var encoded [revisionFields * binary.MaxVarintLen64]byte
	offset := binary.PutUvarint(encoded[:], native.device)
	offset += binary.PutVarint(encoded[offset:], native.signedDevice)
	offset += binary.PutUvarint(encoded[offset:], native.inode)
	offset += binary.PutVarint(encoded[offset:], native.changeSeconds)
	offset += binary.PutVarint(encoded[offset:], native.changeNanos)
	offset += binary.PutUvarint(encoded[offset:], uint64(native.creationHigh))
	offset += binary.PutUvarint(encoded[offset:], uint64(native.creationLow))
	offset += binary.PutVarint(encoded[offset:], info.ModTime().Unix())
	offset += binary.PutVarint(encoded[offset:], int64(info.ModTime().Nanosecond()))
	offset += binary.PutVarint(encoded[offset:], info.Size())
	offset += binary.PutUvarint(encoded[offset:], uint64(info.Mode()))
	hash := sha256.New()
	_, _ = hash.Write([]byte(scope))
	_, _ = hash.Write(encoded[:offset])
	var result [sha256.Size]byte
	hash.Sum(result[:0])
	return result
}
