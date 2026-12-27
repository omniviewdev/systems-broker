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

func systemConfigSource() (configSource, error) {
	programData, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return configSource{}, err
	}
	if !filepath.IsAbs(programData) {
		return configSource{}, errors.New("native ProgramData directory is not absolute")
	}
	directory := filepath.Join(programData, "ssh")
	return configSource{path: filepath.Join(directory, "ssh_config"), includeDir: directory, system: true}, nil
}
