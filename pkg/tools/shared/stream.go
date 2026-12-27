package toolshared

import "context"

// ToolOutputStreamer is called by a tool that can expose output while it is
// still running. snapshot returns the tool's current bounded output and must be
// safe to call concurrently with the tool's own writes; the streamer decides
// when to read it and how to deliver the update.
//
// Only UI-capable channels attach a streamer, so regular tool execution pays
// nothing for this hook.
type ToolOutputStreamer func(snapshot func() string)

type toolOutputStreamerKey struct{}

// WithToolOutputStreamer attaches a live output streamer to ctx.
func WithToolOutputStreamer(ctx context.Context, streamer ToolOutputStreamer) context.Context {
	if streamer == nil {
		return ctx
	}
	return context.WithValue(ctx, toolOutputStreamerKey{}, streamer)
}

// ToolOutputStreamerFromContext returns the streamer attached to ctx, or nil.
func ToolOutputStreamerFromContext(ctx context.Context) ToolOutputStreamer {
	streamer, _ := ctx.Value(toolOutputStreamerKey{}).(ToolOutputStreamer)
	return streamer
}
