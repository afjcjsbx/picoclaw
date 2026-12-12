package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
)

func groupInbound(channel, chatID string) *bus.InboundContext {
	return &bus.InboundContext{
		Channel:          channel,
		ChatID:           chatID,
		ChatType:         "group",
		AllowSilentReply: true,
	}
}

func expectNoOutbound(t *testing.T, msgBus *bus.MessageBus) {
	t.Helper()
	select {
	case msg := <-msgBus.OutboundChan():
		t.Fatalf("unexpected outbound message: %q", msg.Content)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestPublishResponseForInbound_SuppressesSilentGroupReply(t *testing.T) {
	al, msgBus := newRecordTestLoop(t)
	cm := &recordingChannelManager{}
	al.channelManager = cm

	inbound := groupInbound("telegram", "-1001")
	published := al.PublishResponseForInbound(
		context.Background(),
		inbound,
		"telegram",
		"-1001",
		"agent:test",
		constants.SilentReplyMarker,
	)

	if published {
		t.Fatal("PublishResponseForInbound() = true, want suppressed")
	}
	expectNoOutbound(t, msgBus)
	if len(cm.dismissed) == 0 {
		t.Fatal("expected the placeholder/tool feedback cleanup to run")
	}
}

func TestPublishResponseForInbound_SuppressesSilentTelegramGroupWithoutFlag(t *testing.T) {
	al, msgBus := newRecordTestLoop(t)

	inbound := &bus.InboundContext{
		Channel:  "telegram",
		ChatID:   "-1001",
		ChatType: "group",
	}
	published := al.PublishResponseForInbound(
		context.Background(),
		inbound,
		"telegram",
		"-1001",
		"agent:test",
		constants.SilentReplyMarker,
	)

	if published {
		t.Fatal("PublishResponseForInbound() = true, want suppressed")
	}
	expectNoOutbound(t, msgBus)
}

func TestPublishResponseForInbound_DeliversSilentMarkerInDirectChat(t *testing.T) {
	al, msgBus := newRecordTestLoop(t)

	inbound := &bus.InboundContext{
		Channel:  "telegram",
		ChatID:   "123",
		ChatType: "direct",
	}
	published := al.PublishResponseForInbound(
		context.Background(),
		inbound,
		"telegram",
		"123",
		"agent:test",
		constants.SilentReplyMarker,
	)

	if !published {
		t.Fatal("PublishResponseForInbound() = false, want delivered")
	}
	select {
	case msg := <-msgBus.OutboundChan():
		if got := strings.TrimSpace(msg.Content); got != constants.SilentReplyMarker {
			t.Fatalf("outbound content = %q, want %q", got, constants.SilentReplyMarker)
		}
	case <-time.After(time.Second):
		t.Fatal("expected outbound message")
	}
}

func TestPublishResponseForInbound_StripsTrailingSilentMarker(t *testing.T) {
	al, msgBus := newRecordTestLoop(t)

	inbound := groupInbound("discord", "123")
	published := al.PublishResponseForInbound(
		context.Background(),
		inbound,
		"discord",
		"123",
		"agent:test",
		"Here is the answer.\n\n[SILENT]",
	)

	if !published {
		t.Fatal("PublishResponseForInbound() = false, want delivered")
	}
	select {
	case msg := <-msgBus.OutboundChan():
		if got := strings.TrimSpace(msg.Content); got != "Here is the answer." {
			t.Fatalf("outbound content = %q, want %q", got, "Here is the answer.")
		}
	case <-time.After(time.Second):
		t.Fatal("expected outbound message")
	}
}

func TestPromptBuildRequest_AddsSilentReplyInstructionForGroups(t *testing.T) {
	ts := &turnState{
		opts: processOptions{Dispatch: DispatchRequest{
			InboundContext: groupInbound("telegram", "-1001"),
		}},
	}
	req := promptBuildRequestForTurn(ts, nil, "", "hello", nil, config.DefaultConfig())

	found := false
	for _, part := range req.Overlays {
		if part.ID != "instruction.group_silent_reply" {
			continue
		}
		found = true
		if !strings.Contains(part.Content, constants.SilentReplyMarker) {
			t.Fatalf("silent reply instruction does not mention %q: %q", constants.SilentReplyMarker, part.Content)
		}
	}
	if !found {
		t.Fatal("group silent reply instruction missing from prompt overlays")
	}
}

func TestPromptBuildRequest_OmitsSilentReplyInstructionOutsideGroups(t *testing.T) {
	for _, inbound := range []*bus.InboundContext{
		{Channel: "telegram", ChatID: "123", ChatType: "direct"},
		{Channel: "slack", ChatID: "C123", ChatType: "channel"},
	} {
		ts := &turnState{
			opts: processOptions{Dispatch: DispatchRequest{InboundContext: inbound}},
		}
		req := promptBuildRequestForTurn(ts, nil, "", "hello", nil, config.DefaultConfig())
		for _, part := range req.Overlays {
			if part.ID == "instruction.group_silent_reply" {
				t.Fatalf("unexpected silent reply instruction for %+v", inbound)
			}
		}
	}
}
