package toolshared

import (
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/security"
)

const (
	HandledToolLLMNote   = "The requested output has already been delivered to the user in the current chat. Do not call send_file or any other delivery tool again. If you reply, provide only a brief confirmation."
	ArtifactPathsLLMNote = "Use `send_file` with one of these paths to send it to the user, or use file/exec tools to save it inside the workspace if requested."
)

// ToolResult represents the structured return value from tool execution.
// It provides clear semantics for different types of results and supports
// async operations, user-facing messages, and error handling.
type ToolResult struct {
	// ForLLM is the content sent to the LLM for context.
	// Required for all results.
	ForLLM string `json:"for_llm"`

	// ForUser is the content sent directly to the user.
	// If empty, no user message is sent.
	// Silent=true overrides this field.
	ForUser string `json:"for_user,omitempty"`

	// Silent suppresses sending any message to the user.
	// When true, ForUser is ignored even if set.
	Silent bool `json:"silent"`

	// IsError indicates whether the tool execution failed.
	// When true, the result should be treated as an error.
	IsError bool `json:"is_error"`

	// Async indicates whether the tool is running asynchronously.
	// When true, the tool will complete later and notify via callback.
	Async bool `json:"async"`

	// SuppressDelivery marks a result that must not be delivered as a
	// follow-up. It is used when the parent explicitly stopped a subagent: the
	// stop acknowledgement is the only result the parent needs, while the
	// canceled child stays visible in spawn_status.
	SuppressDelivery bool `json:"-"`

	// Err is the underlying error (not JSON serialized).
	// Used for internal error handling and logging.
	Err error `json:"-"`

	// Media contains media store refs produced by this tool.
	// When non-empty, the agent will publish these as OutboundMediaMessage.
	Media []string `json:"media,omitempty"`

	// Messages holds the ephemeral session history after execution.
	// Only populated by SubTurn executions; used by evaluator_optimizer
	// to carry stateful worker context across evaluation iterations.
	Messages []providers.Message `json:"-"`

	// ArtifactTags exposes local artifact paths back to the LLM in a structured
	// form, e.g. "[file:/tmp/example.png]". This is used when a tool produced a
	// reusable local artifact but did not deliver it to the user yet.
	ArtifactTags []string `json:"artifact_tags,omitempty"`

	// ResponseHandled indicates that this tool execution already satisfied the
	// user's request at the channel/output level, so the agent loop can stop
	// without a follow-up assistant response.
	ResponseHandled bool `json:"response_handled,omitempty"`

	// LargeResultSpilled marks a result whose ForLLM is already a bounded
	// preview and whose full payload was persisted by the tool or by the
	// large-result spill. It is set by the tools package rather than inferred
	// from ForLLM, because ForLLM is tool-controlled text that could otherwise
	// forge the marker and bypass the spill.
	LargeResultSpilled bool `json:"-"`

	// FullText is the pre-truncation payload when a tool cut its own output
	// before returning it (for example exec's max_output_chars or web_fetch's
	// maxChars). The large-result spill persists this text instead of the
	// truncated view, so the omitted middle stays readable from the artifact,
	// and clears the field once handled. It is never part of the model-visible
	// result itself.
	FullText string `json:"-"`

	// SelfPaged marks a result the tool already bounded by paging its source
	// itself (read_file, search_files). The per-result spill and the per-turn
	// aggregate leave it alone: spilling would write a formatted copy and send
	// the model to it, where every oversized page spills again. The tool sets it
	// on its own output, so a result that a hook builds instead does not carry it
	// and is bounded like any other.
	SelfPaged bool `json:"-"`

	// NoSpill exempts a result from the large-result artifact spill. It is for
	// machine-consumed discovery payloads (tool_search/tool_describe) whose
	// schema must stay inline to be usable; a preview plus an artifact path
	// would force an extra read and can hide the exact parameters the model
	// needs to call the tool. The producing tool is responsible for bounding
	// the payload itself.
	NoSpill bool `json:"-"`

	// FullTextHeadEnd and FullTextTailStart are byte offsets into FullText: the
	// tool's own preview shows FullText[:FullTextHeadEnd] and
	// FullText[FullTextTailStart:], and the omitted middle lies between them.
	// They let the spill tell the model exactly where to resume reading the
	// artifact. Both zero means the preview does not map onto FullText.
	FullTextHeadEnd   int `json:"-"`
	FullTextTailStart int `json:"-"`

	// ForceArtifact asks the large-result spill to persist FullText even when
	// it fits under the inline budget, because the tool was explicitly asked
	// for a smaller preview (web_fetch's maxChars). The tool's bounded preview
	// stays inline; only the artifact holds the full payload.
	ForceArtifact bool `json:"-"`

	// ArtifactMaxRunes caps the text persisted for this result (0 = no extra
	// cap). Tools that fetch untrusted, potentially huge pages use it to bound
	// disk usage; when the cap applies, the spill tells the model the artifact
	// itself was truncated.
	ArtifactMaxRunes int `json:"-"`

	// UntrustedSource marks ForLLM as external untrusted content. The tool
	// result normalizer wraps it once at the model boundary; ForUser is never
	// wrapped.
	UntrustedSource security.ExternalContentSource `json:"-"`

	// MCPResultPresent reports that this result came from a completed MCP
	// CallToolResult (including a server isError result) rather than an MCP
	// protocol or transport failure. It gates the portable mcp tool profile.
	MCPResultPresent bool `json:"-"`
	// MCPCallToolResult is the completed MCP CallToolResult object returned to
	// the agent, preserving its content types, structuredContent and isError.
	MCPCallToolResult map[string]any `json:"-"`

	// ShellProfile carries the structured captured output and exit code of a
	// completed foreground shell run. Nil when the exit code is unavailable or
	// the call is not a shell profile result.
	ShellProfile *ShellProfileResult `json:"-"`

	// WebSearchProfile carries the structured sources returned by a web search
	// tool. Nil when the result was not produced by a web.search match.
	WebSearchProfile *WebSearchProfileResult `json:"-"`

	// WebFetchProfile carries the HTTP status and returned content of a web
	// fetch. Nil when the HTTP response status is unavailable.
	WebFetchProfile *WebFetchProfileResult `json:"-"`

	// FileReadProfile carries the raw returned bytes and media type when a
	// read_file call returned binary content.
	FileReadProfile *FileReadProfileResult `json:"-"`
}

// ContentForLLM returns the normalized textual content to append to the
// conversation after a tool call. Errors fall back to Err when ForLLM is empty.
func (tr *ToolResult) ContentForLLM() string {
	if tr == nil {
		return ""
	}
	content := tr.ForLLM
	if content == "" && tr.Err != nil {
		content = tr.Err.Error()
	}
	if tr.ResponseHandled {
		if content == "" {
			return HandledToolLLMNote
		}
		if !strings.Contains(content, HandledToolLLMNote) {
			content += "\n" + HandledToolLLMNote
		}
	}
	if len(tr.ArtifactTags) > 0 {
		artifactNote := "Local artifact paths: " + strings.Join(tr.ArtifactTags, " ") + "\n" + ArtifactPathsLLMNote
		if content == "" {
			content = artifactNote
		} else if !strings.Contains(content, artifactNote) {
			content += "\n" + artifactNote
		}
	}
	if content != "" {
		return content
	}
	return ""
}

// NewToolResult creates a basic ToolResult with content for the LLM.
// Use this when you need a simple result with default behavior.
//
// Example:
//
//	result := NewToolResult("File updated successfully")
func NewToolResult(forLLM string) *ToolResult {
	return &ToolResult{
		ForLLM: forLLM,
	}
}

// SilentResult creates a ToolResult that is silent (no user message).
// The content is only sent to the LLM for context.
//
// Use this for operations that should not spam the user, such as:
// - File reads/writes
// - Status updates
// - Background operations
//
// Example:
//
//	result := SilentResult("Config file saved")
func SilentResult(forLLM string) *ToolResult {
	return &ToolResult{
		ForLLM:  forLLM,
		Silent:  true,
		IsError: false,
		Async:   false,
	}
}

// AsyncResult creates a ToolResult for async operations.
// The task will run in the background and complete later.
//
// Use this for long-running operations like:
// - Subagent spawns
// - Background processing
// - External API calls with callbacks
//
// Example:
//
//	result := AsyncResult("Subagent spawned, will report back")
func AsyncResult(forLLM string) *ToolResult {
	return &ToolResult{
		ForLLM:  forLLM,
		Silent:  false,
		IsError: false,
		Async:   true,
	}
}

// ErrorResult creates a ToolResult representing an error.
// Sets IsError=true and includes the error message.
//
// Example:
//
//	result := ErrorResult("Failed to connect to database: connection refused")
func ErrorResult(message string) *ToolResult {
	return &ToolResult{
		ForLLM:  message,
		Silent:  false,
		IsError: true,
		Async:   false,
	}
}

// UserResult creates a ToolResult with content for both LLM and user.
// Both ForLLM and ForUser are set to the same content.
//
// Use this when the user needs to see the result directly:
// - Command execution output
// - Fetched web content
// - Query results
//
// Example:
//
//	result := UserResult("Total files found: 42")
func UserResult(content string) *ToolResult {
	return &ToolResult{
		ForLLM:  content,
		ForUser: content,
		Silent:  false,
		IsError: false,
		Async:   false,
	}
}

// MediaResult creates a ToolResult with media refs for the user.
// The agent will publish these refs as OutboundMediaMessage.
//
// Example:
//
//	result := MediaResult("Image generated successfully", []string{"media://abc123"})
func MediaResult(forLLM string, mediaRefs []string) *ToolResult {
	return &ToolResult{
		ForLLM: forLLM,
		Media:  mediaRefs,
	}
}

// WithError sets the Err field and returns the result for chaining.
// This preserves the error for logging while keeping it out of JSON.
//
// Example:
//
//	result := ErrorResult("Operation failed").WithError(err)
func (tr *ToolResult) WithError(err error) *ToolResult {
	tr.Err = err
	return tr
}

// WithResponseHandled marks the tool result as already delivered to the user.
func (tr *ToolResult) WithResponseHandled() *ToolResult {
	tr.ResponseHandled = true
	return tr
}
