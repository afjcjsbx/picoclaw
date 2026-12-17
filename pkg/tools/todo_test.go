package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func todoContext(agent, session string) context.Context {
	return toolshared.WithToolSessionContext(context.Background(), agent, session, nil)
}

func todoArgs(content string) map[string]any {
	return map[string]any{"action": "write", "todos": []any{map[string]any{"id": "step-1", "content": content}}}
}

func TestTodoTool_ParametersOmitKeysRejectedByGemini(t *testing.T) {
	var walk func(any)
	walk = func(value any) {
		switch node := value.(type) {
		case map[string]any:
			if _, found := node["additionalProperties"]; found {
				t.Fatal("todo schema contains additionalProperties, which the native Gemini API rejects")
			}
			for _, child := range node {
				walk(child)
			}
		case []any:
			for _, child := range node {
				walk(child)
			}
		}
	}
	walk(NewTodoTool().Parameters())
}

func readTodo(t *testing.T, tool *TodoTool, ctx context.Context) []TodoItem {
	t.Helper()
	result := tool.Execute(ctx, map[string]any{"action": "read"})
	if result.IsError || !result.Silent {
		t.Fatalf("read: %+v", result)
	}
	var data struct {
		Todos []TodoItem `json:"todos"`
		Total int        `json:"total_count"`
	}
	if err := json.Unmarshal([]byte(result.ForLLM), &data); err != nil {
		t.Fatal(err)
	}
	if data.Todos == nil || data.Total != len(data.Todos) {
		t.Fatalf("invalid result: %s", result.ForLLM)
	}
	return data.Todos
}

func TestTodoLifecycleAndIsolation(t *testing.T) {
	tool := NewTodoTool()
	ctx := todoContext("main", "chat")
	if len(readTodo(t, tool, ctx)) != 0 {
		t.Fatal("new plan not empty")
	}
	args := todoArgs("implement")
	if r := tool.Execute(ctx, args); r.IsError {
		t.Fatal(r.ForLLM)
	}
	// Mutating caller arguments must not mutate stored state.
	args["todos"].([]any)[0].(map[string]any)["content"] = "mutated"
	got := readTodo(t, tool, ctx)
	if len(got) != 1 || got[0].Content != "implement" || got[0].Status != "pending" || got[0].Priority != "medium" {
		t.Fatalf("got %+v", got)
	}
	for _, other := range []context.Context{todoContext("main", "child"), todoContext("other", "chat")} {
		if len(readTodo(t, tool, other)) != 0 {
			t.Fatal("cross-session leak")
		}
	}
	for _, status := range []string{"in_progress", "completed", "canceled"} {
		r := tool.Execute(
			ctx,
			map[string]any{"action": "write", "todos": []TodoItem{{"step-1", "implement", status, "high"}}},
		)
		if r.IsError {
			t.Fatal(r.ForLLM)
		}
		if got := readTodo(t, tool, ctx); len(got) != 1 || got[0].Status != status {
			t.Fatalf("got %+v", got)
		}
	}
	if r := tool.Execute(ctx, map[string]any{"action": "write", "todos": []any{}}); r.IsError {
		t.Fatal(r.ForLLM)
	}
	if len(readTodo(t, tool, ctx)) != 0 || len(tool.lists) != 0 {
		t.Fatal("clear failed")
	}
}

func TestTodoInvalidWritesAreAtomic(t *testing.T) {
	tool := NewTodoTool()
	ctx := todoContext("main", "chat")
	tool.Execute(ctx, todoArgs("original"))
	cases := []string{
		`{}`,
		`{"action":"delete"}`,
		`{"action":"write"}`,
		`{"action":"write","todos":null}`,
		`{"action":"write","todos":{}}`,
		`{"action":"read","todos":[]}`,
		`{"action":"write","todos":[null]}`,
		`{"action":"write","todos":[1]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","status":"oops"}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","priority":"urgent"}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","status":null}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","status":""}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","extra":true}]}`,
		`{"action":"write","todos":[{"id":" ","content":"x"}]}`,
		`{"action":"write","todos":[{"id":"a","content":" "}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x"},{"id":"a","content":"y"}]}`,
		`{"action":"write","todos":[{"id":"a","content":"x","status":"in_progress"},{"id":"b","content":"y","status":"in_progress"}]}`,
		`{"action":"write","todos":[],"extra":true}`,
	}
	for _, raw := range cases {
		t.Run(raw, func(t *testing.T) {
			var args map[string]any
			json.Unmarshal([]byte(raw), &args)
			if r := tool.Execute(ctx, args); !r.IsError {
				t.Fatalf("accepted %s", raw)
			}
			if got := readTodo(t, tool, ctx); len(got) != 1 || got[0].Content != "original" {
				t.Fatalf("changed state: %+v", got)
			}
		})
	}
	for _, args := range []map[string]any{todoArgs(strings.Repeat("x", 1025)), {"action": "write", "todos": make([]TodoItem, 101)}} {
		if r := tool.Execute(ctx, args); !r.IsError {
			t.Fatal("accepted oversized plan")
		}
	}
	if r := tool.Execute(context.Background(), todoArgs("x")); !r.IsError {
		t.Fatal("missing context accepted")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if r := tool.Execute(canceled, todoArgs("x")); !r.IsError {
		t.Fatal("canceled write accepted")
	}
}

func TestTodoConcurrentSessionsAndCapacity(t *testing.T) {
	tool := NewTodoTool()
	var wg sync.WaitGroup
	for i := 0; i < maxTodoSessions; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := todoContext("main", fmt.Sprint(i))
			for j := 0; j < 3; j++ {
				if r := tool.Execute(ctx, todoArgs(fmt.Sprint(i))); r.IsError {
					t.Error(r.ForLLM)
				}
				readTodo(t, tool, ctx)
			}
		}(i)
	}
	wg.Wait()
	extra := todoContext("main", "extra")
	if r := tool.Execute(extra, todoArgs("x")); !r.IsError {
		t.Fatal("capacity not enforced")
	}
	tool.Execute(todoContext("main", "0"), map[string]any{"action": "write", "todos": []any{}})
	if r := tool.Execute(extra, todoArgs("x")); r.IsError {
		t.Fatal(r.ForLLM)
	}
}
