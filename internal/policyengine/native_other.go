//go:build !linux

package policyengine

import (
	"context"

	pb "github.com/omniviewdev/systems-broker/api/policy/v1alpha1"
	"github.com/omniviewdev/systems-broker/pkg/policy"
)

// unsupported is the transport of platforms without proven policy sources.
// Loads already fail there, because every source kind is Linux-only.
type unsupported struct{}

// NativeTransport returns a transport that reads nothing on this platform.
func NativeTransport() Transport { return unsupported{} }

func (unsupported) Endpoint(path string) string { return path }

func (unsupported) Discover(context.Context, *policy.Source, []uint32) ([]policy.Instance, error) {
	return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE}
}

func (unsupported) Exchange(context.Context, *policy.Request, *policy.Instance, []uint32, Limits,
	func(int64) error,
) ([]byte, error) {
	return nil, &policy.FetchError{Code: pb.LimitationCode_LIMITATION_CODE_UNAVAILABLE}
}

// SupportedHost reports whether this platform has proven policy sources.
func SupportedHost() bool { return false }
