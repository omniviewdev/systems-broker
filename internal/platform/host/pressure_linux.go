//go:build linux

package host

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/procfs"
)

func readPressure(path string, readFull bool) *v1.Pressure {
	raw, err := readSmall(path)
	if err != nil {
		// PSI can be disabled or absent on older kernels. Do not infer it.
		return nil
	}
	return procfs.ParsePressure(raw, readFull)
}
