package weixin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/config"
)

func TestCoreQRProtocolPersistsBindingWithoutReturningCredentials(t *testing.T) {
	const fixtureToken = "fixture-bot-token"
	var polls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			assert.Equal(t, "3", r.URL.Query().Get("bot_type"))
			_ = json.NewEncoder(w).Encode(QRCodeResponse{Qrcode: "fixture-code", QrcodeImgContent: "fixture-display"})
		case "/ilink/bot/get_qrcode_status":
			assert.Equal(t, "fixture-code", r.URL.Query().Get("qrcode"))
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(StatusResponse{Status: qrScanned})
				return
			}
			_ = json.NewEncoder(w).Encode(StatusResponse{
				Status:     qrConfirmed,
				BotToken:   fixtureToken,
				IlinkBotID: "fixture-account",
				Baseurl:    "https://example.com/",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	configPath := filepath.Join(t.TempDir(), "isolated.json")
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.MaxTokens = 3210
	require.NoError(t, config.SaveConfig(configPath, cfg))

	request := func(action string, state *qrState) qrReply {
		t.Helper()
		payload, err := json.Marshal(qrRequest{Action: action, State: state})
		require.NoError(t, err)
		var output bytes.Buffer
		require.NoError(t, ServeQRRequest(t.Context(), configPath, bytes.NewReader(payload), &output,
			AuthFlowOpts{BaseURL: upstream.URL}))
		require.NotContains(t, output.String(), fixtureToken)
		var reply qrReply
		require.NoError(t, json.Unmarshal(output.Bytes(), &reply))
		return reply
	}
	started := request("start", nil)
	require.Equal(t, qrWait, started.Status)
	require.Equal(t, "fixture-display", started.QRContent)
	require.NotNil(t, started.State)
	updated := request("poll", started.State)
	require.Equal(t, qrScanned, updated.Status)
	confirmed := request("poll", updated.State)
	require.Equal(t, qrConfirmed, confirmed.Status)
	require.Equal(t, "fixture-account", confirmed.AccountID)
	require.Nil(t, confirmed.State)

	saved, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	require.Equal(t, 3210, saved.Agents.Defaults.MaxTokens)
	channel := saved.Channels.Get(config.ChannelWeixin)
	require.NotNil(t, channel)
	require.True(t, channel.Enabled)
	var settings config.WeixinSettings
	require.NoError(t, channel.Decode(&settings))
	require.Equal(t, fixtureToken, settings.Token.String())
	require.Equal(t, "fixture-account", settings.AccountID)
	require.Equal(t, "https://example.com/", settings.BaseURL)
	mainConfig, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.NotContains(t, string(mainConfig), fixtureToken)
}

func TestCoreQRProtocolExpiredOrInvalidHostDoesNotPoll(t *testing.T) {
	state := &qrState{Code: "fixture-code", Status: qrWait, ExpiresAt: time.Now().Add(-time.Minute)}
	reply, err := executeQRRequest(t.Context(), "", qrRequest{Action: "poll", State: state}, AuthFlowOpts{})
	require.NoError(t, err)
	require.Equal(t, qrExpired, reply.Status)
	state.Status = qrWait
	state.PollHost = "127.0.0.1:8080"
	_, err = executeQRRequest(t.Context(), "", qrRequest{Action: "poll", State: state}, AuthFlowOpts{})
	require.Error(t, err)
	require.True(t, validQRRedirectHost("ilinkai-sz.weixin.qq.com"))
}

func TestCoreQRProtocolDoesNotFollowCrossOriginHTTPRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("QR request followed a cross-origin HTTP redirect")
		http.NotFound(w, r)
	}))
	t.Cleanup(other.Close)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	t.Cleanup(upstream.Close)

	var output bytes.Buffer
	request := bytes.NewBufferString(`{"action":"start"}`)
	require.NoError(t, ServeQRRequest(t.Context(), "", request, &output, AuthFlowOpts{BaseURL: upstream.URL}))
	var reply qrReply
	require.NoError(t, json.Unmarshal(output.Bytes(), &reply))
	require.Equal(t, "error", reply.Status)
}
