//go:build windows

package packages

import (
	"errors"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

func openNative(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_SEQUENTIAL_SCAN, 0)
	if err != nil {
		return nil, err
	}
	kind, err := windows.GetFileType(handle)
	if err != nil || kind != windows.FILE_TYPE_DISK {
		closeErr := windows.CloseHandle(handle)
		if err == nil {
			err = syscall.EINVAL
		}
		return nil, errors.Join(err, closeErr)
	}
	return os.NewFile(uintptr(handle), "dpkg-status"), nil
}

func nativeStamp(info os.FileInfo) nativeFileStamp {
	stat, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return nativeFileStamp{}
	}
	// os.SameFile separately checks native file identity. Creation time is
	// available here; POSIX change time is not exposed by this metadata type.
	return nativeFileStamp{
		creationHigh: stat.CreationTime.HighDateTime,
		creationLow:  stat.CreationTime.LowDateTime,
	}
}
