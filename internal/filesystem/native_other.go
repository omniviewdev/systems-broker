//go:build !linux && !darwin && !windows

package filesystem

import (
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func openNativeRoot(string) (nativeRoot, error) {
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"native filesystem backend is unavailable on this operating system",
	)
}

func nativeFileMetadata(*os.File) (*v1.FilesystemMetadata, error) {
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"native filesystem metadata is unavailable on this operating system",
	)
}
