//go:build darwin

package portable

import (
	"context"
	"os"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
)

func (api *darwinAPI) observeDarwinAppIcon(
	ctx context.Context, info *unix.KinfoProc, process *v1.Process, executable darwinExecutable,
) {
	scan := processicon.FromContext(ctx)
	if scan == nil {
		return
	}
	uid := os.Getuid()
	if uid == 0 || uid != os.Geteuid() || !darwinIconOwner(info, uint32(uid)) {
		return
	}
	pid := info.Proc.P_pid
	ref := process.GetRef()
	readImage := func() processicon.Image {
		current, err := api.processInfo(ctx, pid)
		if err != nil || !darwinIconOwner(current, uint32(uid)) {
			return processicon.Image{}
		}
		if token, err := darwinToken(current); err != nil || token != ref.GetStartToken() {
			return processicon.Image{}
		}
		image := api.darwinProcessImage(pid)
		return processicon.Image{UniqueID: image.uniqueID, Version: image.version}
	}
	process.IconKey = scan.Resolve(ref, uint32(uid), darwinAppPIDHints, readImage,
		func(image processicon.Image) string {
			generation := darwinProcessImage{uniqueID: image.UniqueID, version: image.Version}
			if executable.image != generation {
				executable = api.resolveDarwinExecutable(pid, generation)
			}
			if executable.image != generation {
				return ""
			}
			return executable.path
		},
		func(path string, cached []byte) ([]byte, bool) { return lookupDarwinAppIcon(pid, path, cached) },
		func(image processicon.Image) bool { return readImage() == image },
	)
}

func darwinIconOwner(info *unix.KinfoProc, uid uint32) bool {
	return info.Eproc.Ucred.Uid == uid && info.Eproc.Pcred.P_ruid == uid && info.Eproc.Pcred.P_svuid == uid
}
