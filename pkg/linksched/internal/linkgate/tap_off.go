//go:build !linkmeasure

package linkgate

import "github.com/omniviewdev/systems-broker/pkg/linksched"

// tap sees nothing outside measurement builds (tag linkmeasure).
func tap(linksched.Group, linksched.Sample) {}
