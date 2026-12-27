package runtime

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestUnknownProbeCarriesStableReason(t *testing.T) {
	t.Parallel()
	r := runtimeTestNew(t, nil)
	_, err := r.lookup("no.such.probe")
	runtimeTestCode(t, err, v1.Code_NOT_FOUND)
	if got := SafeError(err).GetReason(); got != extension.ReasonUnknownProbe {
		t.Fatalf("reason = %q, want %q", got, extension.ReasonUnknownProbe)
	}
}
