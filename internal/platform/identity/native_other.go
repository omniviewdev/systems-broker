//go:build !linux && !darwin && !windows

package identity

import (
	"context"
	"runtime"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func identityFacility() string { return runtime.GOOS + ":unsupported" }
func loadDirectory(ctx context.Context) (*directory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, extension.Status(
		v1.Code_UNSUPPORTED,
		"Native identity enumeration is not implemented for %s",
		runtime.GOOS,
	)
}
func currentCredentials(ctx context.Context) (credentials, error) {
	if err := ctx.Err(); err != nil {
		return credentials{}, err
	}
	return credentials{}, extension.Status(
		v1.Code_UNSUPPORTED,
		"Native credentials are not implemented for %s",
		runtime.GOOS,
	)
}
