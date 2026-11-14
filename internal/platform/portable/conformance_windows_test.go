//go:build windows

package portable_test

import (
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/windows"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/platform/portable"
)

func TestWindowsNativeArgumentQuoting(t *testing.T) {
	t.Parallel()
	args, err := windows.DecomposeCommandLine(`"C:\Program Files\native.exe" "two words" "" plain`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{`C:\Program Files\native.exe`, "two words", "", "plain"}
	if !slices.Equal(args, want) {
		t.Fatalf("native argument parsing: got %q, want %q", args, want)
	}
}

func TestWindowsNativeTokenIdentityConformance(t *testing.T) {
	t.Parallel()
	requireNativeConformance(t)
	token := windows.GetCurrentProcessToken()
	account, userErr := token.GetTokenUser()
	if userErr != nil {
		t.Fatal(userErr)
	}
	group, groupErr := token.GetTokenPrimaryGroup()
	if groupErr != nil {
		t.Fatal(groupErr)
	}
	if account.User.Sid == nil || group.PrimaryGroup == nil {
		t.Fatal("native process token omitted user or primary-group SID")
	}
	batch := nativeTestCollect(
		t,
		portable.Processes(),
		&v1.Request{Filter: &v1.Filter{Pid: uint32(os.Getpid())}},
	)
	self := findNativeSelf(t, batch)
	if self.GetUserId() != account.User.Sid.String() || self.GetGroupId() != group.PrimaryGroup.String() {
		t.Fatalf("native token SID mismatch: got %q/%q, want %q/%q",
			self.GetUserId(), self.GetGroupId(), account.User.Sid.String(), group.PrimaryGroup.String())
	}
}
