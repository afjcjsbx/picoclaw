package weixin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

const (
	fixtureQRHandle  = "synthetic-private-handle"
	fixtureQRDisplay = "https://example.invalid/synthetic-qr"
	fixtureQRToken   = "fixture-private-bot-token"
	fixtureQRHost    = "ilink-demo.weixin.qq.com"
)

func TestWasmQRDriverConvertsContinuationAndKeepsBindingPrivate(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.json")
	require.NoError(t, config.SaveConfig(configPath, config.DefaultConfig()))
	identity := qrPluginRevision{ID: "fixture-weixin", ABI: channelwasm.ABI, Digest: "fixture-revision"}
	var phases int
	driver := qrDriver{
		opts:   normalizeAuthFlow(AuthFlowOpts{}),
		plugin: &identity,
		step: func(_ context.Context, op string, input map[string]string, output any) error {
			login := output.(*channelwasm.Login)
			phases++
			switch phases {
			case 1:
				require.Equal(t, channelwasm.OpLoginStart, op)
				require.Empty(t, input)
				*login = channelwasm.Login{State: "waiting", QRHandle: fixtureQRHandle, QRContent: fixtureQRDisplay}
			case 2:
				require.Equal(t, channelwasm.OpLoginPoll, op)
				require.Equal(t, map[string]string{"qr_handle": fixtureQRHandle}, input)
				*login = channelwasm.Login{State: "scanned", PollHost: fixtureQRHost}
			case 3:
				require.Equal(t, channelwasm.OpLoginPoll, op)
				require.Equal(t, map[string]string{"qr_handle": fixtureQRHandle, "poll_host": fixtureQRHost}, input)
				return &pluginProtocolError{
					protocol: channelwasm.ProtocolError{Retryable: true, Message: fixtureQRToken},
				}
			case 4:
				require.Equal(t, channelwasm.OpLoginPoll, op)
				*login = channelwasm.Login{
					State: "confirmed", BotToken: fixtureQRToken, AccountID: "fixture-account",
					UserID: "fixture-user", BaseURL: "https://" + fixtureQRHost + "/",
				}
			default:
				t.Fatal("extra protocol step")
			}
			return nil
		},
	}
	state, display, err := driver.start(t.Context())
	require.NoError(t, err)
	require.Equal(t, qrWait, state.Status)
	require.Equal(t, fixtureQRDisplay, display)
	require.Equal(t, identity, *state.Plugin)
	require.True(t, state.ExpiresAt.After(time.Now()))
	encodedState, err := json.Marshal(state)
	require.NoError(t, err)
	var resumed qrState
	require.NoError(t, json.Unmarshal(encodedState, &resumed))
	reply := driver.pollReply(t.Context(), configPath, &resumed)
	require.Equal(t, qrScanned, reply.Status)
	require.Equal(t, fixtureQRHost, reply.State.PollHost)
	reply = driver.pollReply(t.Context(), configPath, reply.State)
	require.Equal(t, qrScanned, reply.Status)
	require.Empty(t, reply.Error)
	reply = driver.pollReply(t.Context(), configPath, reply.State)
	require.Equal(t, qrReply{Status: qrConfirmed, AccountID: "fixture-account"}, reply)
	encodedReply, err := json.Marshal(reply)
	require.NoError(t, err)
	require.NotContains(t, string(encodedReply), fixtureQRToken)
	require.NotContains(t, string(encodedReply), fixtureQRHandle)
	requireWasmQRBinding(t, configPath)
}

func TestWasmQRDriverRejectsUntrustedRedirectAndBindingOrigins(t *testing.T) {
	for _, item := range []struct {
		name  string
		login channelwasm.Login
	}{
		{"redirect", channelwasm.Login{State: "scanned", PollHost: "example.invalid"}},
		{"binding", channelwasm.Login{State: "confirmed", BotToken: fixtureQRToken, BaseURL: "https://example.invalid/"}},
	} {
		t.Run(item.name, func(t *testing.T) {
			identity := qrPluginRevision{ID: "fixture-weixin", ABI: channelwasm.ABI, Digest: "fixture-revision"}
			driver := qrDriver{
				plugin: &identity,
				step: func(_ context.Context, _ string, _ map[string]string, output any) error {
					*output.(*channelwasm.Login) = item.login
					return nil
				},
			}
			state := qrState{
				Code:      fixtureQRHandle,
				Status:    qrWait,
				ExpiresAt: time.Now().Add(time.Minute),
				Plugin:    &identity,
			}
			configPath := filepath.Join(t.TempDir(), "must-not-create.json")
			reply := driver.pollReply(t.Context(), configPath, &state)
			require.Equal(t, "error", reply.Status)
			require.NotContains(t, reply.Error, "example.invalid")
			require.NotContains(t, reply.Error, fixtureQRToken)
			require.NoFileExists(t, configPath)
		})
	}
}

func TestQRSelectionDoesNotFallbackForAnEnabledBrokenWasmPlugin(t *testing.T) {
	for _, item := range []struct {
		name string
		abi  int
	}{
		{"missing module", channelwasm.ABI},
		{"wrong ABI", channelwasm.ABI + 1},
	} {
		t.Run(item.name, func(t *testing.T) {
			configPath, _ := wasmQRConfig(t, nil, item.abi)
			t.Setenv("NO_PROXY", "*")
			var calls int
			useQRTransport(t, qrTestRoundTripper(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, errors.New("unexpected network request")
			}))
			reply, _ := runWasmQRRequest(t, configPath, "start", nil)
			require.Equal(t, "error", reply.Status)
			require.Contains(t, reply.Error, "channel plugin")
			require.Nil(t, reply.State)
			require.Zero(t, calls)
		})
	}
}

func TestQRInfoReadsOnlyTheConfiguredDriverDeclaration(t *testing.T) {
	configPath, module := wasmQRConfig(t, nil, channelwasm.ABI)
	var calls int
	useQRTransport(t, qrTestRoundTripper(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, errors.New("unexpected network request")
	}))
	require.NoFileExists(t, module)
	info, raw := runWasmQRRequest(t, configPath, "info", nil)
	require.Equal(t, qrReply{Status: "ok", Adapter: &qrAdapterInfo{ID: "weixin-ilink", ABI: 1}}, info)
	require.JSONEq(t, `{"status":"ok","adapter":{"id":"weixin-ilink","abi":1}}`, raw)
	cfg, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	cfg.Plugins.Enabled = false
	require.NoError(t, config.SaveConfig(configPath, cfg))
	_, raw = runWasmQRRequest(t, configPath, "info", nil)
	require.JSONEq(t, `{"status":"ok","adapter":{"id":"native"}}`, raw)
	_, err = executeQRRequest(t.Context(), configPath, qrRequest{Action: "info", State: &qrState{}}, AuthFlowOpts{})
	require.ErrorContains(t, err, "unexpected WeChat QR state for info")
	require.Zero(t, calls)
}

// This test can use the release Wasm from the sibling plugin repository without
// adding a second copy of the production plugin to the core repository.
func TestWasmQRProtocolWithCompiledPlugin(t *testing.T) {
	fixturePath := os.Getenv("PICOCLAW_TEST_WEIXIN_WASM")
	if fixturePath == "" {
		t.Skip("PICOCLAW_TEST_WEIXIN_WASM is not set")
	}
	wasm, err := os.ReadFile(fixturePath)
	require.NoError(t, err)
	configPath, module := wasmQRConfig(t, wasm, channelwasm.ABI)
	var starts, polls int
	useQRTransport(t, qrTestRoundTripper(func(r *http.Request) (*http.Response, error) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "https", r.URL.Scheme)
		var payload any
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			starts++
			assert.Equal(t, "ilinkai.weixin.qq.com", r.URL.Host)
			assert.Equal(t, "3", r.URL.Query().Get("bot_type"))
			payload = QRCodeResponse{Qrcode: fixtureQRHandle, QrcodeImgContent: fixtureQRDisplay}
		case "/ilink/bot/get_qrcode_status":
			polls++
			assert.Equal(t, fixtureQRHandle, r.URL.Query().Get("qrcode"))
			if polls == 1 {
				assert.Equal(t, "ilinkai.weixin.qq.com", r.URL.Host)
				payload = StatusResponse{Status: "scaned_but_redirect", RedirectHost: fixtureQRHost}
			} else {
				if starts == 1 {
					assert.Equal(t, fixtureQRHost, r.URL.Host)
				}
				payload = StatusResponse{
					Status: qrConfirmed, BotToken: fixtureQRToken, IlinkBotID: "fixture-account",
					IlinkUserID: "fixture-user", Baseurl: "https://" + fixtureQRHost + "/",
				}
			}
		default:
			return nil, errors.New("unexpected QR request path")
		}
		body, marshalErr := json.Marshal(payload)
		if marshalErr != nil {
			return nil, marshalErr
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(bytes.NewReader(body)),
			Request:    r,
		}, nil
	}))
	started, raw := runWasmQRRequest(t, configPath, "start", nil)
	require.Equal(t, qrWait, started.Status)
	require.Equal(t, fixtureQRDisplay, started.QRContent)
	require.NotNil(t, started.State)
	require.NotNil(t, started.State.Plugin)
	require.Len(t, started.State.Plugin.Digest, 64)
	require.NotContains(t, raw, fixtureQRToken)

	native := *started.State
	native.Plugin = nil
	expired, _ := runWasmQRRequest(t, configPath, "poll", &native)
	require.Equal(t, qrExpired, expired.Status)
	require.Zero(t, polls)
	wrongABI := *started.State
	revision := *started.State.Plugin
	revision.ABI++
	wrongABI.Plugin = &revision
	expired, _ = runWasmQRRequest(t, configPath, "poll", &wrongABI)
	require.Equal(t, qrExpired, expired.Status)
	require.Zero(t, polls)

	// A valid Wasm custom section changes the byte identity without changing
	// behavior. A process using the updated plugin must not resume the old scan.
	updated := append(bytes.Clone(wasm), 0, 3, 1, 'x', 1)
	require.NoError(t, os.WriteFile(module, updated, 0o600))
	expired, _ = runWasmQRRequest(t, configPath, "poll", started.State)
	require.Equal(t, qrExpired, expired.Status, expired.Error)
	require.Zero(t, polls)
	require.NoError(t, os.WriteFile(module, wasm, 0o600))

	// Each ServeQRRequest invocation opens and closes its own Wasm instance.
	scanned, _ := runWasmQRRequest(t, configPath, "poll", started.State)
	require.Equal(t, qrScanned, scanned.Status)
	require.Equal(t, fixtureQRHost, scanned.State.PollHost)
	confirmed, raw := runWasmQRRequest(t, configPath, "poll", scanned.State)
	require.Equal(t, qrReply{Status: qrConfirmed, AccountID: "fixture-account"}, confirmed)
	require.NotContains(t, raw, fixtureQRHandle)
	require.NotContains(t, raw, fixtureQRToken)
	requireWasmQRBinding(t, configPath)

	// The configured terminal path uses the same backend with one temporary
	// instance for the whole interactive flow.
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	token, user, account, baseURL, err := PerformConfiguredLoginInteractive(ctx, configPath, AuthFlowOpts{})
	require.NoError(t, err)
	require.Equal(t, fixtureQRToken, token)
	require.Equal(t, "fixture-user", user)
	require.Equal(t, "fixture-account", account)
	require.Equal(t, "https://"+fixtureQRHost+"/", baseURL)
	require.Equal(t, 2, starts)
	require.Equal(t, 3, polls)

	cfg, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	cfg.Plugins.Enabled = false
	require.NoError(t, config.SaveConfig(configPath, cfg))
	expired, _ = runWasmQRRequest(t, configPath, "poll", scanned.State)
	require.Equal(t, qrExpired, expired.Status)
	require.Equal(t, 3, polls)
	nativeStart, _ := runWasmQRRequest(t, configPath, "start", nil)
	require.Equal(t, qrWait, nativeStart.Status)
	require.Nil(t, nativeStart.State.Plugin)
	require.Equal(t, 3, starts)
}

func wasmQRConfig(t *testing.T, wasm []byte, abi int) (configPath, module string) {
	t.Helper()
	home := t.TempDir()
	packagePath := filepath.Join(home, "weixin-ilink")
	require.NoError(t, os.Mkdir(packagePath, 0o700))
	manifest := fmt.Sprintf(`{"$schema":"https://agent-plugins.org/schemas/1.0.0/plugin.schema.json",
		"name":"weixin-ilink","version":"0.1.0","extensions":{"picoclaw.channel":{"abi":%d,"type":"weixin","wasm":"channel.wasm"}}}`, abi)
	require.NoError(t, os.WriteFile(filepath.Join(packagePath, "plugin.json"), []byte(manifest), 0o600))
	module = filepath.Join(packagePath, "channel.wasm")
	if wasm != nil {
		require.NoError(t, os.WriteFile(module, wasm, 0o600))
	}
	configPath = filepath.Join(home, "config.json")
	cfg := config.DefaultConfig()
	cfg.Agents.Defaults.Workspace = filepath.Join(home, "workspace")
	cfg.Plugins.Enabled = true
	cfg.Plugins.Entries = map[string]config.PluginEntryConfig{"weixin-ilink": {Enabled: true, Path: packagePath}}
	require.NoError(t, config.SaveConfig(configPath, cfg))
	return configPath, module
}

func runWasmQRRequest(t *testing.T, configPath, action string, state *qrState) (qrReply, string) {
	t.Helper()
	payload, err := json.Marshal(qrRequest{Action: action, State: state})
	require.NoError(t, err)
	var output bytes.Buffer
	require.NoError(t, ServeQRRequest(t.Context(), configPath, bytes.NewReader(payload), &output, AuthFlowOpts{}))
	var reply qrReply
	require.NoError(t, json.Unmarshal(output.Bytes(), &reply))
	return reply, output.String()
}

func requireWasmQRBinding(t *testing.T, configPath string) {
	t.Helper()
	saved, err := config.LoadConfig(configPath)
	require.NoError(t, err)
	channel := saved.Channels.GetByType(config.ChannelWeixin)
	require.NotNil(t, channel)
	require.True(t, channel.Enabled)
	var settings config.WeixinSettings
	require.NoError(t, channel.Decode(&settings))
	require.Equal(t, fixtureQRToken, settings.Token.String())
	require.Equal(t, "fixture-account", settings.AccountID)
	require.Equal(t, "https://"+fixtureQRHost+"/", settings.BaseURL)
	mainConfig, err := os.ReadFile(configPath)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(mainConfig), fixtureQRToken))
}

type qrTestRoundTripper func(*http.Request) (*http.Response, error)

func (f qrTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func useQRTransport(t *testing.T, transport http.RoundTripper) {
	t.Helper()
	original := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
}
