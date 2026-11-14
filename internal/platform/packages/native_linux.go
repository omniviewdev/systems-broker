//go:build linux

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
		device: stat.Dev, inode: stat.Ino,
		changeSeconds: stat.Ctim.Sec, changeNanos: stat.Ctim.Nsec,
	}
}
