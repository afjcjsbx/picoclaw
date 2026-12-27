package tokenizer

import (
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// EstimateOptions controls which parts of a message are counted.
type EstimateOptions struct {
	// IncludeReasoning counts ReasoningContent. Keep this true unless the
	// provider strips reasoning before sending the request.
	IncludeReasoning bool
}

// EstimateMessageTokens estimates the token count for a single message,
// including Content, ReasoningContent, ToolCalls arguments, ToolCallID
// metadata, and Media items. Uses a heuristic of 2.5 characters per token.
func EstimateMessageTokens(msg providers.Message) int {
	return EstimateMessageTokensWithOptions(msg, EstimateOptions{IncludeReasoning: true})
}

// EstimateMessageTokensWithOptions estimates a message using the supplied
// options, so callers can exclude content the target provider never sends.
func EstimateMessageTokensWithOptions(msg providers.Message, opts EstimateOptions) int {
	contentChars := utf8.RuneCountInString(msg.Content)

	// SystemParts are structured system blocks used for cache-aware adapters.
	// They carry the same content as Content, but in multiple blocks.
	// We estimate them as an alternative representation, not additive.
	systemPartsChars := 0
	if len(msg.SystemParts) > 0 {
		for _, part := range msg.SystemParts {
			systemPartsChars += utf8.RuneCountInString(part.Text)
		}
		// Per-part overhead for JSON structure (type, text, cache_control).
		const perPartOverhead = 20
		systemPartsChars += len(msg.SystemParts) * perPartOverhead
	}

	// Use the larger of the two representations to stay conservative.
	chars := contentChars
	if systemPartsChars > chars {
		chars = systemPartsChars
	}

	if opts.IncludeReasoning {
		chars += utf8.RuneCountInString(msg.ReasoningContent)
	}

	for _, tc := range msg.ToolCalls {
		chars += len(tc.ID) + len(tc.Type)
		if tc.Function != nil {
			// Count function name + arguments (the wire format for most providers).
			// tc.Name mirrors tc.Function.Name — count only once to avoid double-counting.
			chars += len(tc.Function.Name) + len(tc.Function.Arguments)
		} else {
			// Fallback: some provider formats use top-level Name without Function.
			chars += len(tc.Name)
		}
	}

	if msg.ToolCallID != "" {
		chars += len(msg.ToolCallID)
	}

	// Per-message overhead for role label, JSON structure, separators.
	const messageOverhead = 12
	chars += messageOverhead

	tokens := chars * 2 / 5

	// Media items (images, files) are serialized by provider adapters into
	// multipart or image_url payloads. Add a fixed per-item token estimate
	// directly (not through the chars heuristic) since actual cost depends
	// on resolution and provider-specific image tokenization.
	const mediaTokensPerItem = 256
	for _, item := range msg.Media {
		tokens += mediaTokens(item, mediaTokensPerItem)
	}

	return tokens
}

// audioDataURLCharsPerToken converts the size of an inline audio data URL into
// tokens. Audio is billed by duration (about 32 tokens per second on the most
// generous accounting), not per item, and a speech clip carries roughly 8 KB per
// second at the low end of common bitrates, about 11,000 base64 characters. The
// ratio leans towards over-counting so a long clip trips compaction before the
// provider rejects the request.
const audioDataURLCharsPerToken = 333

// mediaTokens estimates one media item: a flat cost for an image or file, and a
// size-based cost for inline audio, floored at the flat cost.
func mediaTokens(item string, flat int) int {
	if strings.HasPrefix(item, "data:audio/") {
		return max(len(item)/audioDataURLCharsPerToken, flat)
	}
	return flat
}

// EstimateToolDefsTokens estimates the total token cost of tool definitions
// as they appear in the LLM request.
func EstimateToolDefsTokens(defs []providers.ToolDefinition) int {
	if len(defs) == 0 {
		return 0
	}

	totalChars := 0
	for _, d := range defs {
		totalChars += len(d.Function.Name) + len(d.Function.Description)

		if d.Function.Parameters != nil {
			if paramJSON, err := json.Marshal(d.Function.Parameters); err == nil {
				totalChars += len(paramJSON)
			}
		}

		// Per-tool overhead: type field, JSON structure, separators.
		totalChars += 20
	}

	return totalChars * 2 / 5
}
