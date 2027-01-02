//go:build linkmeasure

package linkgate

import (
	"sync/atomic"

	"github.com/omniviewdev/systems-broker/pkg/linksched"
)

// Tap is, when set, the function that sees each sample that the wrappers give to a scheduler,
// before the scheduler does. It exists in measurement builds only; it must not block.
//
//nolint:gochecknoglobals // one tap of the process, for the measurements, which need no scheduler of theirs
var Tap atomic.Pointer[func(linksched.Group, linksched.Sample)]

func tap(g linksched.Group, smp linksched.Sample) {
	if f := Tap.Load(); f != nil {
		(*f)(g, smp)
	}
}
