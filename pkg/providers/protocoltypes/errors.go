package protocoltypes

import "errors"

// ErrToolCallMarkup reports a provider response that carried tool-call markup
// in its text channel instead of a structured tool call. It is a protocol
// failure, not a transport failure: the turn cannot execute the action the
// model described, so the agent must surface it instead of accepting the text
// as a final answer.
var ErrToolCallMarkup = errors.New("provider returned tool-call markup as text")
