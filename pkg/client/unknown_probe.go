package client

import (
	"errors"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

// legacyUnknownProbeMessage is the only signal brokers sent before Error.Reason existed.
const legacyUnknownProbeMessage = "unknown probe"

// IsUnknownProbe reports whether err says the connected broker does not register
// the requested probe, so a typed method can report the feature as unsupported.
//
// Current brokers set the stable reason extension.ReasonUnknownProbe. Older
// brokers send only NOT_FOUND with the text "unknown probe", which remains
// recognized. A NOT_FOUND status for anything else, such as a missing record,
// is not an unknown probe.
func IsUnknownProbe(err error) bool {
	status, ok := errors.AsType[*Error](err)
	if !ok || status.Code != v1.Code_NOT_FOUND {
		return false
	}

	return status.Reason == extension.ReasonUnknownProbe || status.Message == legacyUnknownProbeMessage
}
