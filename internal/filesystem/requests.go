package filesystem

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

type operationKind uint8

const (
	rootsOperation operationKind = iota
	statOperation
	listOperation
	readOperation
	closeOperation
)

// preparedOperation owns request slices and becomes immutable before native work starts.
// Workers can outlive Handle after cancellation without retaining mutable request data.
type preparedOperation struct {
	kind             operationKind
	root             *heldRoot
	components       [][]byte
	cursor           string
	limit            int
	includeMetadata  bool
	offset           uint64
	length           uint32
	expectedRevision []byte
}

type operationResult struct {
	result *v1.FilesystemResult
	cursor *directoryCursor
	token  string
	end    bool
	err    error
}

func (s *Service) prepare(request *v1.FilesystemRequest, budget int) (*preparedOperation, error) {
	if request == nil {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem operation is required")
	}
	switch operation := request.GetOperation().(type) {
	case *v1.FilesystemRequest_Roots:
		if operation == nil || operation.Roots == nil {
			break
		}
		return &preparedOperation{kind: rootsOperation}, nil
	case *v1.FilesystemRequest_Stat:
		if operation == nil || operation.Stat == nil {
			break
		}
		return s.prepareTarget(statOperation, operation.Stat.GetTarget(), false)
	case *v1.FilesystemRequest_List:
		if operation == nil || operation.List == nil {
			break
		}
		return s.prepareList(operation.List)
	case *v1.FilesystemRequest_Read:
		if operation == nil || operation.Read == nil {
			break
		}
		return s.prepareRead(operation.Read, budget)
	case *v1.FilesystemRequest_Close:
		if operation == nil || operation.Close == nil {
			break
		}
		return s.prepareClose(operation.Close)
	}
	return nil, extension.Status(
		v1.Code_INVALID_ARGUMENT,
		"exactly one filesystem operation is required",
	)
}

func (s *Service) prepareTarget(
	kind operationKind,
	target *v1.FilesystemTarget,
	continuation bool,
) (*preparedOperation, error) {
	if target == nil || target.GetPath() == nil {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem target and encoded path are required",
		)
	}
	root, err := s.resolveRoot(target.GetRoot(), continuation)
	if err != nil {
		return nil, err
	}
	path := target.GetPath()
	if path.GetEncoding() != root.capabilities.encoding {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem path encoding does not match granted root",
		)
	}
	if err = validateNativePath(path.GetEncoding(), path.GetComponents()); err != nil {
		return nil, safeNativeError(err, "validate path")
	}
	components := make([][]byte, len(path.GetComponents()))
	for index, component := range path.GetComponents() {
		components[index] = bytes.Clone(component)
	}
	return &preparedOperation{kind: kind, root: root, components: components}, nil
}

func (s *Service) prepareList(request *v1.FilesystemListRequest) (*preparedOperation, error) {
	limit := request.GetLimit()
	if limit > maxPageLimit {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem page entry limit exceeds 1024",
		)
	}
	cursor := request.GetCursor()
	if cursor != "" && len(cursor) != opaqueTokenLength {
		return nil, cursorResync()
	}
	operation, err := s.prepareTarget(listOperation, request.GetTarget(), cursor != "")
	if err != nil {
		return nil, err
	}
	operation.limit = int(limit)
	if operation.limit == 0 {
		operation.limit = defaultPageLimit
	}
	operation.includeMetadata = request.GetIncludeMetadata()
	operation.cursor = cursor
	return operation, nil
}

func (s *Service) prepareRead(request *v1.FilesystemReadRequest, budget int) (*preparedOperation, error) {
	offset := request.GetOffset()
	length := request.GetLength()
	if length == 0 || offset > math.MaxInt64 || uint64(length) > math.MaxInt64-offset {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem read range must be positive and fit signed native offsets",
		)
	}
	if length > effectiveReadLimit(budget) {
		return nil, extension.Status(
			v1.Code_RESOURCE_EXHAUSTED,
			"filesystem read length exceeds content or encoded result budget",
		)
	}
	operation, err := s.prepareTarget(readOperation, request.GetTarget(), false)
	if err != nil {
		return nil, err
	}
	if !operation.root.readContent {
		return nil, extension.Status(
			v1.Code_POLICY_DENIED,
			"filesystem file content is not granted for this root",
		)
	}
	if !operation.root.capabilities.readSupported {
		return nil, extension.Status(
			v1.Code_UNSUPPORTED,
			"filesystem native content reads are unavailable for this root",
		)
	}
	// Revisions are SHA-256 metadata evidence, never arbitrary retained request data.
	expectedRevision := request.GetExpectedRevision()
	if len(expectedRevision) != 0 && len(expectedRevision) != expectedRevisionBytes {
		return nil, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem expected revision has invalid length",
		)
	}
	operation.offset = offset
	operation.length = length
	operation.expectedRevision = bytes.Clone(expectedRevision)
	return operation, nil
}

func (s *Service) prepareClose(request *v1.FilesystemCloseRequest) (*preparedOperation, error) {
	if len(request.GetCursor()) != opaqueTokenLength {
		return nil, cursorResync()
	}
	root, err := s.resolveRoot(request.GetRoot(), true)
	if err != nil {
		return nil, err
	}
	return &preparedOperation{kind: closeOperation, root: root, cursor: request.GetCursor()}, nil
}

func (s *Service) resolveRoot(reference *v1.FilesystemRootRef, continuation bool) (*heldRoot, error) {
	if reference == nil || reference.GetId() == "" || len(reference.GetId()) > maxRootRefIDBytes {
		return nil, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem root reference is required and bounded")
	}
	root := s.roots[reference.GetId()]
	if root == nil {
		if continuation {
			return nil, cursorResync()
		}
		return nil, extension.Status(v1.Code_POLICY_DENIED, "filesystem root was not granted")
	}
	if reference.GetGeneration() != root.generation {
		if continuation {
			return nil, cursorResync()
		}
		return nil, extension.Status(v1.Code_STALE_IDENTITY, "filesystem root generation no longer matches")
	}
	return root, nil
}

func (s *Service) perform(ctx context.Context, operation *preparedOperation, budget int) operationResult {
	if err := ctx.Err(); err != nil {
		return operationResult{err: err}
	}
	switch operation.kind {
	case rootsOperation:
		result, err := s.discoverRoots(budget)
		return operationResult{result: result, err: err}
	case statOperation:
		entry, err := operation.root.native.Stat(operation.components)
		if err != nil {
			return operationResult{err: safeNativeError(err, "stat")}
		}
		if entry == nil || entry.GetMetadata() == nil {
			return operationResult{err: extension.Status(v1.Code_INTERNAL, "native filesystem omitted stat metadata")}
		}
		entry.MetadataStatus = v1.FilesystemMetadataStatus_FILESYSTEM_METADATA_STATUS_AVAILABLE
		finalizeEntry(operation.root.capabilities.encoding, entry)
		return operationResult{result: &v1.FilesystemResult{
			Result: &v1.FilesystemResult_Stat{Stat: &v1.FilesystemStatResult{Entry: entry}},
		}}
	case listOperation:
		return s.list(ctx, operation, budget)
	case readOperation:
		return s.read(ctx, operation)
	case closeOperation:
		return s.closeContinuation(operation)
	}
	return operationResult{err: extension.Status(v1.Code_INVALID_ARGUMENT, "unknown filesystem operation")}
}

func (s *Service) discoverRoots(budget int) (*v1.FilesystemResult, error) {
	cursorLimit := s.maxCursors
	idleTicks := s.cursorIdle / time.Millisecond
	if s.cursorIdle%time.Millisecond > 0 {
		idleTicks++
	}
	if cursorLimit < 1 || cursorLimit > hardCursorLimit ||
		idleTicks < 1 || idleTicks > maxCursorIdle/time.Millisecond {
		return nil, extension.Status(v1.Code_INTERNAL, "filesystem resource limits are outside configured bounds")
	}
	roots := &v1.FilesystemRootsResult{
		Roots:                        make([]*v1.FilesystemRoot, 0, len(s.rootOrder)),
		MaxPageEntries:               maxPageLimit,
		MaxReadBytes:                 effectiveReadLimit(budget),
		MaxCursors:                   uint32(cursorLimit),
		CursorIdleMs:                 uint32(idleTicks),
		MaxObservations:              observationStreamLimit,
		MaxObservationPathComponents: observationPathLimit,
		MaxReconciliationEntries:     observationWorkMaxEntries,
		MaxReconciliationStateBytes:  observationWorkMaxStateBytes,
	}
	for _, root := range s.rootOrder {
		observationSupported, observationReason := observationSupport(root)
		roots.Roots = append(roots.GetRoots(), &v1.FilesystemRoot{
			Reference:    &v1.FilesystemRootRef{Id: root.id, Generation: root.generation},
			NameEncoding: root.capabilities.encoding, ContentReadAllowed: root.readContent,
			ContentReadSupported: root.capabilities.readSupported, ContentReadReason: root.capabilities.readReason,
			Source:                 root.capabilities.source,
			ObserveMetadataAllowed: root.observeMetadata, ObserveMetadataSupported: observationSupported,
			ObserveMetadataReason:   observationReason,
			ReconciliationSupported: reconciliationSupport(root),
		})
	}
	return &v1.FilesystemResult{Result: &v1.FilesystemResult_Roots{Roots: roots}}, nil
}

func safeNativeError(err error, operation string) error {
	if err == nil {
		return nil
	}
	if status, ok := errors.AsType[*extension.Error](err); ok {
		return extension.Status(status.Code, "%s", status.Message)
	}
	code := v1.Code_INTERNAL
	switch {
	case errors.Is(err, context.Canceled):
		code = v1.Code_CANCELLED
	case errors.Is(err, context.DeadlineExceeded):
		code = v1.Code_DEADLINE_EXCEEDED
	case errors.Is(err, os.ErrPermission):
		code = v1.Code_PERMISSION_DENIED
	case errors.Is(err, os.ErrNotExist):
		code = v1.Code_NOT_FOUND
	case errors.Is(err, os.ErrInvalid):
		code = v1.Code_INVALID_ARGUMENT
	case errors.Is(err, os.ErrClosed):
		code = v1.Code_RESOURCE_GONE
	}
	return extension.Status(code, "filesystem %s failed", operation)
}

func cursorResync() error {
	return extension.Status(
		v1.Code_RESYNC_REQUIRED,
		"filesystem cursor expired, was consumed, or does not match this root and query",
	)
}

func sameComponents(left, right [][]byte) bool {
	if len(left) != len(right) {
		return false
	}
	for index, component := range left {
		if !bytes.Equal(component, right[index]) {
			return false
		}
	}
	return true
}

func metadataFitsRead(metadata *v1.FilesystemMetadata) bool {
	return metadata != nil && proto.Size(metadata) <= readMetadataBudget
}
