// Package extension defines compiled-in probe contracts.
package extension

import (
	"context"
	"fmt"

	v1 "github.com/omniviewdev/systems-broker/api/v1"
)

// Probe returns immutable snapshots. Callers must not mutate returned records.
// Collect must honor cancellation and bound native work.
type Probe interface {
	Descriptor() *v1.Descriptor
	Capability(context.Context) *v1.Capability
	Collect(context.Context, *v1.Request) (*v1.Batch, error)
}

// CapabilityAssessor can cheaply rule out a probe before collecting records.
// It must not enumerate, read a selected object, or claim availability from
// declaration or successful access to the API endpoint alone.
type CapabilityAssessor interface {
	AssessCapability(context.Context) (v1.CapabilityStatus, string)
}

// MembershipProbe can prove individual removals despite incomplete enumeration.
// ConfirmAbsent receives immutable prior records missing from the current snapshot
// and the same immutable collection request. It returns only candidate IDs whose
// old lifetime is proven gone or whose membership in that query is definitely false.
// Permission, identity, limit, and read uncertainty must omit an ID, never prove absence.
// Work must remain bounded and honor the supplied collection context; no input may be mutated.
// Returned IDs remain authoritative even when an error reports unresolved candidates.
// A scope-wide failure must return no IDs. Runtime retains all unproved candidates.
type MembershipProbe interface {
	ConfirmAbsent(context.Context, *v1.Request, []*v1.Record) ([]string, error)
}

// ActionProbe is an independently authorized typed mutation surface.
type ActionProbe interface {
	Execute(context.Context, *v1.Request) (*v1.Batch, error)
}

// EventProbe owns native resources until Run returns.
type EventProbe interface {
	Run(context.Context, *v1.Request, func(*v1.Batch) error) error
}

// NativeInventoryProbe publishes one complete SNAPSHOT followed by native
// CREATE, UPDATE, and DELETE batches for a single attachment. A source owns
// its subscription until WatchInventory returns. Loss must end the stream
// explicitly; a new attachment must acquire its own fresh cut.
type NativeInventoryProbe interface {
	Probe
	WatchInventory(context.Context, func(*v1.Batch) error) error
}

// ReasonUnknownProbe is the stable Error.Reason of a NOT_FOUND status for a probe
// the broker does not register. Brokers that predate it send only the message
// "unknown probe".
const ReasonUnknownProbe = "unknown_probe"

// Error carries a safe protocol status. Reason is an optional stable refinement
// of Code for programmatic handling; it is never human-readable text.
type Error struct {
	Code    v1.Code
	Message string
	Reason  string
}

func (e *Error) Error() string { return e.Message }
func Status(code v1.Code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
