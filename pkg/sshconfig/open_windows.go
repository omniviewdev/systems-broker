package sshconfig

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

func openConfig(path string) (*os.File, error) {
	return os.Open(path)
}

func systemConfigPath() (string, error) {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(programData) {
		return "", errors.New("native ProgramData directory is not absolute")
	}
	return filepath.Join(programData, "ssh", "ssh_config"), nil
}
