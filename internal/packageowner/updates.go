package packageowner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type updateObservation struct {
	native      *homebrewexec.Snapshot
	metadata    *v1.PackageUpdateSnapshot
	generation  uint64
	expires     time.Time // retains its monotonic component; wire timestamps are display evidence only.
	bytes       int
	lastAttempt int64
	lastError   string
}

func (s *service) refreshUpdates(ctx context.Context, providerID string) (*v1.PackageUpdateSnapshot, error) {
	provider := s.providers[providerID]
	if provider == nil {
		return nil, extension.Status(v1.Code_NOT_FOUND, "exact enrolled Homebrew provider was not found")
	}
	if provider.unavailable != nil {
		return nil, provider.unavailable
	}
	if !provider.identity.ControlsReviewed {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"native Homebrew queries require a supported reviewed entry-control profile; unknown profiles are inspection only",
		)
	}
	if !provider.config.AllowQueries {
		return nil, extension.Status(v1.Code_POLICY_DENIED, "native Homebrew queries were not explicitly granted")
	}
	work, release, err := s.queryAdmission(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	s.mu.Lock()
	if provider.refreshing {
		s.mu.Unlock()
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"this native prefix already has a refresh; no work was queued",
		)
	}
	provider.refreshing = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); provider.refreshing = false; s.mu.Unlock() }()
	attempt := time.Now()
	// Exactly one full-prefix Query per explicit refresh. Query owns its fixed
	// info/outdated calls; no page, search or proposal executes a native process.
	native, err := provider.engine.Query(work)
	if err != nil {
		s.noteRefreshFailure(providerID, attempt, ownerError(err, "refresh native Homebrew updates").Error())
		return nil, err
	}
	if native == nil || native.Identity != provider.identity || native.Start.IsZero() ||
		native.End.Before(native.Start) {
		return nil, extension.Status(
			v1.Code_STALE_IDENTITY,
			"native update refresh did not return a complete enrolled observation",
		)
	}
	id, err := ownerOpaqueID()
	if err != nil {
		return nil, err
	}
	sort.Sort(nativeUpdateOrder(native.Entries))
	retained, count, err := nativeObservationSize(native)
	if err != nil {
		return nil, err
	}
	metadata := &v1.PackageUpdateSnapshot{
		SnapshotId:              id,
		Identity:                ownerExecutionIdentity(s.identity(), &native.Identity, &provider.config),
		CollectionStartUnixNano: native.Start.UnixNano(),
		CollectionEndUnixNano:   native.End.UnixNano(),
		Complete:                true,
		EntryCount:              new(count),
		LastAttemptUnixNano:     attempt.UnixNano(),
		Limits:                  ownerQueryLimits(),
	}
	retained += proto.Size(metadata) + ownerSnapshotMetadataBytes
	if retained > ownerMaxSnapshotBytes {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"complete native update projection exceeds the eight MiB retained snapshot bound",
		)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpired(time.Now())
	for len(s.snapshots) >= ownerMaxSnapshots || s.snapshotBytes+retained > ownerMaxSnapshotBytes {
		s.evictOldestSnapshot()
	}
	s.nextGeneration++
	s.snapshots[id] = &updateObservation{native: native, metadata: metadata, generation: s.nextGeneration,
		expires: time.Now().Add(ownerSnapshotLifetime), bytes: retained, lastAttempt: attempt.UnixNano()}
	s.snapshotBytes += retained
	return proto.CloneOf(metadata), nil
}

func nativeObservationSize(snapshot *homebrewexec.Snapshot) (int, uint32, error) {
	if len(snapshot.Entries) > ownerMaxNativeEntries {
		return 0, 0, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"complete native update observation exceeds its entry bound",
		)
	}
	identity := &snapshot.Identity
	retained := ownerProjectionBaseBytes + cap(snapshot.Entries)*ownerProjectionEntryBytes +
		len(identity.ProviderID) + len(identity.Prefix) + len(identity.Repository) + len(identity.Executable) +
		len(identity.UserConfigHome) + len(identity.Profile) + len(identity.CodeDigest) +
		len(identity.ConfigDigest) + len(identity.Release) +
		len(identity.Git.Executable) + len(identity.Git.ResolvedExecutable) + len(identity.Git.Version) +
		len(identity.Git.CodeDigest) + len(identity.Git.SelectionDigest) +
		len(identity.Git.TrustPolicy) + len(identity.Git.AuthorityDigest)
	if retained > ownerMaxSnapshotBytes {
		return 0, 0, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"complete native update projection exceeds the eight MiB retained snapshot bound",
		)
	}
	var count uint32
	var previousKind, previousName string
	for index := range snapshot.Entries {
		entry := &snapshot.Entries[index]
		if !validNativeObservationEntry(entry) ||
			index != 0 && entry.Kind == previousKind && entry.FullName == previousName {
			return 0, 0, extension.Status(
				v1.Code_DATA_GAP,
				"native update observation contains unsupported or ambiguous canonical evidence",
			)
		}
		previousKind, previousName = entry.Kind, entry.FullName
		retained += len(entry.Name) + len(entry.FullName) + len(entry.CurrentVersion) +
			len(entry.DefinitionDigest) + len(entry.IneligibleReason) +
			cap(entry.InstalledVersions)*ownerProjectionVersionBytes
		for _, version := range entry.InstalledVersions {
			if !ownerText(version, ownerMaxNativeVersionBytes, false) {
				return 0, 0, extension.Status(
					v1.Code_DATA_GAP,
					"native installed version evidence exceeds its text bound",
				)
			}
			retained += len(version)
		}
		if retained > ownerMaxSnapshotBytes {
			return 0, 0, extension.Status(
				v1.Code_RESOURCE_EXHAUSTED,
				"complete native update projection exceeds the eight MiB retained snapshot bound",
			)
		}
		if entry.Outdated {
			count++
		}
	}
	return retained, count, nil
}

func validNativeObservationEntry(entry *homebrewexec.Entry) bool {
	return nativeWireKind(entry.Kind) != v1.PackageNativeKind_PACKAGE_NATIVE_KIND_UNSPECIFIED &&
		ownerText(entry.Name, ownerMaxNativeTokenBytes, false) &&
		ownerText(entry.FullName, ownerMaxCanonicalBytes, false) &&
		ownerText(entry.CurrentVersion, ownerMaxNativeVersionBytes, true) &&
		ownerText(entry.IneligibleReason, ownerMaxNativeReasonBytes, true) &&
		len(entry.InstalledVersions) <= ownerMaxNativeInstalledVersions
}

func (s *service) noteRefreshFailure(providerID string, attempt time.Time, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, snapshot := range s.snapshots {
		if snapshot.native.Identity.ProviderID == providerID {
			snapshot.lastAttempt, snapshot.lastError = attempt.UnixNano(), reason
		}
	}
}

func observationMetadata(snapshot *updateObservation) *v1.PackageUpdateSnapshot {
	metadata := proto.CloneOf(snapshot.metadata)
	metadata.LastAttemptUnixNano, metadata.LastError = snapshot.lastAttempt, snapshot.lastError
	metadata.Stale = snapshot.lastError != ""
	return metadata
}

func (s *service) pageUpdates(request *v1.PackageUpdatesPageRequest, budget int) (*v1.PackageUpdatesPage, error) {
	terms, err := ownerQueryTerms(request.GetQuery())
	if err != nil {
		return nil, err
	}
	pageSize := ownerPageSize(request.GetPageSize())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneExpired(time.Now())
	snapshot := s.snapshots[request.GetSnapshotId()]
	if snapshot == nil || snapshot.native.Identity.ProviderID != request.GetProviderInstanceId() {
		return nil, extension.Status(
			v1.Code_RESOURCE_GONE,
			"native update snapshot expired, was evicted, or belongs to another exact provider",
		)
	}
	scope := "updates\x00" + request.GetProviderInstanceId() + "\x00" + request.GetSnapshotId()
	query := strings.Join(terms, " ")
	offset, err := s.readPageCursor(request.GetCursor(), scope, snapshot.generation, query, pageSize)
	if err != nil {
		return nil, err
	}
	if uint64(offset) > uint64(len(snapshot.native.Entries)) {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "native update cursor offset is invalid")
	}
	page := &v1.PackageUpdatesPage{Snapshot: observationMetadata(snapshot)}
	used := proto.Size(page) + ownerResultWrapperBytes + ownerPageCursorReserveBytes
	if used > budget {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"native snapshot evidence does not fit the response budget",
		)
	}
	for index := offset; int(index) < len(snapshot.native.Entries); index++ {
		entry := &snapshot.native.Entries[index]
		if !entry.Outdated || !nativeEntryMatches(entry, terms) {
			continue
		}
		wire := updateEntry(request.GetProviderInstanceId(), request.GetSnapshotId(), entry)
		entryBytes := protowire.SizeTag(ownerPageEntryFieldNumber) + protowire.SizeBytes(proto.Size(wire))
		if len(page.GetEntries()) == int(pageSize) || entryBytes > budget-used {
			if len(page.GetEntries()) == 0 {
				return nil, extension.Status(
					v1.Code_RESOURCE_EXHAUSTED,
					"one exact native update entry does not fit the response budget",
				)
			}
			page.NextCursor = s.makePageCursor(scope, snapshot.generation, index, query, pageSize)
			break
		}
		page.Entries = append(page.GetEntries(), wire)
		used += entryBytes
	}
	return page, nil
}

func nativeEntryMatches(entry *homebrewexec.Entry, terms []string) bool {
	if len(terms) == 0 {
		return true
	}
	name, fullName := strings.ToLower(entry.Name), strings.ToLower(entry.FullName)
	for _, term := range terms {
		if !strings.Contains(name, term) && !strings.Contains(fullName, term) {
			return false
		}
	}
	return true
}

// pruneExpired runs only under service.mu. Time comparisons use monotonic deadlines.
func (s *service) pruneExpired(now time.Time) {
	for id, pending := range s.proposals {
		if !now.Before(pending.expires) {
			delete(s.proposals, id)
		}
	}
	for id, snapshot := range s.snapshots {
		if !now.Before(snapshot.expires) {
			delete(s.snapshots, id)
			s.snapshotBytes -= snapshot.bytes
		}
	}
}

func (s *service) evictOldestSnapshot() {
	var oldestID string
	var generation uint64
	for id, snapshot := range s.snapshots {
		if oldestID == "" || snapshot.generation < generation {
			oldestID, generation = id, snapshot.generation
		}
	}
	if oldestID != "" {
		s.snapshotBytes -= s.snapshots[oldestID].bytes
		delete(s.snapshots, oldestID)
	}
}

func ownerOpaqueID() (string, error) {
	var entropy [ownerOpaqueEntropyBytes]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", ownerError(err, "generate opaque owner reference")
	}
	return hex.EncodeToString(entropy[:]), nil
}

// nativeUpdateOrder sorts exact native identities for stable cache pagination;
// it never orders versions or supplies upgrade authority.
type nativeUpdateOrder []homebrewexec.Entry

func (entries nativeUpdateOrder) Len() int { return len(entries) }

func (entries nativeUpdateOrder) Less(left, right int) bool {
	first, second := &entries[left], &entries[right]
	if first.Kind != second.Kind {
		return first.Kind < second.Kind
	}
	return first.FullName < second.FullName
}

func (entries nativeUpdateOrder) Swap(left, right int) {
	entries[left], entries[right] = entries[right], entries[left]
}
