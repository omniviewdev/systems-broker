package homebrewexec

import "path/filepath"

// nativeEnvironment never inherits caller environment, proxy settings, credentials, or shell startup options.
// bin/brew derives its prefix from nativeExecutable, not from HOMEBREW_PREFIX.
// Reviewed upstream NO_* controls suppress provider behavior; they are not a sandbox.
// Missing API data, Portable Ruby, or Bundler can still cause downloads and native code changes.
// Native scripts can independently use the network or request privilege without these controls.
// The native runner must separately provide no TTY and no input; environment does not enforce either.
func nativeEnvironment(config *Config) []string {
	return []string{
		"HOME=" + config.Home,
		"PATH=/usr/bin:/bin:/usr/sbin:/sbin",
		"SHELL=/bin/bash",
		"TERM=dumb",
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"CI=1",
		"NO_COLOR=1",
		"TMPDIR=" + config.Temporary,
		"HOMEBREW_USER_CONFIG_HOME=" + filepath.Join(config.Home, ".homebrew"),
		"HOMEBREW_CACHE=" + config.Cache,
		"HOMEBREW_LOGS=" + config.Logs,
		"HOMEBREW_TEMP=" + config.Temporary,
		"HOMEBREW_NO_AUTO_UPDATE=1",
		"HOMEBREW_NO_INSTALL_CLEANUP=1",
		"HOMEBREW_NO_ANALYTICS=1",
		"HOMEBREW_NO_SUDO=1",
	}
}

func nativeExecutable(config *Config) string {
	return filepath.Join(config.Prefix, "bin", "brew")
}

func reviewedEnvironmentValue(config *Config, key string) (string, bool) {
	switch key {
	case "HOMEBREW_NO_AUTO_UPDATE", "HOMEBREW_NO_INSTALL_CLEANUP", "HOMEBREW_NO_ANALYTICS", "HOMEBREW_NO_SUDO":
		return "1", true
	case "HOMEBREW_CACHE":
		return config.Cache, true
	case "HOMEBREW_LOGS":
		return config.Logs, true
	case "HOMEBREW_TEMP":
		return config.Temporary, true
	default:
		return "", false
	}
}
