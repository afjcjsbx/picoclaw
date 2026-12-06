//go:build !custom_channels || channel_weixin

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/channels/weixin"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/logger"
)

const (
	weixinTestBase  = "PICOCLAW_WEIXIN_TEST_BASE_URL"
	weixinTestCode  = "synthetic-private-qr-continuation"
	weixinTestToken = "synthetic-weixin-secret"
)

func syntheticWeixin(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ilink/bot/get_bot_qrcode":
			_ = json.NewEncoder(w).Encode(weixin.QRCodeResponse{
				Qrcode: weixinTestCode, QrcodeImgContent: "synthetic-display-content",
			})
		case "/ilink/bot/get_qrcode_status":
			if r.URL.Query().Get("qrcode") != weixinTestCode {
				t.Error("iLink fixture received a different continuation")
			}
			_ = json.NewEncoder(w).Encode(weixin.StatusResponse{Status: "confirmed", BotToken: weixinTestToken})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func verifyWeixinBrowserFlow(t *testing.T, h *Handler, terminalStatus string) {
	t.Helper()
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	request := func(method, path string) (string, weixinFlowResponse) {
		t.Helper()
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d, headers %v", method, path, response.Code, response.Header())
		}
		body := response.Body.String()
		for _, forbidden := range []string{weixinTestCode, weixinTestToken, `"state"`, `"qr_content"`, `"poll_host"`, `"token"`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s returned private QR data", path)
			}
		}
		var reply weixinFlowResponse
		if err := json.Unmarshal([]byte(body), &reply); err != nil {
			t.Fatal(err)
		}
		return body, reply
	}
	_, start := request(http.MethodPost, "/api/weixin/flows")
	if start.FlowID == "" || start.Status != weixinStatusWait ||
		!strings.HasPrefix(start.QRDataURI, "data:image/png;base64,") {
		t.Fatal("browser did not receive the existing QR display contract")
	}
	flowPath := "/api/weixin/flows/" + start.FlowID
	_, end := request(http.MethodGet, flowPath)
	if end.Status != terminalStatus || end.QRDataURI != "" {
		t.Fatalf("browser terminal response = %q, want %q", end.Status, terminalStatus)
	}
	if cached, found := h.getWeixinFlow(start.FlowID); !found || len(cached.CoreState) != 0 {
		t.Fatal("private continuation retained after terminal response")
	}
	_, repeat := request(http.MethodGet, flowPath)
	if repeat.Status != terminalStatus {
		t.Fatalf("repeat poll status = %q", repeat.Status)
	}
	saved, err := config.LoadConfig(h.configPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings config.WeixinSettings
	channel := saved.Channels.Get(config.ChannelWeixin)
	if err := channel.Decode(&settings); err != nil {
		t.Fatal(err)
	}
	if settings.Token.String() != weixinTestToken || settings.AccountID != "previous-test-binding" || !channel.Enabled {
		t.Fatal("existing binding metadata or new token was not persisted by Core")
	}
	for _, path := range []string{"/api/config", "/api/channels/weixin/config"} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), weixinTestToken) {
			t.Errorf("%s did not safely serialize stored config", path)
		}
	}
}

func newWeixinTestHandler(t *testing.T) *Handler {
	t.Helper()
	h := newGatewayStartTestHandler(t)
	if err := weixin.SaveQRBinding(h.configPath, weixin.StatusResponse{
		BotToken: "previous-test-token", IlinkBotID: "previous-test-binding",
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	return h
}

func expectWeixinAdapter(t *testing.T, h *Handler, status int, id string, abi int) {
	t.Helper()
	mux := http.NewServeMux()
	h.registerWeixinRoutes(mux)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/weixin/adapter?action=start", nil))
	if response.Code != status || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("driver response = %d, headers %v", response.Code, response.Header())
	}
	if status != http.StatusOK {
		return
	}
	want, err := json.Marshal(weixinAdapter{ID: id, ABI: abi})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(response.Body.String()) != string(want) {
		t.Fatalf("unexpected fields in driver response: %s", response.Body.String())
	}
}

func TestWeixinWebViaCoreStdioAndLegacy(t *testing.T) {
	for _, name := range []string{"stdio", "old-info", "legacy"} {
		t.Run(name, func(t *testing.T) {
			h := newWeixinTestHandler(t)
			upstream := syntheticWeixin(t)
			t.Setenv(weixinTestBase, upstream)
			t.Setenv("PICOCLAW_WEIXIN_TEST_MODE", name)
			originalCommand, originalLegacy := weixinCoreCommand, weixinLegacyRequest
			t.Cleanup(func() { weixinCoreCommand, weixinLegacyRequest = originalCommand, originalLegacy })
			weixinCoreCommand = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
				if !slices.Equal(args, []string{"auth", "weixin", "--json"}) {
					t.Fatalf("unexpected stdio command args: %v", args)
				}
				return exec.CommandContext(ctx, os.Args[0], "-test.run=^TestWeixinStdioChild$")
			}
			legacyCalls := 0
			weixinLegacyRequest = func(ctx context.Context, configPath string, input io.Reader, output io.Writer, _ weixin.AuthFlowOpts) error {
				legacyCalls++
				return weixin.ServeQRRequest(ctx, configPath, input, output, weixin.AuthFlowOpts{BaseURL: upstream})
			}
			if name != "stdio" {
				expectWeixinAdapter(t, h, http.StatusServiceUnavailable, "", 0)
			} else {
				expectWeixinAdapter(t, h, http.StatusOK, "native", 0)
			}
			verifyWeixinBrowserFlow(t, h, weixinStatusConfirmed)
			if name == "legacy" && legacyCalls != 2 || name != "legacy" && legacyCalls != 0 {
				t.Fatalf("legacy QR calls = %d", legacyCalls)
			}
		})
	}
}

func TestWeixinStdioChild(t *testing.T) {
	base := os.Getenv(weixinTestBase)
	if base == "" {
		return
	}
	mode := os.Getenv("PICOCLAW_WEIXIN_TEST_MODE")
	if mode == "legacy" {
		_, _ = io.WriteString(os.Stderr, "unknown flag: --json\n")
		os.Exit(1)
	}
	logger.RedirectConsole(io.Discard)
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(1)
	}
	if mode == "old-info" {
		var request weixinCoreRequest
		if json.Unmarshal(input, &request) != nil || request.Action == "info" {
			os.Exit(1)
		}
	}
	if err := weixin.ServeQRRequest(t.Context(), os.Getenv(config.EnvConfig), bytes.NewReader(input), os.Stdout,
		weixin.AuthFlowOpts{BaseURL: base}); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}
