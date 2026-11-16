//go:build !darwin && !linux

package packageowner

import (
	"net"
	"os"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func unsupportedOwnerIPC() error {
	return extension.Status(
		v1.Code_UNSUPPORTED,
		"package owner native same-UID Unix IPC is unsupported on this platform",
	)
}

func currentNativeUID() (uint32, error) { return 0, unsupportedOwnerIPC() }

func validateSocketPath(string, bool) error { return unsupportedOwnerIPC() }

func privateDirectory(string, bool) error { return unsupportedOwnerIPC() }

func validateSocketFile(string) (os.FileInfo, error) { return nil, unsupportedOwnerIPC() }

func authenticatePeer(*net.UnixConn) (int, error) { return 0, unsupportedOwnerIPC() }

func openOwnedSocketPath(string) (*ownedSocketPath, error) { return nil, unsupportedOwnerIPC() }

func (*ownedSocketPath) stat(bool) (storeObject, error) { return storeObject{}, unsupportedOwnerIPC() }

func (*ownedSocketPath) chmod(storeObject) error { return unsupportedOwnerIPC() }

func (*ownedSocketPath) remove(storeObject) error { return unsupportedOwnerIPC() }

func (*ownedSocketPath) removeFile(os.FileInfo) error { return unsupportedOwnerIPC() }
