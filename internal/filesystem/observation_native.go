package filesystem

import "context"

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
