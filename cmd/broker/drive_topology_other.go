//go:build !linux

package main

import "github.com/omniviewdev/systems-broker/pkg/extension"

func appendDriveTopology(probes []extension.Probe, _ bool) []extension.Probe { return probes }
