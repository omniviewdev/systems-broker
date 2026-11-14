package filesystem

import (
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

const (
	defaultCursorLimit       = 32
	hardCursorLimit          = 64
	defaultCursorIdle        = 30 * time.Second
	maxCursorIdle            = 5 * time.Minute
	cursorSweepInterval      = time.Second
	defaultPageLimit         = 128
	maxPageLimit             = 1024
	nativeBatchLimit         = 32
	maxContentBytes          = 64 << 10
	maxFilesystemResultBytes = 64 << 10
	nativeWorkerLimit        = 4
	// Reservations cover Linux's held procfs directory, Darwin's duplicated
	// directory reader, and the bounded current/next-parent promotion sequence.
	nativeRootDescriptors   = 2
	nativeCursorDescriptors = 2
	nativeWorkerDescriptors = 6
	opaqueTokenBytes        = 24
	opaqueTokenLength       = 32
	maxRootRefIDBytes       = 64
	expectedRevisionBytes   = 32
	// Read budgeting reserves two explicitly capped metadata messages plus
	// every scalar, oneof, and length prefix, independently of content length.
	readMetadataBudget = 512
	readResultOverhead = 2*readMetadataBudget + 64
	listResultOverhead = 64
)

func normalizedOptions(options Options) (Options, error) {
	if options.MaxCursors == 0 {
		options.MaxCursors = defaultCursorLimit
	}
	if options.MaxCursors < 1 || options.MaxCursors > hardCursorLimit {
		return Options{}, extension.Status(v1.Code_INVALID_ARGUMENT, "filesystem cursor limit must be between 1 and 64")
	}
	if options.CursorIdleTimeout == 0 {
		options.CursorIdleTimeout = defaultCursorIdle
	}
	if options.CursorIdleTimeout < 0 || options.CursorIdleTimeout > maxCursorIdle {
		return Options{}, extension.Status(
			v1.Code_INVALID_ARGUMENT,
			"filesystem cursor idle timeout must be positive and at most five minutes",
		)
	}
	return options, nil
}

func resultBudget(maxResultBytes int) (int, error) {
	if maxResultBytes <= 0 {
		return 0, extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem result byte budget is exhausted")
	}
	return min(maxResultBytes, maxFilesystemResultBytes), nil
}

func effectiveReadLimit(budget int) uint32 {
	if budget > readResultOverhead && budget < readResultOverhead+maxContentBytes {
		return uint32(budget) - readResultOverhead
	}
	if budget <= readResultOverhead {
		return 0
	}
	return maxContentBytes
}

func checkResultBudget(result *v1.FilesystemResult, budget int) error {
	if proto.Size(result) > budget {
		return extension.Status(v1.Code_RESOURCE_EXHAUSTED, "filesystem result exceeds encoded byte budget")
	}
	return nil
}
