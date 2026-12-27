//go:build linux

package main

import (
	"github.com/omniviewdev/systems-broker/internal/platform/host"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func appendDriveTopology(probes []extension.Probe, enclosureQueries bool) []extension.Probe {
	return append(probes, host.DriveTopology(enclosureQueries))
}
