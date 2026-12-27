//go:build !darwin && !linux

package portable

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// ProcessDetail is unavailable on this platform.
func ProcessDetail(context.Context, *v1.ProcessRef) (*v1.ProcessDetail, error) {
	return nil, extension.Status(v1.Code_UNSUPPORTED, "native process details require Darwin or Linux")
}
