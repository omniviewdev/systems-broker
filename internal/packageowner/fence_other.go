//go:build !darwin && !linux

package packageowner

import (
	"os"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

func openPrefixAnchor(*store, *homebrewexec.Identity, bool) (*prefixAnchor, error) {
	return nil, storeUnsupported()
}

func storeAdoptDescriptor(uintptr) (*os.File, error) {
	return nil, storeUnsupported()
}

func storeCheckInheritedDescriptor(*os.File, string, *os.File) error {
	return storeUnsupported()
}

func storeValidateNativeAt(*os.File) error {
	return storeUnsupported()
}

func storeDirectoryObject(*os.File) (storeObject, error) {
	return storeObject{}, storeUnsupported()
}

func storeFileObjectAt(*os.File, string) (storeObject, error) {
	return storeObject{}, storeUnsupported()
}
