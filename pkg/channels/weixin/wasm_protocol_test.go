package weixin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

type wasmRoundTripFunc func(*http.Request) (*http.Response, error)

func (f wasmRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type stepFunc func(context.Context, channelwasm.Request) (channelwasm.Response, error)

func (f stepFunc) Step(ctx context.Context, r channelwasm.Request) (channelwasm.Response, error) {
	return f(ctx, r)
}

func TestWasmILinkRequestBounds(t *testing.T) {
	const base = "https://ilinkai.weixin.qq.com/"
	p, err := newWasmProtocol(nil, base, "fixture-token", "")
	if err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"cursor": "a"}
	good := channelwasm.HTTP{
		Method:   "POST",
		URL:      base + "ilink/bot/getupdates",
		BodyText: `{"get_updates_buf":"a"}`,
		Headers:  map[string]string{"iLink-App-Id": "bot"},
	}
	r, err := p.request(t.Context(), channelwasm.OpPoll, input, good)
	if err != nil || r.Header.Get("Authorization") != "Bearer fixture-token" {
		t.Fatal("valid poll lost host credential", err)
	}
	for _, url := range []string{
		"http://ilinkai.weixin.qq.com/ilink/bot/getupdates",
		base + "ilink/bot/sendmessage", base + "ilink/bot/%67etupdates", base + "ilink/bot/getupdates?redirect=x",
		"https://other.weixin.qq.com/ilink/bot/getupdates", "https://ilinkai.weixin.qq.com:444/ilink/bot/getupdates",
		"https://ilinkai.weixin.qq.com@other.invalid/ilink/bot/getupdates",
	} {
		bad := good
		bad.URL = url
		if _, reqErr := p.request(t.Context(), channelwasm.OpPoll, input, bad); reqErr == nil {
			t.Errorf("accepted %s", url)
		}
	}
	for _, header := range []string{"Authorization", "Cookie", "Host", "Forwarded", "X-WECHAT-UIN"} {
		bad := good
		bad.Headers = map[string]string{header: "guest"}
		if _, reqErr := p.request(t.Context(), channelwasm.OpPoll, input, bad); reqErr == nil {
			t.Errorf("accepted guest header %s", header)
		}
	}
	spec := channelwasm.HTTP{Method: "GET", URL: base + "ilink/bot/get_qrcode_status?qrcode=test"}
	r, err = p.request(t.Context(), channelwasm.OpLoginPoll, map[string]string{"qr_handle": "test"}, spec)
	if err != nil || r.Header.Get("Authorization") != "" {
		t.Fatal("QR credential isolation", err)
	}
	for _, target := range []string{"https://127.0.0.1", "https://unknown.invalid", "https://evil.invalid@ilinkai.weixin.qq.com", "https://ilinkai.weixin.qq.com/api"} {
		if _, err := newWasmProtocol(nil, target, "credential", ""); err == nil {
			t.Errorf("accepted ungranted origin %s", target)
		}
	}
	if !errors.Is(p.client.CheckRedirect(r, []*http.Request{r}), http.ErrUseLastResponse) {
		t.Fatal("HTTP redirects must not forward credentials")
	}
}

func TestWasmSendMissingReceiptCannotAuthorizeRetry(t *testing.T) {
	const base = "https://ilinkai.weixin.qq.com/"
	input := map[string]string{"chat_id": "a", "text": "hi", "context_token": "private", "client_message_id": "n"}
	spec := channelwasm.HTTP{
		Method:   "POST",
		URL:      base + "ilink/bot/sendmessage",
		BodyText: `{"msg":{"to_user_id":"a","context_token":"private","client_id":"n","item_list":[{"type":1,"text_item":{"text":"hi"}}]}}`,
	}
	p := &wasmProtocol{
		token:   "fixture",
		baseURL: base,
		client: &http.Client{Transport: wasmRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, io.ErrUnexpectedEOF
		})},
	}
	responseCalled := false
	p.guest = stepFunc(func(_ context.Context, r channelwasm.Request) (channelwasm.Response, error) {
		if r.Phase == channelwasm.Prepare {
			data, _ := json.Marshal(spec)
			return channelwasm.Response{Kind: "http", Data: data}, nil
		}
		responseCalled = true
		var result channelwasm.HTTPResponse
		if err := json.Unmarshal(r.Data, &result); err != nil || result.Status != 0 || result.BodyText != "" {
			t.Fatal("unexpected missing receipt", err)
		}
		return channelwasm.Response{Kind: "sent", Data: json.RawMessage(`{}`)}, nil
	})
	var sent channelwasm.Sent
	err := p.step(t.Context(), channelwasm.OpSendText, input, &sent)
	var failure *pluginProtocolError
	if !responseCalled || !errors.As(err, &failure) || !failure.protocol.DeliveryUnknown || failure.protocol.Retryable {
		t.Fatalf("missing receipt was not held: %v", err)
	}
	bad := spec
	bad.BodyText = strings.ReplaceAll(spec.BodyText, `"a"`, `"b"`)
	if _, err := p.request(t.Context(), channelwasm.OpSendText, input, bad); err == nil {
		t.Fatal("plugin substituted the destination")
	}
}
