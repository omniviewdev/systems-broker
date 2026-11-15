package filesystem

import (
	"context"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

const (
	filesystemDomain                 = "filesystem"
	observationContractVersion       = 1
	observationStreamLimit           = 2
	observationPathLimit             = 32
	observationDescriptorReservation = 37
	observationBufferBytes           = 64 << 10
)

// nativeObservationRoot is optional. Read-only native backends do not acquire
// observation support merely by implementing directory enumeration.
type nativeObservationRoot interface {
	OpenObservation(components [][]byte) (nativeObservation, error)
}

// nativeReconciliationRoot reports backend capability without attaching a source.
// The separate observation grant still governs access.
type nativeReconciliationRoot interface {
	SupportsReconciliation() bool
}

// observationEvidence remains immutable until the native owner is closed.
// Identity describes an attached object, not eternal lifetime or authorization.
type observationEvidence struct {
	backend           string
	directoryIdentity []byte
	limitations       []string
}

// nativeObservation owns attached directories and its notification source.
// Run drains independently of delivery and never blocks inside dirty.
// Revalidate runs on the charged observation controller, not the native pump.
// Close follows actual Run completion and revalidation; it is idempotent.
type nativeObservation interface {
	Evidence() observationEvidence
	Revalidate() error
	Run(context.Context, func()) error
	Close() error
}

// nativeReconciliationObservation is optional; version-one invalidation sources
// do not gain reconciliation merely by implementing nativeObservation.
type nativeReconciliationObservation interface {
	OpenReconciliationDirectory(context.Context, *observationWork) (nativeReconciliationDirectory, error)
	RevalidateReconciliation(context.Context, *observationWork) error
}

// nativeReconciliationDirectory enumerates one independently opened held leaf.
// StatChildBounded preserves raw no-follow ENOENT for absence classification.
type nativeReconciliationDirectory interface {
	NextBounded(context.Context, int, *observationWork) ([]*v1.FilesystemEntry, bool, error)
	StatChildBounded(context.Context, []byte, *observationWork) (*v1.FilesystemEntry, error)
	Close() error
}
