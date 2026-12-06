//go:build weixin_wasm_integration

package weixin

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/channels"
	"github.com/sipeed/picoclaw/pkg/config"
)

const (
	qaBot       = "qa-bot-account"
	qaPeer      = "qa-synthetic-peer"
	qaBotToken  = "qa-synthetic-bot-credential"
	qaQRHandle  = "qa-synthetic-qr-handle"
	qaQRDisplay = "https://example.invalid/qa-display"
	qaIlinkHost = "ilink-qa.weixin.qq.com"
	qaContextA  = "qa-synthetic-context-A"
	qaContextB  = "qa-synthetic-context-B"
	qaContextC  = "qa-synthetic-context-C"
	qaAmbiguous = "qa-synthetic-ambiguous-context"
	qaLostReply = "QA reply whose HTTP receipt is lost"
)

type qaWeixinRoundTripper func(*http.Request) (*http.Response, error)

func (f qaWeixinRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func qaHTTP(r *http.Request, body any) (*http.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(data)), Request: r,
	}, nil
}

func qaConfig(t *testing.T) (string, string) {
	t.Helper()
	packagePath := os.Getenv("PICOCLAW_QA_WEIXIN_PACKAGE")
	require.NotEmpty(t, packagePath, "set the directory of the packaged Weixin WASM module")
	home := t.TempDir()
	t.Setenv("PICOCLAW_HOME", home)
	configPath := filepath.Join(home, "config.json")
	t.Setenv("PICOCLAW_CONFIG", configPath)
	workspace := filepath.Join(home, "workspace")
	packageCopy := filepath.Join(workspace, "plugins", "weixin-ilink")
	require.NoError(t, os.MkdirAll(packageCopy, 0o700))
	var digest string
	for _, filename := range []string{"plugin.json", "channel.wasm"} {
		data, err := os.ReadFile(filepath.Join(packagePath, filename))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(packageCopy, filename), data, 0o600))
		if filename == "channel.wasm" {
			sum := sha256.Sum256(data)
			digest = hex.EncodeToString(sum[:])
		}
	}
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = workspace
	cfg.Channels[config.ChannelWeixin] = &config.Channel{
		Type: config.ChannelWeixin, AllowFrom: config.FlexibleStringSlice{qaPeer},
	}
	cfg.Plugins.Enabled = true
	cfg.Plugins.Directories = []string{filepath.Join(workspace, "plugins")}
	cfg.Plugins.Entries = map[string]config.PluginEntryConfig{
		"weixin-ilink": {Enabled: true, Path: packageCopy},
	}
	require.NoError(t, config.SaveConfig(configPath, cfg))
	return configPath, digest
}

func qaBind(t *testing.T, configPath, digest string) {
	t.Helper()
	var calls int
	original := http.DefaultTransport
	http.DefaultTransport = qaWeixinRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("iLink-App-Id") != "bot" || r.Header.Get("iLink-App-ClientVersion") != "131329" {
			return nil, fmt.Errorf("unauthorized or malformed synthetic login request")
		}
		switch {
		case calls == 1 && r.URL.Host == "ilinkai.weixin.qq.com" && r.URL.Path == "/ilink/bot/get_bot_qrcode" &&
			r.URL.Query().Get("bot_type") == "3":
			return qaHTTP(r, QRCodeResponse{Qrcode: qaQRHandle, QrcodeImgContent: qaQRDisplay})
		case calls == 2 && r.URL.Host == "ilinkai.weixin.qq.com" && r.URL.Path == "/ilink/bot/get_qrcode_status" &&
			r.URL.Query().Get("qrcode") == qaQRHandle:
			return qaHTTP(r, StatusResponse{Status: "scaned_but_redirect", RedirectHost: qaIlinkHost})
		case calls == 3 && r.URL.Host == qaIlinkHost && r.URL.Path == "/ilink/bot/get_qrcode_status" &&
			r.URL.Query().Get("qrcode") == qaQRHandle:
			return qaHTTP(r, StatusResponse{
				Status: "confirmed", BotToken: qaBotToken, IlinkBotID: qaBot,
				IlinkUserID: qaPeer, Baseurl: "https://" + qaIlinkHost + "/",
			})
		default:
			return nil, fmt.Errorf("unexpected synthetic QR step %d", calls)
		}
	})
	defer func() { http.DefaultTransport = original }()
	run := func(action string, state *qrState) qrReply {
		payload, err := json.Marshal(qrRequest{Action: action, State: state})
		require.NoError(t, err)
		var output bytes.Buffer
		require.NoError(t, ServeQRRequest(t.Context(), configPath, bytes.NewReader(payload), &output, AuthFlowOpts{}))
		require.NotContains(t, output.String(), qaBotToken)
		var reply qrReply
		require.NoError(t, json.Unmarshal(output.Bytes(), &reply))
		return reply
	}
	started := run("start", nil)
	require.Equal(t, "wait", started.Status)
	require.Equal(t, qaQRDisplay, started.QRContent)
	require.NotNil(t, started.State)
	require.NotNil(t, started.State.Plugin)
	require.Equal(t, digest, started.State.Plugin.Digest, "login must use the exact packaged WASM")
	scanned := run("poll", started.State)
	require.Equal(t, "scaned", scanned.Status)
	require.NotNil(t, scanned.State)
	require.Equal(t, qaIlinkHost, scanned.State.PollHost)
	confirmed := run("poll", scanned.State)
	require.Equal(t, qrReply{Status: "confirmed", AccountID: qaBot}, confirmed)
	require.Equal(t, 3, calls)
	plainConfig, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.NotContains(t, string(plainConfig), qaBotToken)
	_, settings := qaReadWeixinSettings(t, configPath)
	require.Equal(t, qaBotToken, settings.Token.String())
	require.Equal(t, qaBot, settings.AccountID)
}

func qaReadWeixinSettings(t *testing.T, configPath string) (*config.Config, *config.WeixinSettings) {
	t.Helper()
	cfg, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	binding := cfg.Channels.GetByType(config.ChannelWeixin)
	require.NotNil(t, binding)
	require.True(t, binding.Enabled)
	var settings config.WeixinSettings
	require.NoError(t, binding.Decode(&settings))
	return cfg, &settings
}

type qaTextTransport struct {
	usedCursor, nextCursor string
	batch                  []WeixinMessage
	pollWaiting, pollDone  chan struct{}
	mu                     sync.Mutex
	polls                  int
	sends                  []WeixinMessage
}

func qaHeader(header http.Header, name string) string {
	for key, values := range header {
		if strings.EqualFold(key, name) && len(values) == 1 {
			return values[0]
		}
	}
	return ""
}

func (f *qaTextTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	defer r.Body.Close()
	if r.Method != http.MethodPost || r.URL.Host != qaIlinkHost || r.URL.Scheme != "https" ||
		r.Header.Get("Authorization") != "Bearer "+qaBotToken || r.Header.Get("Content-Type") != "application/json" {
		return nil, fmt.Errorf("synthetic delivery did not use the bound account and HTTPS origin")
	}
	uin, decodeErr := base64.StdEncoding.DecodeString(qaHeader(r.Header, "X-WECHAT-UIN"))
	_, numberErr := strconv.ParseUint(string(uin), 10, 32)
	if qaHeader(r.Header, "AuthorizationType") != "ilink_bot_token" || decodeErr != nil || numberErr != nil {
		return nil, fmt.Errorf("the host did not add the expected synthetic account headers")
	}
	switch r.URL.Path {
	case "/ilink/bot/getupdates":
		var request GetUpdatesReq
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.BaseInfo.ChannelVersion != "2.1.1" {
			return nil, fmt.Errorf("invalid synthetic poll request")
		}
		f.mu.Lock()
		f.polls++
		poll := f.polls
		f.mu.Unlock()
		if poll == 1 && request.GetUpdatesBuf == f.usedCursor {
			return qaHTTP(r, GetUpdatesResp{Msgs: f.batch, GetUpdatesBuf: f.nextCursor})
		}
		if poll == 2 && request.GetUpdatesBuf == f.nextCursor {
			close(f.pollWaiting)
			<-r.Context().Done()
			close(f.pollDone)
			return nil, r.Context().Err()
		}
		return nil, fmt.Errorf("unexpected cursor or extra synthetic poll %d", poll)
	case "/ilink/bot/sendmessage":
		var request SendMessageReq
		if json.NewDecoder(r.Body).Decode(&request) != nil || request.BaseInfo.ChannelVersion != "2.1.1" ||
			request.Msg.ToUserID != qaPeer || len(request.Msg.ItemList) != 1 || request.Msg.ItemList[0].TextItem == nil {
			return nil, fmt.Errorf("invalid synthetic send request")
		}
		f.mu.Lock()
		f.sends = append(f.sends, request.Msg)
		f.mu.Unlock()
		if request.Msg.ItemList[0].TextItem.Text == qaLostReply {
			return nil, io.ErrUnexpectedEOF
		}
		return qaHTTP(r, struct {
			MessageID int64 `json:"message_id"`
		}{MessageID: 9223372036854775805})
	default:
		return nil, fmt.Errorf("unexpected synthetic iLink text operation")
	}
}

func (f *qaTextTransport) observeSends() []WeixinMessage {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]WeixinMessage(nil), f.sends...)
}

func qaInbound(id string, number int64, text, replyState string) WeixinMessage {
	return WeixinMessage{
		ClientID: id, MessageID: number, FromUserID: qaPeer, MessageType: MessageTypeUser,
		ItemList:     []MessageItem{{Type: MessageItemTypeText, TextItem: &TextItem{Text: text}}},
		ContextToken: replyState,
	}
}

func qaStartText(t *testing.T, configPath string, f *qaTextTransport) (*wasmWeixinChannel, *bus.MessageBus) {
	t.Helper()
	cfg, settings := qaReadWeixinSettings(t, configPath)
	messages := bus.NewMessageBus()
	channel, err := newConfiguredWeixinChannel(cfg, cfg.Channels.GetByType(config.ChannelWeixin), settings, messages)
	require.NoError(t, err)
	wasmChannel, ok := channel.(*wasmWeixinChannel)
	require.True(t, ok, "configured factory must select the WASM channel adapter")
	wasmChannel.SetName(config.ChannelWeixin)
	wasmChannel.transport = f
	require.NoError(t, wasmChannel.Start(t.Context()))
	t.Cleanup(func() { _ = wasmChannel.Stop(context.Background()) })
	return wasmChannel, messages
}

func qaReadInbound(t *testing.T, messages *bus.MessageBus, wantID, wantText string) bus.InboundMessage {
	t.Helper()
	select {
	case inbound := <-messages.InboundChan():
		if wantID == "" {
			require.NotEmpty(t, inbound.Context.MessageID, "host must identify an idless message for local delivery")
		} else {
			require.Equal(t, weixinKey("message", qaPeer, wantID), inbound.Context.MessageID)
		}
		require.Equal(t, qaPeer, inbound.Context.ChatID)
		require.Equal(t, qaPeer, inbound.Context.SenderID)
		require.Equal(t, config.ChannelWeixin, inbound.Context.Channel)
		require.Equal(t, "direct", inbound.Context.ChatType)
		require.Equal(t, wantText, inbound.Content)
		serialized, err := json.Marshal(inbound)
		require.NoError(t, err)
		for _, private := range []string{qaBotToken, qaContextA, qaContextB, qaContextC, qaAmbiguous} {
			require.NotContains(t, string(serialized), private)
		}
		return inbound
	case <-time.After(5 * time.Second):
		t.Fatal("synthetic inbound message was not published")
		return bus.InboundMessage{}
	}
}

func qaWait(t *testing.T, progress <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-progress:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func qaOutbound(id, text string, in bus.InboundMessage) bus.OutboundMessage {
	return bus.OutboundMessage{
		DeliveryID: id, Channel: in.Context.Channel, ChatID: in.Context.ChatID,
		Context: in.Context, Content: text,
	}
}

func TestWeixinWasmSyntheticAcceptance(t *testing.T) {
	configPath, digest := qaConfig(t)
	qaBind(t, configPath, digest)
	t.Log("real SDK login confirmed with synthetic credentials in isolated storage")

	firstMessage := qaInbound("qa-first-id", 0, "构建验证一", qaContextA)
	secondMessage := qaInbound("", 9223372036854775807, "构建验证二", qaContextB)
	denied := qaInbound("qa-denied-id", 0, "不应进入总线", "qa-denied-context")
	denied.FromUserID = "qa-other-peer"
	noContext := qaInbound("qa-no-context", 0, "有标识，无回复上下文", "")
	idlessA := qaInbound("", 0, "第一条无标识消息", "")
	idlessB := qaInbound("", 0, "第二条无标识消息", qaAmbiguous)
	before := &qaTextTransport{
		nextCursor:  "qa-cursor-1",
		batch:       []WeixinMessage{firstMessage, secondMessage, denied, noContext, idlessA, idlessB},
		pollWaiting: make(chan struct{}),
		pollDone:    make(chan struct{}),
	}
	channel, messages := qaStartText(t, configPath, before)
	first := qaReadInbound(t, messages, "qa-first-id", "构建验证一")
	second := qaReadInbound(t, messages, "9223372036854775807", "构建验证二")
	knownWithoutContext := qaReadInbound(t, messages, "qa-no-context", "有标识，无回复上下文")
	ambiguousA := qaReadInbound(t, messages, "", "第一条无标识消息")
	ambiguousB := qaReadInbound(t, messages, "", "第二条无标识消息")
	require.NotEqual(t, ambiguousA.Context.MessageID, ambiguousB.Context.MessageID)
	qaWait(t, before.pollWaiting, "the next poll to block")
	select {
	case <-messages.InboundChan():
		t.Fatal("the host dispatched a sender outside its allowlist")
	default:
	}
	unknown := qaOutbound("qa-unknown-context-delivery", "不得用最新上下文代发", first)
	unknown.Context.MessageID = "qa-unknown-message"
	explicitUnknown := qaOutbound("qa-explicit-unknown-delivery", "不得忽略未知的显式回复目标", first)
	explicitUnknown.ReplyToMessageID = "qa-explicit-unknown-message"
	for _, message := range []bus.OutboundMessage{
		qaOutbound("qa-missing-context-delivery", "不得回复缺少专属上下文的消息", knownWithoutContext),
		qaOutbound("qa-ambiguous-a-delivery", "不得把模糊上下文分配给第一条", ambiguousA),
		qaOutbound("qa-ambiguous-b-delivery", "不得把模糊上下文分配给第二条", ambiguousB),
		unknown, explicitUnknown,
	} {
		_, err := channel.Send(t.Context(), message)
		require.ErrorIs(t, err, channels.ErrSendFailed, message.DeliveryID)
	}
	require.Empty(t, before.observeSends(), "missing or ambiguous context must not cause any HTTP send")
	t.Log("missing, unknown, explicit-unknown and ambiguous reply contexts produced no HTTP send")

	receipt, err := channel.Send(t.Context(), qaOutbound("qa-delivery-first", "回复一", first))
	require.NoError(t, err)
	require.Equal(t, []string{"9223372036854775805"}, receipt)
	lost := qaOutbound("qa-delivery-lost", qaLostReply, second)
	_, err = channel.Send(t.Context(), lost)
	require.ErrorIs(t, err, channels.ErrSendFailed, "manager must not auto-retry an unknown delivery")
	require.ErrorContains(t, err, "receipt unavailable")
	_, err = channel.Send(t.Context(), lost)
	require.ErrorIs(t, err, channels.ErrSendFailed)
	wire := before.observeSends()
	require.Len(t, wire, 2)
	require.Equal(t, qaContextA, wire[0].ContextToken, "first same-chat message has its own reply context")
	require.Equal(t, qaContextB, wire[1].ContextToken, "second same-chat message has its own reply context")
	require.NotEmpty(t, strings.TrimSpace(wire[1].ClientID))
	require.NoError(t, channel.Stop(t.Context()))
	qaWait(t, before.pollDone, "the old poll to cancel")
	t.Log("normal channel received text, sent during the pending poll and kept one attempted POST for a lost receipt")

	thirdMessage := qaInbound("qa-after-id", 0, "重启验证", qaContextC)
	after := &qaTextTransport{
		usedCursor: "qa-cursor-1",
		nextCursor: "qa-cursor-2",
		batch: []WeixinMessage{
			firstMessage,
			thirdMessage,
		},
		pollWaiting: make(chan struct{}),
		pollDone:    make(chan struct{}),
	}
	restarted, resumedBus := qaStartText(t, configPath, after)
	third := qaReadInbound(t, resumedBus, "qa-after-id", "重启验证")
	qaWait(t, after.pollWaiting, "the resumed channel to commit the next cursor")
	select {
	case <-resumedBus.InboundChan():
		t.Fatal("the restarted channel redelivered a committed message")
	default:
	}
	_, err = restarted.Send(t.Context(), lost)
	require.ErrorIs(t, err, channels.ErrSendFailed, "unknown state must survive restart")
	require.ErrorContains(t, err, "receipt unavailable")
	require.Empty(t, after.observeSends())
	receipt, err = restarted.Send(t.Context(), qaOutbound("qa-delivery-retained-context", "使用重启前的回复上下文", first))
	require.NoError(t, err)
	require.Equal(t, []string{"9223372036854775805"}, receipt)
	receipt, err = restarted.Send(t.Context(), qaOutbound("qa-delivery-after", "重启回复", third))
	require.NoError(t, err)
	require.Equal(t, []string{"9223372036854775805"}, receipt)
	wire = after.observeSends()
	require.Len(t, wire, 2)
	require.Equal(t, qaContextA, wire[0].ContextToken)
	require.Equal(t, qaContextC, wire[1].ContextToken)
	require.NoError(t, restarted.Stop(t.Context()))
	qaWait(t, after.pollDone, "the resumed poll to cancel")
	t.Log(
		"fresh channel restored cursor, suppressed a committed duplicate and retained the unknown send without reposting",
	)
}
