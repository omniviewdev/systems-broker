package extension

import "context"

type responseBudgetKey struct{}

// WithResponseBudget supplies an authoritative encoded-response byte ceiling to
// a handler. Transports set this from negotiated frame, credit, and queue limits;
// it is not a client request field or an authorization grant.
func WithResponseBudget(ctx context.Context, bytes int) context.Context {
	if bytes < 0 {
		bytes = 0
	}
	return context.WithValue(ctx, responseBudgetKey{}, bytes)
}

// ResponseBudget returns the transport's encoded-response ceiling, or zero when
// no transport supplied one. Direct callers must still enforce their own bounds.
func ResponseBudget(ctx context.Context) int {
	bytes, _ := ctx.Value(responseBudgetKey{}).(int)
	return bytes
}
