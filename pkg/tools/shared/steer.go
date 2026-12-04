package toolshared

import "context"

// steerSignalContextKey carries the source of "a user message is queued for
// this turn" signals to a single tool execution.
type steerSignalContextKey struct{}

// WithSteerSignal attaches ready to ctx. ready returns a channel that is
// closed once a message is queued for the running turn, and already closed when
// one is queued now. It is a func so a long-lived tool asks again on each wait
// instead of holding a channel that a later dequeue made stale.
func WithSteerSignal(ctx context.Context, ready func() <-chan struct{}) context.Context {
	return context.WithValue(ctx, steerSignalContextKey{}, ready)
}

// SteerSignal returns the channel for the current queue state. It is nil when
// the caller attached none; a nil channel never fires in a select, so a tool
// can use it unconditionally.
func SteerSignal(ctx context.Context) <-chan struct{} {
	if ready, ok := ctx.Value(steerSignalContextKey{}).(func() <-chan struct{}); ok {
		return ready()
	}
	return nil
}
