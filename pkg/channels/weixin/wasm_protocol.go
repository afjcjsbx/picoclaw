package weixin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sipeed/picoclaw/pkg/plugins/channelwasm"
)

// The plugin translates wire formats. Only the host owns the HTTP client,
// account credential and the destinations granted to each operation.
type wasmProtocol struct {
	guest interface {
		Step(ctx context.Context, request channelwasm.Request) (channelwasm.Response, error)
	}
	client  *http.Client
	baseURL string
	token   string
}

func newWasmProtocol(guest *channelwasm.Instance, baseURL, token, proxy string) (*wasmProtocol, error) {
	client, err := NewApiClient(baseURL, token, proxy)
	if err != nil {
		return nil, errors.New("invalid iLink HTTP configuration")
	}
	if _, err := wasmOrigin(client.BaseURL); err != nil {
		return nil, err
	}
	// iLink names a regional polling host in a protocol response. Never follow
	// transport redirects carrying an account credential or private QR handle.
	client.HttpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &wasmProtocol{guest: guest, client: client.HttpClient, baseURL: client.BaseURL, token: token}, nil
}

func wasmOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || !validQRRedirectHost(u.Host) || u.User != nil ||
		u.Opaque != "" || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return "", errors.New("expected an HTTPS iLink service origin")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

type pluginProtocolError struct {
	protocol channelwasm.ProtocolError
}

func (f *pluginProtocolError) Error() string { return "iLink channel plugin reported a protocol error" }

// step issues one operation. Network errors and malformed replies do not
// include endpoint queries, response bodies, headers, or plugin-provided text.
func (p *wasmProtocol) step(ctx context.Context, op string, input map[string]string, output any) error {
	req, err := channelwasm.NewRequest(op, channelwasm.Prepare, input)
	if err != nil {
		return err
	}
	res, err := p.guest.Step(ctx, req)
	if err != nil {
		return err
	}
	if res.Kind == "error" {
		return stepFailure(res.Data)
	}
	var spec channelwasm.HTTP
	if res.Kind != "http" || json.Unmarshal(res.Data, &spec) != nil {
		return errors.New("invalid iLink HTTP description")
	}
	request, err := p.request(ctx, op, input, spec)
	if err != nil {
		return err
	}
	reply, err := p.exchange(request)
	if err != nil && op != channelwasm.OpSendText {
		if op == channelwasm.OpLoginPoll {
			return &pluginProtocolError{protocol: channelwasm.ProtocolError{Code: "poll_unavailable", Retryable: true}}
		}
		return err
	}
	// A send can reach iLink even when its HTTP reply does not reach us.
	// Let the guest observe a missing receipt, then enforce unknown locally.
	missingReceipt := err != nil
	req.Phase = channelwasm.Respond
	req.Data, err = json.Marshal(reply)
	if err != nil {
		return err
	}
	res, err = p.guest.Step(ctx, req)
	if missingReceipt {
		return &pluginProtocolError{
			protocol: channelwasm.ProtocolError{Code: "delivery_unknown", DeliveryUnknown: true},
		}
	}
	if err != nil {
		return err
	}
	if res.Kind == "error" {
		return stepFailure(res.Data)
	}
	if err := json.Unmarshal(res.Data, output); err != nil {
		return errors.New("invalid iLink operation result")
	}
	return nil
}

func (p *wasmProtocol) exchange(request *http.Request) (channelwasm.HTTPResponse, error) {
	resp, err := p.client.Do(request)
	if err != nil {
		return channelwasm.HTTPResponse{}, errors.New("iLink request did not complete")
	}
	defer resp.Body.Close()
	const maxBody = 512 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		return channelwasm.HTTPResponse{}, errors.New("invalid iLink response size")
	}
	return channelwasm.HTTPResponse{Status: resp.StatusCode, BodyText: string(body)}, nil
}

func stepFailure(raw json.RawMessage) error {
	var problem channelwasm.ProtocolError
	if json.Unmarshal(raw, &problem) != nil {
		return errors.New("invalid iLink plugin error")
	}
	return &pluginProtocolError{protocol: problem}
}

func (p *wasmProtocol) request(
	ctx context.Context,
	op string,
	in map[string]string,
	spec channelwasm.HTTP,
) (*http.Request, error) {
	base := p.baseURL
	method := http.MethodPost
	var endpoint, queryKey, queryValue string
	switch op {
	case channelwasm.OpLoginStart:
		method, endpoint, queryKey, queryValue = http.MethodGet, "get_bot_qrcode", "bot_type", "3"
	case channelwasm.OpLoginPoll:
		method, endpoint, queryKey, queryValue = http.MethodGet, "get_qrcode_status", "qrcode", in["qr_handle"]
		if host := in["poll_host"]; host != "" {
			base = "https://" + host
		}
	case channelwasm.OpPoll:
		endpoint = "getupdates"
	case channelwasm.OpSendText:
		endpoint = "sendmessage"
	default:
		return nil, errors.New("unknown iLink plugin operation")
	}
	origin, err := wasmOrigin(base)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(spec.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
		"https://"+strings.ToLower(
			u.Host,
		) != origin || spec.Method != method || u.EscapedPath() != "/ilink/bot/"+endpoint {
		return nil, errors.New("iLink plugin requested a destination outside its operation")
	}
	if queryKey != "" {
		values, queryErr := url.ParseQuery(u.RawQuery)
		if queryErr != nil || len(values) != 1 || len(values[queryKey]) != 1 || values.Get(queryKey) != queryValue ||
			spec.BodyText != "" {
			return nil, errors.New("invalid iLink QR request")
		}
	} else if u.RawQuery != "" || u.ForceQuery || !json.Valid([]byte(spec.BodyText)) {
		return nil, errors.New("invalid iLink POST request")
	}
	if op == channelwasm.OpSendText {
		var outbound SendMessageReq
		if json.Unmarshal([]byte(spec.BodyText), &outbound) != nil || outbound.Msg.ToUserID != in["chat_id"] ||
			outbound.Msg.ContextToken != in["context_token"] || outbound.Msg.ClientID != in["client_message_id"] ||
			len(outbound.Msg.ItemList) != 1 || outbound.Msg.ItemList[0].Type != MessageItemTypeText ||
			outbound.Msg.ItemList[0].TextItem == nil || outbound.Msg.ItemList[0].TextItem.Text != in["text"] {
			return nil, errors.New("iLink send does not match the authorized chat and text")
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, u.String(), strings.NewReader(spec.BodyText))
	if err != nil {
		return nil, errors.New("invalid iLink request")
	}
	for key, value := range spec.Headers {
		switch strings.ToLower(key) {
		case "content-type", "ilink-app-id", "ilink-app-clientversion":
			r.Header.Set(key, value)
		default:
			return nil, errors.New("iLink plugin requested an unauthorized header")
		}
	}
	if method == http.MethodPost {
		if p.token == "" {
			return nil, errors.New("missing iLink account credential")
		}
		r.Header.Set("Authorization", "Bearer "+p.token)
		r.Header["AuthorizationType"] = []string{"ilink_bot_token"}
		r.Header["X-WECHAT-UIN"] = []string{randomWechatUIN()}
	}
	return r, nil
}
