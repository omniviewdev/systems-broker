package observation

import v1 "github.com/omniviewdev/systems-broker/api/v1"

type networkHealthCounters struct {
	rxErrors, txErrors, rxDrops, txDrops *uint64
}

type networkLinkMetadata struct {
	state string
	speed *uint64
}

type networkHealth struct {
	LinkState              string  `json:"linkState,omitempty"`
	LinkSpeedBitsPerSecond *uint64 `json:"linkSpeedBitsPerSecond,omitempty"`
	RxErrors               *uint64 `json:"rxErrors,omitempty"`
	TxErrors               *uint64 `json:"txErrors,omitempty"`
	RxDrops                *uint64 `json:"rxDrops,omitempty"`
	TxDrops                *uint64 `json:"txDrops,omitempty"`
	RxErrorsIncrease       *uint64 `json:"rxErrorsIncrease,omitempty"`
	TxErrorsIncrease       *uint64 `json:"txErrorsIncrease,omitempty"`
	RxDropsIncrease        *uint64 `json:"rxDropsIncrease,omitempty"`
	TxDropsIncrease        *uint64 `json:"txDropsIncrease,omitempty"`
}

func readNetworkHealth(link *v1.Interface) (networkHealthCounters, *networkHealth) {
	counts := networkHealthCounters{
		rxErrors: safeCounter(optional(link.RxErrors != nil, link.GetRxErrors())),
		txErrors: safeCounter(optional(link.TxErrors != nil, link.GetTxErrors())),
		rxDrops:  safeCounter(optional(link.RxDrops != nil, link.GetRxDrops())),
		txDrops:  safeCounter(optional(link.TxDrops != nil, link.GetTxDrops())),
	}
	if counts == (networkHealthCounters{}) {
		return counts, nil
	}
	return counts, &networkHealth{
		RxErrors: counts.rxErrors, TxErrors: counts.txErrors, RxDrops: counts.rxDrops, TxDrops: counts.txDrops,
	}
}

func readNetworkLinkMetadata(link *v1.InterfaceDetails) networkLinkMetadata {
	speed := safeCounter(optional(link.LinkSpeedBitsPerSecond != nil, link.GetLinkSpeedBitsPerSecond()))
	if link.GetLinkSpeedBitsPerSecond() == 0 {
		speed = nil
	}
	state := link.GetLinkState()
	switch state {
	case "up", "down", "dormant", "testing", "lowerLayerDown", "notPresent":
	default:
		state = ""
	}
	return networkLinkMetadata{state: state, speed: speed}
}

func (m networkLinkMetadata) attach(h *networkHealth) *networkHealth {
	if m.state == "" && m.speed == nil {
		return h
	}
	if h == nil {
		h = &networkHealth{}
	}
	h.LinkState, h.LinkSpeedBitsPerSecond = m.state, m.speed
	return h
}

func (h *networkHealth) compare(current, previous networkHealthCounters) {
	if h == nil {
		return
	}
	h.RxErrorsIncrease = healthIncrease(current.rxErrors, previous.rxErrors)
	h.TxErrorsIncrease = healthIncrease(current.txErrors, previous.txErrors)
	h.RxDropsIncrease = healthIncrease(current.rxDrops, previous.rxDrops)
	h.TxDropsIncrease = healthIncrease(current.txDrops, previous.txDrops)
}

func healthIncrease(current, previous *uint64) *uint64 {
	if current == nil || previous == nil || *current <= *previous {
		return nil
	}
	return new(*current - *previous)
}
