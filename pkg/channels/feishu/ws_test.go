package feishu

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWSFrameRoundTrip(t *testing.T) {
	frame := &wsFrame{
		SeqID:           42,
		LogID:           7,
		Service:         3,
		Method:          wsFrameTypeData,
		Headers:         []wsHeader{{Key: "type", Value: wsMessageTypeEvent}, {Key: "sum", Value: "1"}},
		PayloadEncoding: "json",
		PayloadType:     "event",
		Payload:         []byte(`{"hello":"world"}`),
		LogIDNew:        "log-new",
	}

	decoded, err := unmarshalWSFrame(marshalWSFrame(frame))
	if err != nil {
		t.Fatalf("unmarshalWSFrame() error = %v", err)
	}

	if decoded.SeqID != frame.SeqID || decoded.LogID != frame.LogID {
		t.Fatalf("ids = (%d,%d), want (%d,%d)", decoded.SeqID, decoded.LogID, frame.SeqID, frame.LogID)
	}
	if decoded.Service != frame.Service || decoded.Method != frame.Method {
		t.Fatalf("service/method = (%d,%d), want (%d,%d)", decoded.Service, decoded.Method, frame.Service, frame.Method)
	}
	if decoded.header("type") != wsMessageTypeEvent {
		t.Fatalf("type header = %q, want %q", decoded.header("type"), wsMessageTypeEvent)
	}
	if decoded.PayloadEncoding != frame.PayloadEncoding || decoded.PayloadType != frame.PayloadType {
		t.Fatalf("payload metadata lost: %#v", decoded)
	}
	if !bytes.Equal(decoded.Payload, frame.Payload) {
		t.Fatalf("payload = %q, want %q", decoded.Payload, frame.Payload)
	}
	if decoded.LogIDNew != frame.LogIDNew {
		t.Fatalf("LogIDNew = %q, want %q", decoded.LogIDNew, frame.LogIDNew)
	}
}

func TestDecryptFeishuEvent(t *testing.T) {
	const secret = "encrypt-key"
	plaintext := `{"schema":"2.0","header":{"event_type":"im.message.receive_v1"}}`

	encrypted := encryptFeishuPayload(t, plaintext, secret)
	decrypted, err := decryptFeishuEvent(encrypted, secret)
	if err != nil {
		t.Fatalf("decryptFeishuEvent() error = %v", err)
	}
	if string(decrypted) != plaintext {
		t.Fatalf("decrypted = %q, want %q", decrypted, plaintext)
	}
}

func TestWSClientDispatchMessageReceive(t *testing.T) {
	var received *P2MessageReceiveV1

	client := newFeishuWSClient("app", "secret", feishuBaseURL, "", func(
		_ context.Context,
		event *P2MessageReceiveV1,
	) error {
		received = event
		return nil
	})

	payload := []byte(`{
		"schema": "2.0",
		"header": {"event_type": "im.message.receive_v1"},
		"event": {
			"sender": {"sender_id": {"open_id": "ou_1"}, "tenant_key": "tenant_1"},
			"message": {
				"message_id": "om_1",
				"chat_id": "oc_1",
				"chat_type": "group",
				"message_type": "text",
				"content": "{\"text\":\"hello\"}"
			}
		}
	}`)

	if err := client.dispatch(context.Background(), payload); err != nil {
		t.Fatalf("dispatch() error = %v", err)
	}
	if received == nil || received.Event == nil || received.Event.Message == nil {
		t.Fatal("dispatch() did not deliver the message event")
	}
	if got := stringValue(received.Event.Message.MessageId); got != "om_1" {
		t.Fatalf("message_id = %q, want om_1", got)
	}
	if got := stringValue(received.Event.Sender.SenderId.OpenId); got != "ou_1" {
		t.Fatalf("sender open_id = %q, want ou_1", got)
	}
}

func TestWSClientDispatchIgnoresOtherEvents(t *testing.T) {
	called := false
	client := newFeishuWSClient("app", "secret", feishuBaseURL, "", func(
		context.Context,
		*P2MessageReceiveV1,
	) error {
		called = true
		return nil
	})

	payload, err := json.Marshal(map[string]any{
		"schema": "2.0",
		"header": map[string]string{"event_type": "im.chat.updated_v1"},
		"event":  map[string]any{},
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	if err := client.dispatch(context.Background(), payload); err != nil {
		t.Fatalf("dispatch() error = %v", err)
	}
	if called {
		t.Fatal("handler should not be called for unrelated events")
	}
}

func encryptFeishuPayload(t *testing.T, plaintext, secret string) string {
	t.Helper()

	key := sha256.Sum256([]byte(secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatalf("aes cipher: %v", err)
	}

	iv := bytes.Repeat([]byte{0x42}, aes.BlockSize)
	padding := aes.BlockSize - len(plaintext)%aes.BlockSize
	data := append([]byte(plaintext), bytes.Repeat([]byte{byte(padding)}, padding)...)

	encrypted := make([]byte, len(data))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(encrypted, data)

	return base64.StdEncoding.EncodeToString(append(iv, encrypted...))
}

func TestWSClientReceivesAndAcknowledgesEvent(t *testing.T) {
	eventCh := make(chan *P2MessageReceiveV1, 1)
	ackCh := make(chan wsFrame, 1)

	mux := http.NewServeMux()
	var serverURL string

	mux.HandleFunc(wsEndpointPath, func(w http.ResponseWriter, _ *http.Request) {
		endpoint := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws"
		writeJSON(t, w, map[string]any{
			"code": 0,
			"data": map[string]any{
				"URL":          endpoint,
				"ClientConfig": map[string]int{"PingInterval": 1},
			},
		})
	})

	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade websocket: %v", err)
			return
		}
		defer conn.Close()

		payload := []byte(`{
			"schema": "2.0",
			"header": {"event_type": "im.message.receive_v1"},
			"event": {"message": {"message_id": "om_1", "chat_id": "oc_1", "message_type": "text", "content": "{\"text\":\"hello\"}"}}
		}`)
		frame := &wsFrame{
			SeqID:   1,
			LogID:   2,
			Service: 1,
			Method:  wsFrameTypeData,
			Headers: []wsHeader{{Key: "type", Value: wsMessageTypeEvent}, {Key: "sum", Value: "1"}},
			Payload: payload,
		}
		if err := conn.WriteMessage(websocket.BinaryMessage, marshalWSFrame(frame)); err != nil {
			t.Errorf("write event frame: %v", err)
			return
		}

		for {
			_, message, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			ack, decodeErr := unmarshalWSFrame(message)
			if decodeErr != nil {
				t.Errorf("decode ack: %v", decodeErr)
				return
			}
			if ack.header("type") == wsMessageTypeEvent {
				ackCh <- *ack
				return
			}
		}
	})

	server := httptest.NewServer(mux)
	defer server.Close()
	serverURL = server.URL

	client := newFeishuWSClient("app", "secret", server.URL, "", func(
		_ context.Context,
		event *P2MessageReceiveV1,
	) error {
		eventCh <- event
		return nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() {
		_ = client.Start(ctx)
	}()

	select {
	case event := <-eventCh:
		if got := stringValue(event.Event.Message.MessageId); got != "om_1" {
			t.Fatalf("message_id = %q, want om_1", got)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for websocket event")
	}

	select {
	case ack := <-ackCh:
		var response struct {
			Code int `json:"code"`
		}
		if err := json.Unmarshal(ack.Payload, &response); err != nil {
			t.Fatalf("decode ack payload: %v", err)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("ack code = %d, want 200", response.Code)
		}
		if ack.header("biz_rt") == "" {
			t.Fatal("ack is missing biz_rt header")
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for websocket ack")
	}
}
