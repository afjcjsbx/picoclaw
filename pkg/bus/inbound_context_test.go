package bus

import "testing"

func TestNormalizeInboundMessage_ConversationID(t *testing.T) {
	msg := NormalizeInboundMessage(InboundMessage{
		Context: InboundContext{
			Channel:        " discord ",
			ChatID:         " channel-1 ",
			ConversationID: " tag-1 ",
		},
	})

	if msg.Context.ConversationID != "tag-1" {
		t.Fatalf("ConversationID = %q, want tag-1", msg.Context.ConversationID)
	}
	if msg.Context.Channel != "discord" || msg.Context.ChatID != "channel-1" {
		t.Fatalf("context was not normalized: %#v", msg.Context)
	}
}

func TestInboundContextIsZero_ConversationID(t *testing.T) {
	ctx := InboundContext{ConversationID: "tag-1"}
	if ctx.isZero() {
		t.Fatal("context with only a conversation ID must not be zero")
	}
}
