//go:build !no_mcp

package mcp

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

const (
	maxElicitationFields       = 32
	maxElicitationEnumValues   = 32
	maxElicitationTextRunes    = 4000
	maxElicitationMessageRunes = 2000
)

type activeElicitationCall struct {
	ctx context.Context
}

// elicitationState correlates server-initiated elicitation requests with the
// tool call that is currently running on the same session, so the handler can
// reach the originating channel/chat/user. The SDK passes the connection
// context to ElicitationHandler, not the CallTool context.
type elicitationState struct {
	server  string
	handler ElicitationHandler

	mu     sync.Mutex
	active []*activeElicitationCall
}

func newElicitationState(server string, handler ElicitationHandler) *elicitationState {
	if handler == nil {
		return nil
	}
	return &elicitationState{server: server, handler: handler}
}

// begin marks a call as active and returns the release function. The most
// recently started active call is used as the elicitation origin.
func (s *elicitationState) begin(ctx context.Context) func() {
	if s == nil {
		return func() {}
	}
	call := &activeElicitationCall{ctx: ctx}
	s.mu.Lock()
	s.active = append(s.active, call)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		for i := len(s.active) - 1; i >= 0; i-- {
			if s.active[i] == call {
				s.active = append(s.active[:i], s.active[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
	}
}

func (s *elicitationState) latestContext() context.Context {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.active) - 1; i >= 0; i-- {
		if ctx := s.active[i].ctx; ctx != nil {
			return ctx
		}
	}
	return nil
}

// handle implements the SDK ElicitationHandler for one connection.
func (s *elicitationState) handle(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	decline := &mcp.ElicitResult{Action: "decline"}
	if s == nil || s.handler == nil || req == nil || req.Params == nil {
		return decline, nil
	}
	callCtx := s.latestContext()
	if callCtx == nil {
		// No tool call is responsible for this request: without an origin the
		// agent cannot ask anyone, so refuse automatically.
		callCtx = ctx
	}

	params := req.Params
	mode := strings.TrimSpace(params.Mode)
	if mode == "" {
		if params.URL != "" || params.ElicitationID != "" {
			mode = "url"
		} else {
			mode = "form"
		}
	}
	request := ElicitationRequest{
		Server:  s.server,
		Mode:    mode,
		Message: cleanElicitationText(params.Message, maxElicitationMessageRunes),
		URL:     strings.TrimSpace(params.URL),
	}
	if mode == "form" {
		request.Fields = extractElicitationFields(params.RequestedSchema)
	}

	result, err := s.handler(callCtx, request)
	if err != nil {
		logger.WarnCF("mcp", "Elicitation handler failed; declining request", map[string]any{
			"server": s.server,
			"error":  err.Error(),
		})
		return decline, nil //nolint:nilerr // decline so the server gets a valid refusal instead of a failure
	}
	switch result.Action {
	case "accept":
		content := result.Content
		if len(content) == 0 {
			content = nil
		}
		return &mcp.ElicitResult{Action: "accept", Content: content}, nil
	case "cancel":
		return &mcp.ElicitResult{Action: "cancel"}, nil
	default:
		return decline, nil
	}
}

func cleanElicitationText(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) > maxRunes {
		text = textutil.TruncateRunes(text, maxRunes)
	}
	return text
}

type elicitItemsWire struct {
	Type string `json:"type"`
	Enum []any  `json:"enum"`
}

type elicitPropertyWire struct {
	Type        string           `json:"type"`
	Title       string           `json:"title"`
	Description string           `json:"description"`
	Enum        []any            `json:"enum"`
	Default     any              `json:"default"`
	Items       *elicitItemsWire `json:"items"`
}

type elicitSchemaWire struct {
	Properties map[string]elicitPropertyWire `json:"properties"`
	Required   []string                      `json:"required"`
}

// extractElicitationFields converts the MCP flat form schema into the small
// display/validation model the agent and WebUI use. It bounds every field and
// string so an untrusted server cannot inflate the prompt or pending request.
func extractElicitationFields(schema any) []ElicitationField {
	if schema == nil {
		return nil
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil
	}
	var wire elicitSchemaWire
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Properties) == 0 {
		return nil
	}
	required := make(map[string]struct{}, len(wire.Required))
	for _, name := range wire.Required {
		required[name] = struct{}{}
	}
	names := make([]string, 0, len(wire.Properties))
	for name := range wire.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) > maxElicitationFields {
		names = names[:maxElicitationFields]
	}
	fields := make([]ElicitationField, 0, len(names))
	for _, name := range names {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		prop := wire.Properties[name]
		fieldType := strings.ToLower(strings.TrimSpace(prop.Type))
		if fieldType == "" {
			fieldType = "string"
		}
		field := ElicitationField{
			Name:        textutil.TruncateBytes(name, 64),
			Title:       cleanElicitationText(prop.Title, 128),
			Description: cleanElicitationText(prop.Description, 512),
			Type:        fieldType,
			Required:    hasString(required, name),
			Enum:        elicitationEnum(prop.Enum, prop.Items),
			Default:     boundElicitationDefault(prop.Default),
		}
		fields = append(fields, field)
	}
	return fields
}

func elicitationEnum(values []any, items *elicitItemsWire) []string {
	source := values
	if len(source) == 0 && items != nil {
		source = items.Enum
	}
	if len(source) == 0 {
		return nil
	}
	if len(source) > maxElicitationEnumValues {
		source = source[:maxElicitationEnumValues]
	}
	out := make([]string, 0, len(source))
	for _, value := range source {
		if value == nil {
			continue
		}
		var text string
		switch typed := value.(type) {
		case string:
			text = typed
		default:
			encoded, err := json.Marshal(typed)
			if err != nil {
				continue
			}
			text = string(encoded)
		}
		text = cleanElicitationText(text, 128)
		if text != "" {
			out = append(out, text)
		}
	}
	return out
}

func boundElicitationDefault(value any) any {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case string:
		return cleanElicitationText(typed, 512)
	case bool, float64, int, int64:
		return typed
	case []any:
		if len(typed) > maxElicitationEnumValues {
			typed = typed[:maxElicitationEnumValues]
		}
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				out = append(out, cleanElicitationText(text, 128))
			}
		}
		return out
	default:
		return nil
	}
}

func hasString(set map[string]struct{}, value string) bool {
	_, ok := set[value]
	return ok
}
