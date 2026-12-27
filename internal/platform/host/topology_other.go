//go:build !linux && !darwin

package host

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func readCPUTopology(context.Context, []uint32) *v1.CPUTopology { return nil }
