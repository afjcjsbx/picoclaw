// Package mattermost implements the Mattermost channel.
//
// The channel is designed to stay small and event-driven: a single WebSocket
// connection delivers posted events, replies use the REST API v4, response and
// attachment sizes are bounded, and duplicate post IDs are tracked in a
// fixed-size ring with no background polling or cleanup loops.
package mattermost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

const (
	channelName = "mattermost"

	maxMessageLength          = 4000
	maxResponseBodyBytes      = 64 << 10
	maxWebSocketMessageBytes  = 1 << 20
	maxAttachmentBytes        = 25 << 20
	dedupRingSize             = 1024
	connectTimeout            = 15 * time.Second
	requestTimeout            = 30 * time.Second
	typingInterval            = 4 * time.Second
	typingMaxDuration         = 5 * time.Minute
	wsInitialReconnectDelay   = time.Second
	wsMaxReconnectDelay       = 30 * time.Second
	apiV4Suffix               = "/api/v4"
	websocketPath             = "/api/v4/websocket"
	defaultAttachmentFilename = "file"
)

// MattermostChannel implements channels.Channel and channels.TypingCapable.
type MattermostChannel struct {
	*channels.BaseChannel
	config    *config.MattermostSettings
	client    *http.Client
	baseURL   string
	wsURL     string
	token     string
	authValue string

	ctx         context.Context
	cancel      context.CancelFunc
	gatewayDone chan struct{}

	connMu sync.Mutex
	conn   *wsutil.Conn
	wsSeq  atomic.Uint64

	botMu       sync.RWMutex
	botUserID   string
	botUsername string

	dedup postDedup
}

// NewMattermostChannel creates a Mattermost channel from decoded settings.
func NewMattermostChannel(
	bc *config.Channel,
	cfg *config.MattermostSettings,
	messageBus *bus.MessageBus,
) (*MattermostChannel, error) {
	if bc == nil {
		return nil, fmt.Errorf("mattermost: channel config is required")
	}
	if cfg == nil {
		return nil, fmt.Errorf("mattermost: settings are required")
	}

	normalized := *cfg
	baseURL, err := normalizeBaseURL(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	normalized.BaseURL = baseURL

	token := strings.TrimSpace(cfg.BotToken.String())
	if token == "" {
		return nil, fmt.Errorf("mattermost: bot_token is required")
	}
	normalized.BotToken.Set(token)

	wsURL, err := websocketURLFromBase(baseURL)
	if err != nil {
		return nil, err
	}

	base := channels.NewBaseChannel(
		channelName,
		&normalized,
		messageBus,
		bc.AllowFrom,
		channels.WithMaxMessageLength(maxMessageLength),
		channels.WithGroupTrigger(bc.GroupTrigger),
		channels.WithReasoningChannelID(bc.ReasoningChannelID),
	)

	return &MattermostChannel{
		BaseChannel: base,
		config:      &normalized,
		client: &http.Client{
			Timeout: requestTimeout,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				MaxIdleConns:          4,
				MaxIdleConnsPerHost:   4,
				IdleConnTimeout:       90 * time.Second,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: requestTimeout,
			},
		},
		baseURL:   baseURL,
		wsURL:     wsURL,
		token:     token,
		authValue: "Bearer " + token,
	}, nil
}

func normalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("mattermost: base_url is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("mattermost: base_url must be an absolute http(s) URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if strings.EqualFold(u.Path, apiV4Suffix) {
		u.Path = ""
	} else if len(u.Path) > len(apiV4Suffix) &&
		strings.EqualFold(u.Path[len(u.Path)-len(apiV4Suffix):], apiV4Suffix) {
		u.Path = strings.TrimRight(u.Path[:len(u.Path)-len(apiV4Suffix)], "/")
	}
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func websocketURLFromBase(baseURL string) (string, error) {
	u, err := url.Parse(baseURL)
	if err != nil {
		return "", fmt.Errorf("mattermost: invalid base_url: %w", err)
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + websocketPath
	u.RawPath = ""
	return u.String(), nil
}

// Start validates the bot token and starts the event-driven WebSocket loop.
func (c *MattermostChannel) Start(ctx context.Context) error {
	if _, _, err := c.fetchBotUser(ctx); err != nil {
		return fmt.Errorf("mattermost: fetch bot user: %w", err)
	}

	c.ctx, c.cancel = context.WithCancel(ctx)
	c.SetRunning(true)
	done := make(chan struct{})
	c.gatewayDone = done
	go func() {
		defer close(done)
		c.runGateway()
	}()

	logger.InfoCF(channelName, "Mattermost channel started", map[string]any{
		"base_url": c.baseURL,
	})
	return nil
}

// Stop stops the WebSocket loop and releases idle HTTP connections.
func (c *MattermostChannel) Stop(ctx context.Context) error {
	logger.InfoC(channelName, "Stopping Mattermost channel")
	c.SetRunning(false)
	if c.cancel != nil {
		c.cancel()
	}

	c.connMu.Lock()
	conn := c.conn
	c.conn = nil
	c.connMu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	if c.client != nil {
		c.client.CloseIdleConnections()
	}

	if done := c.gatewayDone; done != nil {
		select {
		case <-done:
		case <-ctx.Done():
		}
	}
	return nil
}

// Send posts a message to a Mattermost channel, thread or direct user.
func (c *MattermostChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}

	target, err := resolveOutboundTarget(msg.ChatID, &msg.Context)
	if err != nil {
		return nil, fmt.Errorf("mattermost: invalid chat_id: %w", channels.ErrSendFailed)
	}

	content := strings.TrimSpace(msg.Content)
	if content == "" {
		return nil, nil
	}

	channelID, err := c.resolveTargetChannel(ctx, target)
	if err != nil {
		return nil, classifyMattermostError(err)
	}

	var ids []string
	for _, chunk := range channels.SplitMessage(content, maxMessageLength) {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		id, err := c.createPost(ctx, channelID, chunk, target.threadID)
		if err != nil {
			return nil, classifyMattermostError(err)
		}
		if id != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return ids, nil
}

// StartTyping implements channels.TypingCapable.
func (c *MattermostChannel) StartTyping(ctx context.Context, chatID string) (func(), error) {
	noop := func() {}
	if !c.IsRunning() {
		return noop, nil
	}
	target, err := resolveOutboundTarget(chatID, nil)
	if err != nil {
		return noop, err
	}
	channelID, err := c.resolveTargetChannel(ctx, target)
	if err != nil {
		return noop, err
	}

	stop := channels.RunTyping(c.baseContext(), typingInterval, typingMaxDuration, func(sendCtx context.Context) {
		if err := c.sendTyping(sendCtx, channelID, target.threadID); err != nil {
			logger.DebugCF(channelName, "Failed to send typing indicator", map[string]any{
				"channel_id": channelID,
				"error":      err.Error(),
			})
		}
	})
	return stop, nil
}

func (c *MattermostChannel) baseContext() context.Context {
	if c.ctx != nil {
		return c.ctx
	}
	return context.Background()
}

func (c *MattermostChannel) runGateway() {
	backoff := wsutil.NewBackoff(wsInitialReconnectDelay, wsMaxReconnectDelay)
	for {
		if c.ctx.Err() != nil {
			return
		}
		connected, err := c.runGatewayOnce()
		if c.ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.WarnCF(channelName, "Mattermost WebSocket disconnected", map[string]any{
				"error": err.Error(),
			})
		}
		if connected {
			backoff.Reset()
		}
		if !backoff.Wait(c.ctx) {
			return
		}
	}
}

func (c *MattermostChannel) runGatewayOnce() (bool, error) {
	dialCtx, cancel := context.WithTimeout(c.ctx, connectTimeout)
	defer cancel()

	conn, err := wsutil.Dial(dialCtx, c.wsURL, nil, connectTimeout)
	if err != nil {
		return false, err
	}
	conn.SetReadLimit(maxWebSocketMessageBytes)

	c.connMu.Lock()
	if c.ctx.Err() != nil {
		c.connMu.Unlock()
		_ = conn.Close()
		return false, nil
	}
	c.conn = conn
	c.connMu.Unlock()

	stopWatcher := conn.CloseOnCancel(c.ctx)
	defer func() {
		stopWatcher()
		c.connMu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.connMu.Unlock()
		_ = conn.Close()
	}()

	auth := wsAuthRequest{
		Seq:    c.wsSeq.Add(1),
		Action: "authentication_challenge",
	}
	auth.Data.Token = c.token
	if err := conn.WriteJSON(auth); err != nil {
		return false, err
	}

	connected := false
	for {
		_, payload, readErr := conn.ReadMessage()
		if readErr != nil {
			if c.ctx.Err() != nil {
				return connected, nil
			}
			return connected, readErr
		}
		if !connected {
			connected = true
			logger.InfoC(channelName, "Mattermost WebSocket connected")
		}
		c.handleGatewayMessage(payload)
	}
}

func (c *MattermostChannel) handleGatewayMessage(payload []byte) {
	var head struct {
		Event string `json:"event"`
	}
	if err := json.Unmarshal(payload, &head); err != nil || head.Event != "posted" {
		return
	}

	var envelope gatewayEvent
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return
	}
	c.handlePostedEvent(&envelope)
}

func (c *MattermostChannel) handlePostedEvent(ev *gatewayEvent) {
	post, ok := decodePost(ev.Data.Post)
	if !ok {
		return
	}
	if post.ID != "" && c.dedup.seen(post.ID) {
		return
	}
	if post.UserID == "" {
		return
	}
	if botID := c.botID(); botID != "" && post.UserID == botID {
		return
	}
	if post.Type != "" {
		return
	}

	channelID := firstNonEmpty(post.ChannelID, ev.Data.ChannelID, ev.Broadcast.ChannelID)
	if channelID == "" {
		return
	}

	senderName := strings.TrimPrefix(strings.TrimSpace(ev.Data.SenderName), "@")
	sender := bus.SenderInfo{
		Platform:    channelName,
		PlatformID:  post.UserID,
		CanonicalID: identity.BuildCanonicalID(channelName, post.UserID),
		Username:    senderName,
		DisplayName: senderName,
	}
	if !c.IsAllowedSender(sender) {
		return
	}

	kind := channelKindFromType(ev.Data.ChannelType)
	content := strings.TrimSpace(post.Message)
	mentioned := false
	if kind != kindDirect {
		mentioned = c.isBotMentioned(content)
		if mentioned {
			content = stripMentionFold(content, "@"+c.botUsernameValue())
		}
		respond, cleaned := c.ShouldRespondInGroup(mentioned, content)
		if !respond {
			return
		}
		content = cleaned
	}

	rootID := strings.TrimSpace(post.RootID)
	chatID := "channel:" + channelID
	if rootID != "" {
		chatID += ":thread:" + rootID
	}

	scope := channels.BuildMediaScope(c.Name(), chatID, post.ID)
	var mediaRefs []string
	for _, fileID := range post.FileIDs {
		fileID = strings.TrimSpace(fileID)
		if fileID == "" {
			continue
		}
		localPath, filename, contentType, err := c.downloadAttachment(c.baseContext(), fileID)
		if err != nil {
			logger.WarnCF(channelName, "Failed to download attachment", map[string]any{
				"file_id": fileID,
				"error":   err.Error(),
			})
			continue
		}
		ref := localPath
		if store := c.GetMediaStore(); store != nil {
			stored, storeErr := store.Store(localPath, media.MediaMeta{
				Filename:      filename,
				ContentType:   contentType,
				Source:        channelName,
				CleanupPolicy: media.CleanupPolicyDeleteOnCleanup,
			}, scope)
			if storeErr == nil {
				ref = stored
			}
		}
		mediaRefs = append(mediaRefs, ref)
		content = appendContent(content, attachmentTag(contentType, filename))
	}
	if content == "" && len(mediaRefs) == 0 {
		return
	}

	teamID := firstNonEmpty(ev.Data.TeamID, ev.Broadcast.TeamID)
	metadata := map[string]string{
		"platform":     channelName,
		"account_id":   c.Name(),
		"channel_id":   channelID,
		"channel_kind": kind.label(),
		"is_dm":        strconv.FormatBool(kind == kindDirect),
		"is_group":     strconv.FormatBool(kind == kindGroup),
	}
	if teamID != "" {
		metadata["team_id"] = teamID
	}
	if rootID != "" {
		metadata["thread_id"] = rootID
	}
	if senderName != "" {
		metadata["sender_name"] = senderName
	}

	inboundCtx := bus.InboundContext{
		Channel:   c.Name(),
		Account:   c.Name(),
		ChatID:    chatID,
		ChatType:  kind.chatType(),
		TopicID:   rootID,
		SenderID:  post.UserID,
		MessageID: post.ID,
		Mentioned: mentioned,
		Raw:       metadata,
	}
	if teamID != "" {
		inboundCtx.SpaceID = teamID
		inboundCtx.SpaceType = "team"
	}

	logger.DebugCF(channelName, "Received message", map[string]any{
		"sender_id":  post.UserID,
		"chat_id":    chatID,
		"message_id": post.ID,
	})

	if err := c.HandleInboundContext(c.baseContext(), chatID, content, mediaRefs, inboundCtx, sender); err != nil {
		logger.ErrorCF(channelName, "Failed to publish inbound message", map[string]any{
			"error": err.Error(),
		})
	}
}

func (c *MattermostChannel) fetchBotUser(ctx context.Context) (string, string, error) {
	var me struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/api/v4/users/me", nil, &me); err != nil {
		return "", "", err
	}
	me.ID = strings.TrimSpace(me.ID)
	if me.ID == "" {
		return "", "", fmt.Errorf("mattermost: /users/me returned no id")
	}
	username := strings.TrimPrefix(strings.TrimSpace(me.Username), "@")

	c.botMu.Lock()
	c.botUserID = me.ID
	c.botUsername = username
	c.botMu.Unlock()
	return me.ID, username, nil
}

func (c *MattermostChannel) botIdentity(ctx context.Context) (string, string, error) {
	c.botMu.RLock()
	id, username := c.botUserID, c.botUsername
	c.botMu.RUnlock()
	if id != "" {
		return id, username, nil
	}
	return c.fetchBotUser(ctx)
}

func (c *MattermostChannel) botID() string {
	c.botMu.RLock()
	defer c.botMu.RUnlock()
	return c.botUserID
}

func (c *MattermostChannel) botUsernameValue() string {
	c.botMu.RLock()
	defer c.botMu.RUnlock()
	return c.botUsername
}

func (c *MattermostChannel) isBotMentioned(text string) bool {
	username := c.botUsernameValue()
	if username == "" {
		return false
	}
	return indexFoldASCII(text, "@"+username) >= 0
}

func (c *MattermostChannel) resolveTargetChannel(ctx context.Context, target target) (string, error) {
	switch target.kind {
	case targetUser:
		return c.resolveDirectChannel(ctx, target.value)
	case targetUsername:
		userID, err := c.resolveUserIDByUsername(ctx, target.value)
		if err != nil {
			return "", err
		}
		return c.resolveDirectChannel(ctx, userID)
	default:
		return target.value, nil
	}
}

func (c *MattermostChannel) resolveUserIDByUsername(ctx context.Context, username string) (string, error) {
	var resp struct {
		ID string `json:"id"`
	}
	path := "/api/v4/users/username/" + url.PathEscape(username)
	if err := c.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", fmt.Errorf("%w: mattermost user %q not found", channels.ErrSendFailed, username)
	}
	return resp.ID, nil
}

func (c *MattermostChannel) resolveDirectChannel(ctx context.Context, userID string) (string, error) {
	botID, _, err := c.botIdentity(ctx)
	if err != nil {
		return "", err
	}
	payload := [2]string{botID, userID}
	var resp struct {
		ID string `json:"id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v4/channels/direct", payload, &resp); err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", fmt.Errorf("%w: mattermost direct channel has no id", channels.ErrSendFailed)
	}
	return resp.ID, nil
}

func (c *MattermostChannel) createPost(ctx context.Context, channelID, message, rootID string) (string, error) {
	req := createPostRequest{
		ChannelID: channelID,
		Message:   message,
		RootID:    rootID,
	}
	var resp struct {
		ID string `json:"id"`
	}
	if err := c.doJSON(ctx, http.MethodPost, "/api/v4/posts", req, &resp); err != nil {
		return "", err
	}
	if resp.ID == "" {
		return "", fmt.Errorf("%w: mattermost post returned no id", channels.ErrSendFailed)
	}
	return resp.ID, nil
}

func (c *MattermostChannel) sendTyping(ctx context.Context, channelID, threadID string) error {
	return c.doJSON(ctx, http.MethodPost, "/api/v4/users/me/typing", typingRequest{
		ChannelID: channelID,
		ParentID:  threadID,
	}, nil)
}

func (c *MattermostChannel) downloadAttachment(
	ctx context.Context,
	fileID string,
) (string, string, string, error) {
	endpoint := c.baseURL + "/api/v4/files/" + url.PathEscape(fileID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Authorization", c.authValue)

	resp, err := c.client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", "", "", mattermostHTTPError(resp.StatusCode, resp.Header, body)
	}

	filename := defaultAttachmentFilename
	if cd := resp.Header.Get("Content-Disposition"); cd != "" {
		if _, params, parseErr := mime.ParseMediaType(cd); parseErr == nil && params["filename"] != "" {
			filename = params["filename"]
		}
	}
	filename = sanitizeFilename(filename)

	if err = os.MkdirAll(media.TempDir(), 0o700); err != nil {
		return "", "", "", err
	}
	ext := strings.ToLower(filepath.Ext(filename))
	f, err := os.CreateTemp(media.TempDir(), "mattermost-*"+ext)
	if err != nil {
		return "", "", "", err
	}
	tmpPath := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpPath)
	}

	written, err := io.Copy(f, io.LimitReader(resp.Body, maxAttachmentBytes+1))
	if err != nil {
		cleanup()
		return "", "", "", err
	}
	if written > maxAttachmentBytes {
		cleanup()
		return "", "", "", fmt.Errorf("mattermost: attachment %s exceeds %d bytes", fileID, maxAttachmentBytes)
	}
	if err = f.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", "", "", err
	}
	return tmpPath, filename, strings.TrimSpace(resp.Header.Get("Content-Type")), nil
}

func (c *MattermostChannel) doJSON(
	ctx context.Context,
	method, path string,
	payload any,
	out any,
) error {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}

	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", c.authValue)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBodyBytes+1))
	if err != nil {
		return err
	}
	if len(respBody) > maxResponseBodyBytes {
		respBody = respBody[:maxResponseBodyBytes]
	}

	if err := mattermostHTTPError(resp.StatusCode, resp.Header, respBody); err != nil {
		return err
	}
	if out != nil && len(respBody) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("mattermost: decode response: %w", err)
		}
	}
	return nil
}

type mattermostAPIError struct {
	status     int
	message    string
	retryAfter time.Duration
}

func (e *mattermostAPIError) Error() string {
	return fmt.Sprintf("mattermost: api status %d: %s", e.status, e.message)
}

func mattermostHTTPError(status int, header http.Header, body []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	message := http.StatusText(status)
	if message == "" {
		message = "request failed"
	}
	if len(body) > 0 {
		var apiErr struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &apiErr) == nil && strings.TrimSpace(apiErr.Message) != "" {
			message = strings.TrimSpace(apiErr.Message)
		}
	}
	apiErr := &mattermostAPIError{status: status, message: message}
	if status == http.StatusTooManyRequests {
		if seconds, err := strconv.Atoi(strings.TrimSpace(header.Get("Retry-After"))); err == nil &&
			seconds > 0 && seconds <= 3600 {
			apiErr.retryAfter = time.Duration(seconds) * time.Second
		}
	}
	return apiErr
}

func classifyMattermostError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, channels.ErrSendFailed) || errors.Is(err, channels.ErrNotRunning) {
		return err
	}
	var apiErr *mattermostAPIError
	if errors.As(err, &apiErr) {
		detail := fmt.Errorf("mattermost: %s", apiErr.message)
		if apiErr.status == http.StatusTooManyRequests && apiErr.retryAfter > 0 {
			return fmt.Errorf("mattermost send: %w", &channels.RateLimitError{
				RetryAfter: apiErr.retryAfter,
				Err:        detail,
			})
		}
		return fmt.Errorf("mattermost send: %w", channels.ClassifySendError(apiErr.status, detail))
	}
	return fmt.Errorf("mattermost send: %w", channels.ClassifyNetError(err))
}

type gatewayEvent struct {
	Event string `json:"event"`
	Data  struct {
		Post        json.RawMessage `json:"post"`
		ChannelType string          `json:"channel_type"`
		ChannelID   string          `json:"channel_id"`
		SenderName  string          `json:"sender_name"`
		TeamID      string          `json:"team_id"`
	} `json:"data"`
	Broadcast struct {
		ChannelID string `json:"channel_id"`
		TeamID    string `json:"team_id"`
		UserID    string `json:"user_id"`
	} `json:"broadcast"`
}

type postPayload struct {
	ID        string   `json:"id"`
	UserID    string   `json:"user_id"`
	ChannelID string   `json:"channel_id"`
	Message   string   `json:"message"`
	RootID    string   `json:"root_id"`
	Type      string   `json:"type"`
	FileIDs   []string `json:"file_ids"`
}

func decodePost(raw json.RawMessage) (postPayload, bool) {
	var post postPayload
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return post, false
	}
	if trimmed[0] == '"' {
		var encoded string
		if err := json.Unmarshal(trimmed, &encoded); err != nil {
			return post, false
		}
		if err := json.Unmarshal([]byte(encoded), &post); err != nil {
			return post, false
		}
		return post, true
	}
	if err := json.Unmarshal(trimmed, &post); err != nil {
		return post, false
	}
	return post, true
}

type wsAuthRequest struct {
	Seq    uint64 `json:"seq"`
	Action string `json:"action"`
	Data   struct {
		Token string `json:"token"`
	} `json:"data"`
}

type typingRequest struct {
	ChannelID string `json:"channel_id"`
	ParentID  string `json:"parent_id,omitempty"`
}

type createPostRequest struct {
	ChannelID string `json:"channel_id"`
	Message   string `json:"message"`
	RootID    string `json:"root_id,omitempty"`
}

type channelKind uint8

const (
	kindChannel channelKind = iota
	kindDirect
	kindGroup
)

func channelKindFromType(raw string) channelKind {
	if raw == "" {
		return kindChannel
	}
	switch raw[0] {
	case 'D', 'd':
		return kindDirect
	case 'G', 'g':
		return kindGroup
	default:
		return kindChannel
	}
}

func (k channelKind) label() string {
	switch k {
	case kindDirect:
		return "direct"
	case kindGroup:
		return "group"
	default:
		return "channel"
	}
}

func (k channelKind) chatType() string {
	switch k {
	case kindDirect:
		return "direct"
	case kindGroup:
		return "group"
	default:
		return "channel"
	}
}

type targetKind uint8

const (
	targetChannel targetKind = iota
	targetUser
	targetUsername
)

type target struct {
	kind     targetKind
	value    string
	threadID string
}

func parseTarget(raw string) (target, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return target{}, fmt.Errorf("empty target")
	}

	threadID := ""
	if idx := strings.LastIndex(trimmed, ":thread:"); idx >= 0 {
		threadID = strings.TrimSpace(trimmed[idx+len(":thread:"):])
		if threadID == "" {
			return target{}, fmt.Errorf("empty thread id")
		}
		trimmed = strings.TrimSpace(trimmed[:idx])
		if trimmed == "" {
			return target{}, fmt.Errorf("empty channel target")
		}
	}

	if rest, ok := trimPrefixFold(trimmed, "channel:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return target{}, fmt.Errorf("empty channel id")
		}
		return target{kind: targetChannel, value: rest, threadID: threadID}, nil
	}
	if rest, ok := trimPrefixFold(trimmed, "group:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return target{}, fmt.Errorf("empty channel id")
		}
		return target{kind: targetChannel, value: rest, threadID: threadID}, nil
	}
	if rest, ok := trimPrefixFold(trimmed, "user:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return target{}, fmt.Errorf("empty user id")
		}
		return target{kind: targetUser, value: rest, threadID: threadID}, nil
	}
	if rest, ok := trimPrefixFold(trimmed, "mattermost:"); ok {
		rest = strings.TrimSpace(rest)
		if rest == "" {
			return target{}, fmt.Errorf("empty user id")
		}
		return target{kind: targetUser, value: rest, threadID: threadID}, nil
	}
	if trimmed[0] == '@' {
		username := strings.TrimSpace(trimmed[1:])
		if username == "" {
			return target{}, fmt.Errorf("empty username")
		}
		return target{kind: targetUsername, value: username, threadID: threadID}, nil
	}
	if trimmed[0] == '#' {
		channelID := strings.TrimSpace(trimmed[1:])
		if channelID == "" {
			return target{}, fmt.Errorf("empty channel id")
		}
		return target{kind: targetChannel, value: channelID, threadID: threadID}, nil
	}
	return target{kind: targetChannel, value: trimmed, threadID: threadID}, nil
}

func resolveOutboundTarget(chatID string, inboundCtx *bus.InboundContext) (target, error) {
	trimmed := strings.TrimSpace(chatID)
	if trimmed == "" && inboundCtx != nil {
		trimmed = strings.TrimSpace(inboundCtx.ChatID)
	}
	parsed, err := parseTarget(trimmed)
	if err != nil {
		return target{}, err
	}
	if parsed.threadID == "" && inboundCtx != nil {
		parsed.threadID = strings.TrimSpace(inboundCtx.TopicID)
	}
	return parsed, nil
}

func trimPrefixFold(value, prefix string) (string, bool) {
	if len(value) < len(prefix) || !strings.EqualFold(value[:len(prefix)], prefix) {
		return "", false
	}
	return value[len(prefix):], true
}

type postDedup struct {
	mu    sync.Mutex
	ring  [dedupRingSize]uint64
	pos   int
	count int
}

func (d *postDedup) seen(id string) bool {
	hash := fnv1a64(id)
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := 0; i < d.count; i++ {
		if d.ring[i] == hash {
			return true
		}
	}
	d.ring[d.pos] = hash
	d.pos = (d.pos + 1) % dedupRingSize
	if d.count < dedupRingSize {
		d.count++
	}
	return false
}

func fnv1a64(value string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	hash := uint64(offset64)
	for i := 0; i < len(value); i++ {
		hash ^= uint64(value[i])
		hash *= prime64
	}
	return hash
}

func indexFoldASCII(text, needle string) int {
	n := len(needle)
	if n == 0 || n > len(text) {
		return -1
	}
	for i := 0; i+n <= len(text); i++ {
		match := true
		for j := 0; j < n; j++ {
			a := text[i+j]
			b := needle[j]
			if a >= 'A' && a <= 'Z' {
				a += 'a' - 'A'
			}
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

func stripMentionFold(text, mention string) string {
	idx := indexFoldASCII(text, mention)
	if idx < 0 {
		return text
	}
	var builder strings.Builder
	for idx >= 0 {
		builder.WriteString(text[:idx])
		text = text[idx+len(mention):]
		idx = indexFoldASCII(text, mention)
	}
	builder.WriteString(text)
	return strings.TrimSpace(builder.String())
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func sanitizeFilename(name string) string {
	name = filepath.Base(strings.TrimSpace(name))
	name = strings.ReplaceAll(name, "\\", "_")
	if name == "" || name == "." || name == ".." || name == string(filepath.Separator) {
		return defaultAttachmentFilename
	}
	return name
}

func attachmentTag(contentType, filename string) string {
	ct := strings.ToLower(contentType)
	kind := "file"
	switch {
	case strings.HasPrefix(ct, "image/"):
		kind = "image"
	case strings.HasPrefix(ct, "audio/"), strings.Contains(ct, "ogg"):
		kind = "audio"
	case strings.HasPrefix(ct, "video/"):
		kind = "video"
	default:
		switch strings.ToLower(filepath.Ext(filename)) {
		case ".jpg", ".jpeg", ".png", ".gif", ".webp", ".bmp":
			kind = "image"
		case ".mp3", ".wav", ".ogg", ".m4a", ".flac", ".aac":
			kind = "audio"
		case ".mp4", ".mov", ".webm", ".mkv", ".avi":
			kind = "video"
		}
	}
	return "[" + kind + ": " + filename + "]"
}

func appendContent(content, addition string) string {
	if content == "" {
		return addition
	}
	return content + "\n" + addition
}
