// PicoClaw - Ultra-lightweight personal AI agent

package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/cron"
	"github.com/sipeed/picoclaw/pkg/tools"
)

// A scheduled job bound to an existing conversation must not persist its cron
// prompt there; only the delivered reply is appended, so recurring WebUI jobs
// stay in the chat without flooding the transcript with synthetic user turns.
func TestProcessScheduledWithChannel_KeepsPromptOutOfConversation(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	al := NewAgentLoop(cfg, bus.NewMessageBus(), &simpleMockProvider{response: "time is 12:00"})
	defer al.Close()

	const channelName = "pico"
	const chatID = "pico:session-1"
	msg := bus.InboundMessage{Context: bus.InboundContext{
		Channel:  channelName,
		ChatID:   chatID,
		ChatType: "direct",
		SenderID: "pico-user",
	}}
	route, _, err := al.resolveMessageRoute(msg)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	sessionKey := al.allocateRouteSession(route, msg).SessionKey

	ctx := context.Background()
	if _, turnErr := al.ProcessDirectWithChannel(ctx, "hello", sessionKey, channelName, chatID); turnErr != nil {
		t.Fatalf("initial turn error = %v", turnErr)
	}

	agent := al.GetRegistry().GetDefaultAgent()
	before, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetHistory() before = %v", err)
	}

	response, err := al.ProcessScheduledWithChannel(
		ctx, "tell me the current time", sessionKey, channelName, chatID,
	)
	if err != nil {
		t.Fatalf("ProcessScheduledWithChannel() error = %v", err)
	}
	if response == "" {
		t.Fatal("ProcessScheduledWithChannel() returned an empty response")
	}

	afterScheduled, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetHistory() after scheduled turn = %v", err)
	}
	if len(afterScheduled) != len(before) {
		t.Fatalf("scheduled turn persisted %d messages, want no change (%d)", len(afterScheduled), len(before))
	}
	for _, message := range afterScheduled {
		if message.Content == "tell me the current time" {
			t.Fatal("scheduled prompt leaked into the target conversation")
		}
	}

	if deliverErr := al.DeliverScheduledResponse(
		ctx, channelName, chatID, sessionKey, "agent:cron-job-1-run-1", response,
	); deliverErr != nil {
		t.Fatalf("DeliverScheduledResponse() error = %v", deliverErr)
	}

	afterDelivery, err := agent.Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetHistory() after delivery = %v", err)
	}
	if len(afterDelivery) != len(before)+1 {
		t.Fatalf("delivered session has %d messages, want %d", len(afterDelivery), len(before)+1)
	}
	last := afterDelivery[len(afterDelivery)-1]
	if last.Role != "assistant" || last.Content != response {
		t.Fatalf("last message = %+v, want assistant %q", last, response)
	}
}

// End-to-end through the cron tool: a job bound to the WebUI conversation runs
// there, delivers once, and leaves only the reply in the transcript.
func TestCronToolBoundJobDeliversInConversation(t *testing.T) {
	cfg := &config.Config{
		Agents: config.AgentsConfig{
			Defaults: config.AgentDefaults{
				Workspace:         t.TempDir(),
				ModelName:         "test-model",
				MaxTokens:         4096,
				MaxToolIterations: 10,
			},
		},
	}
	msgBus := bus.NewMessageBus()
	al := NewAgentLoop(cfg, msgBus, &simpleMockProvider{response: "time is 12:00"})
	defer al.Close()

	const channelName = "pico"
	const chatID = "pico:session-1"
	msg := bus.InboundMessage{Context: bus.InboundContext{
		Channel:  channelName,
		ChatID:   chatID,
		ChatType: "direct",
		SenderID: "pico-user",
	}}
	route, _, err := al.resolveMessageRoute(msg)
	if err != nil {
		t.Fatalf("resolveMessageRoute() error = %v", err)
	}
	sessionKey := al.allocateRouteSession(route, msg).SessionKey

	ctx := context.Background()
	if _, turnErr := al.ProcessDirectWithChannel(ctx, "hello", sessionKey, channelName, chatID); turnErr != nil {
		t.Fatalf("initial turn error = %v", turnErr)
	}

	cronService := cron.NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	tool, err := tools.NewCronTool(cronService, al, msgBus, t.TempDir(), false, 0, config.DefaultConfig())
	if err != nil {
		t.Fatalf("NewCronTool() error = %v", err)
	}
	job := &cron.CronJob{
		ID: "job-bound",
		Payload: cron.CronPayload{
			Message:          "tell me the current time",
			Channel:          channelName,
			To:               chatID,
			TargetSessionKey: sessionKey,
		},
	}
	if _, jobErr := tool.ExecuteJob(ctx, job); jobErr != nil {
		t.Fatalf("ExecuteJob() error = %v", jobErr)
	}

	select {
	case outbound := <-msgBus.OutboundChan():
		if outbound.Content != "time is 12:00" {
			t.Fatalf("outbound content = %q, want the scheduled reply", outbound.Content)
		}
		if outbound.ChatID != chatID {
			t.Fatalf("outbound chat ID = %q, want %q", outbound.ChatID, chatID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the scheduled reply")
	}

	history, err := al.GetRegistry().GetDefaultAgent().Sessions.GetHistory(ctx, sessionKey)
	if err != nil {
		t.Fatalf("GetHistory() error = %v", err)
	}
	for _, message := range history {
		if strings.Contains(message.Content, "tell me the current time") {
			t.Fatalf("cron prompt leaked into the conversation: %+v", history)
		}
	}
	last := history[len(history)-1]
	if last.Role != "assistant" || last.Content != "time is 12:00" {
		t.Fatalf("last message = %+v, want delivered assistant reply", last)
	}
}
