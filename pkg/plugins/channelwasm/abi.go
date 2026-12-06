// Package channelwasm loads explicitly enabled channel plugins and runs ABI v1
// steps. Network operations described by a plugin are executed by the caller.
package channelwasm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/net/http/httpguts"
)

const (
	ABI        = 1
	StepExport = "channel_step"

	OpLoginStart = "login.start"
	OpLoginPoll  = "login.poll"
	OpPoll       = "poll"
	OpSendText   = "send.text"
	Prepare      = "prepare"
	Respond      = "response"

	maxMessageBytes = 2 << 20
)

type Request struct {
	Version int             `json:"v"`
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Phase   string          `json:"phase"`
	Data    json.RawMessage `json:"data"`
}

type Response struct {
	Version int             `json:"v"`
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	Data    json.RawMessage `json:"data"`
}

type HTTP struct {
	Method   string            `json:"method"`
	URL      string            `json:"url"`
	Headers  map[string]string `json:"headers"`
	BodyText string            `json:"body_text,omitempty"`
}

type HTTPResponse struct {
	Status   int    `json:"http_status"`
	BodyText string `json:"body_text"`
}

type Login struct {
	State     string `json:"state"`
	QRContent string `json:"qr_content,omitempty"`
	QRHandle  string `json:"qr_handle,omitempty"`
	PollHost  string `json:"poll_host,omitempty"`
	AccountID string `json:"account_id,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	BotToken  string `json:"bot_token,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
}

type Batch struct {
	Messages   []Message    `json:"messages"`
	NextCursor string       `json:"next_cursor"`
	ReplyState []ReplyState `json:"reply_state"`
}

type Message struct {
	ID       string `json:"id"`
	ChatID   string `json:"chat_id"`
	SenderID string `json:"sender_id"`
	Text     string `json:"text"`
}

type ReplyState struct {
	ChatID       string `json:"chat_id"`
	MessageID    string `json:"message_id,omitempty"`
	ContextToken string `json:"context_token"`
}

type Sent struct {
	MessageID string `json:"message_id,omitempty"`
}

type ProtocolError struct {
	Code            string `json:"code"`
	Message         string `json:"message,omitempty"`
	Retryable       bool   `json:"retryable,omitempty"`
	Reauthenticate  bool   `json:"reauthenticate,omitempty"`
	DeliveryUnknown bool   `json:"delivery_unknown,omitempty"`
}

// NewRequest constructs a request carrying a host-generated operation ID.
// Reuse that ID when building the response phase for the same operation.
func NewRequest(op, phase string, data any) (Request, error) {
	id, err := uuid.NewRandom()
	if err != nil {
		return Request{}, err
	}
	if data == nil {
		data = struct{}{}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return Request{}, errors.New("cannot encode channel plugin data")
	}
	req := Request{Version: ABI, ID: id.String(), Op: op, Phase: phase, Data: payload}
	return req, validateRequest(req)
}

func validateRequest(req Request) error {
	if req.Version != ABI || !validIdentifier(req.ID) {
		return errors.New("invalid channel plugin request version or ID")
	}
	if req.Op != OpLoginStart && req.Op != OpLoginPoll && req.Op != OpPoll && req.Op != OpSendText {
		return errors.New("unknown channel plugin operation")
	}
	if req.Phase != Prepare && req.Phase != Respond {
		return errors.New("unknown channel plugin phase")
	}
	if len(req.Data) > maxMessageBytes || !isJSONObject(req.Data) {
		return errors.New("invalid channel plugin request data")
	}
	if req.Phase == Respond {
		var data struct {
			Status   *int    `json:"http_status"`
			BodyText *string `json:"body_text"`
		}
		if !decodeObject(req.Data, &data) || data.Status == nil || data.BodyText == nil {
			return errors.New("invalid input HTTP response")
		}
		// A missing send receipt is represented explicitly rather than
		// reclassified as a failed delivery or an ordinary HTTP error.
		if *data.Status == 0 && req.Op == OpSendText && *data.BodyText == "" {
			return nil
		}
		if *data.Status < 100 || *data.Status > 599 {
			return errors.New("invalid input HTTP response")
		}
	}
	return nil
}

func parseResponse(req Request, raw []byte) (Response, error) {
	var response Response
	if len(raw) > maxMessageBytes || !decodeObject(raw, &response) || response.Version != ABI || response.ID != req.ID {
		return Response{}, errors.New("invalid channel plugin response envelope")
	}
	if response.Kind != "error" && response.Kind != expectedKind(req) {
		return Response{}, errors.New("channel plugin result kind does not match the operation phase")
	}
	if !validResultData(response, req.Op) {
		return Response{}, errors.New("invalid channel plugin result data")
	}
	return response, nil
}

func expectedKind(req Request) string {
	if req.Phase == Prepare {
		return "http"
	}
	switch req.Op {
	case OpLoginStart, OpLoginPoll:
		return "login"
	case OpPoll:
		return "batch"
	default:
		return "sent"
	}
}

func validResultData(response Response, op string) bool {
	switch response.Kind {
	case "http":
		var spec HTTP
		return decodeObject(response.Data, &spec) && validHTTP(spec)
	case "login":
		var login Login
		if !decodeObject(response.Data, &login) {
			return false
		}
		switch login.State {
		case "waiting", "scanned", "expired":
			if login.BotToken != "" {
				return false
			}
			return op != OpLoginStart || login.State != "waiting" || (login.QRContent != "" && login.QRHandle != "")
		case "confirmed":
			return validIdentifier(login.AccountID) && login.BotToken != ""
		}
	case "batch":
		var batch Batch
		if !decodeObject(response.Data, &batch) || batch.Messages == nil {
			return false
		}
		for _, msg := range batch.Messages {
			if !validIdentifier(msg.ChatID) || !validIdentifier(msg.SenderID) || msg.Text == "" ||
				(msg.ID != "" && !validIdentifier(msg.ID)) {
				return false
			}
		}
		for _, state := range batch.ReplyState {
			if !validIdentifier(state.ChatID) || state.ContextToken == "" ||
				(state.MessageID != "" && !validIdentifier(state.MessageID)) {
				return false
			}
		}
		return true
	case "sent":
		var sent Sent
		return decodeObject(response.Data, &sent) && (sent.MessageID == "" || validIdentifier(sent.MessageID))
	case "error":
		var failure ProtocolError
		return decodeObject(response.Data, &failure) && validIdentifier(failure.Code)
	}
	return false
}

func validHTTP(spec HTTP) bool {
	target, err := url.Parse(spec.URL)
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" ||
		target.User != nil || target.Fragment != "" || !httpguts.ValidHeaderFieldName(spec.Method) ||
		((spec.Method == http.MethodGet || spec.Method == http.MethodHead) && spec.BodyText != "") {
		return false
	}
	for key, value := range spec.Headers {
		if !httpguts.ValidHeaderFieldName(key) || !httpguts.ValidHeaderFieldValue(value) {
			return false
		}
	}
	return true
}

func validIdentifier(value string) bool {
	return value != "" && len(value) <= 512 && strings.TrimSpace(value) == value &&
		!strings.ContainsAny(value, "\x00\r\n")
}

func isJSONObject(raw []byte) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 1 && trimmed[0] == '{' && utf8.Valid(raw) && json.Valid(raw)
}

func decodeObject(raw []byte, dest any) bool {
	if !isJSONObject(raw) || !uniqueKeys(raw) {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dest) == nil && decoder.Decode(new(json.RawMessage)) == io.EOF
}

func uniqueKeys(raw []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if _, err := decoder.Token(); err != nil {
		return false
	}
	keys := map[string]struct{}{}
	for decoder.More() {
		field, err := decoder.Token()
		if err != nil {
			return false
		}
		name, ok := field.(string)
		if !ok {
			return false
		}
		key := strings.ToLower(name) // encoding/json also matches struct tags case-insensitively.
		if _, exists := keys[key]; exists {
			return false
		}
		keys[key] = struct{}{}
		if decoder.Decode(new(json.RawMessage)) != nil {
			return false
		}
	}
	return true
}
