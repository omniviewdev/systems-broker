//go:build linux

package servicecontrol_test

import (
	"strings"
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/servicecontrol"
)

func TestManagerOwnerMismatchIsStale(t *testing.T) {
	t.Parallel()
	if err := servicecontrol.MatchManagerOwnerForTest(":1.2", ":1.2"); err != nil {
		t.Fatal(err)
	}
	assertCode(t, servicecontrol.MatchManagerOwnerForTest(":1.2", ":1.3"), v1.Code_STALE_IDENTITY)
}

func TestBusReplacementRevokesEvenReusedManagerOwnerNames(t *testing.T) {
	t.Parallel()
	service := newService(t, nil)
	oldBus := strings.Repeat("a", 32)
	newBus := strings.Repeat("b", 32)
	if err := service.PinBusIdentityForTest(oldBus); err != nil {
		t.Fatal(err)
	}
	if err := service.PinBusIdentityForTest(oldBus); err != nil {
		t.Fatal(err)
	}
	// A replacement daemon can assign the same unique owner to a new manager.
	// Owner equality alone must never revive the old broker-qualified reference.
	if err := servicecontrol.MatchManagerOwnerForTest(":1.2", ":1.2"); err != nil {
		t.Fatal(err)
	}
	assertCode(t, service.PinBusIdentityForTest(newBus), v1.Code_STALE_IDENTITY)
	assertCode(t, service.PinBusIdentityForTest(oldBus), v1.Code_STALE_IDENTITY)
}

func TestMalformedBusIdentityDoesNotExposeOrPinNativeText(t *testing.T) {
	t.Parallel()
	service := newService(t, nil)
	private := "private-native-body"
	err := service.PinBusIdentityForTest(private)
	assertCode(t, err, v1.Code_TRANSPORT)
	if strings.Contains(err.Error(), private) {
		t.Fatal("native identity text leaked")
	}
	if err = service.PinBusIdentityForTest(strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
}
