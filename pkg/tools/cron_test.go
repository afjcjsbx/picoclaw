package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/cron"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type stubJobExecutor struct {
	response        string
	err             error
	alreadySent     bool // simulate message tool having already sent in this round
	lastPrompt      string
	lastKey         string
	lastChan        string
	lastChatID      string
	publishedResp   string
	publishedChan   string
	publishedChatID string
	publishedKey    string
	deliverErr      error
	deliveredChan   string
	deliveredChatID string
	deliveredText   string
}

func (s *stubJobExecutor) ProcessDirectWithChannel(
	_ context.Context,
	content, sessionKey, channel, chatID string,
) (string, error) {
	s.lastPrompt = content
	s.lastKey = sessionKey
	s.lastChan = channel
	s.lastChatID = chatID
	return s.response, s.err
}

func (s *stubJobExecutor) DeliverResponse(
	_ context.Context,
	channel, chatID, sessionKey, response string,
) error {
	if s.alreadySent || response == "" {
		return nil
	}
	s.publishedResp = response
	s.publishedChan = channel
	s.publishedChatID = chatID
	s.publishedKey = sessionKey
	return s.deliverErr
}

func (s *stubJobExecutor) DeliverMessage(
	_ context.Context,
	channel, chatID, content string,
) error {
	s.deliveredChan = channel
	s.deliveredChatID = chatID
	s.deliveredText = content
	return s.deliverErr
}

func newTestCronToolWithExecutorAndConfig(t *testing.T, executor JobExecutor, cfg *config.Config) *CronTool {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "cron.json")
	cronService := cron.NewCronService(storePath, nil)
	msgBus := bus.NewMessageBus()
	tool, err := NewCronTool(cronService, executor, msgBus, t.TempDir(), true, 0, cfg)
	if err != nil {
		t.Fatalf("NewCronTool() error: %v", err)
	}
	return tool
}

func newTestCronToolWithConfig(t *testing.T, cfg *config.Config) *CronTool {
	t.Helper()
	return newTestCronToolWithExecutorAndConfig(t, nil, cfg)
}

func newTestCronTool(t *testing.T) *CronTool {
	t.Helper()
	return newTestCronToolWithConfig(t, config.DefaultConfig())
}

// mustExecuteJobOK runs a job that is expected to succeed.
func mustExecuteJobOK(t *testing.T, tool *CronTool, job *cron.CronJob) string {
	t.Helper()
	got, err := tool.ExecuteJob(context.Background(), job)
	if err != nil {
		t.Fatalf("ExecuteJob() error = %v, want nil", err)
	}
	if got != "ok" {
		t.Fatalf("ExecuteJob() = %q, want ok", got)
	}
	return got
}

func parseCronJobResult(t *testing.T, result *toolshared.ToolResult) cron.CronJob {
	t.Helper()
	text := result.ForLLM
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	var job cron.CronJob
	if err := json.Unmarshal([]byte(text), &job); err != nil {
		t.Fatalf("failed to parse cron job JSON %q: %v", result.ForLLM, err)
	}
	return job
}

func addTestCronJob(t *testing.T, tool *CronTool, name, channel, chatID, command string) *cron.CronJob {
	t.Helper()
	everyMS := int64(60_000)
	job, err := tool.cronService.AddJob(
		name,
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		name+" message",
		channel,
		chatID,
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	if command != "" {
		job.Payload.Command = command
		if err := tool.cronService.UpdateJob(job); err != nil {
			t.Fatalf("UpdateJob() error: %v", err)
		}
	}
	return job
}

func waitCronOutboundMessage(t *testing.T, tool *CronTool) bus.OutboundMessage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	select {
	case msg := <-tool.msgBus.OutboundChan():
		return msg
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
		return bus.OutboundMessage{}
	}
}

// TestCronTool_CommandBlockedFromRemoteChannel verifies command scheduling is restricted by default.
func TestCronTool_CommandBlockedFromRemoteChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if !result.IsError {
		t.Fatal("expected command scheduling to be blocked from remote channel")
	}
	if !strings.Contains(result.ForLLM, "restricted to internal channels or configured remote channels") {
		t.Errorf("expected remote restriction message, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandAllowedFromRemoteChannelAllowlist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if result.IsError {
		t.Fatalf("expected command scheduling from allowed remote channel to succeed, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandAllowedFromRemoteChatIDAllowlist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{" telegram:1234567890 "}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "1234567890")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if result.IsError {
		t.Fatalf("expected command scheduling from allowed remote chat to succeed, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandAllowedFromRemoteWildcardAllowlist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"*"}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if result.IsError {
		t.Fatalf("expected wildcard allowlist to allow remote command scheduling, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandAllowedRemoteWildcardRequiresNonEmptyChannel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"*"}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected missing channel to remain blocked even with wildcard allowlist")
	}
	if !strings.Contains(result.ForLLM, "no session context") {
		t.Errorf("expected session context error, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandBlockedFromDifferentRemoteChatID(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:1234567890"}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "other-chat")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if !result.IsError {
		t.Fatal("expected command scheduling from non-allowlisted remote chat to fail")
	}
	if !strings.Contains(result.ForLLM, "restricted to internal channels or configured remote channels") {
		t.Errorf("expected remote restriction message, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandAllowedRemoteBlockedWhenAllowCommandDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.AllowCommand = false
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected allowlisted remote command scheduling to remain disabled when allow_command is disabled")
	}
	if !strings.Contains(result.ForLLM, "tools.cron.allow_command") {
		t.Errorf("expected allow_command message, got: %s", result.ForLLM)
	}
}

func TestCronTool_AllowCommandDoesNotBypassRemoteAllowlist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.AllowCommand = true

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected allow_command=true not to bypass remote allowlist")
	}
	if !strings.Contains(result.ForLLM, "restricted to internal channels or configured remote channels") {
		t.Errorf("expected remote restriction message, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandDoesNotRequireConfirmByDefault(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if result.IsError {
		t.Fatalf("expected command scheduling without confirm to succeed by default, got: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "Cron job added") {
		t.Errorf("expected 'Cron job added', got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandBlockedWhenAllowCommandDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.AllowCommand = false

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "check disk",
		"command":    "df -h",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected command scheduling to remain disabled when allow_command is disabled")
	}
	if !strings.Contains(result.ForLLM, "tools.cron.allow_command") {
		t.Errorf("expected allow_command message, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandConfirmDoesNotOverrideAllowCommand(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.AllowCommand = false

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if !result.IsError {
		t.Fatal("expected model-provided command_confirm to be ignored when allow_command is disabled")
	}
	if !strings.Contains(result.ForLLM, "tools.cron.allow_command") {
		t.Errorf("expected allow_command message, got: %s", result.ForLLM)
	}
}

func TestCronTool_CommandBlockedWhenExecDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Exec.Enabled = false

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if !result.IsError {
		t.Fatal("expected command scheduling to be blocked when exec is disabled")
	}
	if !strings.Contains(result.ForLLM, "command execution is disabled") {
		t.Errorf("expected exec disabled message, got: %s", result.ForLLM)
	}
}

// TestCronTool_CommandAllowedFromInternalChannel verifies command scheduling works from internal channels
func TestCronTool_CommandAllowedFromInternalChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	result := tool.Execute(ctx, map[string]any{
		"action":          "add",
		"message":         "check disk",
		"command":         "df -h",
		"command_confirm": true,
		"at_seconds":      float64(60),
	})

	if result.IsError {
		t.Fatalf("expected command scheduling to succeed from internal channel, got: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, "Cron job added") {
		t.Errorf("expected 'Cron job added', got: %s", result.ForLLM)
	}
}

// TestCronTool_AddJobRequiresSessionContext verifies fail-closed when channel/chatID missing
func TestCronTool_AddJobRequiresSessionContext(t *testing.T) {
	tool := newTestCronTool(t)
	result := tool.Execute(context.Background(), map[string]any{
		"action":     "add",
		"message":    "reminder",
		"at_seconds": float64(60),
	})

	if !result.IsError {
		t.Fatal("expected error when session context is missing")
	}
	if !strings.Contains(result.ForLLM, "no session context") {
		t.Errorf("expected 'no session context' message, got: %s", result.ForLLM)
	}
}

func wakeConversationContext(channel, chatID, sessionKey string) context.Context {
	ctx := toolshared.WithToolContext(context.Background(), channel, chatID)
	return toolshared.WithToolSessionContext(ctx, "main", sessionKey, nil)
}

func TestCronTool_AddWakeSessionStoresConversationBinding(t *testing.T) {
	tool := newTestCronTool(t)
	const sessionKey = "agent:main:telegram:chat-1"
	ctx := wakeConversationContext("telegram", "chat-1", sessionKey)

	result := tool.Execute(ctx, map[string]any{
		"action":       "add",
		"message":      "continue the task after sleeping",
		"at_seconds":   float64(60),
		"wake_session": true,
	})
	if result.IsError {
		t.Fatalf("add wake_session failed: %s", result.ForLLM)
	}

	jobs := tool.cronService.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("expected one job, got %d", len(jobs))
	}
	job := jobs[0]
	if !job.Payload.WakeSession || job.Payload.SessionKey != sessionKey || job.Payload.AgentID != "main" {
		t.Fatalf("wake binding not stored: %+v", job.Payload)
	}
	if job.Payload.Channel != "telegram" || job.Payload.To != "chat-1" {
		t.Fatalf("delivery target not stored: %+v", job.Payload)
	}
	if job.Schedule.Kind != "at" || !job.DeleteAfterRun {
		t.Fatalf("wake job should be a one-time at schedule: %+v", job)
	}
}

func TestCronTool_WakeSessionValidation(t *testing.T) {
	tool := newTestCronTool(t)
	validSession := "agent:main:telegram:chat-1"
	remote := wakeConversationContext("telegram", "chat-1", validSession)
	noSession := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	badSession := wakeConversationContext("telegram", "chat-1", "not-a-session-key")
	internal := wakeConversationContext("cli", "direct", "agent:main:cli:direct")

	tests := []struct {
		name string
		ctx  context.Context
		args map[string]any
		want string
	}{
		{
			name: "missing session key",
			ctx:  noSession,
			args: map[string]any{
				"action": "add", "message": "wake", "at_seconds": float64(60), "wake_session": true,
			},
			want: "requires an active conversation session",
		},
		{
			name: "non explicit session key",
			ctx:  badSession,
			args: map[string]any{
				"action": "add", "message": "wake", "at_seconds": float64(60), "wake_session": true,
			},
			want: "requires an active conversation session",
		},
		{
			name: "recurring schedule",
			ctx:  remote,
			args: map[string]any{
				"action": "add", "message": "wake", "every_seconds": float64(60), "wake_session": true,
			},
			want: "only supported with at_seconds",
		},
		{
			name: "combined with command",
			ctx:  internal,
			args: map[string]any{
				"action": "add", "message": "wake", "at_seconds": float64(60),
				"command": "echo hi", "wake_session": true,
			},
			want: "cannot be combined with command",
		},
		{
			name: "non boolean",
			ctx:  remote,
			args: map[string]any{
				"action": "add", "message": "wake", "at_seconds": float64(60), "wake_session": "yes",
			},
			want: "must be a boolean",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tool.Execute(tt.ctx, tt.args)
			if !result.IsError {
				t.Fatalf("expected error, got: %s", result.ForLLM)
			}
			if !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("error = %q, want substring %q", result.ForLLM, tt.want)
			}
			if jobs := tool.cronService.ListJobs(true); len(jobs) != 0 {
				t.Fatalf("invalid job was stored: %+v", jobs)
			}
		})
	}
}

func TestCronTool_UpdateWakeSession(t *testing.T) {
	tool := newTestCronTool(t)
	atMS := time.Now().Add(time.Hour).UnixMilli()
	job, err := tool.cronService.AddJob(
		"wake me",
		cron.CronSchedule{Kind: "at", AtMS: &atMS},
		"continue",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	const sessionKey = "agent:main:telegram:chat-1"
	ctx := wakeConversationContext("telegram", "chat-1", sessionKey)

	result := tool.Execute(ctx, map[string]any{
		"action":       "update",
		"job_id":       job.ID,
		"wake_session": true,
	})
	if result.IsError {
		t.Fatalf("enable wake_session failed: %s", result.ForLLM)
	}
	updated, _ := tool.cronService.GetJob(job.ID)
	if !updated.Payload.WakeSession || updated.Payload.SessionKey != sessionKey || updated.Payload.AgentID != "main" {
		t.Fatalf("wake binding not saved: %+v", updated.Payload)
	}

	result = tool.Execute(ctx, map[string]any{
		"action":  "update",
		"job_id":  job.ID,
		"message": "continue now",
	})
	if result.IsError {
		t.Fatalf("update message failed: %s", result.ForLLM)
	}
	updated, _ = tool.cronService.GetJob(job.ID)
	if !updated.Payload.WakeSession || updated.Payload.SessionKey != sessionKey {
		t.Fatalf("message update dropped wake binding: %+v", updated.Payload)
	}
	if updated.Payload.Message != "continue now" {
		t.Fatalf("message not updated: %+v", updated.Payload)
	}

	result = tool.Execute(ctx, map[string]any{
		"action":       "update",
		"job_id":       job.ID,
		"wake_session": false,
	})
	if result.IsError {
		t.Fatalf("disable wake_session failed: %s", result.ForLLM)
	}
	updated, _ = tool.cronService.GetJob(job.ID)
	if updated.Payload.WakeSession || updated.Payload.SessionKey != "" || updated.Payload.AgentID != "" {
		t.Fatalf("wake binding not cleared: %+v", updated.Payload)
	}
}

func TestCronTool_ExecuteJobWakeSessionPublishesSystemMessage(t *testing.T) {
	executor := &stubJobExecutor{response: "must not be called"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())
	const sessionKey = "agent:main:telegram:chat-1"

	job := &cron.CronJob{ID: "job-wake"}
	job.Payload = cron.CronPayload{
		Message:     "continue the task",
		Channel:     "telegram",
		To:          "chat-1",
		WakeSession: true,
		SessionKey:  sessionKey,
		AgentID:     "main",
	}
	mustExecuteJobOK(t, tool, job)

	select {
	case msg := <-tool.msgBus.InboundChan():
		if msg.Context.Channel != "system" || msg.Context.ChatID != "telegram:chat-1" {
			t.Fatalf("wake context = %+v, want system to telegram:chat-1", msg.Context)
		}
		if msg.Context.SenderID != constants.CronWakeSender || msg.Context.ChatType != "direct" {
			t.Fatalf("wake sender/type = %+v", msg.Context)
		}
		if msg.SessionKey != sessionKey || msg.AgentID != "main" {
			t.Fatalf("wake session binding = %q/%q, want %q/main", msg.SessionKey, msg.AgentID, sessionKey)
		}
		if msg.Content != "continue the task" {
			t.Fatalf("wake content = %q, want original message", msg.Content)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for wake system message")
	}
	if executor.lastPrompt != "" || executor.publishedResp != "" {
		t.Fatalf("wake job ran a direct cron turn: prompt=%q resp=%q", executor.lastPrompt, executor.publishedResp)
	}
}

func TestCronTool_ExecuteJobWakeSessionRejectsInvalidPayload(t *testing.T) {
	tool := newTestCronTool(t)
	job := &cron.CronJob{ID: "job-wake"}
	job.Payload = cron.CronPayload{
		Message:     "wake",
		Channel:     "telegram",
		To:          "chat-1",
		WakeSession: true,
	}
	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() = %q, want error without saved session key", got)
	}
	if !strings.Contains(err.Error(), "saved session key") {
		t.Fatalf("error = %v, want saved session key mention", err)
	}
}

// TestCronTool_NonCommandJobAllowedFromRemoteChannel verifies regular reminders work from any channel
func TestCronTool_NonCommandJobAllowedFromRemoteChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	result := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "time to stretch",
		"at_seconds": float64(600),
	})

	if result.IsError {
		t.Fatalf("expected non-command reminder to succeed from remote channel, got: %s", result.ForLLM)
	}
}

func TestCronTool_GetReturnsFullJobPayload(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	everyMS := int64(60_000)
	message := strings.Repeat("daily briefing details ", 8)
	job, err := tool.cronService.AddJob(
		"daily",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		message,
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}

	result := tool.Execute(ctx, map[string]any{
		"action": "get",
		"job_id": job.ID,
	})

	if result.IsError {
		t.Fatalf("get failed: %s", result.ForLLM)
	}
	got := parseCronJobResult(t, result)
	if got.ID != job.ID || got.Payload.Message != message || got.Payload.Channel != "telegram" ||
		got.Payload.To != "chat-1" {
		t.Fatalf("get returned wrong payload: %+v", got)
	}
	if got.Schedule.Kind != "every" || got.Schedule.EveryMS == nil || *got.Schedule.EveryMS != everyMS {
		t.Fatalf("get returned wrong schedule: %+v", got.Schedule)
	}
	if got.State.NextRunAtMS == nil {
		t.Fatal("get should include next run state")
	}
}

func TestCronTool_UpdateSchedulePreservesPayload(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	original, err := tool.cronService.AddJob(
		"AI daily",
		cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
		"fetch RSS, include source links",
		"weixin",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}

	result := tool.Execute(ctx, map[string]any{
		"action":    "update",
		"job_id":    original.ID,
		"cron_expr": "30 10 * * *",
	})

	if result.IsError {
		t.Fatalf("update failed: %s", result.ForLLM)
	}
	updated, ok := tool.cronService.GetJob(original.ID)
	if !ok {
		t.Fatal("updated job not found")
	}
	if updated.ID != original.ID || updated.CreatedAtMS != original.CreatedAtMS {
		t.Fatalf("identity changed after update: before=%+v after=%+v", original, updated)
	}
	if updated.Payload.Message != original.Payload.Message || updated.Payload.Channel != original.Payload.Channel ||
		updated.Payload.To != original.Payload.To {
		t.Fatalf("payload was not preserved: %+v", updated.Payload)
	}
	if updated.Schedule.Kind != "cron" || updated.Schedule.Expr != "30 10 * * *" {
		t.Fatalf("schedule not updated: %+v", updated.Schedule)
	}
	if updated.DeleteAfterRun {
		t.Fatal("cron schedule should not delete after run")
	}
}

func TestCronTool_UpdateMessagePreservesScheduleAndNextRun(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	everyMS := int64(120_000)
	original, err := tool.cronService.AddJob(
		"reminder",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"old message",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	if original.State.NextRunAtMS == nil {
		t.Fatal("expected original next run")
	}
	nextRunBefore := *original.State.NextRunAtMS

	result := tool.Execute(ctx, map[string]any{
		"action":  "update",
		"job_id":  original.ID,
		"message": "new message",
	})

	if result.IsError {
		t.Fatalf("update failed: %s", result.ForLLM)
	}
	updated, _ := tool.cronService.GetJob(original.ID)
	if updated.Payload.Message != "new message" {
		t.Fatalf("message not updated: %+v", updated.Payload)
	}
	if updated.Name != "reminder" {
		t.Fatalf("name should be preserved, got %q", updated.Name)
	}
	if updated.Schedule.Kind != "every" || updated.Schedule.EveryMS == nil || *updated.Schedule.EveryMS != everyMS {
		t.Fatalf("schedule should be preserved: %+v", updated.Schedule)
	}
	if updated.State.NextRunAtMS == nil || *updated.State.NextRunAtMS != nextRunBefore {
		t.Fatalf("next run should be preserved: before=%d after=%v", nextRunBefore, updated.State.NextRunAtMS)
	}
}

func TestCronTool_UpdateValidationErrors(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	job, err := tool.cronService.AddJob(
		"job",
		cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
		"message",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "invalid job id",
			args: map[string]any{"action": "update", "job_id": "missing", "message": "new"},
			want: "not found",
		},
		{
			name: "missing patch",
			args: map[string]any{"action": "update", "job_id": job.ID},
			want: "at least one update field",
		},
		{
			name: "multiple schedule fields",
			args: map[string]any{
				"action":        "update",
				"job_id":        job.ID,
				"every_seconds": float64(60),
				"cron_expr":     "0 9 * * *",
			},
			want: "only one of",
		},
		{
			name: "invalid cron expression",
			args: map[string]any{
				"action":    "update",
				"job_id":    job.ID,
				"cron_expr": "not a cron",
			},
			want: "invalid cron expression",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tool.Execute(ctx, tt.args)
			if !result.IsError {
				t.Fatalf("expected error, got: %s", result.ForLLM)
			}
			if !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("error = %q, want substring %q", result.ForLLM, tt.want)
			}
		})
	}
}

func TestCronTool_AddJobWithTimezone(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

	result := tool.Execute(ctx, map[string]any{
		"action":    "add",
		"message":   "morning report",
		"cron_expr": "0 9 * * *",
		"timezone":  "America/New_York",
	})
	if result.IsError {
		t.Fatalf("add failed: %s", result.ForLLM)
	}

	jobs := tool.cronService.ListJobs(true)
	if len(jobs) != 1 {
		t.Fatalf("expected one job, got %d", len(jobs))
	}
	job := jobs[0]
	if job.Schedule.Kind != "cron" || job.Schedule.TZ != "America/New_York" {
		t.Fatalf("timezone was not stored: %+v", job.Schedule)
	}
	if job.State.NextRunAtMS == nil {
		t.Fatal("job has no next run")
	}
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}
	next := time.UnixMilli(*job.State.NextRunAtMS).In(loc)
	if next.Hour() != 9 || next.Minute() != 0 {
		t.Fatalf("next run = %s, want 09:00 in America/New_York", next.Format(time.RFC3339))
	}
}

func TestCronTool_AddJobTimezoneValidation(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{
			name: "timezone without cron expression",
			args: map[string]any{
				"action":        "add",
				"message":       "interval job",
				"every_seconds": float64(60),
				"timezone":      "Europe/Rome",
			},
			want: "timezone is only supported with cron_expr",
		},
		{
			name: "invalid timezone",
			args: map[string]any{
				"action":    "add",
				"message":   "daily job",
				"cron_expr": "0 9 * * *",
				"timezone":  "Mars/Olympus",
			},
			want: "not a valid IANA location",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tool.Execute(ctx, tt.args)
			if !result.IsError {
				t.Fatalf("expected error, got: %s", result.ForLLM)
			}
			if !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("error = %q, want substring %q", result.ForLLM, tt.want)
			}
			if jobs := tool.cronService.ListJobs(true); len(jobs) != 0 {
				t.Fatalf("invalid job was stored: %+v", jobs)
			}
		})
	}
}

func TestCronTool_UpdateTimezone(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	job, err := tool.cronService.AddJob(
		"daily",
		cron.CronSchedule{Kind: "cron", Expr: "0 9 * * *"},
		"daily message",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	result := tool.Execute(ctx, map[string]any{
		"action":   "update",
		"job_id":   job.ID,
		"timezone": "Asia/Tokyo",
	})
	if result.IsError {
		t.Fatalf("update failed: %s", result.ForLLM)
	}
	updated, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("updated job not found")
	}
	if updated.Schedule.TZ != "Asia/Tokyo" {
		t.Fatalf("timezone not updated: %+v", updated.Schedule)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}
	if updated.State.NextRunAtMS == nil {
		t.Fatal("timezone update removed the next run")
	}
	if next := time.UnixMilli(*updated.State.NextRunAtMS).In(tokyo); next.Hour() != 9 {
		t.Fatalf("next run = %s, want 09:00 in Asia/Tokyo", next.Format(time.RFC3339))
	}

	// Changing only the expression must keep the job's zone.
	result = tool.Execute(ctx, map[string]any{
		"action":    "update",
		"job_id":    job.ID,
		"cron_expr": "30 10 * * *",
	})
	if result.IsError {
		t.Fatalf("expression update failed: %s", result.ForLLM)
	}
	updated, _ = tool.cronService.GetJob(job.ID)
	if updated.Schedule.Expr != "30 10 * * *" {
		t.Fatalf("expression not updated: %+v", updated.Schedule)
	}
	if updated.Schedule.TZ != "Asia/Tokyo" {
		t.Fatalf("expression update dropped the timezone: %+v", updated.Schedule)
	}

	// An explicit empty value clears the per-job zone.
	result = tool.Execute(ctx, map[string]any{
		"action":   "update",
		"job_id":   job.ID,
		"timezone": "",
	})
	if result.IsError {
		t.Fatalf("clearing timezone failed: %s", result.ForLLM)
	}
	updated, _ = tool.cronService.GetJob(job.ID)
	if updated.Schedule.TZ != "" {
		t.Fatalf("timezone was not cleared: %+v", updated.Schedule)
	}
}

func TestCronTool_UpdateTimezoneRejectsNonCronSchedule(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	everyMS := int64(60_000)
	job, err := tool.cronService.AddJob(
		"interval",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"interval message",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	tests := map[string]map[string]any{
		"timezone alone": {
			"action":   "update",
			"job_id":   job.ID,
			"timezone": "Europe/Rome",
		},
		"timezone with every_seconds": {
			"action":        "update",
			"job_id":        job.ID,
			"every_seconds": float64(120),
			"timezone":      "Europe/Rome",
		},
	}

	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			result := tool.Execute(ctx, args)
			if !result.IsError || !strings.Contains(result.ForLLM, "timezone is only supported with cron_expr") {
				t.Fatalf("want timezone-only-for-cron error, got: %+v", result)
			}
		})
	}

	stored, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared after rejected update")
	}
	if stored.Schedule.Kind != "every" || stored.Schedule.TZ != "" {
		t.Fatalf("rejected update changed the schedule: %+v", stored.Schedule)
	}
}

func TestCronTool_ListRendersNextRunInJobTimezone(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

	result := tool.Execute(ctx, map[string]any{
		"action":    "add",
		"message":   "tokyo report",
		"cron_expr": "0 9 * * *",
		"timezone":  "Asia/Tokyo",
	})
	if result.IsError {
		t.Fatalf("add failed: %s", result.ForLLM)
	}

	jobs := tool.cronService.ListJobs(true)
	if len(jobs) != 1 || jobs[0].State.NextRunAtMS == nil {
		t.Fatalf("unexpected stored job: %+v", jobs)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}

	result = tool.Execute(ctx, map[string]any{"action": "list"})
	if result.IsError {
		t.Fatalf("list failed: %s", result.ForLLM)
	}
	if want := "0 9 * * * (Asia/Tokyo)"; !strings.Contains(result.ForLLM, want) {
		t.Fatalf("list should show the job timezone %q, got: %s", want, result.ForLLM)
	}
	next := time.UnixMilli(*jobs[0].State.NextRunAtMS).In(tokyo).Format(cronLocalTimeLayout)
	if want := "next run: " + next; !strings.Contains(result.ForLLM, want) {
		t.Fatalf("list should show next run in the job timezone %q, got: %s", want, result.ForLLM)
	}
}

func TestCronTool_ListFiltersJobsForRemoteChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	everyMS := int64(60_000)

	ownJob, err := tool.cronService.AddJob(
		"own",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"visible",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	otherChatJob, err := tool.cronService.AddJob(
		"other-chat",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"hidden",
		"telegram",
		"chat-2",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	otherChannelJob, err := tool.cronService.AddJob(
		"other-channel",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"hidden",
		"feishu",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	commandJob, err := tool.cronService.AddJob(
		"command",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"hidden command",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	commandJob.Payload.Command = "df -h"
	if err := tool.cronService.UpdateJob(commandJob); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}

	result := tool.Execute(ctx, map[string]any{"action": "list"})

	if result.IsError {
		t.Fatalf("list failed: %s", result.ForLLM)
	}
	if !strings.Contains(result.ForLLM, ownJob.ID) {
		t.Fatalf("list should include own job %s, got: %s", ownJob.ID, result.ForLLM)
	}
	for _, hiddenID := range []string{otherChatJob.ID, otherChannelJob.ID, commandJob.ID} {
		if strings.Contains(result.ForLLM, hiddenID) {
			t.Fatalf("list should not include hidden job %s, got: %s", hiddenID, result.ForLLM)
		}
	}
}

func TestCronTool_RemoteCannotAccessOtherChatJob(t *testing.T) {
	tool := newTestCronTool(t)
	job, err := tool.cronService.AddJob(
		"private",
		cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
		"secret",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-2")

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if !getResult.IsError || !strings.Contains(getResult.ForLLM, "not accessible") {
		t.Fatalf("expected inaccessible get, got: %+v", getResult)
	}

	updateResult := tool.Execute(ctx, map[string]any{"action": "update", "job_id": job.ID, "message": "changed"})
	if !updateResult.IsError || !strings.Contains(updateResult.ForLLM, "not accessible") {
		t.Fatalf("expected inaccessible update, got: %+v", updateResult)
	}
	unchanged, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job should still exist")
	}
	if unchanged.Payload.Message != "secret" {
		t.Fatalf("unauthorized update mutated job: %+v", unchanged.Payload)
	}
}

func TestCronTool_RemoteCannotAccessCommandJob(t *testing.T) {
	tool := newTestCronTool(t)
	job, err := tool.cronService.AddJob(
		"command",
		cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
		"run command",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	job.Payload.Command = "df -h"
	if err := tool.cronService.UpdateJob(job); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if !getResult.IsError || !strings.Contains(getResult.ForLLM, "not accessible") {
		t.Fatalf("expected inaccessible get, got: %+v", getResult)
	}

	updateResult := tool.Execute(ctx, map[string]any{"action": "update", "job_id": job.ID, "message": "changed"})
	if !updateResult.IsError || !strings.Contains(updateResult.ForLLM, "not accessible") {
		t.Fatalf("expected inaccessible update, got: %+v", updateResult)
	}
	unchanged, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job should still exist")
	}
	if unchanged.Payload.Message != "run command" || unchanged.Payload.Command != "df -h" {
		t.Fatalf("unauthorized update mutated command job: %+v", unchanged.Payload)
	}
}

func TestCronTool_AllowlistedRemoteCanAccessOwnCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-1"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to include own command job, got: %+v", listResult)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected get to access own command job, got: %s", getResult.ForLLM)
	}
	got := parseCronJobResult(t, getResult)
	if got.ID != job.ID || got.Payload.Command != "df -h" {
		t.Fatalf("get returned wrong command job: %+v", got)
	}

	updateResult := tool.Execute(ctx, map[string]any{
		"action":  "update",
		"job_id":  job.ID,
		"message": "updated command description",
	})
	if updateResult.IsError {
		t.Fatalf("expected update to access own command job, got: %s", updateResult.ForLLM)
	}
	updated, _ := tool.cronService.GetJob(job.ID)
	if updated.Payload.Message != "updated command description" || updated.Payload.Command != "df -h" {
		t.Fatalf("update returned wrong command payload: %+v", updated.Payload)
	}
}

func TestCronTool_AllowlistedRemoteCannotAccessOtherChatCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-2", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to hide other chat command job, got: %+v", listResult)
	}

	for _, action := range []string{"get", "update"} {
		args := map[string]any{"action": action, "job_id": job.ID}
		if action == "update" {
			args["message"] = "changed"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
			t.Fatalf("expected %s to reject other chat command job, got: %+v", action, result)
		}
	}
}

// TestCronTool_PicoJobsAreVisibleAcrossChats verifies job access on the Pico
// channel is scoped to the whole channel: it has a single owner (one shared
// token and the fixed pico-user sender), so every WebUI chat belongs to the
// same owner and a job created in one chat stays manageable from another.
func TestCronTool_PicoJobsAreVisibleAcrossChats(t *testing.T) {
	tool := newTestCronTool(t)
	picoJob := addTestCronJob(t, tool, "daily", "pico", "pico:chat-a", "")
	telegramJob := addTestCronJob(t, tool, "other", "telegram", "chat-1", "")
	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:chat-b")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError {
		t.Fatalf("list failed: %s", listResult.ForLLM)
	}
	if !strings.Contains(listResult.ForLLM, picoJob.ID) {
		t.Fatalf("list should include pico job from another chat, got: %s", listResult.ForLLM)
	}
	if strings.Contains(listResult.ForLLM, telegramJob.ID) {
		t.Fatalf("list should not include jobs of other channels, got: %s", listResult.ForLLM)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": picoJob.ID})
	if getResult.IsError {
		t.Fatalf("get from another pico chat failed: %s", getResult.ForLLM)
	}

	updateResult := tool.Execute(ctx, map[string]any{"action": "update", "job_id": picoJob.ID, "message": "updated"})
	if updateResult.IsError {
		t.Fatalf("update from another pico chat failed: %s", updateResult.ForLLM)
	}
	updated, ok := tool.cronService.GetJob(picoJob.ID)
	if !ok {
		t.Fatal("job should still exist")
	}
	if updated.Payload.Message != "updated" {
		t.Fatalf("update did not apply: %+v", updated.Payload)
	}

	removeResult := tool.Execute(ctx, map[string]any{"action": "remove", "job_id": picoJob.ID})
	if removeResult.IsError {
		t.Fatalf("remove from another pico chat failed: %s", removeResult.ForLLM)
	}
	if _, ok := tool.cronService.GetJob(picoJob.ID); ok {
		t.Fatal("job should have been removed")
	}
}

// TestCronTool_PicoCommandJobsStillRequireAllowlist verifies the
// command_allowed_remotes gate still applies to command jobs on the
// single-owner Pico channel, even though their visibility spans chats.
func TestCronTool_PicoCommandJobsStillRequireAllowlist(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "command", "pico", "pico:chat-a", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:chat-b")

	for _, action := range []string{"get", "update", "run", "remove"} {
		args := map[string]any{"action": action, "job_id": job.ID}
		if action == "update" {
			args["message"] = "changed"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
			t.Fatalf("expected %s to reject non-allowlisted pico command job, got: %+v", action, result)
		}
	}
	unchanged, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("rejected management must not remove the job")
	}
	if unchanged.Payload.Message != "command message" || unchanged.Payload.Command != "df -h" {
		t.Fatalf("rejected management mutated the job: %+v", unchanged.Payload)
	}

	allowedCfg := config.DefaultConfig()
	allowedCfg.Tools.Cron.CommandAllowedRemotes = []string{"pico"}
	allowedTool := newTestCronToolWithConfig(t, allowedCfg)
	allowedJob := addTestCronJob(t, allowedTool, "command", "pico", "pico:chat-a", "df -h")

	getResult := allowedTool.Execute(ctx, map[string]any{"action": "get", "job_id": allowedJob.ID})
	if getResult.IsError {
		t.Fatalf("allowlisted pico command job should be visible from another chat, got: %s", getResult.ForLLM)
	}
}

// TestCronTool_RunPicoJobFromAnotherChat verifies on-demand runs honor the
// channel-wide access of the single-owner Pico channel.
func TestCronTool_RunPicoJobFromAnotherChat(t *testing.T) {
	tool, ran := startRunnableCronTool(t, config.DefaultConfig())
	job := addTestCronJob(t, tool, "hourly", "pico", "pico:chat-a", "")
	ctx := toolshared.WithToolContext(context.Background(), "pico", "pico:chat-b")

	result := tool.Execute(ctx, map[string]any{"action": "run", "job_id": job.ID})
	if result.IsError {
		t.Fatalf("run from another pico chat failed: %s", result.ForLLM)
	}
	select {
	case id := <-ran:
		if id != job.ID {
			t.Fatalf("ran %s, want %s", id, job.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("job was not executed")
	}
	waitCronJobDone(t, tool, job.ID)
}

func TestCronTool_NonAllowlistedRemoteCannotAccessOwnCommandJob(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected list to hide non-allowlisted command job, got: %+v", listResult)
	}

	for _, action := range []string{"get", "update"} {
		args := map[string]any{"action": action, "job_id": job.ID}
		if action == "update" {
			args["message"] = "changed"
		}
		result := tool.Execute(ctx, args)
		if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
			t.Fatalf("expected %s to reject non-allowlisted command job, got: %+v", action, result)
		}
	}
}

func TestCronTool_WildcardRemoteCanAccessOwnCommandJob(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"*"}
	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	other := addTestCronJob(t, tool, "other", "telegram", "chat-2", "uptime")
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected wildcard list to include own command job, got: %+v", listResult)
	}
	if strings.Contains(listResult.ForLLM, other.ID) {
		t.Fatalf("wildcard list should still hide other chat job, got: %s", listResult.ForLLM)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected wildcard get to access own command job, got: %s", getResult.ForLLM)
	}
}

func TestCronTool_InternalChannelCanAccessAllCommandJobs(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

	listResult := tool.Execute(ctx, map[string]any{"action": "list"})
	if listResult.IsError || !strings.Contains(listResult.ForLLM, job.ID) {
		t.Fatalf("expected internal list to include command job, got: %+v", listResult)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("expected internal get to access command job, got: %s", getResult.ForLLM)
	}

	updateResult := tool.Execute(ctx, map[string]any{
		"action":  "update",
		"job_id":  job.ID,
		"message": "internal update",
	})
	if updateResult.IsError {
		t.Fatalf("expected internal update to access command job, got: %s", updateResult.ForLLM)
	}
}

func TestCronTool_AllowlistedRemoteCanManageOwnCommandJob(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram:chat-1"}
			tool := newTestCronToolWithConfig(t, cfg)
			job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
			if action == "enable" {
				tool.cronService.EnableJob(job.ID, false)
			}
			ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if result.IsError {
				t.Fatalf("expected %s to access own command job, got: %s", action, result.ForLLM)
			}

			saved, ok := tool.cronService.GetJob(job.ID)
			switch action {
			case "remove":
				if ok {
					t.Fatalf("remove should delete own command job: %+v", saved)
				}
			case "enable":
				if !ok || !saved.Enabled {
					t.Fatalf("enable should enable own command job: %+v", saved)
				}
			case "disable":
				if !ok || saved.Enabled {
					t.Fatalf("disable should disable own command job: %+v", saved)
				}
			}
		})
	}
}

func TestCronTool_RemoteCannotManageOtherChatJob(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
			tool := newTestCronToolWithConfig(t, cfg)
			job := addTestCronJob(t, tool, "command", "telegram", "chat-2", "df -h")
			ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
				t.Fatalf("expected %s to reject other chat job, got: %+v", action, result)
			}

			saved, ok := tool.cronService.GetJob(job.ID)
			if !ok {
				t.Fatalf("%s should not remove other chat job", action)
			}
			if !saved.Enabled {
				t.Fatalf("%s should not disable other chat job: %+v", action, saved)
			}
		})
	}
}

func TestCronTool_RemoteCannotManageCommandJobUnlessAllowlisted(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			tool := newTestCronTool(t)
			job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
			ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if !result.IsError || !strings.Contains(result.ForLLM, "not accessible") {
				t.Fatalf("expected %s to reject non-allowlisted command job, got: %+v", action, result)
			}

			saved, ok := tool.cronService.GetJob(job.ID)
			if !ok {
				t.Fatalf("%s should not remove non-allowlisted command job", action)
			}
			if !saved.Enabled {
				t.Fatalf("%s should not disable non-allowlisted command job: %+v", action, saved)
			}
		})
	}
}

func TestCronTool_InternalChannelCanManageAllJobs(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			tool := newTestCronTool(t)
			job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
			if action == "enable" {
				tool.cronService.EnableJob(job.ID, false)
			}
			ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if result.IsError {
				t.Fatalf("expected internal %s to access command job, got: %s", action, result.ForLLM)
			}

			saved, ok := tool.cronService.GetJob(job.ID)
			switch action {
			case "remove":
				if ok {
					t.Fatalf("internal remove should delete command job: %+v", saved)
				}
			case "enable":
				if !ok || !saved.Enabled {
					t.Fatalf("internal enable should enable command job: %+v", saved)
				}
			case "disable":
				if !ok || saved.Enabled {
					t.Fatalf("internal disable should disable command job: %+v", saved)
				}
			}
		})
	}
}

func TestCronTool_RemoteCanManageOwnNonCommandJob(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			tool := newTestCronTool(t)
			job := addTestCronJob(t, tool, "reminder", "telegram", "chat-1", "")
			if action == "enable" {
				tool.cronService.EnableJob(job.ID, false)
			}
			ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if result.IsError {
				t.Fatalf("expected %s to access own non-command job, got: %s", action, result.ForLLM)
			}
		})
	}
}

func TestCronTool_WildcardRemoteCanManageOwnCommandJob(t *testing.T) {
	for _, action := range []string{"remove", "enable", "disable"} {
		t.Run(action, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Tools.Cron.CommandAllowedRemotes = []string{"*"}
			tool := newTestCronToolWithConfig(t, cfg)
			job := addTestCronJob(t, tool, "command", "telegram", "chat-1", "df -h")
			if action == "enable" {
				tool.cronService.EnableJob(job.ID, false)
			}
			other := addTestCronJob(t, tool, "other", "telegram", "chat-2", "uptime")
			ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

			result := tool.Execute(ctx, map[string]any{"action": action, "job_id": job.ID})
			if result.IsError {
				t.Fatalf("expected wildcard %s to access own command job, got: %s", action, result.ForLLM)
			}

			otherResult := tool.Execute(ctx, map[string]any{"action": action, "job_id": other.ID})
			if !otherResult.IsError || !strings.Contains(otherResult.ForLLM, "not accessible") {
				t.Fatalf("wildcard %s should still reject other chat job, got: %+v", action, otherResult)
			}
		})
	}
}

func TestCronTool_CommandUpdateSafetyGates(t *testing.T) {
	t.Run("exec disabled", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Tools.Exec.Enabled = false
		tool := newTestCronToolWithConfig(t, cfg)
		ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
		job, err := tool.cronService.AddJob(
			"job",
			cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
			"message",
			"cli",
			"direct",
		)
		if err != nil {
			t.Fatalf("AddJob() error: %v", err)
		}

		result := tool.Execute(ctx, map[string]any{
			"action":          "update",
			"job_id":          job.ID,
			"command":         "df -h",
			"command_confirm": true,
		})

		if !result.IsError || !strings.Contains(result.ForLLM, "command execution is disabled") {
			t.Fatalf("expected exec disabled error, got: %+v", result)
		}
	})

	t.Run("allow_command disabled", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Tools.Cron.AllowCommand = false
		tool := newTestCronToolWithConfig(t, cfg)
		ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
		job, err := tool.cronService.AddJob(
			"job",
			cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
			"message",
			"cli",
			"direct",
		)
		if err != nil {
			t.Fatalf("AddJob() error: %v", err)
		}

		result := tool.Execute(ctx, map[string]any{
			"action":  "update",
			"job_id":  job.ID,
			"command": "df -h",
		})

		if !result.IsError || !strings.Contains(result.ForLLM, "tools.cron.allow_command") {
			t.Fatalf("expected allow_command error, got: %+v", result)
		}

		result = tool.Execute(ctx, map[string]any{
			"action":          "update",
			"job_id":          job.ID,
			"command":         "df -h",
			"command_confirm": true,
		})

		if !result.IsError || !strings.Contains(result.ForLLM, "tools.cron.allow_command") {
			t.Fatalf("expected command_confirm not to bypass allow_command, got: %s", result.ForLLM)
		}

		result = tool.Execute(ctx, map[string]any{
			"action":          "update",
			"job_id":          job.ID,
			"command":         "",
			"command_confirm": true,
		})

		if result.IsError {
			t.Fatalf("expected clearing an empty command to remain allowed, got: %s", result.ForLLM)
		}
		updated, _ := tool.cronService.GetJob(job.ID)
		if updated.Payload.Command != "" {
			t.Fatalf("command not cleared: %+v", updated.Payload)
		}
	})
	t.Run("clearing does not require confirm", func(t *testing.T) {
		cfg := config.DefaultConfig()
		cfg.Tools.Cron.AllowCommand = false
		tool := newTestCronToolWithConfig(t, cfg)
		ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
		job, err := tool.cronService.AddJob(
			"job",
			cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
			"message",
			"cli",
			"direct",
		)
		if err != nil {
			t.Fatalf("AddJob() error: %v", err)
		}
		job.Payload.Command = "df -h"
		if err := tool.cronService.UpdateJob(job); err != nil {
			t.Fatalf("UpdateJob() error: %v", err)
		}

		result := tool.Execute(ctx, map[string]any{
			"action":  "update",
			"job_id":  job.ID,
			"command": "",
		})
		if result.IsError {
			t.Fatalf("expected clearing command without confirm to succeed, got: %s", result.ForLLM)
		}
		updated, _ := tool.cronService.GetJob(job.ID)
		if updated.Payload.Command != "" {
			t.Fatalf("command not cleared: %+v", updated.Payload)
		}
	})
}

func TestCronTool_InternalCanAccessCommandJobFromAnyChannel(t *testing.T) {
	tool := newTestCronTool(t)
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	job, err := tool.cronService.AddJob(
		"command",
		cron.CronSchedule{Kind: "cron", Expr: "0 8 * * *"},
		"run command",
		"telegram",
		"chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	job.Payload.Command = "df -h"
	if err := tool.cronService.UpdateJob(job); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}

	getResult := tool.Execute(ctx, map[string]any{"action": "get", "job_id": job.ID})
	if getResult.IsError {
		t.Fatalf("get failed: %s", getResult.ForLLM)
	}
	got := parseCronJobResult(t, getResult)
	if got.Payload.Command != "df -h" || got.Payload.Channel != "telegram" || got.Payload.To != "chat-1" {
		t.Fatalf("get returned wrong command job: %+v", got.Payload)
	}

	updateResult := tool.Execute(ctx, map[string]any{
		"action":    "update",
		"job_id":    job.ID,
		"cron_expr": "30 10 * * *",
	})
	if updateResult.IsError {
		t.Fatalf("update failed: %s", updateResult.ForLLM)
	}
	updated, _ := tool.cronService.GetJob(job.ID)
	if updated.Payload.Command != "df -h" {
		t.Fatalf("command should be preserved: %+v", updated.Payload)
	}
	if updated.Schedule.Kind != "cron" || updated.Schedule.Expr != "30 10 * * *" {
		t.Fatalf("schedule not updated: %+v", updated.Schedule)
	}
}

func TestCronTool_ExecuteJobPublishesErrorWhenExecDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Exec.Enabled = false

	tool := newTestCronToolWithConfig(t, cfg)
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "df -h"

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() error = nil, want error when command execution is disabled (result %q)", got)
	}
	if !strings.Contains(err.Error(), "command execution is disabled") {
		t.Fatalf("ExecuteJob() error = %v, want mention of disabled command execution", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	var msg bus.OutboundMessage
	select {
	case msg = <-tool.msgBus.OutboundChan():
		// got message
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
	}
	if !strings.Contains(msg.Content, "command execution is disabled") {
		t.Fatalf("expected exec disabled message, got: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobPublishesAgentResponse(t *testing.T) {
	executor := &stubJobExecutor{response: "generated reply"}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-1"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "send me a poem"

	mustExecuteJobOK(t, tool, job)

	if !strings.HasPrefix(executor.lastKey, "agent:cron-job-1-") {
		t.Fatalf("sessionKey = %q, want agent:cron-job-1-{uuid}", executor.lastKey)
	}
	if executor.lastChan != "telegram" || executor.lastChatID != "chat-1" {
		t.Fatalf("executor target = %s/%s, want telegram/chat-1", executor.lastChan, executor.lastChatID)
	}
	if executor.lastPrompt != "send me a poem" {
		t.Fatalf("prompt = %q, want original message", executor.lastPrompt)
	}
	if executor.publishedResp != "generated reply" {
		t.Fatalf("published response = %q, want generated reply", executor.publishedResp)
	}
	if executor.publishedKey != executor.lastKey {
		t.Fatalf("published sessionKey = %q, want %q", executor.publishedKey, executor.lastKey)
	}
	if executor.publishedChan != "telegram" || executor.publishedChatID != "chat-1" {
		t.Fatalf("published target = %s/%s, want telegram/chat-1", executor.publishedChan, executor.publishedChatID)
	}
}

func TestCronTool_ExecuteJobSkipsEmptyAgentResponse(t *testing.T) {
	executor := &stubJobExecutor{}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-empty"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "say nothing"

	mustExecuteJobOK(t, tool, job)

	if executor.publishedResp != "" {
		t.Fatalf("unexpected published response: %q", executor.publishedResp)
	}
}

func TestIsSilentCronResponse(t *testing.T) {
	tests := []struct {
		name     string
		response string
		want     bool
	}{
		{name: "empty", response: "", want: true},
		{name: "whitespace only", response: " \n\t ", want: true},
		{name: "marker", response: "[SILENT]", want: true},
		{name: "marker lowercase and padded", response: "  [silent]\n", want: true},
		{name: "marker with note on same line", response: "[SILENT] no changes", want: true},
		{name: "marker first line", response: "[SILENT]\nNo changes detected.", want: true},
		{name: "marker last line", response: "No changes detected.\n[SILENT]", want: true},
		{name: "marker mid sentence", response: "Use [SILENT] to suppress delivery.", want: false},
		{name: "marker mid report", response: "Line one.\n[SILENT]\nLine three.", want: false},
		{name: "normal reply", response: "Disk usage is 95%.", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isSilentCronResponse(tt.response); got != tt.want {
				t.Fatalf("isSilentCronResponse(%q) = %v, want %v", tt.response, got, tt.want)
			}
		})
	}
}

func TestCronTool_ExecuteJobSkipsSilentAgentResponse(t *testing.T) {
	tests := []struct {
		name     string
		response string
	}{
		{name: "marker", response: "[SILENT]"},
		{name: "lowercase marker", response: "[silent]"},
		{name: "marker with note", response: "[SILENT] no changes detected"},
		{name: "whitespace only", response: "  \n\t "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			executor := &stubJobExecutor{response: tt.response}
			tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

			job := &cron.CronJob{ID: "job-silent"}
			job.Payload.Channel = "telegram"
			job.Payload.To = "chat-1"
			job.Payload.Message = "monitor something"

			mustExecuteJobOK(t, tool, job)

			if executor.publishedResp != "" {
				t.Fatalf("unexpected published response for %q: %q", tt.response, executor.publishedResp)
			}
		})
	}
}

func TestCronTool_ExecuteJobSkipsSilentCommandOutput(t *testing.T) {
	tests := []struct {
		name    string
		command string
	}{
		{name: "silence marker", command: "echo '[SILENT]'"},
		{name: "no output", command: "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			executor := &stubJobExecutor{}
			tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

			job := &cron.CronJob{}
			job.Payload.Channel = "cli"
			job.Payload.To = "direct"
			job.Payload.Command = tt.command

			mustExecuteJobOK(t, tool, job)

			if executor.deliveredText != "" {
				t.Fatalf("unexpected delivered command output: %q", executor.deliveredText)
			}
		})
	}
}

func TestCronTool_DescriptionOmitsSilenceMarker(t *testing.T) {
	tool := newTestCronTool(t)
	if desc := tool.Description(); strings.Contains(desc, constants.CronSilentMarker) {
		t.Fatalf(
			"cron tool description must not carry %s; the rule belongs to the scheduled-turn prompt",
			constants.CronSilentMarker,
		)
	}
}

func TestCronTool_ExecuteJobSkipsWhenMessageToolAlreadySent(t *testing.T) {
	executor := &stubJobExecutor{response: "Sent.", alreadySent: true}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-msg-sent"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "send weather"

	mustExecuteJobOK(t, tool, job)

	if executor.publishedResp != "" {
		t.Fatalf("expected no published response when message tool already sent, got: %q", executor.publishedResp)
	}
}

func TestCronTool_ExecuteJobRunsCommand(t *testing.T) {
	tool := newTestCronToolWithConfig(t, config.DefaultConfig())
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "echo cron-test-ok"

	mustExecuteJobOK(t, tool, job)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var msg bus.OutboundMessage
	select {
	case msg = <-tool.msgBus.OutboundChan():
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
	}
	if !strings.Contains(msg.Content, "cron-test-ok") {
		t.Fatalf("expected command output containing 'cron-test-ok', got: %s", msg.Content)
	}
	if strings.Contains(msg.Content, execRunMetaPrefix) {
		t.Fatalf("cron published the model-facing exec header: %s", msg.Content)
	}
}

// TestCronTool_ExecuteJobRunsAllowlistedRemoteCommandWithoutAllowRemote pins
// that the cron allowlist, not tools.exec.allow_remote, authorizes scheduled
// command jobs.
func TestCronTool_ExecuteJobRunsAllowlistedRemoteCommandWithoutAllowRemote(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
	cfg.Tools.Exec.AllowRemote = false

	tool := newTestCronToolWithConfig(t, cfg)
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")
	addResult := tool.Execute(ctx, map[string]any{
		"action":     "add",
		"message":    "remote command",
		"command":    "echo remote-cron-ok",
		"at_seconds": float64(60),
	})
	if addResult.IsError {
		t.Fatalf("scheduling allowlisted remote command failed: %s", addResult.ForLLM)
	}

	jobs := tool.cronService.ListJobs(false)
	if len(jobs) != 1 {
		t.Fatalf("expected 1 scheduled job, got %d", len(jobs))
	}
	job := jobs[0]

	mustExecuteJobOK(t, tool, &job)

	msg := waitCronOutboundMessage(t, tool)
	if !strings.Contains(msg.Content, "remote-cron-ok") {
		t.Fatalf("expected command output in job message, got: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobBlocksPersistedCommandWhenAllowCommandDisabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.AllowCommand = false

	tool := newTestCronToolWithConfig(t, cfg)
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "echo must-not-run"

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() = %q, want error when allow_command is disabled", got)
	}
	if !strings.Contains(err.Error(), "tools.cron.allow_command") {
		t.Fatalf("ExecuteJob() error = %v, want mention of tools.cron.allow_command", err)
	}

	msg := waitCronOutboundMessage(t, tool)
	if !strings.Contains(msg.Content, "tools.cron.allow_command") {
		t.Fatalf("expected allow_command refusal, got: %s", msg.Content)
	}
	if strings.Contains(msg.Content, "must-not-run") {
		t.Fatalf("refusal unexpectedly included command output: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobRechecksRemoteCommandAllowlist(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
	cfg.Tools.Exec.AllowRemote = false

	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "remote", "telegram", "chat-1", "echo must-not-run")

	// Simulate revoking the channel after the job was scheduled.
	tool.commandAllowedRemotes = nil

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() = %q, want error after allowlist revocation", got)
	}
	if !strings.Contains(err.Error(), "not allowed to run scheduled commands") {
		t.Fatalf("ExecuteJob() error = %v, want allowlist rejection", err)
	}

	msg := waitCronOutboundMessage(t, tool)
	if strings.Contains(msg.Content, "must-not-run") {
		t.Fatalf("revoked command ran and produced output: %s", msg.Content)
	}
	if !strings.Contains(msg.Content, "not allowed to run scheduled commands") {
		t.Fatalf("expected published revocation detail, got: %s", msg.Content)
	}
}

func TestCronTool_ExecuteJobReportsExecGuardDetail(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.Cron.CommandAllowedRemotes = []string{"telegram"}
	cfg.Tools.Exec.AllowRemote = false
	cfg.Tools.Exec.CustomDenyPatterns = []string{`^echo scheduled-blocked$`}

	tool := newTestCronToolWithConfig(t, cfg)
	job := addTestCronJob(t, tool, "remote", "telegram", "chat-1", "echo scheduled-blocked")

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() = %q, want guard rejection", got)
	}
	if !strings.Contains(err.Error(), "scheduled command failed:") {
		t.Fatalf("ExecuteJob() error = %v, want scheduled command failure", err)
	}
	detail := strings.TrimSpace(strings.TrimPrefix(err.Error(), "scheduled command failed:"))
	if detail == "" {
		t.Fatalf("ExecuteJob() error has empty detail: %v", err)
	}
	if !strings.Contains(detail, "safety guard") {
		t.Fatalf("ExecuteJob() detail = %q, want guard message", detail)
	}

	msg := waitCronOutboundMessage(t, tool)
	if !strings.Contains(msg.Content, detail) {
		t.Fatalf("published message %q does not contain detail %q", msg.Content, detail)
	}
}

// TestCronTool_ExecuteJobReportsDroppedOutput pins that a command job whose
// result cannot be published fails with the bus error instead of "ok".
func TestCronTool_ExecuteJobReportsDroppedOutput(t *testing.T) {
	tool := newTestCronToolWithConfig(t, config.DefaultConfig())
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "echo dropped-output"

	// A closed bus rejects the publish; the command itself already ran.
	tool.msgBus.Close()

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil || !strings.Contains(err.Error(), "deliver job output to cli:direct") {
		t.Fatalf("ExecuteJob() = %q, %v; want delivery error", got, err)
	}
}

// TestCronTool_ExecuteJobReportsCommandDeliveryFailure pins that the channel
// manager's send error, not just a bus hand-off error, reaches the run state.
func TestCronTool_ExecuteJobReportsCommandDeliveryFailure(t *testing.T) {
	cause := errors.New("channel send failed")
	executor := &stubJobExecutor{deliverErr: cause}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())
	job := &cron.CronJob{ID: "j-command"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Command = "echo hello"

	got, err := tool.ExecuteJob(context.Background(), job)
	if !errors.Is(err, cause) {
		t.Fatalf("ExecuteJob() = %q, %v; want wrapped %v", got, err, cause)
	}
	if executor.deliveredText == "" {
		t.Fatal("command output was not handed to the synchronous deliverer")
	}
}

// TestCronTool_ExecuteJobReportsAgentDeliveryFailure pins the same for agent
// jobs: the real delivery error reaches the run state, not "ok".
func TestCronTool_ExecuteJobReportsAgentDeliveryFailure(t *testing.T) {
	cause := errors.New("message bus backpressure")
	executor := &stubJobExecutor{response: "hello", deliverErr: cause}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())
	job := &cron.CronJob{ID: "j1"}
	job.Payload.Message = "say hello"

	got, err := tool.ExecuteJob(context.Background(), job)
	if !errors.Is(err, cause) {
		t.Fatalf("ExecuteJob() = %q, %v; want wrapped %v", got, err, cause)
	}
}

func TestCronTool_ExecuteJobReturnsErrorWithoutPublish(t *testing.T) {
	executor := &stubJobExecutor{
		response: "this response must not be published",
		err:      fmt.Errorf("agent failure"),
	}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	job := &cron.CronJob{ID: "job-err"}
	job.Payload.Channel = "telegram"
	job.Payload.To = "chat-1"
	job.Payload.Message = "do something"

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() error = nil, want error (result %q)", got)
	}
	if !strings.Contains(err.Error(), "agent failure") {
		t.Fatalf("ExecuteJob() error = %v, want wrapped agent failure", err)
	}

	if executor.publishedResp != "" {
		t.Fatalf("unexpected publish on error path: %q", executor.publishedResp)
	}
}

func TestCronTool_ExecuteJobFailureRecordedInJobState(t *testing.T) {
	executor := &stubJobExecutor{err: fmt.Errorf("agent failure")}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	// Same wiring as the gateway: the handler's error must reach the cron
	// service so the job state records the failed run instead of "ok".
	tool.cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
		return tool.ExecuteJob(context.Background(), job)
	})
	if err := tool.cronService.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	t.Cleanup(tool.cronService.Stop)

	everyMS := time.Hour.Milliseconds()
	job, err := tool.cronService.AddJob(
		"failing", cron.CronSchedule{Kind: "every", EveryMS: &everyMS}, "do it", "telegram", "chat-1",
	)
	if err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}
	if err := tool.cronService.RunJob(job.ID); err != nil {
		t.Fatalf("RunJob() error: %v", err)
	}
	waitCronJobDone(t, tool, job.ID)

	current, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared")
	}
	if current.State.LastStatus != "error" {
		t.Fatalf("lastStatus = %q, want error", current.State.LastStatus)
	}
	if !strings.Contains(current.State.LastError, "agent failure") {
		t.Fatalf("lastError = %q, want mention of agent failure", current.State.LastError)
	}
}

func TestCronTool_ExecuteJobDeliveryFailureRecordedInJobState(t *testing.T) {
	cause := errors.New("channel send failed")
	executor := &stubJobExecutor{deliverErr: cause}
	tool := newTestCronToolWithExecutorAndConfig(t, executor, config.DefaultConfig())

	tool.cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
		return tool.ExecuteJob(context.Background(), job)
	})
	if err := tool.cronService.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	t.Cleanup(tool.cronService.Stop)

	job := addTestCronJob(t, tool, "delivery-failure", "telegram", "chat-1", "echo hello")
	if err := tool.cronService.RunJob(job.ID); err != nil {
		t.Fatalf("RunJob() error: %v", err)
	}
	waitCronJobDone(t, tool, job.ID)

	current, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared")
	}
	if current.State.LastStatus != "error" {
		t.Fatalf("lastStatus = %q, want error", current.State.LastStatus)
	}
	if !strings.Contains(current.State.LastError, cause.Error()) {
		t.Fatalf("lastError = %q, want mention of %q", current.State.LastError, cause)
	}
}

func TestCronTool_ExecuteJobReportsCommandFailure(t *testing.T) {
	tool := newTestCronToolWithConfig(t, config.DefaultConfig())
	job := &cron.CronJob{}
	job.Payload.Channel = "cli"
	job.Payload.To = "direct"
	job.Payload.Command = "exit 3"

	got, err := tool.ExecuteJob(context.Background(), job)
	if err == nil {
		t.Fatalf("ExecuteJob() error = nil, want error for failing command (result %q)", got)
	}
	if !strings.Contains(err.Error(), "scheduled command failed") {
		t.Fatalf("ExecuteJob() error = %v, want scheduled command failure", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var msg bus.OutboundMessage
	select {
	case msg = <-tool.msgBus.OutboundChan():
	case <-ctx.Done():
		t.Fatal("timeout waiting for outbound message")
	}
	if !strings.Contains(msg.Content, "Error executing scheduled command") {
		t.Fatalf("expected failure message, got: %s", msg.Content)
	}
}

// startRunnableCronTool starts the tool's service with a handler that reports
// every executed job ID, so run requests can be observed.
func startRunnableCronTool(t *testing.T, cfg *config.Config) (*CronTool, chan string) {
	t.Helper()
	tool := newTestCronToolWithConfig(t, cfg)
	ran := make(chan string, 4)
	tool.cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
		ran <- job.ID
		return "ok", nil
	})
	if err := tool.cronService.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	t.Cleanup(tool.cronService.Stop)
	return tool, ran
}

// waitCronJobDone blocks until a triggered job has recorded its result, so the
// service's final store write cannot race the test's temp dir cleanup.
func waitCronJobDone(t *testing.T, tool *CronTool, jobID string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if job, ok := tool.cronService.GetJob(jobID); ok && job.State.LastStatus != "" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s never finished", jobID)
}

func TestCronTool_RunTriggersJobNow(t *testing.T) {
	tool, ran := startRunnableCronTool(t, config.DefaultConfig())
	job := addTestCronJob(t, tool, "hourly", "cli", "direct", "")
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")

	result := tool.Execute(ctx, map[string]any{"action": "run", "job_id": job.ID})
	if result.IsError {
		t.Fatalf("run failed: %s", result.ForLLM)
	}
	select {
	case id := <-ran:
		if id != job.ID {
			t.Fatalf("ran %s, want %s", id, job.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("job was not executed")
	}
	waitCronJobDone(t, tool, job.ID)
}

func TestCronTool_RunValidationAndAccess(t *testing.T) {
	tool, ran := startRunnableCronTool(t, config.DefaultConfig())
	own := addTestCronJob(t, tool, "own", "telegram", "chat-1", "")
	other := addTestCronJob(t, tool, "other", "telegram", "chat-2", "")
	command := addTestCronJob(t, tool, "cmd", "telegram", "chat-1", "df -h")
	ctx := toolshared.WithToolContext(context.Background(), "telegram", "chat-1")

	tests := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing id", map[string]any{"action": "run"}, "job_id is required for run"},
		{"unknown job", map[string]any{"action": "run", "job_id": "nope"}, "not found"},
		{"other chat", map[string]any{"action": "run", "job_id": other.ID}, "not accessible"},
		{
			"command job, remote not allowlisted",
			map[string]any{"action": "run", "job_id": command.ID},
			"not accessible",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tool.Execute(ctx, tt.args)
			if !result.IsError || !strings.Contains(result.ForLLM, tt.want) {
				t.Fatalf("want error containing %q, got: %+v", tt.want, result)
			}
		})
	}

	// Rejected requests must not have started anything.
	select {
	case id := <-ran:
		t.Fatalf("rejected run executed job %s", id)
	case <-time.After(100 * time.Millisecond):
	}

	if result := tool.Execute(ctx, map[string]any{"action": "run", "job_id": own.ID}); result.IsError {
		t.Fatalf("run of own job failed: %s", result.ForLLM)
	}
	waitCronJobDone(t, tool, own.ID)
}

func TestCronTool_RunReportsAlreadyRunning(t *testing.T) {
	tool := newTestCronTool(t)
	gate := make(chan struct{})
	started := make(chan struct{}, 1)
	tool.cronService.SetOnJob(func(job *cron.CronJob) (string, error) {
		started <- struct{}{}
		<-gate
		return "ok", nil
	})
	if err := tool.cronService.Start(); err != nil {
		t.Fatalf("Start() error: %v", err)
	}
	t.Cleanup(tool.cronService.Stop)

	job := addTestCronJob(t, tool, "slow", "cli", "direct", "")
	t.Cleanup(func() {
		close(gate)
		waitCronJobDone(t, tool, job.ID)
	})
	ctx := toolshared.WithToolContext(context.Background(), "cli", "direct")
	args := map[string]any{"action": "run", "job_id": job.ID}

	if result := tool.Execute(ctx, args); result.IsError {
		t.Fatalf("first run failed: %s", result.ForLLM)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("job did not start")
	}

	result := tool.Execute(ctx, args)
	if !result.IsError || !strings.Contains(result.ForLLM, "already running") {
		t.Fatalf("want already-running error, got: %+v", result)
	}
}

// TestCronTool_ListShowsLocalRunTimes verifies list output renders last and
// next run as local times next to the raw job metadata, so agents can report
// schedules without shelling out to a date command.
func TestCronTool_ListShowsLocalRunTimes(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "timed", "cli", "direct", "")

	last := time.Now().Add(-2 * time.Hour).UnixMilli()
	next := time.Now().Add(2 * time.Hour).UnixMilli()
	current, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job not found")
	}
	current.State.LastRunAtMS = &last
	current.State.LastStatus = "ok"
	current.State.NextRunAtMS = &next
	if err := tool.cronService.UpdateJob(current); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}

	result := tool.Execute(
		toolshared.WithToolContext(context.Background(), "cli", "direct"),
		map[string]any{"action": "list"},
	)
	if result.IsError {
		t.Fatalf("list failed: %s", result.ForLLM)
	}

	wantLast := "last run: " + time.UnixMilli(last).Format(cronLocalTimeLayout) + " (ok)"
	if !strings.Contains(result.ForLLM, wantLast) {
		t.Fatalf("list should show local last run %q, got: %s", wantLast, result.ForLLM)
	}
	wantNext := "next run: " + time.UnixMilli(next).Format(cronLocalTimeLayout)
	if !strings.Contains(result.ForLLM, wantNext) {
		t.Fatalf("list should show local next run %q, got: %s", wantNext, result.ForLLM)
	}
}

// TestCronTool_ListShowsOneTimeScheduleInLocalTime verifies one-time jobs show
// their target time in the schedule summary without duplicating it as next run.
func TestCronTool_ListShowsOneTimeScheduleInLocalTime(t *testing.T) {
	tool := newTestCronTool(t)
	atMS := time.Now().Add(45 * time.Minute).UnixMilli()
	if _, err := tool.cronService.AddJob(
		"once",
		cron.CronSchedule{Kind: "at", AtMS: &atMS},
		"once message",
		"cli",
		"direct",
	); err != nil {
		t.Fatalf("AddJob() error: %v", err)
	}

	result := tool.Execute(
		toolshared.WithToolContext(context.Background(), "cli", "direct"),
		map[string]any{"action": "list"},
	)
	if result.IsError {
		t.Fatalf("list failed: %s", result.ForLLM)
	}

	local := time.UnixMilli(atMS).Format(cronLocalTimeLayout)
	if want := "one-time at " + local; !strings.Contains(result.ForLLM, want) {
		t.Fatalf("list should show %q, got: %s", want, result.ForLLM)
	}
	if dup := "next run: " + local; strings.Contains(result.ForLLM, dup) {
		t.Fatalf("one-time job should not repeat its target as next run, got: %s", result.ForLLM)
	}
}

// TestFormatLocalTimeMS_ISO8601 verifies rendered times are ISO 8601
// (RFC 3339) with an offset and round-trip to the original instant.
func TestFormatLocalTimeMS_ISO8601(t *testing.T) {
	ms := int64(1792393200000)
	got := formatLocalTimeMS(&ms)
	if want := time.UnixMilli(ms).Format(time.RFC3339); got != want {
		t.Fatalf("formatLocalTimeMS() = %q, want %q", got, want)
	}
	parsed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("rendered time %q is not ISO 8601: %v", got, err)
	}
	if !parsed.Equal(time.UnixMilli(ms)) {
		t.Fatalf("rendered time %q does not round-trip the instant", got)
	}
	if empty := formatLocalTimeMS(nil); empty != "" {
		t.Fatalf("nil timestamp should render empty, got %q", empty)
	}
}

// TestCronTool_GetIncludesLocalTimesJSON verifies get keeps the raw epoch
// fields and adds derived local times under localTimes.
func TestCronTool_GetIncludesLocalTimesJSON(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "timed", "pico", "pico:chat-a", "")

	last := time.Now().Add(-90 * time.Minute).UnixMilli()
	next := time.Now().Add(30 * time.Minute).UnixMilli()
	current, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job not found")
	}
	current.State.LastRunAtMS = &last
	current.State.LastStatus = "ok"
	current.State.NextRunAtMS = &next
	if err := tool.cronService.UpdateJob(current); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}

	result := tool.Execute(
		toolshared.WithToolContext(context.Background(), "pico", "pico:chat-b"),
		map[string]any{"action": "get", "job_id": job.ID},
	)
	if result.IsError {
		t.Fatalf("get failed: %s", result.ForLLM)
	}

	// Existing consumers still parse the payload as a plain cron job.
	got := parseCronJobResult(t, result)
	if got.ID != job.ID {
		t.Fatalf("get returned wrong job: %+v", got)
	}
	if got.State.NextRunAtMS == nil || *got.State.NextRunAtMS != next {
		t.Fatalf("get payload lost nextRunAtMs: %+v", got.State)
	}

	var envelope struct {
		LocalTimes map[string]string `json:"localTimes"`
	}
	text := result.ForLLM
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		t.Fatalf("failed to parse get JSON %q: %v", result.ForLLM, err)
	}
	if want := time.UnixMilli(last).Format(cronLocalTimeLayout); envelope.LocalTimes["lastRun"] != want {
		t.Fatalf("localTimes.lastRun = %q, want %q", envelope.LocalTimes["lastRun"], want)
	}
	if want := time.UnixMilli(next).Format(cronLocalTimeLayout); envelope.LocalTimes["nextRun"] != want {
		t.Fatalf("localTimes.nextRun = %q, want %q", envelope.LocalTimes["nextRun"], want)
	}
}

// TestCronTool_UpdateIncludesLocalTimesJSON verifies update keeps the raw epoch
// fields and adds derived local times under localTimes.
func TestCronTool_UpdateIncludesLocalTimesJSON(t *testing.T) {
	tool := newTestCronTool(t)
	job := addTestCronJob(t, tool, "timed", "cli", "direct", "")

	last := time.Now().Add(-45 * time.Minute).UnixMilli()
	next := time.Now().Add(15 * time.Minute).UnixMilli()
	current, ok := tool.cronService.GetJob(job.ID)
	if !ok {
		t.Fatal("job not found")
	}
	current.State.LastRunAtMS = &last
	current.State.LastStatus = "ok"
	current.State.NextRunAtMS = &next
	if err := tool.cronService.UpdateJob(current); err != nil {
		t.Fatalf("UpdateJob() error: %v", err)
	}

	result := tool.Execute(
		toolshared.WithToolContext(context.Background(), "cli", "direct"),
		map[string]any{"action": "update", "job_id": job.ID, "message": "updated message"},
	)
	if result.IsError {
		t.Fatalf("update failed: %s", result.ForLLM)
	}

	got := parseCronJobResult(t, result)
	if got.Payload.Message != "updated message" {
		t.Fatalf("update returned wrong message: %+v", got.Payload)
	}
	if got.State.NextRunAtMS == nil || *got.State.NextRunAtMS != next {
		t.Fatalf("update payload lost nextRunAtMs: %+v", got.State)
	}

	var envelope struct {
		LocalTimes *cronJobLocalTimes `json:"localTimes"`
	}
	text := result.ForLLM
	if idx := strings.Index(text, "{"); idx >= 0 {
		text = text[idx:]
	}
	if err := json.Unmarshal([]byte(text), &envelope); err != nil {
		t.Fatalf("failed to parse update JSON %q: %v", result.ForLLM, err)
	}
	if envelope.LocalTimes == nil {
		t.Fatalf("update payload is missing localTimes: %s", result.ForLLM)
	}
	if want := time.UnixMilli(last).Format(cronLocalTimeLayout); envelope.LocalTimes.LastRun != want {
		t.Fatalf("localTimes.lastRun = %q, want %q", envelope.LocalTimes.LastRun, want)
	}
	if want := time.UnixMilli(next).Format(cronLocalTimeLayout); envelope.LocalTimes.NextRun != want {
		t.Fatalf("localTimes.nextRun = %q, want %q", envelope.LocalTimes.NextRun, want)
	}
}

func TestCronToolPromptDocumentsConfirmAndExamples(t *testing.T) {
	tool := &CronTool{}

	desc := tool.Description()
	for _, want := range []string{"'remind me in 10 minutes'", "'every 2 hours'"} {
		if !strings.Contains(desc, want) {
			t.Errorf("cron description missing %q: %s", want, desc)
		}
	}

	props, ok := tool.Parameters()["properties"].(map[string]any)
	if !ok {
		t.Fatal("cron parameters properties is not a map")
	}
	paramDesc := func(name string) string {
		prop, _ := props[name].(map[string]any)
		text, _ := prop["description"].(string)
		return text
	}
	confirmDesc := paramDesc("command_confirm")
	if !strings.Contains(confirmDesc, "cannot override tools.cron.allow_command") {
		t.Errorf("command_confirm description must document that it cannot override allow_command: %q", confirmDesc)
	}
	if strings.Contains(confirmDesc, "required when tools.cron.allow_command is false") {
		t.Errorf("command_confirm description must not advertise confirmation as an override: %q", confirmDesc)
	}
	if got := paramDesc("at_seconds"); !strings.Contains(got, "remind me in 10 minutes") {
		t.Errorf("at_seconds description missing natural-language example: %q", got)
	}
	if got := paramDesc("every_seconds"); !strings.Contains(got, "every 2 hours") ||
		!strings.Contains(got, "daily reminder") {
		t.Errorf("every_seconds description missing natural-language examples: %q", got)
	}
	wakeProp, _ := props["wake_session"].(map[string]any)
	if wakeProp["default"] != false {
		t.Errorf("wake_session default = %v, want false", wakeProp["default"])
	}
	if got := paramDesc("wake_session"); !strings.Contains(got, "exec sleep") ||
		!strings.Contains(got, "Default false") {
		t.Errorf("wake_session description must document default false and exec sleep replacement: %q", got)
	}
}

// TestFormatTimeMSInLocation verifies the rendered offset is RFC 3339: UTC
// renders as Z, while non-UTC zones carry a numeric offset.
func TestFormatTimeMSInLocation(t *testing.T) {
	ms := int64(1792393200000)
	tests := []struct {
		name string
		loc  *time.Location
		want string
	}{
		{"UTC", time.UTC, "2026-10-19T07:00:00Z"},
		{"fixed offset", time.FixedZone("CEST", 2*60*60), "2026-10-19T09:00:00+02:00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatTimeMSInLocation(&ms, tt.loc); got != tt.want {
				t.Fatalf("formatTimeMSInLocation() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestFormatTimeMSInLocation_TruncatesMilliseconds documents that RFC 3339
// output is second-granular even though the stored epoch value has milliseconds.
func TestFormatTimeMSInLocation_TruncatesMilliseconds(t *testing.T) {
	ms := int64(1792393200123)
	got := formatTimeMSInLocation(&ms, time.UTC)
	if want := "2026-10-19T07:00:00Z"; got != want {
		t.Fatalf("formatTimeMSInLocation() = %q, want %q", got, want)
	}
	parsed, err := time.Parse(time.RFC3339, got)
	if err != nil {
		t.Fatalf("rendered time %q is not ISO 8601: %v", got, err)
	}
	if want := int64(1792393200000); parsed.UnixMilli() != want {
		t.Fatalf("rendered time %q resolves to %d ms, want %d ms", got, parsed.UnixMilli(), want)
	}
}
