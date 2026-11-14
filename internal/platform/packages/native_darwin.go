//go:build darwin

package packages

import (
	"os"
	"syscall"
)

func nativeStamp(info os.FileInfo) nativeFileStamp {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nativeFileStamp{}
	}
	return nativeFileStamp{
		signedDevice: int64(stat.Dev), inode: stat.Ino,
		changeSeconds: stat.Ctimespec.Sec, changeNanos: stat.Ctimespec.Nsec,
	}
}
