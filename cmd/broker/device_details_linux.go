//go:build linux

package main

import (
	"github.com/omniviewdev/systems-broker/internal/platform/host"
	"github.com/omniviewdev/systems-broker/internal/platform/linuxnetwork"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func appendDeviceDetails(probes []extension.Probe) []extension.Probe {
	return append(probes, host.DiskDetails(), linuxnetwork.InterfaceDetails())
}
