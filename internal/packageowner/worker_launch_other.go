//go:build !darwin && !linux

package packageowner

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func (s *service) launchWorker(_ *jobRecord, _ *prefixFence) (bool, error) {
	return false, extension.Status(
		v1.Code_UNSUPPORTED,
		"detached typed package workers require supported native POSIX session and descriptor semantics",
	)
}
