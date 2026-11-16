//go:build !darwin && !linux

package packageowner

import (
	"errors"
	"os"
	"time"
)

func storeUnsupported() error {
	return errors.New("native package owner durable storage is unsupported on this platform")
}

func storeOpenRoot(string, bool) (*os.File, storeObject, bool, error) {
	return nil, storeObject{}, false, storeUnsupported()
}

func storeCheckRoot(*os.File, string, storeObject) error {
	return storeUnsupported()
}

func storeCreateAt(*os.File, string, []byte, bool) error {
	return storeUnsupported()
}

func storeSyncDirectory(*os.File) error {
	return storeUnsupported()
}

func storeLockAt(*os.File, string, time.Duration) (*os.File, error) {
	return nil, storeUnsupported()
}

func storeRequireAbsent(*os.File, string) error {
	return storeUnsupported()
}

func storeReadAt(*os.File, string) ([]byte, error) {
	return nil, storeUnsupported()
}

func storeNamesAt(*os.File, int) ([]string, error) {
	return nil, storeUnsupported()
}

func storeValidateAt(*os.File, string, bool) error {
	return storeUnsupported()
}

func storeReplaceReservedAt(*os.File, string, string, []byte) error {
	return storeUnsupported()
}

func storeRemoveAt(*os.File, string) error {
	return storeUnsupported()
}

func storeWriteReservedAt(*os.File, string, []byte) error {
	return storeUnsupported()
}

func storeEnsureReservedAt(*os.File, string) error {
	return storeUnsupported()
}

func storeEnsureJobLockAt(*os.File, string, bool) error {
	return storeUnsupported()
}

func storeExistsAt(*os.File, string) (bool, error) {
	return false, storeUnsupported()
}

func storeMoveAt(*os.File, string, string) error {
	return storeUnsupported()
}
