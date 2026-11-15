package extension

import "context"

type responseAbortKey struct{}

// WithResponseAbort supplies a transport-owned terminal failure hook to a handler.
// The hook belongs only to this response. It must be safe for concurrent calls and
// must cancel blocked emission, discard unsent output, and retain a terminal error.
// It does not revoke batches the transport has already delivered.
func WithResponseAbort(ctx context.Context, abort func(error)) context.Context {
	return context.WithValue(ctx, responseAbortKey{}, abort)
}

// AbortResponse asks the owning transport to terminate this response with err.
// It returns false when err is nil or no hook exists. A true result means the hook
// ran, not that terminal delivery or native resource teardown has completed.
func AbortResponse(ctx context.Context, err error) bool {
	abort, _ := ctx.Value(responseAbortKey{}).(func(error))
	if err == nil || abort == nil {
		return false
	}
	abort(err)
	return true
}
