//go:build !darwin

package packages

import (
	"context"
	"time"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (p *ProviderProbe) collectHomebrewProviders(_ context.Context, _ time.Time) (*v1.Batch, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native Homebrew provider discovery requires Darwin")
}
