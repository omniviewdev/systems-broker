package packageowner

import "golang.org/x/sys/unix"

func nativePeerCredentials(fd int) (uint32, int, error) {
	credentials, err := unix.GetsockoptUcred(fd, unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return 0, 0, err
	}
	return credentials.Uid, int(credentials.Pid), nil
}
