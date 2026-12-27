//go:build darwin

package portable //nolint:testpackage // Injects a reused native PID across launchd reads.

import (
	"errors"
	"slices"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func TestDarwinServiceMembershipBracketsJobWithProcessLifetime(t *testing.T) {
	t.Parallel()
	identity, _ := detailFixtureRef()
	for _, test := range []struct {
		name       string
		after      detailIdentityRead
		jobChanged bool
		calls      []string
	}{
		{"same PID reused", detailIdentityRead{seconds: detailFixtureSeconds + 1}, false,
			[]string{"identity", "launchd", "clock", "virtual", "launchd", "identity"}},
		{"job changes after metrics", detailIdentityRead{}, true,
			[]string{"identity", "launchd", "clock", "virtual", "launchd"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fixture := darwinDetailFixture{
				identityReads: []detailIdentityRead{{seconds: detailFixtureSeconds}, test.after},
			}
			lookups := 0
			row, stamp, err := fixture.api(t).readServiceMain(t.Context(), identity, detailFixturePID, func() error {
				fixture.calls = append(fixture.calls, "launchd")
				lookups++
				if lookups == 2 && test.jobChanged {
					return extension.Status(v1.Code_STALE_IDENTITY, "main changed")
				}
				return nil
			})
			if status, ok := errors.AsType[*extension.Error](
				err,
			); row != nil || stamp != 0 || !ok ||
				status.Code != v1.Code_STALE_IDENTITY ||
				!slices.Equal(fixture.calls, test.calls) {
				t.Fatalf(
					"unverified launchd lifetime escaped: row=%v sample=%d err=%v calls=%v",
					row,
					stamp,
					err,
					fixture.calls,
				)
			}
		})
	}
}
