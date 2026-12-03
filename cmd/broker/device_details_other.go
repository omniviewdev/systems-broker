//go:build !darwin

package main

import "github.com/omniviewdev/systems-broker/pkg/extension"

func appendDeviceDetails(probes []extension.Probe) []extension.Probe { return probes }
