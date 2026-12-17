package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

const (
	metadataKeyApprovalKind   = "approval_kind"
	metadataKeyApprovalServer = "approval_server"
	metadataKeyApprovalFields = "approval_fields"

	approvalKindMCPElicitation = "mcp_elicitation"

	maxMCPElicitationFields       = 32
	maxMCPElicitationFieldValue   = 4000
	maxMCPElicitationPayloadBytes = 32 * 1024
	maxMCPElicitationPromptRunes  = 1500
)

type elicitationFieldSpec struct {
	Name        string
	Title       string
	Description string
	Type        string
	Required    bool
	Enum        []string
	Default     any
}

type pendingMCPElicitation struct {
	origin   bus.InboundContext
	server   string
	mode     string
	fields   []elicitationFieldSpec
	decision chan mcp.ElicitationResult
	expires  time.Time
}

// handleMCPElicitation forwards a server input request to the originating
// user. When no interactive origin exists (cron, heartbeat, headless CLI,
// stopped channel) it declines immediately.
func (al *AgentLoop) handleMCPElicitation(
	ctx context.Context,
	req mcp.ElicitationRequest,
) (mcp.ElicitationResult, error) {
	decline := mcp.ElicitationResult{Action: "decline"}
	if al == nil {
		return decline, nil
	}
	origin := toolshared.ToolInboundOrigin(ctx)
	if !al.mcpElicitationInteractive(origin) {
		return decline, nil
	}

	timeout := time.Duration(config.DefaultMCPElicitationTimeoutSeconds) * time.Second
	if cfg := al.GetConfig(); cfg != nil {
		timeout = time.Duration(cfg.Tools.MCP.GetElicitationTimeoutSeconds()) * time.Second
	}
	if timeout <= 0 {
		timeout = time.Duration(config.DefaultMCPElicitationTimeoutSeconds) * time.Second
	}
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if waitCtx.Err() != nil {
		return decline, nil
	}

	fields := sanitizeElicitationFields(req.Fields)
	var nonce [execApprovalTokenBytes]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return decline, nil
	}
	token := hex.EncodeToString(nonce[:])
	deadline := time.Now().Add(timeout)

	pending := &pendingMCPElicitation{
		origin:   *origin,
		server:   req.Server,
		mode:     req.Mode,
		fields:   fields,
		decision: make(chan mcp.ElicitationResult, 1),
		expires:  deadline,
	}
	al.pendingMCPElicitations.Store(token, pending)
	defer al.pendingMCPElicitations.Delete(token)

	message := formatMCPElicitationPrompt(req, fields, token, timeout)
	outboundCtx := outboundContextFromInbound(
		origin, origin.Channel, origin.ChatID, origin.MessageID,
	)
	if outboundCtx.Raw == nil {
		outboundCtx.Raw = make(map[string]string, 8)
	}
	outboundCtx.Raw[metadataKeyMessageKind] = messageKindApproval
	outboundCtx.Raw[metadataKeyApprovalToken] = token
	outboundCtx.Raw[metadataKeyApprovalCommand] = formatMCPElicitationCard(req, fields)
	reasonText := fmt.Sprintf("MCP server %q requests input", cleanMCPElicitationDisplay(req.Server, 128))
	if reqMessage := cleanMCPElicitationDisplay(req.Message, maxMCPElicitationPromptRunes); reqMessage != "" {
		reasonText += ": " + reqMessage
	}
	outboundCtx.Raw[metadataKeyApprovalReason] = reasonText
	outboundCtx.Raw[metadataKeyApprovalExpires] = strconv.FormatInt(deadline.UnixMilli(), 10)
	outboundCtx.Raw[metadataKeyApprovalKind] = approvalKindMCPElicitation
	outboundCtx.Raw[metadataKeyApprovalServer] = req.Server
	if encodedFields, err := json.Marshal(fieldsToPayload(fields)); err == nil {
		outboundCtx.Raw[metadataKeyApprovalFields] = string(encodedFields)
	}

	sendCtx, sendCancel := context.WithTimeout(waitCtx, 5*time.Second)
	err := al.channelManager.SendMessage(sendCtx, bus.OutboundMessage{
		Context:    outboundCtx,
		AgentID:    toolshared.ToolAgentID(ctx),
		SessionKey: toolshared.ToolSessionKey(ctx),
		Content:    message,
	})
	sendCancel()
	if err != nil {
		logger.WarnCF("agent", "Failed to deliver MCP elicitation prompt", map[string]any{
			"server":  req.Server,
			"channel": origin.Channel,
			"error":   err.Error(),
		})
		return decline, nil
	}

	select {
	case result := <-pending.decision:
		return result, nil
	case <-waitCtx.Done():
		select {
		case result := <-pending.decision:
			return result, nil
		default:
		}
		al.sendExecApprovalReply(
			context.WithoutCancel(ctx),
			*origin,
			fmt.Sprintf("MCP input request %s expired; the request was declined.", token),
		)
		return decline, nil
	}
}

func (al *AgentLoop) mcpElicitationInteractive(origin *bus.InboundContext) bool {
	if al == nil || !al.running.Load() || al.channelManager == nil || origin == nil {
		return false
	}
	if origin.Channel == "" || origin.ChatID == "" || origin.SenderID == "" {
		return false
	}
	if origin.Channel == "system" || constants.IsInternalChannel(origin.Channel) {
		return false
	}
	if isAutomatedExecSender(origin.SenderID) {
		return false
	}
	channel, ok := al.channelManager.GetChannel(origin.Channel)
	return ok && channel != nil && channel.IsRunning()
}

func sanitizeElicitationFields(input []mcp.ElicitationField) []elicitationFieldSpec {
	if len(input) == 0 {
		return nil
	}
	if len(input) > maxMCPElicitationFields {
		input = input[:maxMCPElicitationFields]
	}
	seen := make(map[string]struct{}, len(input))
	out := make([]elicitationFieldSpec, 0, len(input))
	for _, field := range input {
		name := strings.TrimSpace(field.Name)
		if name == "" || len(name) > 64 {
			continue
		}
		if _, exists := seen[name]; exists {
			continue
		}
		seen[name] = struct{}{}
		fieldType := strings.ToLower(strings.TrimSpace(field.Type))
		switch fieldType {
		case "string", "number", "integer", "boolean", "array":
		default:
			fieldType = "string"
		}
		spec := elicitationFieldSpec{
			Name:        name,
			Title:       cleanMCPElicitationDisplay(field.Title, 128),
			Description: cleanMCPElicitationDisplay(field.Description, 512),
			Type:        fieldType,
			Required:    field.Required,
		}
		if len(field.Enum) > maxMCPElicitationFields {
			spec.Enum = append([]string(nil), field.Enum[:maxMCPElicitationFields]...)
		} else {
			spec.Enum = append([]string(nil), field.Enum...)
		}
		for i, value := range spec.Enum {
			spec.Enum[i] = cleanMCPElicitationDisplay(value, 128)
		}
		spec.Default = cloneElicitationDefault(field.Default)
		out = append(out, spec)
	}
	return out
}

func cloneElicitationDefault(value any) any {
	if value == nil {
		return nil
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var cloned any
	if json.Unmarshal(raw, &cloned) != nil {
		return nil
	}
	return cloned
}

func cleanMCPElicitationDisplay(value string, maxRunes int) string {
	value = utils.SanitizeMessageContent(strings.TrimSpace(value))
	if maxRunes > 0 && utf8.RuneCountInString(value) > maxRunes {
		value = textutil.TruncateRunes(value, maxRunes)
	}
	return value
}

type elicitationFieldPayload struct {
	Name        string   `json:"name"`
	Title       string   `json:"title,omitempty"`
	Description string   `json:"description,omitempty"`
	Type        string   `json:"type,omitempty"`
	Required    bool     `json:"required,omitempty"`
	Enum        []string `json:"enum,omitempty"`
	Default     any      `json:"default,omitempty"`
}

func fieldsToPayload(fields []elicitationFieldSpec) []elicitationFieldPayload {
	out := make([]elicitationFieldPayload, 0, len(fields))
	for _, field := range fields {
		out = append(out, elicitationFieldPayload{
			Name:        field.Name,
			Title:       field.Title,
			Description: field.Description,
			Type:        field.Type,
			Required:    field.Required,
			Enum:        field.Enum,
			Default:     field.Default,
		})
	}
	return out
}

func formatMCPElicitationPrompt(
	req mcp.ElicitationRequest,
	fields []elicitationFieldSpec,
	token string,
	timeout time.Duration,
) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Approval required: MCP server %q requests input.\n", cleanMCPElicitationDisplay(req.Server, 128))
	if message := cleanMCPElicitationDisplay(req.Message, maxMCPElicitationPromptRunes); message != "" {
		fmt.Fprintf(&b, "Message: %s\n", message)
	}
	if req.Mode == "url" && strings.TrimSpace(req.URL) != "" {
		fmt.Fprintf(&b, "Open this URL and complete the interaction:\n%s\n", cleanMCPElicitationDisplay(req.URL, 2048))
	}
	if len(fields) > 0 {
		b.WriteString("Fields:\n")
		for _, field := range fields {
			fmt.Fprintf(&b, "- `%s` (%s", field.Name, field.Type)
			if field.Required {
				b.WriteString(", required")
			}
			b.WriteString(")")
			label := field.Title
			if label == "" {
				label = field.Description
			} else if field.Description != "" {
				label = label + ": " + field.Description
			}
			if label != "" {
				b.WriteString(": " + cleanMCPElicitationDisplay(label, 512))
			}
			if len(field.Enum) > 0 {
				b.WriteString(" [choices: " + strings.Join(field.Enum, ", ") + "]")
			}
			if field.Default != nil {
				if encoded, err := json.Marshal(field.Default); err == nil {
					b.WriteString(" [default: " + textutil.TruncateRunes(string(encoded), 128) + "]")
				}
			}
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n")
	if len(fields) > 0 {
		b.WriteString("Reply with one `field=value` line per field, then `approve " + token + "`; ")
	} else {
		b.WriteString("Reply `approve " + token + "` to accept; ")
	}
	b.WriteString("reply `deny " + token + "` to decline. This request expires in " +
		timeout.Round(time.Second).String() + ".")
	return b.String()
}

func formatMCPElicitationCard(req mcp.ElicitationRequest, fields []elicitationFieldSpec) string {
	if len(fields) == 0 {
		if req.Mode == "url" && strings.TrimSpace(req.URL) != "" {
			return cleanMCPElicitationDisplay(req.URL, 2048)
		}
		return cleanMCPElicitationDisplay(req.Message, maxMCPElicitationPromptRunes)
	}
	var b strings.Builder
	if message := cleanMCPElicitationDisplay(req.Message, maxMCPElicitationPromptRunes); message != "" {
		b.WriteString(message)
		b.WriteString("\n\n")
	}
	for _, field := range fields {
		fmt.Fprintf(&b, "%s (%s", field.Name, field.Type)
		if field.Required {
			b.WriteString(", required")
		}
		b.WriteString(")")
		if info := field.Description; info != "" {
			b.WriteString(": " + info)
		} else if field.Title != "" {
			b.WriteString(": " + field.Title)
		}
		if len(field.Enum) > 0 {
			b.WriteString(" [" + strings.Join(field.Enum, ", ") + "]")
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

// handleMCPElicitationReply validates a user's answer and wakes the waiting
// handler. Invalid input keeps the request pending so the user can retry.
func (al *AgentLoop) handleMCPElicitationReply(
	ctx context.Context,
	origin bus.InboundContext,
	token, action, payload string,
) (handled bool, response string) {
	value, ok := al.pendingMCPElicitations.Load(token)
	if !ok {
		return false, ""
	}
	pending, _ := value.(*pendingMCPElicitation)
	if pending == nil {
		al.pendingMCPElicitations.Delete(token)
		return true, "No pending approval for that token."
	}
	unexpired := time.Now().Before(pending.expires)
	switch {
	case !unexpired:
		return true, "That approval request has expired."
	case !sameExecRequester(pending.origin, origin):
		return true, "Only the requesting user can answer this approval."
	}

	if action == "deny" {
		if _, loaded := al.pendingMCPElicitations.LoadAndDelete(token); loaded {
			pending.decision <- mcp.ElicitationResult{Action: "decline"}
			logger.InfoCF("agent", "MCP elicitation declined", map[string]any{
				"server":   pending.server,
				"channel":  origin.Channel,
				"approved": false,
			})
		}
		return true, "Approval response received."
	}

	content, err := parseElicitationReplyContent(payload, pending.fields)
	if err != nil {
		return true, fmt.Sprintf(
			"Invalid input for MCP request %s: %v. Reply with one `field=value` line per field and the `approve %s` line.",
			token,
			err,
			token,
		)
	}
	if _, loaded := al.pendingMCPElicitations.LoadAndDelete(token); loaded {
		pending.decision <- mcp.ElicitationResult{Action: "accept", Content: content}
		logger.InfoCF("agent", "MCP elicitation answered", map[string]any{
			"server":   pending.server,
			"channel":  origin.Channel,
			"approved": true,
		})
	}
	return true, "Approval response received."
}

func parseElicitationReplyContent(payload string, fields []elicitationFieldSpec) (map[string]any, error) {
	payload = strings.TrimSpace(payload)
	if len(payload) > maxMCPElicitationPayloadBytes {
		return nil, fmt.Errorf("input is too large")
	}
	raw := map[string]any{}
	if payload != "" {
		if strings.HasPrefix(payload, "{") {
			if err := json.Unmarshal([]byte(payload), &raw); err != nil {
				return nil, fmt.Errorf("invalid JSON input")
			}
			if raw == nil {
				raw = map[string]any{}
			}
		} else {
			for _, line := range strings.Split(payload, "\n") {
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				key, value, found := strings.Cut(line, "=")
				if !found {
					return nil, fmt.Errorf("expected key=value, got %q", textutil.TruncateRunes(line, 80))
				}
				key = strings.TrimSpace(key)
				if key == "" {
					return nil, fmt.Errorf("empty field name")
				}
				if _, duplicate := raw[key]; duplicate {
					return nil, fmt.Errorf("field %q is specified more than once", key)
				}
				value = strings.TrimSpace(value)
				if len(value) >= 2 {
					if (value[0] == '"' && value[len(value)-1] == '"') ||
						(value[0] == '\'' && value[len(value)-1] == '\'') {
						value = value[1 : len(value)-1]
					}
				}
				raw[key] = value
			}
		}
	}
	if len(fields) == 0 {
		if len(raw) > 0 {
			return nil, fmt.Errorf("this request accepts no fields")
		}
		return map[string]any{}, nil
	}
	byName := make(map[string]elicitationFieldSpec, len(fields))
	for _, field := range fields {
		byName[field.Name] = field
	}
	content := make(map[string]any, len(fields))
	for name, value := range raw {
		field, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("unknown field %q", textutil.TruncateRunes(name, 80))
		}
		coerced, err := coerceElicitationValue(field, value)
		if err != nil {
			return nil, err
		}
		content[name] = coerced
	}
	for _, field := range fields {
		if _, ok := content[field.Name]; ok {
			continue
		}
		if field.Default != nil {
			coerced, err := coerceElicitationValue(field, field.Default)
			if err != nil {
				return nil, fmt.Errorf("invalid default for %s", field.Name)
			}
			content[field.Name] = coerced
		}
	}
	var missing []string
	for _, field := range fields {
		if _, ok := content[field.Name]; field.Required && !ok {
			missing = append(missing, field.Name)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing required field(s): %s", strings.Join(missing, ", "))
	}
	return content, nil
}

func coerceElicitationValue(field elicitationFieldSpec, value any) (any, error) {
	switch field.Type {
	case "string":
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("field %s must be a string", field.Name)
		}
		if utf8.RuneCountInString(text) > maxMCPElicitationFieldValue {
			return nil, fmt.Errorf("field %s is too long", field.Name)
		}
		if len(field.Enum) > 0 && !containsString(field.Enum, text) {
			return nil, fmt.Errorf("field %s must be one of: %s", field.Name, strings.Join(field.Enum, ", "))
		}
		return text, nil
	case "number":
		number, err := elicitationNumber(value)
		if err != nil {
			return nil, fmt.Errorf("field %s must be a number", field.Name)
		}
		return number, nil
	case "integer":
		number, err := elicitationNumber(value)
		if err != nil || math.Trunc(number) != number {
			return nil, fmt.Errorf("field %s must be an integer", field.Name)
		}
		return int64(number), nil
	case "boolean":
		switch typed := value.(type) {
		case bool:
			return typed, nil
		case string:
			switch strings.ToLower(strings.TrimSpace(typed)) {
			case "true", "yes", "1":
				return true, nil
			case "false", "no", "0":
				return false, nil
			}
		}
		return nil, fmt.Errorf("field %s must be true or false", field.Name)
	case "array":
		var items []string
		switch typed := value.(type) {
		case []any:
			for _, item := range typed {
				text, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("field %s must be an array of strings", field.Name)
				}
				items = append(items, text)
			}
		case []string:
			items = append(items, typed...)
		case string:
			if strings.TrimSpace(typed) != "" {
				for _, part := range strings.Split(typed, ",") {
					items = append(items, strings.TrimSpace(part))
				}
			}
		default:
			return nil, fmt.Errorf("field %s must be an array", field.Name)
		}
		if len(items) > maxMCPElicitationFields {
			return nil, fmt.Errorf("field %s has too many values", field.Name)
		}
		out := make([]any, 0, len(items))
		for _, item := range items {
			if utf8.RuneCountInString(item) > maxMCPElicitationFieldValue {
				return nil, fmt.Errorf("field %s has a value that is too long", field.Name)
			}
			if len(field.Enum) > 0 && !containsString(field.Enum, item) {
				return nil, fmt.Errorf(
					"field %s contains a value not in: %s",
					field.Name,
					strings.Join(field.Enum, ", "),
				)
			}
			out = append(out, item)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("field %s has an unsupported type", field.Name)
	}
}

func elicitationNumber(value any) (float64, error) {
	var number float64
	switch typed := value.(type) {
	case float64:
		number = typed
	case float32:
		number = float64(typed)
	case int:
		number = float64(typed)
	case int64:
		number = float64(typed)
	case json.Number:
		parsed, err := typed.Float64()
		if err != nil {
			return 0, err
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		if err != nil {
			return 0, err
		}
		number = parsed
	default:
		return 0, fmt.Errorf("not a number")
	}
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return 0, fmt.Errorf("not a finite number")
	}
	return number, nil
}

func containsString(values []string, candidate string) bool {
	for _, value := range values {
		if value == candidate {
			return true
		}
	}
	return false
}
