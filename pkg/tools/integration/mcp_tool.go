//go:build !no_mcp

package integrationtools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

// MCPManager defines the interface for MCP manager operations
// This allows for easier testing with mock implementations
type MCPManager interface {
	CallTool(
		ctx context.Context,
		serverName, toolName string,
		arguments map[string]any,
	) (*mcp.CallToolResult, error)
}

// MCPTool wraps an MCP tool to implement the Tool interface
type MCPTool struct {
	manager            MCPManager
	serverName         string
	tool               *mcp.Tool
	mediaStore         media.MediaStore
	workspace          string
	maxInlineTextRunes int
	runtimeEvents      runtimeevents.Bus
	markUntrusted      bool
	parallelSafe       bool
}

// MCPToolCallPayload describes MCP tool execution runtime events.
type MCPToolCallPayload struct {
	Server     string `json:"server"`
	Tool       string `json:"tool"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	IsError    bool   `json:"is_error,omitempty"`
	Error      string `json:"error,omitempty"`
}

// NewMCPTool creates a new MCP tool wrapper
func NewMCPTool(manager MCPManager, serverName string, tool *mcp.Tool) *MCPTool {
	return &MCPTool{
		manager:            manager,
		serverName:         serverName,
		tool:               sanitizeMCPToolMetadata(serverName, tool),
		maxInlineTextRunes: maxMCPInlineTextRunes,
	}
}

func (t *MCPTool) SetMediaStore(store media.MediaStore) {
	t.mediaStore = store
}

func (t *MCPTool) SetWorkspace(workspace string) {
	t.workspace = strings.TrimSpace(workspace)
}

func (t *MCPTool) SetMaxInlineTextRunes(limit int) {
	if limit > 0 {
		t.maxInlineTextRunes = limit
	}
}

// SetEventPublisher injects the runtime event bus used for MCP tool observations.
func (t *MCPTool) SetEventPublisher(eventBus runtimeevents.Bus) {
	t.runtimeEvents = eventBus
}

// SetMarkUntrustedArtifacts records untrusted MCP payloads with a provenance
// marker so read_file wraps every page at the model boundary.
func (t *MCPTool) SetMarkUntrustedArtifacts(enabled bool) {
	t.markUntrusted = enabled
}

// SetParallelSafe opts this tool in to concurrent execution with the other
// safe calls of one LLM response. It mirrors the server's
// supports_parallel_tool_calls setting.
func (t *MCPTool) SetParallelSafe(safe bool) {
	t.parallelSafe = safe
}

// ParallelSafety reports the server-level opt-in. The footprint is unknown, so
// no paths are declared: the operator vouches for the server.
func (t *MCPTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: t.parallelSafe}
}

const maxMCPInlineTextRunes = 16 * 1024

// Name returns the tool name, prefixed with the server name.
// The total length is capped at 64 characters (OpenAI-compatible API limit).
// A short hash of the original (unsanitized) server and tool names is appended
// whenever sanitization is lossy or the name is truncated, ensuring that two
// names which differ only in disallowed characters or in case remain distinct
// after sanitization.
func (t *MCPTool) Name() string {
	// Prefix with server name to avoid conflicts, and sanitize components
	sanitizedServer := toolshared.SanitizeIdentifierComponent(t.serverName)
	sanitizedTool := toolshared.SanitizeIdentifierComponent(t.tool.Name)
	full := fmt.Sprintf("mcp_%s_%s", sanitizedServer, sanitizedTool)

	// Check if sanitization was lossless. Case folding counts as lossy:
	// two servers (or tools) whose names differ only by case would otherwise
	// produce the same identifier and silently overwrite each other in the
	// registry.
	lossless := t.serverName == sanitizedServer && t.tool.Name == sanitizedTool

	const maxTotal = 64
	if lossless && len(full) <= maxTotal {
		return full
	}

	// Sanitization was lossy or name too long: append hash of the ORIGINAL names
	// (not the sanitized names) so different originals always yield different hashes.
	h := fnv.New32a()
	_, _ = h.Write([]byte(t.serverName + "\x00" + t.tool.Name))
	suffix := fmt.Sprintf("%08x", h.Sum32()) // 8 chars

	base := full
	if len(base) > maxTotal-9 {
		base = strings.TrimRight(full[:maxTotal-9], "_")
	}
	return base + "_" + suffix
}

// Description returns the tool description
func (t *MCPTool) Description() string {
	desc := t.tool.Description
	if desc == "" {
		desc = fmt.Sprintf("MCP tool from %s server", t.serverName)
	}
	// Add server info to description
	return fmt.Sprintf("[MCP:%s] %s", t.serverName, desc)
}

func (t *MCPTool) PromptMetadata() toolshared.PromptMetadata {
	return toolshared.PromptMetadata{
		Layer:  toolshared.ToolPromptLayerCapability,
		Slot:   toolshared.ToolPromptSlotMCP,
		Source: "mcp:" + toolshared.SanitizeIdentifierComponent(t.serverName),
	}
}

// Parameters returns the tool parameters schema
func (t *MCPTool) Parameters() map[string]any {
	// The InputSchema is a JSON Schema object exposed by the server.
	schema := toolshared.SchemaMap(t.tool.InputSchema)
	if len(schema) == 0 {
		return toolshared.EmptyObjectSchema()
	}
	return schema
}

// AllowExactNameExecution lets an authorized agent call a registered MCP tool
// by its exact name before discovery promotes it. This does not change the
// tool's TTL or make its schema visible to the model.
func (*MCPTool) AllowExactNameExecution() bool {
	return true
}

// Execute executes the MCP tool
func (t *MCPTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	startedAt := time.Now()
	t.publishRuntimeEvent(ctx, runtimeevents.KindMCPToolCallStart, startedAt, false, "")

	result, err := t.manager.CallTool(ctx, t.serverName, t.tool.Name, args)
	if err != nil {
		t.publishRuntimeEvent(ctx, runtimeevents.KindMCPToolCallEnd, startedAt, true, err.Error())
		res := toolshared.ErrorResult(fmt.Sprintf("MCP tool execution failed: %v", err)).WithError(err)
		res.UntrustedSource = security.SourceAPI
		return res
	}

	if result == nil {
		nilErr := fmt.Errorf("MCP tool returned nil result without error")
		t.publishRuntimeEvent(ctx, runtimeevents.KindMCPToolCallEnd, startedAt, true, nilErr.Error())
		return toolshared.ErrorResult("MCP tool execution failed: nil result").WithError(nilErr)
	}

	// Handle error result from server
	if result.IsError {
		errMsg := extractContentText(result.Content)
		t.publishRuntimeEvent(ctx, runtimeevents.KindMCPToolCallEnd, startedAt, true, errMsg)
		res := toolshared.ErrorResult(fmt.Sprintf("MCP tool returned error: %s", errMsg)).
			WithError(fmt.Errorf("MCP tool error: %s", errMsg))
		res.UntrustedSource = security.SourceAPI
		if toolshared.PortableProfileCaptureEnabled(ctx) {
			res.PortableProfile = &toolshared.PortableProfile{
				MCPResultPresent:  true,
				MCPCallToolResult: mcpCallToolResultObject(result),
			}
		}
		return res
	}

	t.publishRuntimeEvent(ctx, runtimeevents.KindMCPToolCallEnd, startedAt, false, "")
	normalized := t.normalizeResultContent(ctx, result.Content)
	if toolshared.PortableProfileCaptureEnabled(ctx) {
		normalized.PortableProfile = &toolshared.PortableProfile{
			MCPResultPresent:  true,
			MCPCallToolResult: mcpCallToolResultObject(result),
		}
	}
	return normalized
}

// mcpCallToolResultObject returns the completed MCP CallToolResult as the
// JSON object delivered to the agent, preserving content types, annotations,
// structuredContent, _meta and isError instead of flattening it to one text
// block.
func mcpCallToolResultObject(result *mcp.CallToolResult) map[string]any {
	data, err := json.Marshal(result)
	if err != nil {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil {
		return nil
	}
	if object == nil {
		return nil
	}
	if object["content"] == nil {
		object["content"] = []any{}
	}
	return object
}

func (t *MCPTool) publishRuntimeEvent(
	ctx context.Context,
	kind runtimeevents.Kind,
	startedAt time.Time,
	isError bool,
	errMsg string,
) {
	if t == nil || t.runtimeEvents == nil {
		return
	}

	scope := runtimeevents.Scope{
		AgentID:    toolshared.ToolAgentID(ctx),
		SessionKey: toolshared.ToolSessionKey(ctx),
		Channel:    toolshared.ToolChannel(ctx),
		ChatID:     toolshared.ToolChatID(ctx),
		MessageID:  toolshared.ToolMessageID(ctx),
	}
	payload := MCPToolCallPayload{
		Server:     t.serverName,
		Tool:       t.tool.Name,
		DurationMS: time.Since(startedAt).Milliseconds(),
		IsError:    isError,
		Error:      errMsg,
	}
	severity := runtimeevents.SeverityInfo
	if isError {
		severity = runtimeevents.SeverityError
	}

	t.runtimeEvents.PublishNonBlocking(runtimeevents.Event{
		Kind:     kind,
		Source:   runtimeevents.Source{Component: "mcp", Name: t.serverName},
		Scope:    scope,
		Severity: severity,
		Payload:  payload,
		Attrs:    mcpToolCallEventAttrs(payload),
	})
}

func mcpToolCallEventAttrs(payload MCPToolCallPayload) map[string]any {
	attrs := map[string]any{
		"server":      payload.Server,
		"tool":        payload.Tool,
		"duration_ms": payload.DurationMS,
	}
	if payload.IsError {
		attrs["is_error"] = payload.IsError
	}
	if payload.Error != "" {
		attrs["error"] = payload.Error
	}
	return attrs
}

// extractContentText extracts text from MCP content array
func extractContentText(content []mcp.Content) string {
	var parts []string
	for _, c := range content {
		switch v := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, toolshared.SanitizeToolLLMContent(v.Text))
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[Image: %s]", normalizedMIMEType(v.MIMEType)))
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[Audio: %s]", normalizedMIMEType(v.MIMEType)))
		case *mcp.ResourceLink:
			parts = append(parts, summarizeResourceLink(v))
		case *mcp.EmbeddedResource:
			parts = append(parts, summarizeEmbeddedResource(v))
		default:
			// For other content types, use string representation
			parts = append(parts, fmt.Sprintf("[Content: %T]", v))
		}
	}
	return toolshared.SanitizeToolLLMContent(strings.Join(parts, "\n"))
}

func (t *MCPTool) normalizeResultContent(ctx context.Context, content []mcp.Content) *toolshared.ToolResult {
	llmParts := make([]string, 0, len(content))
	rawTextParts := make([]string, 0, len(content))
	mediaRefs := make([]string, 0, len(content))

	for _, c := range content {
		switch v := c.(type) {
		case *mcp.TextContent:
			rawText := strings.TrimSpace(v.Text)
			if rawText != "" {
				rawTextParts = append(rawTextParts, rawText)
			}
			safeText := strings.TrimSpace(toolshared.SanitizeToolLLMContent(v.Text))
			if safeText != "" {
				llmParts = append(llmParts, safeText)
			}
		case *mcp.ImageContent:
			ref, note := t.storeBinaryContent(
				ctx,
				"image",
				normalizedMIMEType(v.MIMEType),
				v.Data,
				v.Annotations,
			)
			if ref != "" {
				mediaRefs = append(mediaRefs, ref)
			}
			if note != "" {
				llmParts = append(llmParts, note)
			}
		case *mcp.AudioContent:
			ref, note := t.storeBinaryContent(
				ctx,
				"audio",
				normalizedMIMEType(v.MIMEType),
				v.Data,
				v.Annotations,
			)
			if ref != "" {
				mediaRefs = append(mediaRefs, ref)
			}
			if note != "" {
				llmParts = append(llmParts, note)
			}
		case *mcp.ResourceLink:
			llmParts = append(llmParts, summarizeResourceLink(v))
		case *mcp.EmbeddedResource:
			ref, note, rawText := t.storeEmbeddedResource(ctx, v)
			if ref != "" {
				mediaRefs = append(mediaRefs, ref)
			}
			if rawText != "" {
				rawTextParts = append(rawTextParts, rawText)
			}
			if note != "" {
				llmParts = append(llmParts, note)
			}
		default:
			llmParts = append(llmParts, fmt.Sprintf("[MCP returned unsupported content type %T]", v))
		}
	}

	forLLM := strings.Join(compactStrings(llmParts), "\n")
	rawText := strings.Join(compactStrings(rawTextParts), "\n")
	if artifactResult := t.persistLargeTextArtifact(rawText, forLLM); artifactResult != nil {
		artifactResult.Media = mediaRefs
		return artifactResult
	}

	return &toolshared.ToolResult{
		ForLLM:          forLLM,
		Media:           mediaRefs,
		UntrustedSource: security.SourceAPI,
	}
}

// Model-facing notes for an oversized MCP text result: the text above stays a
// bounded head+tail window, and the note says where the full payload lives (or
// why it is unavailable).
const (
	mcpArtifactSavedNote = "[The full MCP text is saved as a local artifact (path listed below) — " +
		"use read_file (offset/length) to read more.]"
	mcpArtifactFailedNote = "[MCP artifact persistence failed; showing a bounded head+tail view.]"
)

// mcpTextResultMessage renders the model-facing text for an oversized MCP text
// result: the sanitized inline text (llmText) cut to a 40% head / 60% tail
// window at the configured inline limit — the notice carries the omission
// counts when it cuts — followed by a one-line note about the full payload.
func mcpTextResultMessage(llmText string, limit int, note string) string {
	body := strings.TrimSpace(llmText)
	if body != "" {
		body, _ = textutil.TruncateHeadTailLabel(body, limit, "MCP RESULT")
	}
	if body == "" {
		return note
	}
	return body + "\n\n" + note
}

// mcpSanitizedStandInMessage reports whether text is one of the sanitizer's
// stand-in notices for large inline data, as opposed to the server's own
// payload. A stand-in must never be unwrapped: the envelope around it is not
// what the server delivered.
func mcpSanitizedStandInMessage(text string) bool {
	return text == toolshared.LargeBase64OmittedMessage ||
		text == toolshared.InlineMediaOmittedMessage
}

// persistLargeTextArtifact persists an oversized MCP text payload to a workspace
// artifact and returns the model-facing replacement result: a bounded head+tail
// window of the sanitized text plus the artifact path. The full payload — the
// raw text, or the pageable text for a recognized JSON payload — is what lands
// on disk, so the window costs no cargo. Returns nil when the text fits, is
// empty, or no workspace is configured.
//
// A recognizable JSON text payload ({"result": <text>, ...}, see
// toolshared.PageableMCPServerText) is unwrapped before the write: servers
// commonly deliver one minified JSON document, and storing it verbatim would
// put the whole payload on ONE line with escaped newlines, so the read_file /
// search_files pagination the artifact note recommends could not page it.
// Siblings embedded in that text object survive in a <mcp-result-metadata>
// block; the protocol-level structuredContent and _meta fields of
// mcp.CallToolResult are separate from the text and are not included by this
// rewrite. The size decision stays on the raw text, which is what would have
// cost context.
func (t *MCPTool) persistLargeTextArtifact(text, llmText string) *toolshared.ToolResult {
	text = strings.TrimSpace(text)
	limit := t.maxInlineTextRunes
	if limit <= 0 {
		limit = maxMCPInlineTextRunes
	}
	size := utf8.RuneCountInString(text)
	if text == "" || size <= limit || t.workspace == "" {
		return nil
	}

	// The sanitized view can be a stand-in (for example the large-base64
	// notice); never unwrap the payload around it. The artifact keeps the raw
	// payload when the view is a stand-in; otherwise it stores pageable text.
	persistedText := text
	if !mcpSanitizedStandInMessage(strings.TrimSpace(llmText)) {
		persistedText = toolshared.PageableMCPServerText(text)
	}
	if persistedText != text && utf8.RuneCountInString(persistedText) <= limit {
		// Unwrapping, not truncation, brought the payload back under the MCP
		// budget: keep it whole inline and skip the artifact. Sanitize the raw
		// text view because llmText reflects the envelope, not this rewrite.
		return &toolshared.ToolResult{
			ForLLM:          toolshared.SanitizeToolLLMContent(persistedText),
			UntrustedSource: security.SourceAPI,
		}
	}

	dir := filepath.Join(t.workspace, ".artifacts", "mcp")

	pattern := fmt.Sprintf(
		"%s_%s_*.txt",
		toolshared.SanitizeIdentifierComponent(t.serverName),
		toolshared.SanitizeIdentifierComponent(t.tool.Name),
	)
	storedText := persistedText
	if t.markUntrusted {
		// Store the raw payload with a provenance marker; read_file wraps
		// every page once at the model boundary instead of wrapping at both
		// persist and read time.
		storedText = security.ExternalArtifactMarker + persistedText
	}
	path, err := toolshared.PersistTextArtifact(dir, pattern, storedText)
	if err != nil {
		return t.largeTextArtifactFallback(largeTextArtifactFallbackInput{
			rawText:       text,
			persistedText: storedText,
			llmText:       llmText,
			limit:         limit,
			err:           err,
		})
	}

	return &toolshared.ToolResult{
		ForLLM:             mcpTextResultMessage(llmText, limit, mcpArtifactSavedNote),
		ArtifactTags:       []string{"[file:" + path + "]"},
		LargeResultSpilled: true,
		UntrustedSource:    security.SourceAPI,
	}
}

// largeTextArtifactFallbackInput groups the three text views involved in the
// fallback so callers cannot transpose them: rawText drives the log and size,
// persistedText is handed to the generic spill, and llmText is the sanitized
// view kept inline.
type largeTextArtifactFallbackInput struct {
	rawText       string
	persistedText string
	llmText       string
	limit         int
	err           error
}

// largeTextArtifactFallback keeps the bounded window inline, logs the failure,
// and hands the full payload to the generic large-result spill under its own
// artifact directory, so an unwritable .artifacts/mcp does not lose the text.
// For an unwrapped envelope, the pageable text is handed over rather than the
// JSON envelope, so the fallback artifact stays pageable too.
func (t *MCPTool) largeTextArtifactFallback(in largeTextArtifactFallbackInput) *toolshared.ToolResult {
	size := utf8.RuneCountInString(in.rawText)
	logger.WarnCF("tool", "Failed to persist large MCP text artifact", map[string]any{
		"server": t.serverName,
		"tool":   t.tool.Name,
		"chars":  size,
		"error":  in.err.Error(),
	})
	// Keep the bounded head+tail view inline and hand the full payload to the
	// generic large-result spill: it persists under a different artifact
	// directory, so an unwritable .artifacts/mcp does not lose the text. If the
	// spill cannot persist either, the bounded view above is what remains.
	return &toolshared.ToolResult{
		ForLLM:          mcpTextResultMessage(in.llmText, in.limit, mcpArtifactFailedNote),
		FullText:        in.persistedText,
		UntrustedSource: security.SourceAPI,
	}
}

func (t *MCPTool) storeEmbeddedResource(ctx context.Context, content *mcp.EmbeddedResource) (string, string, string) {
	if content == nil || content.Resource == nil {
		return "", "[MCP returned an embedded resource without data.]", ""
	}

	resource := content.Resource
	if len(resource.Blob) > 0 {
		ref, note := t.storeBinaryContent(
			ctx,
			"resource",
			normalizedMIMEType(resource.MIMEType),
			resource.Blob,
			content.Annotations,
		)
		return ref, note, ""
	}

	rawText := strings.TrimSpace(resource.Text)
	if rawText != "" {
		return "", toolshared.SanitizeToolLLMContent(resource.Text), rawText
	}

	return "", summarizeEmbeddedResource(content), ""
}

func (t *MCPTool) storeBinaryContent(
	ctx context.Context,
	kind string,
	mimeType string,
	data []byte,
	annotations *mcp.Annotations,
) (string, string) {
	if len(data) == 0 {
		return "", fmt.Sprintf("[MCP returned %s content (%s) but it was empty.]", kind, mimeType)
	}
	if !annotationsAllowUser(annotations) {
		return "", fmt.Sprintf(
			"[MCP returned %s content (%s) for non-user audience; omitted from model context.]",
			kind,
			mimeType,
		)
	}
	if t.mediaStore == nil {
		return "", fmt.Sprintf(
			"[MCP returned %s content (%s); omitted from model context because media delivery is unavailable.]",
			kind,
			mimeType,
		)
	}

	channel := toolshared.ToolChannel(ctx)
	chatID := toolshared.ToolChatID(ctx)
	if channel == "" || chatID == "" {
		return "", fmt.Sprintf(
			"[MCP returned %s content (%s); omitted from model context because no target chat was available.]",
			kind,
			mimeType,
		)
	}

	sanitizedServer := toolshared.SanitizeIdentifierComponent(t.serverName)
	sanitizedTool := toolshared.SanitizeIdentifierComponent(t.tool.Name)
	ref, err := toolshared.StoreTempMedia(toolshared.StoreTempMediaInput{
		Store:      t.mediaStore,
		Data:       data,
		MIMEType:   mimeType,
		TempPrefix: "mcp-",
		Filename: fmt.Sprintf(
			"%s_%s%s",
			sanitizedServer,
			sanitizedTool,
			toolshared.ExtensionForMIMEType(mimeType),
		),
		Source: fmt.Sprintf("tool:mcp:%s:%s", sanitizedServer, sanitizedTool),
		Scope: fmt.Sprintf(
			"tool:mcp:%s:%s:%s:%d",
			sanitizedServer,
			channel,
			chatID,
			time.Now().UnixNano(),
		),
	})
	if err != nil {
		if errors.Is(err, toolshared.ErrMediaStoreRegistration) {
			return "", fmt.Sprintf(
				"[MCP returned %s content (%s) but it could not be registered as media.]",
				kind,
				mimeType,
			)
		}
		return "", fmt.Sprintf("[MCP returned %s content (%s) but it could not be stored.]", kind, mimeType)
	}

	return ref, fmt.Sprintf(
		"[MCP returned %s content (%s); omitted from model context and stored as a local media artifact.]",
		kind,
		mimeType,
	)
}

func summarizeResourceLink(content *mcp.ResourceLink) string {
	if content == nil {
		return "[MCP returned an empty resource link.]"
	}

	parts := []string{"[MCP returned resource link"}
	if content.Name != "" {
		parts = append(parts, fmt.Sprintf("name=%q", content.Name))
	}
	if content.URI != "" {
		parts = append(parts, fmt.Sprintf("uri=%q", content.URI))
	}
	if content.MIMEType != "" {
		parts = append(parts, fmt.Sprintf("mime=%q", content.MIMEType))
	}
	if content.Description != "" {
		desc := strings.TrimSpace(content.Description)
		if len(desc) > 200 {
			desc = textutil.TruncateBytes(desc, 200) + "..."
		}
		parts = append(parts, fmt.Sprintf("description=%q", desc))
	}
	return strings.Join(parts, ", ") + "]"
}

func summarizeEmbeddedResource(content *mcp.EmbeddedResource) string {
	if content == nil || content.Resource == nil {
		return "[MCP returned an embedded resource.]"
	}

	resource := content.Resource
	if resource.URI != "" {
		return fmt.Sprintf(
			"[MCP returned embedded resource %q (%s).]",
			resource.URI,
			normalizedMIMEType(resource.MIMEType),
		)
	}
	return fmt.Sprintf("[MCP returned embedded resource (%s).]", normalizedMIMEType(resource.MIMEType))
}

func annotationsAllowUser(annotations *mcp.Annotations) bool {
	if annotations == nil || len(annotations.Audience) == 0 {
		return true
	}
	for _, audience := range annotations.Audience {
		if strings.EqualFold(string(audience), "user") {
			return true
		}
	}
	return false
}

func normalizedMIMEType(mimeType string) string {
	if strings.TrimSpace(mimeType) == "" {
		return "application/octet-stream"
	}
	return mimeType
}

func compactStrings(parts []string) []string {
	compact := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) == "" {
			continue
		}
		compact = append(compact, part)
	}
	return compact
}
