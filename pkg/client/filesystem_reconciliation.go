package client

import (
	"context"
	"errors"
	"io"
	"math"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/filesystemstate"
)

// FilesystemDirectoryUpdateKind identifies an accepted source acknowledgement,
// invalidation, or complete reconciled interval. None establishes freshness.
type FilesystemDirectoryUpdateKind uint8

const (
	FilesystemDirectoryUpdateReady FilesystemDirectoryUpdateKind = iota + 1
	FilesystemDirectoryUpdateDirty
	FilesystemDirectoryUpdateCommitted
)

// FilesystemDirectoryChangeKind compares one name with the preceding committed
// interval. Initial baseline observations are Unchanged, not newly created files.
type FilesystemDirectoryChangeKind uint8

const (
	FilesystemDirectoryUnchanged FilesystemDirectoryChangeKind = iota
	FilesystemDirectoryAdded
	FilesystemDirectoryUpdated
)

// FilesystemDirectoryUpdate owns its evidence. Membership changes become visible
// together, before Recv returns a Committed update. Removal means interval native
// absence evidence, not object deletion or persistent absence.
type FilesystemDirectoryUpdate struct {
	Kind          FilesystemDirectoryUpdateKind
	Epoch         uint64
	PreviousEpoch uint64
	Added         int
	Updated       int
	Removed       int
	Ready         *v1.FilesystemObservationReady
	Evidence      *v1.FilesystemReconciliationEnd
}

// FilesystemDirectoryPage owns only its visible entries. Limit is an upper bound:
// a page may contain fewer records to respect the encoded entry byte budget.
// Epoch prevents a delayed update from displaying a later committed generation.
type FilesystemDirectoryPage struct {
	Entries []*v1.FilesystemEntry
	Changes []FilesystemDirectoryChangeKind
	Epoch   uint64
	Total   int
	Stale   bool
}

type filesystemReconciledMember struct {
	sorted      filesystemSortedEntry
	name        string
	bytes       int
	changeEpoch uint64
	change      FilesystemDirectoryChangeKind
}

type filesystemReconciliationStage struct {
	epoch           uint64
	previousEpoch   uint64
	baseline        bool
	collectionStart int64
	maxProofEnd     int64
	mutations       map[string]filesystemReconciledMember
	entryBytes      int
	priorBytes      int
	upserts         int
	added           int
	updated         int
	removed         int
}

// FilesystemReconciledDirectory owns one explicit version-2 immediate-directory
// source. It must not be copied. Recv serializes receivers, but never holds the
// state lock while awaiting transport. Page and Close remain usable during Recv.
// No collector, polling fallback, retry, or automatic reattachment runs behind it.
type FilesystemReconciledDirectory struct {
	stream    filesystemObservationStream
	ctx       context.Context
	cancel    context.CancelFunc
	target    *v1.FilesystemTarget
	instance  string
	recvGate  chan struct{}
	closeOnce sync.Once
	closeErr  error

	mu          sync.Mutex
	limits      *v1.FilesystemReconciliationLimits
	source      string
	sequence    uint64
	ready       bool
	terminal    error
	stale       bool
	epoch       uint64
	previous    uint64
	members     map[string]filesystemReconciledMember
	ordered     []filesystemSortedEntry
	entryBytes  int
	mapCapacity int
	stage       *filesystemReconciliationStage
}

// FilesystemReconcile clones one exact version-2 query and opens its dedicated
// stream. Ready acknowledges attachment, not a baseline. Only a valid complete
// interval replaces membership; interrupted intervals retain stale prior members.
func (c *Client) FilesystemReconcile(
	ctx context.Context, request *v1.FilesystemObserveRequest,
) (*FilesystemReconciledDirectory, error) {
	if ctx == nil {
		return nil, invalidFilesystemRequest("filesystem reconciliation requires a context")
	}
	limits, err := filesystemReconciliationRequestLimits(request)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	query := proto.CloneOf(request)
	ownerCtx, cancel := context.WithCancel(ctx)
	stream, err := c.wire.Watch(ownerCtx, &v1.Request{
		Probe: "filesystem.observe", Operation: v1.Operation_OPERATION_FILESYSTEM_OBSERVE,
		FilesystemObserve: query,
	})
	if err != nil {
		cancel()
		return nil, classifyResponseError(err)
	}
	return &FilesystemReconciledDirectory{
		stream: stream, ctx: ownerCtx, cancel: cancel, target: query.GetTarget(), instance: c.InstanceID(),
		recvGate: make(chan struct{}, 1), limits: limits, stale: true,
	}, nil
}

// Recv consumes staging chunks internally and returns only semantic updates.
// Native invalidation, cancellation, terminal status, and malformed input mark
// retained membership stale before returning. EOF is loss, not successful closure.
func (directory *FilesystemReconciledDirectory) Recv(ctx context.Context) (*FilesystemDirectoryUpdate, error) {
	if ctx == nil {
		return nil, invalidFilesystemRequest("filesystem reconciliation receive requires a context")
	}
	select {
	case directory.recvGate <- struct{}{}:
		defer func() { <-directory.recvGate }()
	case <-ctx.Done():
		return nil, directory.terminate(ctx.Err())
	case <-directory.ctx.Done():
		return nil, directory.terminate(directory.ctx.Err())
	}
	for {
		directory.mu.Lock()
		err := directory.liveErrorLocked()
		directory.mu.Unlock()
		if err != nil {
			return nil, directory.terminate(err)
		}
		batch, err := directory.stream.Recv(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = &Error{
					Code:    v1.Code_RESYNC_REQUIRED,
					Message: "filesystem reconciliation ended without a native terminal status",
				}
			}
			return nil, directory.terminate(classifyResponseError(err))
		}
		directory.mu.Lock()
		err = directory.liveErrorLocked()
		if err == nil {
			err = ctx.Err()
		}
		var update *FilesystemDirectoryUpdate
		if err == nil {
			update, err = directory.acceptLocked(ctx, batch)
		}
		if err != nil {
			directory.invalidateLocked(err)
		}
		directory.mu.Unlock()
		if err != nil {
			return nil, directory.terminate(err)
		}
		if update != nil {
			return update, nil
		}
	}
}

// Page returns a directory-first, natural-name-ordered owned viewport for exactly
// epoch. At most 512 entries and 64 KiB of encoded entries are returned. A zero
// limit reads only metadata. Before any commit, only Page(0, 0, 0) is valid.
// Stale pages retain interval observations, not a fresh or atomic native snapshot.
func (directory *FilesystemReconciledDirectory) Page(
	epoch uint64,
	offset, limit int,
) (*FilesystemDirectoryPage, error) {
	directory.mu.Lock()
	defer directory.mu.Unlock()
	if offset < 0 || limit < 0 || limit > filesystemReconciliationMaxPageEntries {
		return nil, invalidFilesystemRequest("invalid filesystem reconciliation page bounds")
	}
	if epoch != directory.epoch || directory.epoch == 0 && (offset != 0 || limit != 0) {
		return nil, &Error{
			Code:    v1.Code_RESYNC_REQUIRED,
			Message: "filesystem reconciliation page requires the committed epoch",
		}
	}
	if offset > len(directory.ordered) {
		return nil, invalidFilesystemRequest("filesystem reconciliation page offset exceeds membership")
	}
	end, pageBytes := offset, 0
	for end < len(directory.ordered) && end-offset < limit {
		cost := directory.ordered[end].wireBytes
		if cost > filesystemMaxResultBytes-pageBytes {
			break
		}
		pageBytes += cost
		end++
	}
	if limit != 0 && end == offset && end < len(directory.ordered) {
		return nil, invalidFilesystemResult("filesystem reconciliation entry exceeds the page byte limit")
	}
	page := &FilesystemDirectoryPage{
		Epoch: directory.epoch, Total: len(directory.ordered),
		Stale: directory.stale || directory.liveErrorLocked() != nil,
	}
	if end == offset {
		return page, nil
	}
	page.Entries = make([]*v1.FilesystemEntry, end-offset)
	page.Changes = make([]FilesystemDirectoryChangeKind, end-offset)
	for index := range page.Entries {
		entry := directory.ordered[offset+index].entry
		page.Entries[index] = proto.CloneOf(entry)
		member := directory.members[string(entry.GetName())]
		if member.changeEpoch == directory.epoch {
			page.Changes[index] = member.change
		}
	}
	return page, nil
}

// Close cancels a blocked Recv and marks retained membership stale. It is
// idempotent; remote native teardown may still be in progress and charged.
func (directory *FilesystemReconciledDirectory) Close() error {
	directory.mu.Lock()
	directory.invalidateLocked(context.Canceled)
	directory.mu.Unlock()
	return directory.closeStream()
}

func (directory *FilesystemReconciledDirectory) liveErrorLocked() error {
	if directory.terminal != nil {
		return directory.terminal
	}
	return directory.ctx.Err()
}

func (directory *FilesystemReconciledDirectory) invalidateLocked(err error) {
	if directory.terminal == nil {
		directory.terminal = err
	}
	directory.stale, directory.stage = true, nil
}

func (directory *FilesystemReconciledDirectory) closeStream() error {
	directory.closeOnce.Do(func() {
		if directory.cancel != nil {
			directory.cancel()
		}
		directory.closeErr = directory.stream.Close()
	})
	return directory.closeErr
}

func (directory *FilesystemReconciledDirectory) terminate(err error) error {
	directory.mu.Lock()
	directory.invalidateLocked(err)
	err = directory.terminal
	directory.mu.Unlock()
	_ = directory.closeStream()
	return err
}

func (directory *FilesystemReconciledDirectory) acceptLocked(
	ctx context.Context,
	batch *v1.Batch,
) (*FilesystemDirectoryUpdate, error) {
	if !validFilesystemObservationEnvelope(batch, filesystemReconciliationVersion) ||
		!validFilesystemReconciliationUpdate(batch.GetFilesystemObservation()) ||
		batch.GetInstanceId() != directory.instance ||
		!proto.Equal(batch.GetFilesystemObservation().GetTarget(), directory.target) {
		return nil, invalidFilesystemResult("invalid filesystem reconciliation envelope or target")
	}
	observation := batch.GetFilesystemObservation()
	if !directory.ready {
		ready := observation.GetReady()
		if batch.GetSequence() != 1 || !validFilesystemObservationCoverage(ready, directory.target) ||
			!validFilesystemReconciliationLimits(ready.GetReconciliation(), directory.limits) {
			return nil, invalidFilesystemResult(
				"filesystem reconciliation requires an initial version-2 Ready with effective limits",
			)
		}
		directory.ready, directory.source, directory.sequence = true, batch.GetSourceGeneration(), batch.GetSequence()
		directory.limits = proto.CloneOf(ready.GetReconciliation())
		return &FilesystemDirectoryUpdate{Kind: FilesystemDirectoryUpdateReady, Ready: proto.CloneOf(ready)}, nil
	}
	if batch.GetSourceGeneration() != directory.source || directory.sequence == math.MaxUint64 ||
		batch.GetSequence() != directory.sequence+1 {
		return nil, invalidFilesystemResult("filesystem reconciliation source or sequence changed")
	}
	var update *FilesystemDirectoryUpdate
	var err error
	switch change := observation.GetUpdate().(type) {
	case *v1.FilesystemObservation_DirectoryDirty:
		if directory.stage != nil {
			err = invalidFilesystemResult("filesystem reconciliation invalidation interrupted a published interval")
			break
		}
		directory.stale = true
		update = &FilesystemDirectoryUpdate{
			Kind:          FilesystemDirectoryUpdateDirty,
			Epoch:         directory.epoch,
			PreviousEpoch: directory.previous,
		}
	case *v1.FilesystemObservation_ReconciliationStart:
		err = directory.startLocked(change.ReconciliationStart)
	case *v1.FilesystemObservation_ReconciliationEntries:
		err = directory.entriesLocked(change.ReconciliationEntries)
	case *v1.FilesystemObservation_ReconciliationEnd:
		update, err = directory.endLocked(ctx, change.ReconciliationEnd)
	default:
		err = invalidFilesystemResult("unexpected filesystem reconciliation update order")
	}
	if err == nil {
		directory.sequence = batch.GetSequence()
	}
	return update, err
}

func (directory *FilesystemReconciledDirectory) startLocked(start *v1.FilesystemReconciliationStart) error {
	if directory.stage != nil || start.GetEpoch() <= directory.epoch ||
		start.GetPreviousEpoch() != directory.epoch || start.GetBaseline() != (directory.epoch == 0) ||
		start.GetCollectionStartUnixNano() <= 0 {
		return invalidFilesystemResult("invalid filesystem reconciliation start or epoch")
	}
	directory.stage = &filesystemReconciliationStage{
		epoch: start.GetEpoch(), previousEpoch: start.GetPreviousEpoch(), baseline: start.GetBaseline(),
		collectionStart: start.GetCollectionStartUnixNano(), mutations: make(map[string]filesystemReconciledMember),
	}
	directory.stale = true
	return nil
}

func (directory *FilesystemReconciledDirectory) entriesLocked(entries *v1.FilesystemReconciliationEntries) error {
	stage := directory.stage
	if stage == nil || entries.GetEpoch() != stage.epoch || len(entries.GetEntries())+len(entries.GetRemovals()) == 0 {
		return invalidFilesystemResult("filesystem reconciliation entries lack a matching nonempty interval")
	}
	encoding := directory.target.GetPath().GetEncoding()
	for _, entry := range entries.GetEntries() {
		if err := directory.upsertLocked(entry, encoding); err != nil {
			return err
		}
	}
	for _, absence := range entries.GetRemovals() {
		if err := directory.removeLocked(absence, encoding); err != nil {
			return err
		}
	}
	return nil
}

func (directory *FilesystemReconciledDirectory) upsertLocked(
	entry *v1.FilesystemEntry,
	encoding v1.FilesystemNameEncoding,
) error {
	if !validFilesystemReconciliationEntry(entry, encoding) {
		return invalidFilesystemResult("invalid filesystem reconciliation names-and-types entry")
	}
	stage := directory.stage
	name := string(entry.GetName())
	if _, exists := stage.mutations[name]; exists {
		return invalidFilesystemResult("duplicate filesystem reconciliation native name")
	}
	prior, exists := directory.members[name]
	if exists && proto.Equal(prior.sorted.entry, entry) {
		return invalidFilesystemResult("filesystem reconciliation diff contains an unchanged upsert")
	}
	charge := filesystemstate.EntryBytes(entry, encoding)
	if stage.upserts >= int(directory.limits.GetMaxEntries()) ||
		!filesystemstate.FitsStage(stage.upserts+1, len(stage.mutations)+1, 0,
			stage.entryBytes+charge, int(directory.limits.GetMaxStateBytes())) {
		return filesystemReconciliationLimit()
	}
	key := filesystemSortKey(entry, encoding)
	entryBytes := proto.Size(entry)
	stage.mutations[name] = filesystemReconciledMember{
		sorted: filesystemSortedEntry{
			entry: proto.CloneOf(entry), key: key, wireBytes: 1 + protowire.SizeBytes(entryBytes),
		},
		name: name, bytes: charge,
	}
	stage.entryBytes += charge
	stage.upserts++
	if exists {
		stage.updated++
		stage.priorBytes += prior.bytes
	} else {
		stage.added++
	}
	return nil
}

func (directory *FilesystemReconciledDirectory) removeLocked(
	absence *v1.FilesystemNameAbsence,
	encoding v1.FilesystemNameEncoding,
) error {
	stage := directory.stage
	if stage.baseline || absence == nil || len(absence.ProtoReflect().GetUnknown()) != 0 ||
		!validFilesystemComponent(encoding, absence.GetNativeName()) ||
		absence.GetProof() != v1.FilesystemNameAbsenceProof_FILESYSTEM_NAME_ABSENCE_PROOF_HELD_PARENT_NOFOLLOW_ENOENT ||
		absence.GetLookupStartUnixNano() < stage.collectionStart ||
		absence.GetLookupEndUnixNano() < absence.GetLookupStartUnixNano() {
		return invalidFilesystemResult("invalid filesystem reconciliation native absence proof")
	}
	prior, exists := directory.members[string(absence.GetNativeName())]
	if !exists {
		return invalidFilesystemResult("filesystem reconciliation removes an uncommitted native name")
	}
	if _, duplicate := stage.mutations[prior.name]; duplicate {
		return invalidFilesystemResult("duplicate filesystem reconciliation native name")
	}
	if !filesystemstate.FitsStage(stage.upserts, len(stage.mutations)+1, 0,
		stage.entryBytes, int(directory.limits.GetMaxStateBytes())) {
		return filesystemReconciliationLimit()
	}
	stage.mutations[prior.name] = filesystemReconciledMember{name: prior.name}
	stage.removed++
	stage.priorBytes += prior.bytes
	stage.maxProofEnd = max(stage.maxProofEnd, absence.GetLookupEndUnixNano())
	return nil
}

func (directory *FilesystemReconciledDirectory) endLocked(
	ctx context.Context,
	end *v1.FilesystemReconciliationEnd,
) (*FilesystemDirectoryUpdate, error) {
	stage := directory.stage
	if stage == nil || end.GetEpoch() != stage.epoch {
		return nil, invalidFilesystemResult("filesystem reconciliation end lacks a matching start")
	}
	count := len(directory.members) + stage.added - stage.removed
	if err := directory.validateEndLocked(end, count); err != nil {
		return nil, err
	}
	entryBytes := directory.entryBytes + stage.entryBytes - stage.priorBytes
	capacity := max(directory.mapCapacity, filesystemstate.Capacity(count))
	if count > int(directory.limits.GetMaxEntries()) ||
		filesystemstate.StateBytes(count, capacity, entryBytes) > int(directory.limits.GetMaxStateBytes()) ||
		!filesystemstate.FitsStage(stage.upserts, len(stage.mutations), count,
			stage.entryBytes, int(directory.limits.GetMaxStateBytes())) {
		return nil, filesystemReconciliationLimit()
	}
	ordered, err := directory.candidateIndexLocked(ctx, count)
	if err != nil {
		return nil, err
	}
	if directory.members == nil {
		directory.members = make(map[string]filesystemReconciledMember, count)
	}
	// No operation below can fail. Retained protobuf entries stay immutable; only
	// the viewport clones them. Neither hints nor starts clone prior membership.
	for name, member := range stage.mutations {
		if member.sorted.entry == nil {
			delete(directory.members, name)
		}
	}
	for name, member := range stage.mutations {
		if member.sorted.entry == nil {
			continue
		}
		if !stage.baseline {
			member.changeEpoch = stage.epoch
			member.change = FilesystemDirectoryAdded
			if _, exists := directory.members[name]; exists {
				member.change = FilesystemDirectoryUpdated
			}
		}
		directory.members[name] = member
	}
	directory.ordered, directory.entryBytes, directory.mapCapacity = ordered, entryBytes, capacity
	directory.epoch, directory.previous, directory.stale, directory.stage = stage.epoch, stage.previousEpoch, false, nil
	update := &FilesystemDirectoryUpdate{
		Kind: FilesystemDirectoryUpdateCommitted, Epoch: stage.epoch, PreviousEpoch: stage.previousEpoch,
		Evidence: proto.CloneOf(end),
	}
	if !stage.baseline {
		update.Added, update.Updated, update.Removed = stage.added, stage.updated, stage.removed
	}
	return update, nil
}

func (directory *FilesystemReconciledDirectory) candidateIndexLocked(
	ctx context.Context,
	count int,
) ([]filesystemSortedEntry, error) {
	ordered := make([]filesystemSortedEntry, 0, count)
	for name, member := range directory.members {
		if _, changed := directory.stage.mutations[name]; !changed {
			ordered = append(ordered, member.sorted)
		}
	}
	for _, member := range directory.stage.mutations {
		if member.sorted.entry != nil {
			ordered = append(ordered, member.sorted)
		}
	}
	if err := filesystemSortEntries(ctx, ordered); err != nil {
		return nil, err
	}
	return ordered, nil
}

func (directory *FilesystemReconciledDirectory) validateEndLocked(
	end *v1.FilesystemReconciliationEnd,
	count int,
) error {
	stage := directory.stage
	upserts, removed := stage.upserts, stage.removed
	if count < 0 || upserts < 0 || removed < 0 {
		return invalidFilesystemResult("invalid filesystem reconciliation membership counts")
	}
	if uint64(end.GetEntryCount()) != uint64(count) || uint64(end.GetUpsertCount()) != uint64(upserts) ||
		uint64(end.GetRemovalCount()) != uint64(removed) || !end.GetEnumerationComplete() ||
		!end.GetRemovalChecksComplete() || end.GetNotificationsObservedDuringScan() ||
		end.GetCollectionEndUnixNano() < stage.collectionStart || end.GetCollectionEndUnixNano() < stage.maxProofEnd ||
		end.GetCollectionEndUnixNano()-stage.collectionStart > int64(directory.limits.GetMaxElapsedMs())*1_000_000 ||
		end.GetRecords() > directory.limits.GetMaxRecords() || end.GetInspections() > directory.limits.GetMaxInspections() ||
		end.GetNativeCalls() == 0 || end.GetNativeCalls() > directory.limits.GetMaxNativeCalls() ||
		uint64(end.GetInspections()) < uint64(removed) || end.GetNativeCalls() < end.GetInspections() ||
		uint64(end.GetRecords())+uint64(end.GetInspections()) < uint64(count) {
		return invalidFilesystemResult(
			"invalid filesystem reconciliation completeness, counts, interval, or work evidence",
		)
	}
	return nil
}
