package commands

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// ExportFormat is the serialization format used by /export.
type ExportFormat string

const (
	ExportFormatMarkdown ExportFormat = "markdown"
	ExportFormatJSON     ExportFormat = "json"
)

// ExportOptions configures how a conversation export is rendered.
// The zero value uses Markdown and includes tool calls and tool results,
// matching the default behavior of /export.
type ExportOptions struct {
	Format       ExportFormat
	ExcludeTools bool
	SessionKey   string
	ExportedAt   time.Time
}

// ExportResult is a rendered conversation export ready to be returned inline
// or delivered as a file.
type ExportResult struct {
	Filename    string
	ContentType string
	Content     []byte
}

// BuildExport renders messages according to opts.
func BuildExport(messages []providers.Message, opts ExportOptions) (ExportResult, error) {
	if opts.Format == "" {
		opts.Format = ExportFormatMarkdown
	}
	if opts.ExportedAt.IsZero() {
		opts.ExportedAt = time.Now().UTC()
	} else {
		opts.ExportedAt = opts.ExportedAt.UTC()
	}

	switch opts.Format {
	case ExportFormatMarkdown:
		return ExportResult{
			Filename:    exportFilename(ExportFormatMarkdown, opts.ExportedAt),
			ContentType: "text/markdown; charset=utf-8",
			Content:     []byte(FormatConversationMarkdown(messages, opts)),
		}, nil
	case ExportFormatJSON:
		content, err := FormatConversationJSON(messages, opts)
		if err != nil {
			return ExportResult{}, err
		}
		return ExportResult{
			Filename:    exportFilename(ExportFormatJSON, opts.ExportedAt),
			ContentType: "application/json; charset=utf-8",
			Content:     content,
		}, nil
	default:
		return ExportResult{}, fmt.Errorf("unsupported export format %q", opts.Format)
	}
}

// FilterExportMessages removes tool calls and tool result messages when
// includeTools is false. The input slice is never modified.
func FilterExportMessages(messages []providers.Message, includeTools bool) []providers.Message {
	if includeTools {
		return messages
	}

	filtered := make([]providers.Message, 0, len(messages))
	for _, msg := range messages {
		if msg.Role == "tool" {
			continue
		}
		msg.ToolCalls = nil
		msg.ToolCallID = ""
		if msg.Role == "assistant" &&
			strings.TrimSpace(msg.Content) == "" &&
			len(msg.Media) == 0 &&
			len(msg.Attachments) == 0 {
			continue
		}
		filtered = append(filtered, msg)
	}
	return filtered
}

// FormatConversationMarkdown renders the conversation as a Markdown document.
func FormatConversationMarkdown(messages []providers.Message, opts ExportOptions) string {
	if opts.ExportedAt.IsZero() {
		opts.ExportedAt = time.Now().UTC()
	}
	includeTools := !opts.ExcludeTools
	exported := FilterExportMessages(messages, includeTools)

	var b strings.Builder
	b.WriteString("# Conversation Export\n\n")
	if key := strings.TrimSpace(opts.SessionKey); key != "" {
		fmt.Fprintf(&b, "- Session: `%s`\n", key)
	}
	fmt.Fprintf(&b, "- Exported: %s\n", opts.ExportedAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "- Messages: %d\n", len(exported))
	if !includeTools {
		b.WriteString("- Tool usage: excluded\n")
	}
	b.WriteString("\n")

	toolNames := make(map[string]string)
	if includeTools {
		for _, msg := range messages {
			for _, tc := range msg.ToolCalls {
				if id := strings.TrimSpace(tc.ID); id != "" {
					toolNames[id] = toolCallName(tc)
				}
			}
		}
	}

	for _, msg := range exported {
		switch msg.Role {
		case "tool":
			writeMarkdownToolResult(&b, msg, toolNames)
		case "assistant":
			writeMarkdownAssistantMessage(&b, msg, includeTools)
		default:
			writeMarkdownMessage(&b, markdownRoleTitle(msg.Role), msg)
		}
	}
	return b.String()
}

// FormatConversationJSON renders the conversation as an indented JSON document
// that preserves every persisted message field, including tool calls and
// per-message usage.
func FormatConversationJSON(messages []providers.Message, opts ExportOptions) ([]byte, error) {
	if opts.ExportedAt.IsZero() {
		opts.ExportedAt = time.Now().UTC()
	}
	includeTools := !opts.ExcludeTools
	exported := FilterExportMessages(messages, includeTools)

	document := struct {
		Version      int                 `json:"version"`
		SessionKey   string              `json:"session_key,omitempty"`
		ExportedAt   string              `json:"exported_at"`
		IncludeTools bool                `json:"include_tools"`
		MessageCount int                 `json:"message_count"`
		Messages     []providers.Message `json:"messages"`
	}{
		Version:      1,
		SessionKey:   strings.TrimSpace(opts.SessionKey),
		ExportedAt:   opts.ExportedAt.UTC().Format(time.RFC3339),
		IncludeTools: includeTools,
		MessageCount: len(exported),
		Messages:     exported,
	}

	data, err := json.MarshalIndent(document, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode conversation export: %w", err)
	}
	return append(data, '\n'), nil
}

func exportFilename(format ExportFormat, at time.Time) string {
	ext := "md"
	if format == ExportFormatJSON {
		ext = "json"
	}
	return fmt.Sprintf("conversation-%s.%s", at.UTC().Format("20060102-150405"), ext)
}

func markdownRoleTitle(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "User"
	case "assistant":
		return "Assistant"
	case "system":
		return "System"
	case "":
		return "Message"
	default:
		return role
	}
}

func writeMarkdownMessage(b *strings.Builder, title string, msg providers.Message) {
	content := strings.TrimSpace(msg.Content)
	attachments := markdownAttachments(msg)
	if content == "" && attachments == "" {
		return
	}

	fmt.Fprintf(b, "## %s\n\n", title)
	writeMarkdownTimestamp(b, msg)
	writeMarkdownParagraph(b, content)
	if attachments != "" {
		b.WriteString(attachments)
		b.WriteString("\n")
	}
}

func writeMarkdownAssistantMessage(b *strings.Builder, msg providers.Message, includeTools bool) {
	content := strings.TrimSpace(msg.Content)
	attachments := markdownAttachments(msg)
	hasTools := includeTools && len(msg.ToolCalls) > 0
	if content == "" && attachments == "" && !hasTools {
		return
	}

	b.WriteString("## Assistant\n\n")
	writeMarkdownTimestamp(b, msg)
	writeMarkdownParagraph(b, content)
	if attachments != "" {
		b.WriteString(attachments)
		b.WriteString("\n")
	}
	if !hasTools {
		return
	}
	for _, tc := range msg.ToolCalls {
		writeMarkdownToolCall(b, tc)
	}
}

func writeMarkdownTimestamp(b *strings.Builder, msg providers.Message) {
	if msg.CreatedAt == nil || msg.CreatedAt.IsZero() {
		return
	}
	fmt.Fprintf(b, "_%s_\n\n", msg.CreatedAt.UTC().Format(time.RFC3339))
}

func writeMarkdownParagraph(b *strings.Builder, text string) {
	if text == "" {
		return
	}
	b.WriteString(text)
	b.WriteString("\n\n")
}

func markdownAttachments(msg providers.Message) string {
	var b strings.Builder
	for _, media := range msg.Media {
		media = strings.TrimSpace(media)
		if media == "" {
			continue
		}
		if strings.HasPrefix(media, "data:") {
			b.WriteString("- Media: (inline data)\n")
			continue
		}
		fmt.Fprintf(&b, "- Media: `%s`\n", media)
	}
	for _, attachment := range msg.Attachments {
		label := strings.TrimSpace(attachment.Filename)
		if label == "" {
			label = strings.TrimSpace(attachment.Type)
		}
		if label == "" {
			label = "attachment"
		}
		if url := strings.TrimSpace(attachment.URL); url != "" {
			fmt.Fprintf(&b, "- Attachment: [%s](%s)\n", label, url)
		} else {
			fmt.Fprintf(&b, "- Attachment: `%s`\n", label)
		}
	}
	return b.String()
}

func writeMarkdownToolCall(b *strings.Builder, tc providers.ToolCall) {
	name := toolCallName(tc)
	if name == "" {
		name = "tool"
	}
	fmt.Fprintf(b, "### Tool call: `%s`\n\n", name)
	if id := strings.TrimSpace(tc.ID); id != "" {
		fmt.Fprintf(b, "- Call ID: `%s`\n\n", id)
	}
	if args := strings.TrimSpace(toolCallArguments(tc)); args != "" {
		writeMarkdownFence(b, "json", args)
	}
}

func writeMarkdownToolResult(b *strings.Builder, msg providers.Message, toolNames map[string]string) {
	name := toolNames[strings.TrimSpace(msg.ToolCallID)]
	if name == "" {
		name = "tool"
	}
	fmt.Fprintf(b, "### Tool result: `%s`\n\n", name)
	if id := strings.TrimSpace(msg.ToolCallID); id != "" {
		fmt.Fprintf(b, "- Call ID: `%s`\n\n", id)
	}
	content := strings.TrimSpace(msg.Content)
	if content == "" {
		content = "(empty)"
	}
	writeMarkdownFence(b, "text", content)
}

func writeMarkdownFence(b *strings.Builder, language, content string) {
	content = strings.TrimRight(content, "\n")
	fence := "```"
	for strings.Contains(content, fence) {
		fence += "`"
	}
	b.WriteString(fence)
	b.WriteString(language)
	b.WriteString("\n")
	b.WriteString(content)
	b.WriteString("\n")
	b.WriteString(fence)
	b.WriteString("\n\n")
}

func toolCallName(tc providers.ToolCall) string {
	if tc.Function != nil {
		if name := strings.TrimSpace(tc.Function.Name); name != "" {
			return name
		}
	}
	return strings.TrimSpace(tc.Name)
}

func toolCallArguments(tc providers.ToolCall) string {
	if tc.Function != nil {
		if raw := strings.TrimSpace(tc.Function.Arguments); raw != "" {
			return prettyJSON(raw)
		}
	}
	if len(tc.Arguments) == 0 {
		return ""
	}
	data, err := json.MarshalIndent(tc.Arguments, "", "  ")
	if err != nil {
		return ""
	}
	return string(data)
}

func prettyJSON(raw string) string {
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return raw
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return raw
	}
	return string(data)
}
