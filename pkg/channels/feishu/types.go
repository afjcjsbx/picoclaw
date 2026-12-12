package feishu

// This file mirrors the subset of the Feishu/Lark Open Platform data model
// that this channel actually consumes. Keeping local structs avoids pulling
// the full official SDK (all IM, contact, calendar, ... services) into the
// binary for a dozen HTTP calls and one websocket event.

const (
	feishuBaseURL = "https://open.feishu.cn"
	larkBaseURL   = "https://open.larksuite.com"

	msgTypeText        = "text"
	msgTypePost        = "post"
	msgTypeInteractive = "interactive"
	msgTypeImage       = "image"
	msgTypeFile        = "file"
	msgTypeAudio       = "audio"
	msgTypeMedia       = "media"
)

// UserId is the set of IDs Feishu exposes for a user.
type UserId struct {
	UserId  *string `json:"user_id,omitempty"`
	OpenId  *string `json:"open_id,omitempty"`
	UnionId *string `json:"union_id,omitempty"`
}

// EventSender describes who sent an event.
type EventSender struct {
	SenderId   *UserId `json:"sender_id,omitempty"`
	SenderType *string `json:"sender_type,omitempty"`
	TenantKey  *string `json:"tenant_key,omitempty"`
}

// MentionEvent is an @mention embedded in an inbound message.
type MentionEvent struct {
	Key  *string `json:"key,omitempty"`
	Id   *UserId `json:"id,omitempty"`
	Name *string `json:"name,omitempty"`
}

// EventMessage is the message payload of an im.message.receive_v1 event.
type EventMessage struct {
	MessageId   *string         `json:"message_id,omitempty"`
	RootId      *string         `json:"root_id,omitempty"`
	ParentId    *string         `json:"parent_id,omitempty"`
	CreateTime  *string         `json:"create_time,omitempty"`
	UpdateTime  *string         `json:"update_time,omitempty"`
	ChatId      *string         `json:"chat_id,omitempty"`
	ThreadId    *string         `json:"thread_id,omitempty"`
	ChatType    *string         `json:"chat_type,omitempty"`
	MessageType *string         `json:"message_type,omitempty"`
	Content     *string         `json:"content,omitempty"`
	Mentions    []*MentionEvent `json:"mentions,omitempty"`
}

// Message is a message returned by the get-message API.
type Message struct {
	MessageId *string      `json:"message_id,omitempty"`
	RootId    *string      `json:"root_id,omitempty"`
	ParentId  *string      `json:"parent_id,omitempty"`
	ThreadId  *string      `json:"thread_id,omitempty"`
	MsgType   *string      `json:"msg_type,omitempty"`
	ChatId    *string      `json:"chat_id,omitempty"`
	Body      *MessageBody `json:"body,omitempty"`
}

// MessageBody carries the raw JSON content of a message.
type MessageBody struct {
	Content *string `json:"content,omitempty"`
}

// P2MessageReceiveV1Data is the "event" object of im.message.receive_v1.
type P2MessageReceiveV1Data struct {
	Sender  *EventSender  `json:"sender,omitempty"`
	Message *EventMessage `json:"message,omitempty"`
}

// P2MessageReceiveV1 is the im.message.receive_v1 event envelope.
type P2MessageReceiveV1 struct {
	Schema string                  `json:"schema,omitempty"`
	Header *eventHeader            `json:"header,omitempty"`
	Event  *P2MessageReceiveV1Data `json:"event,omitempty"`
}

type eventHeader struct {
	EventID    string `json:"event_id"`
	EventType  string `json:"event_type"`
	AppID      string `json:"app_id"`
	TenantKey  string `json:"tenant_key"`
	CreateTime string `json:"create_time"`
	Token      string `json:"token"`
}
