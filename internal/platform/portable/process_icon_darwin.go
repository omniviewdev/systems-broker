//go:build darwin

package portable

import (
	"context"
	"math"
	"os"

	"golang.org/x/sys/unix"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/internal/processicon"
)

func darwinIconScope(ctx context.Context) (*processicon.Scan, uint32) {
	scan := processicon.FromContext(ctx)
	if scan == nil {
		return nil, 0
	}
	uid := os.Getuid()
	if uid <= 0 || uid != os.Geteuid() || uid > math.MaxUint32 {
		return nil, 0
	}
	return scan, uint32(uid)
}

func (api *darwinAPI) observeDarwinAppIcon(
	ctx context.Context, scan *processicon.Scan, uid uint32, process *v1.Process, executable darwinExecutable,
) {
	ref := process.GetRef()
	pid := darwinPID(ref.GetPid())
	readImage := func() processicon.Image {
		image := api.darwinProcessImage(pid)
		return processicon.Image{UniqueID: image.uniqueID, Version: image.version}
	}
	process.IconKey = scan.Resolve(ref, uid, darwinAppPIDHints, readImage,
		func(image processicon.Image) string {
			generation := darwinProcessImage{uniqueID: image.UniqueID, version: image.Version}
			if executable.image == generation && executable.path != "" {
				return executable.path
			}
			// A cached, denied basename lookup must not block icon discovery.
			path, _ := api.processExecutable(pid)
			return path
		},
		func(path string, cached []byte) ([]byte, bool) { return lookupDarwinAppIcon(pid, path, cached) },
		func(image processicon.Image) bool {
			current, err := api.processInfo(ctx, pid)
			if err != nil || !darwinIconOwner(current, uid) {
				return false
			}
			token, err := darwinToken(current)
			return err == nil && token == ref.GetStartToken() && readImage() == image
		},
	)
}

func darwinIconOwner(info *unix.KinfoProc, uid uint32) bool {
	return info.Eproc.Ucred.Uid == uid && info.Eproc.Pcred.P_ruid == uid && info.Eproc.Pcred.P_svuid == uid
}
