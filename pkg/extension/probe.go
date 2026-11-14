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

// ActionProbe is an independently authorized typed mutation surface.
type ActionProbe interface {
	Execute(context.Context, *v1.Request) (*v1.Batch, error)
}

// EventProbe owns native resources until Run returns.
type EventProbe interface {
	Run(context.Context, *v1.Request, func(*v1.Batch) error) error
}

// Error carries a safe protocol status.
type Error struct {
	Code    v1.Code
	Message string
}

func (e *Error) Error() string { return e.Message }
func Status(code v1.Code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}
