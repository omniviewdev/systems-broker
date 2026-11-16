// Package packageowner provides an explicitly started, same-UID package operation owner.
// It never installs, starts, or restarts an owner on behalf of a client.
package packageowner

import (
	"time"

	"github.com/omniviewdev/systems-broker/internal/platform/homebrewexec"
)

// Options is operator-owned policy, not a package-management request payload.
// StateDirectory and SocketPath must be explicit absolute canonical paths.
// SocketPath must be outside the durable state store namespace.
// Native execution directories are private children of StateDirectory. Prefix
// grants remain default-deny. ExpectedCodeDigest pins code identity, not protocol
// support. Unknown native control profiles remain inspection-only even when the
// digest matches.
// Each prefix's GitTrustPolicy defaults to strict-v1; only the operator may opt
// into darwin-admin-git-v1. Requests cannot change that immutable authority.
type Options struct {
	StateDirectory string
	SocketPath     string
	Prefixes       []homebrewexec.Config
}

const (
	transportMaxPrefixes        = 16
	transportMaxConnections     = 16
	transportMaxPathBytes       = 4096
	transportWorkerNameBytes    = 31 // w-<24 lowercase hexadecimal characters>.sock
	transportSocketProbeTimeout = 250 * time.Millisecond
)
