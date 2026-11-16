//go:build !darwin && !linux

package packageowner

import (
	v1 "github.com/omniviewdev/systems-broker/api/v1"
	"github.com/omniviewdev/systems-broker/pkg/extension"
)

func workerNativeAvailable() error {
	return extension.Status(
		v1.Code_UNSUPPORTED,
		"native package upgrade workers support only Darwin Homebrew formula upgrades",
	)
}

func validateWorkerRuntime() error {
	return workerNativeAvailable()
}

func prepareWorkerBootstrap() error {
	return workerNativeAvailable()
}

func notifyWorkerStartup(workerStartupStatus) error {
	return workerNativeAvailable()
}

func nativeWorkerIdentity(int) (workerIdentity, error) {
	return workerIdentity{}, workerNativeAvailable()
}
