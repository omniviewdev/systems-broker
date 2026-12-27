//go:build !unix && !windows

package sshconfig

import (
	"errors"
	"os"
)

func openConfig(path string) (*os.File, error) {
	return os.Open(path)
}

func systemConfigPath() (string, error) {
	return "", errors.New("no system SSH configuration on this platform")
}
