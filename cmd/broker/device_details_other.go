//go:build !darwin && !linux

package main

import "github.com/omniviewdev/systems-broker/pkg/extension"

func appendDeviceDetails(probes []extension.Probe) []extension.Probe { return probes }
