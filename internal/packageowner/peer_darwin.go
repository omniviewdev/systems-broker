package packageowner

import (
	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func nativePeerCredentials(fd int) (uint32, int, error) {
	credentials, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, 0, err
	}
	if credentials.Version != 0 {
		return 0, 0, extension.Status(v1.Code_UNSUPPORTED, "unknown native Unix peer credential version")
	}
	pid, err := unix.GetsockoptInt(fd, unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	return credentials.Uid, pid, err
}
