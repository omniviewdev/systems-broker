//go:build !darwin

package homebrewexec

import (
	"errors"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestNativeProfilesExplicitlyRejectOtherPlatforms(t *testing.T) {
	t.Parallel()
	config := identityTestConfig()
	identity, err := Inspect(t.Context(), &config)
	status, ok := errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_UNSUPPORTED || identity != (Identity{}) {
		t.Fatalf("non-Darwin inspection = %v, %v", identity, err)
	}
	engine, err := Open(t.Context(), &config)
	status, ok = errors.AsType[*extension.Error](err)
	if !ok || status.Code != v1.Code_UNSUPPORTED || engine != nil {
		t.Fatalf("non-Darwin enrollment = %v", err)
	}
}
