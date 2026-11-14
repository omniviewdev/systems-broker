package filesystem

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *Service) read(ctx context.Context, operation *preparedOperation) operationResult {
	file, before, err := operation.root.native.OpenRegular(operation.components)
	if err != nil {
		if file != nil {
			s.rememberCloseError(safeNativeError(file.Close(), "close file"))
		}
		return operationResult{err: safeNativeError(err, "open regular file")}
	}
	if file == nil {
		return operationResult{err: extension.Status(v1.Code_INTERNAL, "native filesystem omitted regular file")}
	}
	result, err := readOpenedRange(ctx, file, before, operation)
	closeErr := safeNativeError(file.Close(), "close file")
	if closeErr != nil {
		s.rememberCloseError(closeErr)
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return operationResult{err: err}
	}
	return operationResult{result: &v1.FilesystemResult{Result: &v1.FilesystemResult_Read{Read: result}}}
}

func readOpenedRange(
	ctx context.Context,
	file *os.File,
	before *v1.FilesystemMetadata,
	operation *preparedOperation,
) (*v1.FilesystemReadResult, error) {
	if before == nil {
		return nil, extension.Status(v1.Code_INTERNAL, "native filesystem omitted regular-file metadata")
	}
	finalizeMetadata(before)
	if !metadataFitsRead(before) {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem metadata exceeds read result byte reserve")
	}
	if len(operation.expectedRevision) != 0 && !bytes.Equal(operation.expectedRevision, before.GetRevision()) {
		return nil, extension.Status(v1.Code_STALE_IDENTITY, "filesystem metadata revision changed before read")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	offset := operation.offset
	if offset > math.MaxInt64 {
		return nil, extension.Status(v1.Code_INTERNAL, "prepared filesystem offset exceeds signed native range")
	}
	data := make([]byte, operation.length)
	count, readErr := file.ReadAt(data, int64(offset))
	eof := errors.Is(readErr, io.EOF)
	if readErr != nil && !eof {
		return nil, safeNativeError(readErr, "read file range")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	after, err := nativeFileMetadata(file)
	if err != nil {
		return nil, safeNativeError(err, "inspect file after read")
	}
	if after == nil {
		return nil, extension.Status(v1.Code_INTERNAL, "native filesystem omitted post-read metadata")
	}
	finalizeMetadata(after)
	if !metadataFitsRead(after) {
		return nil, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem metadata exceeds read result byte reserve")
	}
	return &v1.FilesystemReadResult{
		Offset: offset, Data: data[:count], RequestedLength: operation.length,
		Eof: eof, Before: before, After: after,
		SourceChanged: !bytes.Equal(before.GetRevision(), after.GetRevision()),
	}, nil
}
