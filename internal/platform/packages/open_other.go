//go:build !unix && !windows

package packages

import (
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func openNative(_ string) (*os.File, error) {
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"offline dpkg status inspection requires a supported native regular-file backend",
	)
}
