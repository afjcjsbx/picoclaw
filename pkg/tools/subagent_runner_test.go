package tools

import (
	"strings"
	"testing"
)

func TestSubagentRunnerPrepare(t *testing.T) {
	runner := &subagentRunner{
		allowlistCheck: func(targetAgentID string) bool {
			return targetAgentID == "allowed"
		},
		selfAgentID: "self",
	}

	tests := []struct {
		name      string
		mode      subagentMode
		args      map[string]any
		wantErr   string
		wantAgent string
	}{
		{
			name:    "background requires task",
			mode:    subagentBackground,
			args:    map[string]any{},
			wantErr: "task is required",
		},
		{
			name:    "foreground rejects empty task",
			mode:    subagentForeground,
			args:    map[string]any{"task": "   "},
			wantErr: "task is required",
		},
		{
			name:    "delegate requires agent id",
			mode:    subagentDelegate,
			args:    map[string]any{"task": "do work"},
			wantErr: "agent_id is required",
		},
		{
			name:    "delegate rejects self",
			mode:    subagentDelegate,
			args:    map[string]any{"task": "do work", "agent_id": "SELF"},
			wantErr: "cannot delegate to self",
		},
		{
			name:    "delegate checks allowlist",
			mode:    subagentDelegate,
			args:    map[string]any{"task": "do work", "agent_id": "nope"},
			wantErr: "not allowed to delegate",
		},
		{
			name:    "background checks allowlist",
			mode:    subagentBackground,
			args:    map[string]any{"task": "do work", "agent_id": "nope"},
			wantErr: "not allowed to spawn",
		},
		{
			name:      "foreground ignores agent id",
			mode:      subagentForeground,
			args:      map[string]any{"task": "do work", "agent_id": "allowed"},
			wantAgent: "",
		},
		{
			name:      "delegate normalizes target",
			mode:      subagentDelegate,
			args:      map[string]any{"task": "do work", "agent_id": " Allowed "},
			wantAgent: "allowed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, errResult := runner.prepare(tt.args, tt.mode)
			if tt.wantErr != "" {
				if errResult == nil || !errResult.IsError {
					t.Fatalf("expected error %q, got request %+v", tt.wantErr, req)
				}
				if !strings.Contains(errResult.ForLLM, tt.wantErr) {
					t.Errorf("error = %q, want %q", errResult.ForLLM, tt.wantErr)
				}
				return
			}
			if errResult != nil {
				t.Fatalf("unexpected error: %s", errResult.ForLLM)
			}
			if req.TargetAgentID != tt.wantAgent {
				t.Errorf("TargetAgentID = %q, want %q", req.TargetAgentID, tt.wantAgent)
			}
			if req.Task == "" {
				t.Error("Task should be preserved for valid calls")
			}
		})
	}
}

func TestSubagentRunnerPrepareAllocatesChildID(t *testing.T) {
	runner := &subagentRunner{spawner: &mockSpawner{nextID: "subturn-7"}}

	req, errResult := runner.prepare(map[string]any{"task": "do work", "label": "report"}, subagentBackground)
	if errResult != nil {
		t.Fatalf("unexpected error: %s", errResult.ForLLM)
	}
	if req.ChildID != "subturn-7" {
		t.Errorf("ChildID = %q, want subturn-7", req.ChildID)
	}

	cfg := runner.config(req, subagentBackground, true)
	if cfg.ChildID != "subturn-7" {
		t.Errorf("config ChildID = %q, want subturn-7", cfg.ChildID)
	}
	if cfg.Label != "report" {
		t.Errorf("config Label = %q, want report", cfg.Label)
	}
}

func TestSubagentModeSystemPrompt(t *testing.T) {
	tests := []struct {
		name string
		mode subagentMode
		req  subagentRequest
		want string
	}{
		{
			name: "background with label",
			mode: subagentBackground,
			req:  subagentRequest{Task: "write", Label: "report"},
			want: "You are a spawned subagent labeled \"report\" running in the background. " +
				"Complete the given task independently and report back when done.\n\nTask: write",
		},
		{
			name: "foreground without label",
			mode: subagentForeground,
			req:  subagentRequest{Task: "write"},
			want: "You are a subagent. " +
				"Complete the given task independently and provide a clear, concise result.\n\nTask: write",
		},
		{
			name: "delegate passes the raw task",
			mode: subagentDelegate,
			req:  subagentRequest{Task: "write", TargetAgentID: "research"},
			want: "write",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.mode.systemPrompt(tt.req); got != tt.want {
				t.Errorf("systemPrompt() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}
