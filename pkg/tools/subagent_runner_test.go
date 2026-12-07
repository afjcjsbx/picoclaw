package tools

import (
	"strings"
	"testing"
	"time"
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
			if req.Goal == "" {
				t.Error("Goal should be preserved for valid calls")
			}
		})
	}
}

func TestSubagentRunnerPrepareAllocatesChildIDAndOutcome(t *testing.T) {
	runner := &subagentRunner{spawner: &mockSpawner{nextID: "subturn-7"}}

	req, errResult := runner.prepare(map[string]any{
		"task":    "do work",
		"context": "the parent is auditing pricing",
		"label":   "report",
		"group":   "research",
	}, subagentBackground)
	if errResult != nil {
		t.Fatalf("unexpected error: %s", errResult.ForLLM)
	}
	if req.ChildID != "subturn-7" {
		t.Errorf("ChildID = %q, want subturn-7", req.ChildID)
	}
	if req.Outcome == nil || req.Outcome.ChildID != "subturn-7" {
		t.Fatalf("Outcome = %+v, want child ID subturn-7", req.Outcome)
	}

	cfg := runner.config(req, true)
	if cfg.ChildID != "subturn-7" {
		t.Errorf("config ChildID = %q, want subturn-7", cfg.ChildID)
	}
	if cfg.Label != "report" {
		t.Errorf("config Label = %q, want report", cfg.Label)
	}
	if cfg.Goal != "do work" {
		t.Errorf("config Goal = %q, want do work", cfg.Goal)
	}
	if cfg.Context != "the parent is auditing pricing" {
		t.Errorf("config Context = %q", cfg.Context)
	}
	if cfg.Outcome != req.Outcome {
		t.Error("config should carry the request outcome pointer")
	}
}

func TestSubagentRunnerParsesLimitsAndSchema(t *testing.T) {
	runner := &subagentRunner{spawner: &mockSpawner{nextID: "subturn-8"}}
	schema := map[string]any{"type": "object"}

	req, errResult := runner.prepare(map[string]any{
		"task":                       "do work",
		"timeout_seconds":            float64(90),
		"inactivity_timeout_seconds": float64(15),
		"output_schema":              schema,
	}, subagentBackground)
	if errResult != nil {
		t.Fatalf("unexpected error: %s", errResult.ForLLM)
	}
	if req.Timeout != 90*time.Second {
		t.Errorf("Timeout = %v, want 90s", req.Timeout)
	}
	if req.InactivityTimeout != 15*time.Second {
		t.Errorf("InactivityTimeout = %v, want 15s", req.InactivityTimeout)
	}
	if req.OutputSchema == nil {
		t.Fatal("OutputSchema should be preserved")
	}
}

func TestSubagentGoalMessage(t *testing.T) {
	tests := []struct {
		name    string
		context string
		goal    string
		want    string
	}{
		{
			name:    "context and goal",
			context: "  the parent is auditing pricing  ",
			goal:    "  write the report  ",
			want:    "Context:\nthe parent is auditing pricing\n\nGoal:\nwrite the report",
		},
		{
			name: "goal only",
			goal: "write the report",
			want: "Goal:\nwrite the report",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SubagentGoalMessage(tt.context, tt.goal); got != tt.want {
				t.Errorf("SubagentGoalMessage() =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}
