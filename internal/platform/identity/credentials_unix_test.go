//go:build linux || darwin

package identity_test

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/omniviewdev/systems-broker/internal/platform/identity"
)

func TestCurrentCredentialsUseNativeIDsWithoutDirectoryLookup(t *testing.T) {
	t.Parallel()
	p := identity.New()[2]
	batch, err := p.Collect(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	records := batch.GetRecords()
	if len(records) != 2 {
		t.Fatalf("records=%d", len(records))
	}
	actual, effective := records[0].GetIdentity(), records[1].GetIdentity()
	if records[0].GetId() != "current" || actual.GetUserId() != strconv.Itoa(os.Getuid()) ||
		actual.GetGroupId() != strconv.Itoa(os.Getgid()) {
		t.Fatalf("real credentials = %v", actual)
	}
	if records[1].GetId() != "effective" || effective.GetUserId() != strconv.Itoa(os.Geteuid()) ||
		effective.GetGroupId() != strconv.Itoa(os.Getegid()) || actual.GetEffectiveUserId() != effective.GetUserId() {
		t.Fatalf("effective credentials = %v", effective)
	}
	if !actual.GetCurrent() || !effective.GetCurrent() || actual.GetSource() == "" || effective.GetSource() == "" {
		t.Fatal("missing credential provenance")
	}
	if len(actual.GetMemberIds()) > 0 {
		actual.GetMemberIds()[0] = "changed"
		if effective.GetMemberIds()[0] == "changed" {
			t.Fatal("credential records share mutable group slices")
		}
	}
}
