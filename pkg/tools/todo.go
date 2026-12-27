package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	maxTodos        = 100
	maxTodoSessions = 256
)

// TodoItem is a planning step, not a scheduled job or proof of execution.
type TodoItem struct {
	ID       string `json:"id"`
	Content  string `json:"content"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
}

type todoSession struct{ agent, session string }

// TodoTool keeps bounded, process-local plans isolated by agent and session.
// Registry clones may share this tool safely, including across sub-turns.
type TodoTool struct {
	mu    sync.Mutex
	lists map[todoSession][]TodoItem
}

func NewTodoTool() *TodoTool { return &TodoTool{lists: make(map[todoSession][]TodoItem)} }

// ClearSession discards the plan when the owning conversation is cleared.
func (t *TodoTool) ClearSession(agentID, sessionKey string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.lists, todoSession{agentID, sessionKey})
}

func (t *TodoTool) Name() string { return "todo" }
func (t *TodoTool) Description() string {
	return "Structured task list for this session; tracks progress and shows status to the user. " +
		"Each write replaces the whole list: send all items (including unchanged) with stable unique ids. Use `read` before resuming or after context loss; never rewrite from memory. " +
		"Use when: 3+ distinct steps, multiple files, or user lists several tasks/asks for a todo list. Add new user instructions as items before starting. Several tool calls for one conceptual step are not separate steps. " +
		"Skip: single actions, <3 trivial steps, informational/conversational requests. " +
		"Examples: \"Add dark mode toggle and run tests\" -> feature + test items; \"Rename getCwd across repo\" (15 hits, 8 files) -> rename + verify; \"How do I print Hello World?\" / \"Add comment to calculateTotal\" / \"Run npm install\" -> skip. " +
		"States: `pending` (not started); `in_progress` (active; max 1, more rejected); `completed` (done AND verified); `canceled` (not needed; cancel instead of deleting). " +
		"Priority: `high` (blocks work/user-critical); `medium` (default if omitted); `low` (optional/cleanup). " +
		"Rules: mark `completed` right after finishing (not in batches) and only after verification (tests/build/confirmed change); on failure/not run keep `in_progress` or add fix item. If blocked: keep `in_progress`, add `pending` blocker item, tell user what is needed. Add follow-ups as new `pending` items. Content: specific, imperative, user's language (\"Add dark mode toggle to Settings\", not \"Dark mode\"); keep commands/flags/paths/identifiers verbatim (`go test ./... -race`); plan, not log (no item per tool call). Clear obsolete plan with `todos: []`. " +
		"Limits: max 100 items; content <=1024 bytes; id <=128 bytes; in-memory session only (lost on restart, cleared with conversation). Does not execute or schedule tasks."
}

// Parameters returns the tool schema without "additionalProperties": Google's
// native Gemini API rejects that keyword in function declarations. The local
// validator already rejects unknown properties when the key is absent.
func (t *TodoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []string{"read", "write"}},
			"todos": map[string]any{
				"type": "array", "maxItems": maxTodos,
				"description": "Required for write: the full replacement list. An empty array clears it.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
						"content": map[string]any{"type": "string", "minLength": 1, "maxLength": 1024},
						"status": map[string]any{
							"type":    "string",
							"enum":    []string{"pending", "in_progress", "completed", "canceled"},
							"default": "pending",
						},
						"priority": map[string]any{
							"type":    "string",
							"enum":    []string{"low", "medium", "high"},
							"default": "medium",
						},
					},
					"required": []string{"id", "content"},
				},
			},
		},
		"required": []string{"action"},
	}
}

func (t *TodoTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	if err := ctx.Err(); err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	key := todoSession{toolshared.ToolAgentID(ctx), toolshared.ToolSessionKey(ctx)}
	if key.agent == "" || key.session == "" {
		return toolshared.ErrorResult("todo requires an agent and session context")
	}
	action, _ := args["action"].(string)
	if action != "read" && action != "write" {
		return toolshared.ErrorResult("action must be read or write")
	}
	for name := range args {
		if name != "action" && name != "todos" {
			return toolshared.ErrorResult("unknown argument: " + name)
		}
	}
	var todos []TodoItem
	if action == "read" {
		if _, exists := args["todos"]; exists {
			return toolshared.ErrorResult("todos is only accepted for write")
		}
	} else {
		raw, err := json.Marshal(args["todos"])
		if err != nil || len(raw) == 0 || raw[0] != '[' {
			return toolshared.ErrorResult("write requires a todos array; use [] to clear")
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		// Decode each item with defaults, while rejecting explicit null fields.
		var items []map[string]json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return toolshared.ErrorResult("todos must contain objects")
		}
		if len(items) > maxTodos {
			return toolshared.ErrorResult(fmt.Sprintf("cannot store more than %d todos", maxTodos))
		}
		if err := decoder.Decode(&todos); err != nil {
			return toolshared.ErrorResult("invalid todos: " + err.Error())
		}
		ids := make(map[string]bool, len(todos))
		for i := range todos {
			item := &todos[i]
			for _, value := range items[i] {
				if string(value) == "null" {
					return toolshared.ErrorResult("todo fields must not be null")
				}
			}
			if strings.TrimSpace(item.ID) == "" || len(item.ID) > 128 {
				return toolshared.ErrorResult("todo id must contain 1-128 bytes of nonblank text")
			}
			if strings.TrimSpace(item.Content) == "" || len(item.Content) > 1024 {
				return toolshared.ErrorResult("todo content must contain 1-1024 bytes of nonblank text")
			}
			if ids[item.ID] {
				return toolshared.ErrorResult("todo IDs must be unique")
			}
			ids[item.ID] = true
			if _, exists := items[i]["status"]; !exists {
				item.Status = "pending"
			}
			if _, exists := items[i]["priority"]; !exists {
				item.Priority = "medium"
			}
			switch item.Status {
			case "pending", "in_progress", "completed", "canceled":
			default:
				return toolshared.ErrorResult("invalid todo status")
			}
			switch item.Priority {
			case "low", "medium", "high":
			default:
				return toolshared.ErrorResult("invalid todo priority")
			}
		}
		inProgress := 0
		for _, item := range todos {
			if item.Status == "in_progress" {
				inProgress++
			}
		}
		if inProgress > 1 {
			return toolshared.ErrorResult(
				"at most one todo may be in_progress; set the others to pending or completed and retry",
			)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return toolshared.ErrorResult(err.Error())
	}
	verb := "Retrieved"
	if action == "write" {
		if len(todos) == 0 {
			delete(t.lists, key)
		} else {
			if _, exists := t.lists[key]; !exists && len(t.lists) >= maxTodoSessions {
				return toolshared.ErrorResult(
					"todo session capacity reached; clear an obsolete plan before creating another",
				)
			}
			t.lists[key] = todos
		}
		verb = "Updated"
	}
	todos = t.lists[key]
	if todos == nil {
		todos = []TodoItem{}
	}
	data, _ := json.Marshal(struct {
		Todos      []TodoItem `json:"todos"`
		TotalCount int        `json:"total_count"`
		Message    string     `json:"message"`
	}{todos, len(todos), fmt.Sprintf("%s %d todos", verb, len(todos))})
	return toolshared.SilentResult(string(data))
}
