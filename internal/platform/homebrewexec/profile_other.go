//go:build !darwin

package homebrewexec

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func nativeProfileAvailable() error {
	return extension.Status(v1.Code_UNSUPPORTED, "native Homebrew execution profiles require Darwin")
}

func inspectNativeIdentity(context.Context, *Config) (Identity, error) {
	return Identity{}, nativeProfileAvailable()
}
