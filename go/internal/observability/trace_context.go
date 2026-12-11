package observability

import "context"

type traceContextKey struct{}

// WithTrace supplies correlation to the host's diagnostic logger.
func WithTrace(ctx context.Context, trace Trace) context.Context {
	return context.WithValue(ctx, traceContextKey{}, trace)
}

// TraceFromContext reads the correlation of the closest declared trace.
func TraceFromContext(ctx context.Context) (*Trace, bool) {
	trace, ok := ctx.Value(traceContextKey{}).(Trace)
	if !ok {
		return nil, false
	}
	return &trace, true
}
