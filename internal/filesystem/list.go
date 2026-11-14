package filesystem

import (
	"context"
	"errors"
	"os"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *Service) list(ctx context.Context, operation *preparedOperation, budget int) operationResult {
	var cursor *directoryCursor
	var err error
	if operation.cursor == "" {
		cursor, err = s.newCursor(operation)
		if err == nil {
			cursor.directory, err = operation.root.native.OpenDirectory(operation.components)
		}
	} else {
		cursor, err = s.acquireCursor(operation, true)
	}
	outcome := operationResult{cursor: cursor}
	if err != nil {
		outcome.err = safeNativeError(err, "open directory")
		return outcome
	}
	if cursor.directory == nil {
		outcome.err = extension.Status(v1.Code_INTERNAL, "native filesystem omitted directory iterator")
		return outcome
	}
	page, err := s.fillPage(ctx, cursor, budget)
	if err != nil {
		outcome.err = err
		return outcome
	}
	outcome.end = page.GetEndOfDirectory()
	if !outcome.end {
		outcome.token, err = s.reserveCursorToken(cursor)
		if err != nil {
			outcome.err = err
			return outcome
		}
		page.NextCursor = outcome.token
	}
	outcome.result = &v1.FilesystemResult{Result: &v1.FilesystemResult_List{List: page}}
	return outcome
}

func (s *Service) fillPage(
	ctx context.Context,
	cursor *directoryCursor,
	budget int,
) (*v1.FilesystemListResult, error) {
	page := &v1.FilesystemListResult{}
	remaining := budget - listResultOverhead
	for len(page.GetEntries()) < cursor.limit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pending, available, err := nextListEntry(cursor, cursor.limit-len(page.GetEntries()))
		if err != nil {
			return nil, err
		}
		if !available {
			break
		}
		if pending.size > remaining {
			if len(page.GetEntries()) == 0 {
				return nil, extension.Status(
					v1.Code_RESOURCE_EXHAUSTED,
					"filesystem directory entry exceeds encoded page byte budget",
				)
			}
			break
		}
		page.Entries = append(page.GetEntries(), pending.entry)
		remaining -= pending.size
		cursor.pending[cursor.pendingStart] = pendingEntry{}
		cursor.pendingStart++
		cursor.pendingCount--
	}
	page.EndOfDirectory = cursor.nativeEnd && cursor.pendingCount == 0
	return page, nil
}

// nextListEntry leaves the prepared entry pending until byte-budget admission.
func nextListEntry(cursor *directoryCursor, limit int) (*pendingEntry, bool, error) {
	if cursor.pendingCount == 0 && !cursor.nativeEnd {
		if err := refillCursor(cursor, min(nativeBatchLimit, limit)); err != nil {
			return nil, false, err
		}
	}
	if cursor.pendingCount == 0 {
		return nil, false, nil
	}
	pending := &cursor.pending[cursor.pendingStart]
	if !pending.ready {
		prepareListEntry(cursor, pending)
	}
	return pending, true, nil
}

func refillCursor(cursor *directoryCursor, limit int) error {
	entries, end, err := cursor.directory.Next(limit)
	if err != nil {
		return safeNativeError(err, "iterate directory")
	}
	if len(entries) > limit {
		return extension.Status(v1.Code_INTERNAL, "native filesystem exceeded directory batch limit")
	}
	cursor.nativeEnd = end
	cursor.pendingStart = 0
	cursor.pendingCount = len(entries)
	for index, entry := range entries {
		if entry == nil {
			return extension.Status(v1.Code_INTERNAL, "native filesystem omitted directory entry")
		}
		cursor.pending[index].entry = entry
	}
	return nil
}

func prepareListEntry(cursor *directoryCursor, pending *pendingEntry) {
	entry := pending.entry
	entry.Metadata = nil
	entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSPECIFIED
	finalizeEntry(cursor.root.capabilities.encoding, entry)
	if entry.GetAccessibleName() {
		childIndex := len(cursor.components)
		cursor.childPath[childIndex] = entry.GetName()
		entry.AccessibleName = validateNativePath(cursor.root.capabilities.encoding, cursor.childPath) == nil
		cursor.childPath[childIndex] = nil
	}
	if cursor.includeMetadata {
		inspectListEntry(cursor, entry)
	}
	pending.ready = true
	size := proto.Size(entry)
	pending.size = protowire.SizeTag(1) + protowire.SizeBytes(size)
}

func inspectListEntry(cursor *directoryCursor, entry *v1.FilesystemEntry) {
	if !entry.GetAccessibleName() {
		entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSUPPORTED
		return
	}
	observed, err := cursor.directory.StatChild(entry.GetName())
	if err != nil {
		entry.MetadataStatus = listMetadataStatus(err)
		return
	}
	if observed == nil || observed.GetMetadata() == nil {
		entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_FAILED
		return
	}
	entry.Type = observed.GetType()
	entry.Metadata = observed.GetMetadata()
	entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE
	finalizeMetadata(entry.GetMetadata())
}

func listMetadataStatus(err error) v1.FilesystemMetadataStatus {
	code := v1.Code_INTERNAL
	if status, ok := errors.AsType[*extension.Error](err); ok {
		code = status.Code
	}
	switch {
	case code == v1.Code_PERMISSION_DENIED || code == v1.Code_POLICY_DENIED || errors.Is(err, os.ErrPermission):
		return v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_PERMISSION_DENIED
	case code == v1.Code_NOT_FOUND || code == v1.Code_RESOURCE_GONE || errors.Is(err, os.ErrNotExist):
		return v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_GONE
	case code == v1.Code_UNSUPPORTED:
		return v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_UNSUPPORTED
	default:
		return v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_FAILED
	}
}
