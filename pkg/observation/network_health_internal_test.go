package observation

import (
	"testing"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

func TestNetworkHealthKeepsOnlyNativeValues(t *testing.T) {
	t.Parallel()
	_, missing := readNetworkHealth(
		&v1.Interface{Up: true, LinkState: new("up"), LinkSpeedBitsPerSecond: new(uint64(1000))},
	)
	if missing != nil {
		t.Fatalf("link metadata from the counters probe entered the frame: %+v", missing)
	}
	_, health := readNetworkHealth(&v1.Interface{
		RxErrors: new(uint64(0)), TxDrops: new(uint64(maxSafeInt)), RxDrops: new(uint64(maxSafeInt + 1)),
	})
	link := readNetworkLinkMetadata(&v1.InterfaceDetails{
		LinkState: new("lowerLayerDown"), LinkSpeedBitsPerSecond: new(uint64(maxSafeInt + 1)),
	})
	health = link.attach(health)
	if health == nil || health.LinkState != "lowerLayerDown" || health.LinkSpeedBitsPerSecond != nil ||
		health.RxErrors == nil || *health.RxErrors != 0 || health.TxErrors != nil ||
		health.RxDrops != nil || health.TxDrops == nil || *health.TxDrops != maxSafeInt {
		t.Fatalf("lost zero or counter presence: %+v", health)
	}
}

func TestNetworkHealthOnlyAccentsComparableIncreases(t *testing.T) {
	t.Parallel()
	previous, _ := readNetworkHealth(&v1.Interface{
		RxErrors: new(uint64(7)), TxErrors: new(uint64(7)), RxDrops: new(uint64(7)),
	})
	current, health := readNetworkHealth(&v1.Interface{
		RxErrors: new(uint64(9)), TxErrors: new(uint64(7)), RxDrops: new(uint64(1)), TxDrops: new(uint64(4)),
	})
	health.compare(current, previous)
	if health.RxErrorsIncrease == nil || *health.RxErrorsIncrease != 2 || health.TxErrorsIncrease != nil ||
		health.RxDropsIncrease != nil || health.TxDropsIncrease != nil {
		t.Fatalf("growth confused with a stable, reset, or newly available counter: %+v", health)
	}
}
