package wecom

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// QR login protocol constants shared between the CLI auth command and the web API handler.
const (
	QRSourceID          = "picoclaw"
	QRGenerateEndpoint  = "https://work.weixin.qq.com/ai/qc/generate"
	QRQueryEndpoint     = "https://work.weixin.qq.com/ai/qc/query_result"
	QRCodePageEndpoint  = "https://work.weixin.qq.com/ai/qc/gen"
	QRHTTPTimeout       = 15 * time.Second
	DefaultWebSocketURL = "wss://openws.work.weixin.qq.com"
)

// QRGenerateResponse is the JSON body returned by the QR generate endpoint.
type QRGenerateResponse struct {
	ErrCode int    `json:"errcode,omitempty"`
	ErrMsg  string `json:"errmsg,omitempty"`
	Data    struct {
		SCode   string `json:"scode"`
		AuthURL string `json:"auth_url"`
	} `json:"data"`
}

// QRQueryResponse is the JSON body returned by the QR query endpoint.
type QRQueryResponse struct {
	ErrCode int    `json:"errcode,omitempty"`
	ErrMsg  string `json:"errmsg,omitempty"`
	Data    struct {
		Status  string `json:"status"`
		BotInfo struct {
			BotID  string `json:"botid"`
			Secret string `json:"secret"`
		} `json:"bot_info"`
	} `json:"data"`
}

// QRSession holds the data returned by the generate endpoint.
type QRSession struct {
	SCode   string
	AuthURL string
}

// QRBotInfo holds the bot credentials delivered on a successful QR scan.
type QRBotInfo struct {
	BotID  string
	Secret string
}

// PlatformCode returns the WeCom integer platform code for the current OS.
func PlatformCode() int {
	switch runtime.GOOS {
	case "darwin":
		return 1
	case "windows":
		return 2
	case "linux":
		return 3
	default:
		return 0
	}
}

// BuildQRGenerateURL appends source/platform query parameters to baseURL.
func BuildQRGenerateURL(baseURL, sourceID string, platformCode int) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid WeCom QR generate URL: %w", err)
	}
	q := u.Query()
	q.Set("source", sourceID)
	q.Set("sourceID", sourceID)
	q.Set("plat", strconv.Itoa(platformCode))
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// BuildQRQueryURL appends the scode query parameter to baseURL.
func BuildQRQueryURL(baseURL, scode string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid WeCom QR query URL: %w", err)
	}
	q := u.Query()
	q.Set("scode", scode)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// BuildQRCodePageURL builds the shareable QR code page URL for display.
func BuildQRCodePageURL(baseURL, sourceID, scode string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid WeCom QR page URL: %w", err)
	}
	q := u.Query()
	q.Set("source", sourceID)
	q.Set("sourceID", sourceID)
	q.Set("scode", scode)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// DoJSONGet performs a GET request with the provided client and decodes the JSON response into out.
func DoJSONGet(ctx context.Context, client *http.Client, targetURL string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 8192))
		if readErr != nil {
			return fmt.Errorf("unexpected status %s", resp.Status)
		}
		return fmt.Errorf("unexpected status %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode JSON response: %w", err)
	}
	return nil
}

// FetchQRCode calls the generate endpoint and returns a QRSession containing the scode and auth URL.
func FetchQRCode(
	ctx context.Context,
	client *http.Client,
	generateURL, sourceID string,
	platformCode int,
) (QRSession, error) {
	targetURL, err := BuildQRGenerateURL(generateURL, sourceID, platformCode)
	if err != nil {
		return QRSession{}, err
	}
	var resp QRGenerateResponse
	if err := DoJSONGet(ctx, client, targetURL, &resp); err != nil {
		return QRSession{}, fmt.Errorf("failed to get WeCom QR code: %w", err)
	}
	if resp.ErrCode != 0 {
		return QRSession{}, fmt.Errorf("failed to get WeCom QR code: errcode=%d errmsg=%s", resp.ErrCode, resp.ErrMsg)
	}
	if resp.Data.SCode == "" || resp.Data.AuthURL == "" {
		return QRSession{}, fmt.Errorf("failed to get WeCom QR code: response missing scode or auth_url")
	}
	return QRSession{SCode: resp.Data.SCode, AuthURL: resp.Data.AuthURL}, nil
}

// QueryQRCodeStatus calls the query endpoint and returns the raw response.
func QueryQRCodeStatus(ctx context.Context, client *http.Client, queryURL, scode string) (QRQueryResponse, error) {
	targetURL, err := BuildQRQueryURL(queryURL, scode)
	if err != nil {
		return QRQueryResponse{}, err
	}
	var resp QRQueryResponse
	if err := DoJSONGet(ctx, client, targetURL, &resp); err != nil {
		return QRQueryResponse{}, fmt.Errorf("failed to query WeCom QR result: %w", err)
	}
	if resp.ErrCode != 0 {
		return QRQueryResponse{}, fmt.Errorf(
			"failed to query WeCom QR result: errcode=%d errmsg=%s",
			resp.ErrCode,
			resp.ErrMsg,
		)
	}
	return resp, nil
}
