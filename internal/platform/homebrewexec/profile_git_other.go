//go:build !darwin

package homebrewexec

import "context"

func enrollProfileGit(context.Context, *Config, string) (GitIdentity, error) {
	return GitIdentity{}, nativeProfileAvailable()
}
