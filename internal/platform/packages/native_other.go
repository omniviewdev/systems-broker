//go:build !linux && !darwin && !windows

package packages

import "os"

func nativeStamp(_ os.FileInfo) nativeFileStamp { return nativeFileStamp{} }
