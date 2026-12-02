package protocoltypes

import "time"

type ToolCall struct {
	ID               string         `json:"id"`
	Type             string         `json:"type,omitempty"`
	Function         *FunctionCall  `json:"function,omitempty"`
	Name             string         `json:"-"`
	Arguments        map[string]any `json:"-"`
	ThoughtSignature string         `json:"-"` // Internal use only
	ExtraContent     *ExtraContent  `json:"extra_content,omitempty"`
}

type ExtraContent struct {
	Google                  *GoogleExtra `json:"google,omitempty"`
	OpenAI                  *OpenAIExtra `json:"openai,omitempty"`
	ToolFeedbackExplanation string       `json:"tool_feedback_explanation,omitempty"`
}

type GoogleExtra struct {
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// OpenAIExtra carries the Responses API reasoning items that preceded a tool
// call. With store=false they are not kept server-side, so they have to be
// sent back alongside the tool output on the next request.
type OpenAIExtra struct {
	ReasoningItems []OpenAIReasoningItem `json:"reasoning_items,omitempty"`
}

type OpenAIReasoningItem struct {
	ID               string   `json:"id"`
	EncryptedContent string   `json:"encrypted_content"`
	Summary          []string `json:"summary,omitempty"`
}

type FunctionCall struct {
	Name             string `json:"name"`
	Arguments        string `json:"arguments"`
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

type LLMResponse struct {
	Content          string            `json:"content"`
	ReasoningContent string            `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall        `json:"tool_calls,omitempty"`
	FinishReason     string            `json:"finish_reason"`
	Usage            *UsageInfo        `json:"usage,omitempty"`
	Reasoning        string            `json:"reasoning"`
	ReasoningDetails []ReasoningDetail `json:"reasoning_details"`
}

type StreamChunk struct {
	Content          string
	ReasoningContent string
}

type ReasoningDetail struct {
	Format string `json:"format"`
	Index  int    `json:"index"`
	Type   string `json:"type"`
	Text   string `json:"text"`
}

type UsageInfo struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`

	// Prompt-cache breakdown; both are already included in PromptTokens.
	// A persistent zero CacheReadTokens means the cache is not being hit.
	CacheReadTokens     int `json:"cache_read_tokens,omitempty"`     // prompt tokens served from cache
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"` // prompt tokens written to cache (Anthropic)

	// ReasoningTokens is the part of CompletionTokens spent on hidden reasoning.
	// Zero means the provider did not report a split, not that none was used.
	ReasoningTokens int `json:"reasoning_tokens,omitempty"`

	// CostUSD is the provider-reported cost for the request in US dollars.
	// Zero means the provider did not report a cost (for example most HTTP
	// providers); the web UI falls back to an approximate list-price estimate.
	CostUSD float64 `json:"cost_usd,omitempty"`

	// Requests and ContextTokens are turn-level aggregates, not per-request
	// provider values. Requests counts the LLM calls (including tool-call
	// iterations) aggregated into a turn; ContextTokens is the prompt size of
	// the last call, i.e. the context actually in the window at the end.
	Requests      int `json:"requests,omitempty"`
	ContextTokens int `json:"context_tokens,omitempty"`

	// DurationMS is how long the provider calls aggregated into the turn took,
	// measured by the agent around each request and excluding tool execution.
	// Clients divide CompletionTokens by it to show generation throughput. Zero
	// means the duration was not recorded, as for usage from older sessions.
	DurationMS int64 `json:"duration_ms,omitempty"`

	// ElapsedMS is the wall-clock duration of the turn, from agent turn start
	// to final model/tool work, before persistence and post-turn compaction.
	ElapsedMS int64 `json:"elapsed_ms,omitempty"`
	// ToolDurationMS is wall-clock time spent executing tools. Parallel tool
	// batches count their shared wall span once rather than summing each call.
	ToolDurationMS int64 `json:"tool_duration_ms,omitempty"`
	// ToolCalls is the number of tool calls executed during the turn.
	ToolCalls int `json:"tool_calls,omitempty"`
	// AverageTTFTMS is the average time to first non-empty token across the
	// turn's successful streaming model calls. Zero means no sample was observed.
	AverageTTFTMS int64 `json:"average_ttft_ms,omitempty"`

	// ByModel splits a turn aggregate by the model that served each call. It is
	// set only when the turn used more than one model, for example after a
	// light-model escalation, so per-model totals stay exact.
	ByModel []ModelUsage `json:"by_model,omitempty"`
}

// ModelUsage is the usage of one model within a turn aggregate.
type ModelUsage struct {
	Model string    `json:"model"`
	Usage UsageInfo `json:"usage"`
}

// HasUsage reports whether the report carries any tokens or cost.
func (u UsageInfo) HasUsage() bool {
	return u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0 ||
		u.CacheReadTokens > 0 || u.CacheCreationTokens > 0 || u.ReasoningTokens > 0 || u.CostUSD > 0
}

// CacheControl marks a content block for LLM-side prefix caching.
// Currently only "ephemeral" is supported (used by Anthropic).
type CacheControl struct {
	Type string `json:"type"` // "ephemeral"
}

// ContentBlock represents a structured segment of a system message.
// Adapters that understand SystemParts can use these blocks to set
// per-block cache control (e.g. Anthropic's cache_control: ephemeral).
type ContentBlock struct {
	Type         string        `json:"type"` // "text"
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`

	// Prompt metadata is internal to the agent runtime. It records which
	// structured prompt segment produced this block without changing provider
	// JSON.
	PromptLayer  string `json:"-"`
	PromptSlot   string `json:"-"`
	PromptSource string `json:"-"`
}

type Attachment struct {
	Type        string `json:"type,omitempty"`
	Ref         string `json:"ref,omitempty"`
	URL         string `json:"url,omitempty"`
	Filename    string `json:"filename,omitempty"`
	ContentType string `json:"content_type,omitempty"`
}

type Message struct {
	Role             string         `json:"role"`
	Content          string         `json:"content"`
	ModelName        string         `json:"model_name,omitempty"`
	CreatedAt        *time.Time     `json:"created_at,omitempty"`
	Media            []string       `json:"media,omitempty"`
	Attachments      []Attachment   `json:"attachments,omitempty"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	SystemParts      []ContentBlock `json:"system_parts,omitempty"` // structured system blocks for cache-aware adapters
	ToolCalls        []ToolCall     `json:"tool_calls,omitempty"`
	ToolCallID       string         `json:"tool_call_id,omitempty"`
	// Usage records the provider-reported token usage for a finalized assistant
	// message. It is persisted with session history, but provider adapters must
	// not send it upstream because it is not part of any provider wire format.
	Usage *UsageInfo `json:"usage,omitempty"`

	// Prompt metadata is internal to the agent runtime. It records where a
	// message or system part came from without changing provider/session JSON.
	PromptLayer  string `json:"-"`
	PromptSlot   string `json:"-"`
	PromptSource string `json:"-"`
}

type ToolDefinition struct {
	Type     string                 `json:"type"`
	Function ToolFunctionDefinition `json:"function"`

	// Prompt metadata is internal to the agent runtime. Tool definitions are
	// model-visible capability prompts even though providers send them outside
	// the system message.
	PromptLayer  string `json:"-"`
	PromptSlot   string `json:"-"`
	PromptSource string `json:"-"`
}

type ToolFunctionDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}
