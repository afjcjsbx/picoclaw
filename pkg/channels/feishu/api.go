package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const (
	tenantTokenInvalidCode = 99991663
	tenantTokenPath        = "/open-apis/auth/v3/tenant_access_token/internal"
	tenantTokenExpiryDelta = 3 * time.Minute
	maxAPIResponseBytes    = 8 << 20
)

// larkAPIError is a non-zero business code returned by the Feishu API.
type larkAPIError struct {
	Code int
	Msg  string
}

func (e *larkAPIError) Error() string {
	return fmt.Sprintf("feishu api error (code=%d msg=%s)", e.Code, e.Msg)
}

// tenantToken is a cached tenant_access_token and its expiry.
type tenantToken struct {
	value    string
	expireAt time.Time
}

// larkClient is a deliberately small Feishu/Lark HTTP client implementing
// only the endpoints used by this channel.
type larkClient struct {
	appID     string
	appSecret string
	baseURL   string
	http      *http.Client
	upload    *http.Client
	stream    *http.Client

	tokenMu sync.Mutex
	token   tenantToken
}

func newLarkClient(appID, appSecret string, isLark bool) *larkClient {
	baseURL := feishuBaseURL
	if isLark {
		baseURL = larkBaseURL
	}
	return &larkClient{
		appID:     appID,
		appSecret: appSecret,
		baseURL:   baseURL,
		http:      &http.Client{Timeout: 30 * time.Second},
		upload:    &http.Client{Timeout: 5 * time.Minute},
		stream:    &http.Client{Timeout: 5 * time.Minute},
	}
}

// apiEnvelope is the common response envelope of the Feishu API.
type apiEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

// accessToken returns a cached tenant access token, fetching a new one when
// the cache is empty or expired.
func (c *larkClient) accessToken(ctx context.Context) (string, error) {
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()

	if c.token.value != "" && time.Now().Before(c.token.expireAt) {
		return c.token.value, nil
	}

	token, ttl, err := c.fetchTenantToken(ctx)
	if err != nil {
		return "", err
	}
	c.token = tenantToken{value: token, expireAt: time.Now().Add(ttl)}
	return token, nil
}

func (c *larkClient) invalidateToken() {
	c.tokenMu.Lock()
	c.token = tenantToken{}
	c.tokenMu.Unlock()
}

func (c *larkClient) fetchTenantToken(ctx context.Context) (string, time.Duration, error) {
	payload, err := json.Marshal(map[string]string{
		"app_id":     c.appID,
		"app_secret": c.appSecret,
	})
	if err != nil {
		return "", 0, fmt.Errorf("feishu token encode: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+tenantTokenPath, bytes.NewReader(payload))
	if err != nil {
		return "", 0, fmt.Errorf("feishu token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("feishu token request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return "", 0, fmt.Errorf("feishu token response: %w", err)
	}

	var result struct {
		Code              int    `json:"code"`
		Msg               string `json:"msg"`
		TenantAccessToken string `json:"tenant_access_token"`
		Expire            int    `json:"expire"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", 0, fmt.Errorf("feishu token decode: %w", err)
	}
	if result.Code != 0 {
		return "", 0, &larkAPIError{Code: result.Code, Msg: result.Msg}
	}
	if result.TenantAccessToken == "" {
		return "", 0, errors.New("feishu token response is empty")
	}

	ttl := time.Duration(result.Expire)*time.Second - tenantTokenExpiryDelta
	if ttl < time.Minute {
		ttl = time.Minute
	}
	return result.TenantAccessToken, ttl, nil
}

// callEnvelope performs an authenticated API request and validates the
// response envelope. A stale token is invalidated and the request is retried
// once, matching the SDK behavior that the channel relied on.
func (c *larkClient) callEnvelope(
	ctx context.Context,
	method, path string,
	query url.Values,
	body any,
) (*apiEnvelope, []byte, error) {
	var payload []byte
	var err error
	if body != nil {
		payload, err = json.Marshal(body)
		if err != nil {
			return nil, nil, fmt.Errorf("feishu request encode: %w", err)
		}
	}

	for attempt := 0; ; attempt++ {
		token, tokenErr := c.accessToken(ctx)
		if tokenErr != nil {
			return nil, nil, tokenErr
		}

		raw, doErr := c.do(ctx, token, method, path, query, payload)
		if doErr != nil {
			return nil, nil, doErr
		}

		env := &apiEnvelope{}
		if unmarshalErr := json.Unmarshal(raw, env); unmarshalErr != nil {
			return nil, nil, fmt.Errorf("feishu response decode: %w", unmarshalErr)
		}
		if env.Code != 0 {
			if attempt == 0 && env.Code == tenantTokenInvalidCode {
				logger.WarnC("feishu", "Invalidated cached token due to auth error")
				c.invalidateToken()
				continue
			}
			return nil, nil, &larkAPIError{Code: env.Code, Msg: env.Msg}
		}
		return env, raw, nil
	}
}

// callData performs an authenticated JSON request and decodes the "data"
// field into out.
func (c *larkClient) callData(
	ctx context.Context,
	method, path string,
	query url.Values,
	body, out any,
) error {
	env, _, err := c.callEnvelope(ctx, method, path, query, body)
	if err != nil {
		return err
	}
	if out == nil || len(env.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("feishu response data decode: %w", err)
	}
	return nil
}

func (c *larkClient) do(
	ctx context.Context,
	token, method, path string,
	query url.Values,
	payload []byte,
) ([]byte, error) {
	requestURL := c.baseURL + path
	if len(query) > 0 {
		requestURL += "?" + query.Encode()
	}

	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, requestURL, body)
	if err != nil {
		return nil, fmt.Errorf("feishu request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("feishu request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("feishu response: %w", err)
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return raw, nil
	}

	// Error responses usually carry a Feishu error envelope; surface its code
	// and message when possible.
	env := &apiEnvelope{}
	if json.Unmarshal(raw, env) == nil && env.Code != 0 {
		return nil, &larkAPIError{Code: env.Code, Msg: env.Msg}
	}
	return nil, fmt.Errorf(
		"feishu http %d: %s",
		resp.StatusCode,
		snippet(string(raw), 200),
	)
}

// callMultipart uploads a multipart form and decodes the "data" field.
func (c *larkClient) callMultipart(
	ctx context.Context,
	path string,
	fields map[string]string,
	fileField, filename string,
	file io.ReadSeeker,
	out any,
) error {
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return err
		}

		raw, doErr := c.doMultipart(ctx, token, path, fields, fileField, filename, file)
		if doErr != nil {
			if attempt == 0 && errors.Is(doErr, errTokenInvalid) {
				logger.WarnC("feishu", "Invalidated cached token due to auth error")
				c.invalidateToken()
				continue
			}
			return doErr
		}

		env := &apiEnvelope{}
		if err := json.Unmarshal(raw, env); err != nil {
			return fmt.Errorf("feishu response decode: %w", err)
		}
		if env.Code != 0 {
			if attempt == 0 && env.Code == tenantTokenInvalidCode {
				logger.WarnC("feishu", "Invalidated cached token due to auth error")
				c.invalidateToken()
				continue
			}
			return &larkAPIError{Code: env.Code, Msg: env.Msg}
		}
		if out == nil || len(env.Data) == 0 {
			return nil
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("feishu response data decode: %w", err)
		}
		return nil
	}
}

func (c *larkClient) doMultipart(
	ctx context.Context,
	token, path string,
	fields map[string]string,
	fileField, filename string,
	file io.ReadSeeker,
) ([]byte, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("feishu upload rewind: %w", err)
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			return nil, fmt.Errorf("feishu upload field: %w", err)
		}
	}
	part, err := writer.CreateFormFile(fileField, filename)
	if err != nil {
		return nil, fmt.Errorf("feishu upload form: %w", err)
	}
	if _, copyErr := io.Copy(part, file); copyErr != nil {
		return nil, fmt.Errorf("feishu upload copy: %w", copyErr)
	}
	if closeErr := writer.Close(); closeErr != nil {
		return nil, fmt.Errorf("feishu upload close: %w", closeErr)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, &buf)
	if err != nil {
		return nil, fmt.Errorf("feishu upload request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := c.upload.Do(req)
	if err != nil {
		return nil, fmt.Errorf("feishu upload request: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("feishu upload response: %w", err)
	}
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		return raw, nil
	}
	env := &apiEnvelope{}
	if json.Unmarshal(raw, env) == nil && env.Code != 0 {
		if env.Code == tenantTokenInvalidCode {
			return nil, errTokenInvalid
		}
		return nil, &larkAPIError{Code: env.Code, Msg: env.Msg}
	}
	return nil, fmt.Errorf(
		"feishu upload http %d: %s",
		resp.StatusCode,
		snippet(string(raw), 200),
	)
}

// callStream performs an authenticated request returning a binary body,
// along with the filename advertised by Content-Disposition.
func (c *larkClient) callStream(
	ctx context.Context,
	path string,
	query url.Values,
) (io.ReadCloser, string, error) {
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx)
		if err != nil {
			return nil, "", err
		}

		body, filename, doErr := c.doStream(ctx, token, path, query)
		if doErr == nil {
			return body, filename, nil
		}
		if attempt == 0 && errors.Is(doErr, errTokenInvalid) {
			logger.WarnC("feishu", "Invalidated cached token due to auth error")
			c.invalidateToken()
			continue
		}
		return nil, "", doErr
	}
}

var errTokenInvalid = errors.New("feishu token invalid")

func (c *larkClient) doStream(
	ctx context.Context,
	token, path string,
	query url.Values,
) (io.ReadCloser, string, error) {
	requestURL := c.baseURL + path
	if len(query) > 0 {
		requestURL += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("feishu download request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := c.stream.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("feishu download request: %w", err)
	}

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
		resp.Body.Close()
		env := &apiEnvelope{}
		if json.Unmarshal(raw, env) == nil && env.Code != 0 {
			if env.Code == tenantTokenInvalidCode {
				return nil, "", errTokenInvalid
			}
			return nil, "", &larkAPIError{Code: env.Code, Msg: env.Msg}
		}
		return nil, "", fmt.Errorf("feishu download http %d: %s", resp.StatusCode, snippet(string(raw), 200))
	}

	contentType := resp.Header.Get("Content-Type")
	if strings.Contains(contentType, "application/json") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
		resp.Body.Close()
		env := &apiEnvelope{}
		if json.Unmarshal(raw, env) == nil && env.Code != 0 {
			if env.Code == tenantTokenInvalidCode {
				return nil, "", errTokenInvalid
			}
			return nil, "", &larkAPIError{Code: env.Code, Msg: env.Msg}
		}
		return nil, "", fmt.Errorf("feishu download returned JSON: %s", snippet(string(raw), 200))
	}

	return resp.Body, filenameFromHeader(resp.Header), nil
}

func filenameFromHeader(header http.Header) string {
	_, params, err := mime.ParseMediaType(header.Get("Content-Disposition"))
	if err != nil {
		return ""
	}
	return params["filename"]
}

// --- API methods ---

func (c *larkClient) botOpenID(ctx context.Context) (string, error) {
	_, raw, err := c.callEnvelope(ctx, http.MethodGet, "/open-apis/bot/v3/info", nil, nil)
	if err != nil {
		return "", err
	}
	var result struct {
		Code int `json:"code"`
		Bot  struct {
			OpenID string `json:"open_id"`
		} `json:"bot"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return "", fmt.Errorf("feishu bot info decode: %w", err)
	}
	if result.Code != 0 {
		return "", &larkAPIError{Code: result.Code}
	}
	return result.Bot.OpenID, nil
}

func (c *larkClient) createMessage(ctx context.Context, chatID, messageType, content string) (string, error) {
	body := map[string]string{
		"receive_id": chatID,
		"msg_type":   messageType,
		"content":    content,
	}
	var data struct {
		MessageID string `json:"message_id"`
	}
	err := c.callData(
		ctx,
		http.MethodPost,
		"/open-apis/im/v1/messages",
		url.Values{"receive_id_type": []string{"chat_id"}},
		body,
		&data,
	)
	if err != nil {
		return "", err
	}
	return data.MessageID, nil
}

func (c *larkClient) patchMessage(ctx context.Context, messageID, content string) error {
	return c.callData(
		ctx,
		http.MethodPatch,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID),
		nil,
		map[string]string{"content": content},
		nil,
	)
}

func (c *larkClient) deleteMessage(ctx context.Context, messageID string) error {
	return c.callData(
		ctx,
		http.MethodDelete,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID),
		nil,
		nil,
		nil,
	)
}

func (c *larkClient) getMessage(ctx context.Context, messageID string) (*Message, error) {
	var data struct {
		Items []*Message `json:"items"`
	}
	err := c.callData(
		ctx,
		http.MethodGet,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID),
		nil,
		nil,
		&data,
	)
	if err != nil {
		return nil, err
	}
	if len(data.Items) == 0 || data.Items[0] == nil {
		return nil, errors.New("feishu get message: empty response")
	}
	return data.Items[0], nil
}

func (c *larkClient) getMessageResource(
	ctx context.Context,
	messageID, fileKey, resourceType string,
) (io.ReadCloser, string, error) {
	return c.callStream(
		ctx,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/resources/"+url.PathEscape(fileKey),
		url.Values{"type": []string{resourceType}},
	)
}

func (c *larkClient) getImage(ctx context.Context, imageKey string) (io.ReadCloser, string, error) {
	return c.callStream(ctx, "/open-apis/im/v1/images/"+url.PathEscape(imageKey), nil)
}

func (c *larkClient) uploadImage(ctx context.Context, file io.ReadSeeker, filename string) (string, error) {
	var data struct {
		ImageKey string `json:"image_key"`
	}
	err := c.callMultipart(
		ctx,
		"/open-apis/im/v1/images",
		map[string]string{"image_type": "message"},
		"image",
		filename,
		file,
		&data,
	)
	if err != nil {
		return "", err
	}
	if data.ImageKey == "" {
		return "", errors.New("feishu image upload: no image_key returned")
	}
	return data.ImageKey, nil
}

func (c *larkClient) uploadFile(
	ctx context.Context,
	file io.ReadSeeker,
	filename, fileType string,
) (string, error) {
	var data struct {
		FileKey string `json:"file_key"`
	}
	err := c.callMultipart(
		ctx,
		"/open-apis/im/v1/files",
		map[string]string{
			"file_type": fileType,
			"file_name": filename,
		},
		"file",
		filename,
		file,
		&data,
	)
	if err != nil {
		return "", err
	}
	if data.FileKey == "" {
		return "", errors.New("feishu file upload: no file_key returned")
	}
	return data.FileKey, nil
}

func (c *larkClient) createReaction(ctx context.Context, messageID, emojiType string) (string, error) {
	var data struct {
		ReactionID string `json:"reaction_id"`
	}
	err := c.callData(
		ctx,
		http.MethodPost,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions",
		nil,
		map[string]any{"reaction_type": map[string]string{"emoji_type": emojiType}},
		&data,
	)
	if err != nil {
		return "", err
	}
	return data.ReactionID, nil
}

func (c *larkClient) deleteReaction(ctx context.Context, messageID, reactionID string) error {
	return c.callData(
		ctx,
		http.MethodDelete,
		"/open-apis/im/v1/messages/"+url.PathEscape(messageID)+"/reactions/"+url.PathEscape(reactionID),
		nil,
		nil,
		nil,
	)
}

func snippet(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
