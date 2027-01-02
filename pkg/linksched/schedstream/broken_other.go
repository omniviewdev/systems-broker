//go:build !windows

package schedstream

// brokenErrnos returns the errors beside the portable ones that Broken knows: none here.
func brokenErrnos() []error { return nil }
