// Package filesystem serves bounded, independently authorized read-only filesystem operations.
// Native handles and file bytes never enter telemetry collection or history.
package filesystem

import (
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// nativeCapabilities describes backend facts, independently of configured authority.
type nativeCapabilities struct {
	encoding      v1.FilesystemNameEncoding
	readSupported bool
	readReason    string
	source        string
}

// nativeRoot holds the directory object selected by trusted startup configuration.
// Implementations never follow request symlinks/reparse points, use absolute
// request paths, or reopen a validated object using an unanchored pathname.
// Native calls may block on an unhealthy filesystem; service admission must keep
// workers and their handles charged until actual completion.
type nativeRoot interface {
	Capabilities() nativeCapabilities
	Stat(components [][]byte) (*v1.FilesystemEntry, error)
	OpenDirectory(components [][]byte) (nativeDirectory, error)
	OpenRegular(components [][]byte) (*os.File, *v1.FilesystemMetadata, error)
	Close() error
}

// nativeDirectory retains one live iterator; EOF is not atomic snapshot completeness.
// Native-order batches are bounded. Next must not materialize a whole directory.
// Names forbidden for access remain visible as exact raw names in returned entries.
// Entry metadata is omitted unless explicitly requested through StatChild.
// Darwin implementations using Go directory enumeration charge two descriptors.
type nativeDirectory interface {
	Next(maxEntries int) (entries []*v1.FilesystemEntry, end bool, err error)
	StatChild(name []byte) (*v1.FilesystemEntry, error)
	Close() error
}

// Platform files implement openNativeRoot(path string) (nativeRoot, error) and
// nativeFileMetadata(file *os.File) (*v1.FilesystemMetadata, error).
// Opening a configured root must require a directory before a FIFO can block.
// Stat/OpenDirectory/OpenRegular validate components using validateNativePath.
// The common service supplies validateNativePath(encoding, components) error,
// finalizeEntry(encoding, entry) and finalizeMetadata(metadata) helpers.
// Metadata identity is full-width native evidence, not eternal object lifetime.
// Darwin ordinary reads use documented VS Code-compatible nonblocking opens and
// held-handle regularity validation. They do not promise zero device-open effects
// under hostile local replacement. Linux uses inert O_PATH acquisition followed
// by verified descriptor promotion; Windows uses handle-relative native opens.
