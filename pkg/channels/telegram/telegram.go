package telegram

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mymmrac/telego"
	ta "github.com/mymmrac/telego/telegoapi"
	th "github.com/mymmrac/telego/telegohandler"
	tu "github.com/mymmrac/telego/telegoutil"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/channels"
	"github.com/afjcjsbx/picoclaw/pkg/commands"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/identity"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

var (
	reHeading    = regexp.MustCompile(`(?m)^#{1,6}\s+([^\n]+)`)
	reBlockquote = regexp.MustCompile(`^>\s*(.*)$`)
	reLink       = regexp.MustCompile(`\[([^\]]+)\]\(([^)]+)\)`)
	reBoldStar   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	reBoldUnder  = regexp.MustCompile(`__(.+?)__`)
	reItalic     = regexp.MustCompile(`_([^_]+)_`)
	reStrike     = regexp.MustCompile(`~~(.+?)~~`)
	reListItem   = regexp.MustCompile(`^[-*]\s+`)
	reCodeBlock  = regexp.MustCompile("```[\\w]*\\n?([\\s\\S]*?)```")
	reInlineCode = regexp.MustCompile("`([^`]+)`")
)

const (
	defaultMediaGroupDelay = 500 * time.Millisecond
	telegramCaptionLimit   = 1024

	// telegramAckReaction is the emoji used to acknowledge inbound messages and
	// by the reaction tool. Telegram only accepts a fixed set of standard
	// reactions; 👀 is on that list and matches the acknowledgment reaction
	// used by other channels such as Slack.
	telegramAckReaction = "👀"

	// telegramLongPollTimeoutSeconds is the getUpdates long-poll timeout sent
	// to Telegram: the server holds the request until an update arrives or the
	// timeout expires.
	telegramLongPollTimeoutSeconds = 30

	// HTTP client timeouts for the Telegram Bot API. No overall client timeout
	// is set on purpose: getUpdates is a long poll and an overall timeout would
	// abort healthy polls. The per-transport timeouts bound requests whose
	// connection silently stops delivering data (half-open TCP, stalled proxy
	// tunnel), so telego receives an error and retries instead of hanging
	// forever. ResponseHeaderTimeout must stay above the long-poll timeout,
	// because Telegram sends no response headers until the poll finishes.
	telegramHTTPDialTimeout           = 15 * time.Second
	telegramHTTPKeepAlive             = 30 * time.Second
	telegramHTTPTLSHandshakeTimeout   = 15 * time.Second
	telegramHTTPResponseHeaderTimeout = 60 * time.Second
	telegramHTTPIdleConnTimeout       = 90 * time.Second
)

type TelegramChannel struct {
	*channels.BaseChannel
	channels.ToolFeedbackTracker
	bot       *telego.Bot
	bh        *th.BotHandler
	bc        *config.Channel
	chatIDsMu sync.Mutex
	chatIDs   map[string]int64
	ctx       context.Context
	cancel    context.CancelFunc
	tgCfg     *config.TelegramSettings

	registerFunc      func(context.Context, []commands.Definition) error
	commandDefs       func() []commands.Definition
	commandRegDelayFn func(int) time.Duration
	commandRegCancel  context.CancelFunc

	mediaGroupMu    sync.Mutex
	mediaGroups     map[string]*telegramMediaGroup
	mediaGroupDelay time.Duration
}

type telegramMediaGroup struct {
	messages   []*telego.Message
	timer      *time.Timer
	generation uint64
}

type telegramMessageParts struct {
	content    []string
	mediaPaths []string
	// failedMedia lists human-readable attachment kinds (voice, audio, photo,
	// file) whose download failed, so the channel can tell the user instead of
	// dropping the message silently.
	failedMedia []string
}

// newTelegramHTTPClient builds the HTTP client used for every Telegram Bot API
// call. proxy may be nil for a direct connection.
//
// The client carries no overall timeout on purpose: getUpdates is a long poll
// and an overall timeout would abort healthy polls (Telegram sends no response
// headers until the poll finishes). The per-transport timeouts exist so that a
// request stalled by a half-open connection or a dead proxy/tunnel fails with
// an ordinary error within minutes instead of hanging forever, allowing telego
// to log it and retry.
func newTelegramHTTPClient(proxy func(*http.Request) (*url.URL, error)) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy: proxy,
			DialContext: (&net.Dialer{
				Timeout:   telegramHTTPDialTimeout,
				KeepAlive: telegramHTTPKeepAlive,
			}).DialContext,
			TLSHandshakeTimeout:   telegramHTTPTLSHandshakeTimeout,
			ResponseHeaderTimeout: telegramHTTPResponseHeaderTimeout,
			IdleConnTimeout:       telegramHTTPIdleConnTimeout,
		},
	}
}

// TelegramChannelOption customizes a Telegram channel during construction.
type TelegramChannelOption func(*TelegramChannel)

// WithCommandDefinitionsProvider supplies the definitions used to register
// Telegram's bot command menu. The provider runs when the channel starts so it
// can include workspace custom commands discovered at startup.
func WithCommandDefinitionsProvider(provider func() []commands.Definition) TelegramChannelOption {
	return func(ch *TelegramChannel) {
		ch.commandDefs = provider
	}
}

func NewTelegramChannel(
	bc *config.Channel,
	telegramCfg *config.TelegramSettings,
	bus *bus.MessageBus,
	channelOpts ...TelegramChannelOption,
) (*TelegramChannel, error) {
	channelName := bc.Name()
	var opts []telego.BotOption

	// Every configuration (explicit proxy, environment proxy, direct) installs
	// a client with bounded transport timeouts. getUpdates is a long poll, so a
	// connection that silently stops delivering data must fail instead of
	// hanging forever without telego ever seeing an error to retry.
	var proxyFunc func(*http.Request) (*url.URL, error)
	switch {
	case telegramCfg.Proxy != "":
		proxyURL, parseErr := url.Parse(telegramCfg.Proxy)
		if parseErr != nil {
			return nil, fmt.Errorf("invalid proxy URL %q: %w", telegramCfg.Proxy, parseErr)
		}
		proxyFunc = http.ProxyURL(proxyURL)
	case os.Getenv("HTTP_PROXY") != "" || os.Getenv("HTTPS_PROXY") != "":
		// Use environment proxy if configured
		proxyFunc = http.ProxyFromEnvironment
	}
	opts = append(opts, telego.WithHTTPClient(newTelegramHTTPClient(proxyFunc)))

	if baseURL := strings.TrimRight(strings.TrimSpace(telegramCfg.BaseURL), "/"); baseURL != "" {
		opts = append(opts, telego.WithAPIServer(baseURL))
	}
	opts = append(opts, telego.WithLogger(logger.NewLogger("telego")))

	bot, err := telego.NewBot(telegramCfg.Token.String(), opts...)
	if err != nil {
		return nil, fmt.Errorf("failed to create telegram bot: %w", err)
	}

	base := channels.NewBaseChannel(
		channelName,
		telegramCfg,
		bus,
		bc.AllowFrom,
		channels.WithMaxMessageLength(4000),
		channels.WithGroupTrigger(bc.GroupTrigger),
		channels.WithReasoningChannelID(bc.ReasoningChannelID),
		channels.WithSilentReply(),
	)

	ch := &TelegramChannel{
		BaseChannel: base,
		bot:         bot,
		bc:          bc,
		chatIDs:     make(map[string]int64),
		tgCfg:       telegramCfg,

		mediaGroups:     make(map[string]*telegramMediaGroup),
		mediaGroupDelay: telegramMediaGroupDelay(telegramCfg),
	}
	ch.ToolFeedbackTracker = channels.NewToolFeedbackTracker(
		channels.NewToolFeedbackAnimator(ch.EditMessage),
		ch.DeleteMessage,
	)
	for _, opt := range channelOpts {
		if opt != nil {
			opt(ch)
		}
	}
	return ch, nil
}

func telegramMediaGroupDelay(telegramCfg *config.TelegramSettings) time.Duration {
	if telegramCfg != nil && telegramCfg.MediaGroupDelayMS > 0 {
		return time.Duration(telegramCfg.MediaGroupDelayMS) * time.Millisecond
	}
	return defaultMediaGroupDelay
}

func (c *TelegramChannel) commandDefinitions() []commands.Definition {
	if !c.commandsEnabled() {
		return nil
	}
	if c.commandDefs != nil {
		if defs := c.commandDefs(); len(defs) > 0 {
			return defs
		}
	}
	return commands.BuiltinDefinitions()
}

func (c *TelegramChannel) commandsEnabled() bool {
	return c.bc == nil || c.bc.CommandsAreEnabled()
}

func (c *TelegramChannel) Start(ctx context.Context) error {
	logger.InfoC("telegram", "Starting Telegram bot (polling mode)...")

	c.ctx, c.cancel = context.WithCancel(ctx)

	updates, err := c.bot.UpdatesViaLongPolling(c.ctx, &telego.GetUpdatesParams{
		Timeout: telegramLongPollTimeoutSeconds,
	})
	if err != nil {
		c.cancel()
		return fmt.Errorf("failed to start long polling: %w", err)
	}

	bh, err := th.NewBotHandler(c.bot, updates)
	if err != nil {
		c.cancel()
		return fmt.Errorf("failed to create bot handler: %w", err)
	}
	c.bh = bh

	bh.HandleMessage(func(ctx *th.Context, message telego.Message) error {
		return c.handleMessage(ctx, &message)
	}, th.AnyMessage())
	bh.HandleCallbackQuery(func(ctx *th.Context, query telego.CallbackQuery) error {
		return c.handleCallbackQuery(ctx, query)
	}, th.AnyCallbackQuery())

	c.SetRunning(true)
	logger.InfoCF("telegram", "Telegram bot connected", map[string]any{
		"username": c.bot.Username(),
	})

	c.startCommandRegistration(c.ctx, c.commandDefinitions())

	go func() {
		if err = bh.Start(); err != nil {
			logger.ErrorCF("telegram", "Bot handler failed", map[string]any{
				"error": err.Error(),
			})
		}
	}()

	return nil
}

func (c *TelegramChannel) Stop(ctx context.Context) error {
	logger.InfoC("telegram", "Stopping Telegram bot...")
	c.SetRunning(false)

	// Stop the bot handler
	if c.bh != nil {
		_ = c.bh.StopWithContext(ctx)
	}
	c.flushPendingMediaGroups(ctx)

	// Cancel our context (stops long polling)
	if c.cancel != nil {
		c.cancel()
	}
	if c.Progress != nil {
		c.Progress.StopAll()
	}
	if c.commandRegCancel != nil {
		c.commandRegCancel()
	}

	return nil
}

func (c *TelegramChannel) Send(ctx context.Context, msg bus.OutboundMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}

	useMarkdownV2 := c.tgCfg.UseMarkdownV2

	chatID, threadID, err := resolveTelegramOutboundTarget(msg.ChatID, &msg.Context)
	if err != nil {
		return nil, fmt.Errorf("invalid chat ID %s: %w", msg.ChatID, channels.ErrSendFailed)
	}

	if msg.Content == "" {
		return nil, nil
	}

	isToolFeedback := bus.OutboundMessageIsToolFeedback(msg)
	toolFeedbackContent := msg.Content
	if isToolFeedback {
		toolFeedbackContent = fitToolFeedbackForTelegram(msg.Content, useMarkdownV2, 4096)
	}

	// Command usage replies get an inline keyboard built from the command
	// definitions. Exec approval prompts get Approve/Deny buttons so the user
	// can answer without retyping the token. Tool feedback is excluded: it is an
	// ephemeral progress update, not a command result.
	var actionMarkup *telego.InlineKeyboardMarkup
	if !isToolFeedback {
		actionMarkup = telegramApprovalKeyboardMarkup(msg.Context.Raw)
		if actionMarkup == nil {
			actionMarkup = telegramCommandMenuMarkup(msg.Content, c.commandDefinitions())
		}
	}

	trackedChatID := telegramToolFeedbackChatKey(msg.ChatID, &msg.Context)
	terminalToolFeedback := isToolFeedback && channels.OutboundToolFeedbackIsTerminal(msg)
	if isToolFeedback && !terminalToolFeedback {
		if msgID, handled, err := c.Progress.Update(ctx, trackedChatID, toolFeedbackContent); handled {
			if err != nil {
				return nil, err
			}
			return []string{msgID}, nil
		}
	}
	trackedMsgID, hasTrackedMsg := c.currentToolFeedbackMessage(trackedChatID)
	if !isToolFeedback && actionMarkup == nil {
		if msgIDs, handled := c.finalizeToolFeedbackMessageForChat(ctx, trackedChatID, msg); handled {
			return msgIDs, nil
		}
	}

	// The Manager already splits messages to ≤4000 chars (WithMaxMessageLength),
	// so msg.Content is guaranteed to be within that limit. We still need to
	// check if HTML expansion pushes it beyond Telegram's 4096-char API limit.
	replyToID := msg.ReplyToMessageID
	var messageIDs []string
	queue := []string{msg.Content}
	if isToolFeedback && !terminalToolFeedback {
		queue = []string{channels.InitialAnimatedToolFeedbackContent(toolFeedbackContent)}
	}
	for len(queue) > 0 {
		chunk := queue[0]
		queue = queue[1:]

		// Attach the inline keyboard only to the last chunk. If this chunk
		// gets split further, it is not sent and the final sub-chunk receives
		// the keyboard instead.
		chunkIsFinal := len(queue) == 0
		var chunkMarkup *telego.InlineKeyboardMarkup
		if chunkIsFinal {
			chunkMarkup = actionMarkup
		}

		content := parseContent(chunk, useMarkdownV2)

		if len([]rune(content)) > 4096 {
			if isToolFeedback {
				fittedChunk := fitToolFeedbackForTelegram(chunk, useMarkdownV2, 4096)
				if fittedChunk != "" && fittedChunk != chunk {
					queue = append([]string{fittedChunk}, queue...)
					continue
				}
			}
			runeChunk := []rune(chunk)
			ratio := float64(len(runeChunk)) / float64(len([]rune(content)))
			smallerLen := int(float64(4096) * ratio * 0.95) // 5% safety margin

			// Guarantee progress: if estimated length is >= chunk length, force it smaller
			if smallerLen >= len(runeChunk) {
				smallerLen = len(runeChunk) - 1
			}

			if smallerLen <= 0 {
				msgID, err := c.sendChunk(ctx, sendChunkParams{
					chatID:        chatID,
					threadID:      threadID,
					content:       content,
					replyToID:     replyToID,
					mdFallback:    chunk,
					useMarkdownV2: useMarkdownV2,
					replyMarkup:   chunkMarkup,
				})
				if err != nil {
					return nil, err
				}
				messageIDs = append(messageIDs, msgID)
				replyToID = ""
				continue
			}

			// Use the estimated smaller length as a guide for SplitMessage.
			// SplitMessage will find natural break points (newlines/spaces) and respect code blocks.
			subChunks := channels.SplitMessage(chunk, smallerLen)

			// Safety fallback: If SplitMessage failed to shorten the chunk, force a manual hard split.
			if len(subChunks) == 1 && subChunks[0] == chunk {
				part1 := string(runeChunk[:smallerLen])
				part2 := string(runeChunk[smallerLen:])
				subChunks = []string{part1, part2}
			}

			// Filter out empty chunks to avoid sending empty messages to Telegram.
			nonEmpty := make([]string, 0, len(subChunks))
			for _, s := range subChunks {
				if s != "" {
					nonEmpty = append(nonEmpty, s)
				}
			}

			// Push sub-chunks back to the front of the queue
			queue = append(nonEmpty, queue...)
			continue
		}

		msgID, err := c.sendChunk(ctx, sendChunkParams{
			chatID:        chatID,
			threadID:      threadID,
			content:       content,
			replyToID:     replyToID,
			mdFallback:    chunk,
			useMarkdownV2: useMarkdownV2,
			replyMarkup:   chunkMarkup,
		})
		if err != nil {
			return nil, err
		}
		messageIDs = append(messageIDs, msgID)
		// Only the first chunk should be a reply; subsequent chunks are normal messages.
		replyToID = ""
	}

	if isToolFeedback && !terminalToolFeedback && len(messageIDs) > 0 {
		c.RecordToolFeedbackMessage(trackedChatID, messageIDs[0], toolFeedbackContent)
	} else if !isToolFeedback && hasTrackedMsg {
		c.DismissTracked(ctx, trackedChatID, trackedMsgID)
	}

	return messageIDs, nil
}

type sendChunkParams struct {
	chatID        int64
	threadID      int
	content       string
	replyToID     string
	mdFallback    string
	useMarkdownV2 bool
	replyMarkup   *telego.InlineKeyboardMarkup
}

// classifyTelegramError maps a telego API error to the channel sentinel that
// Manager's retry loop keys on. Rate limits keep the platform-provided retry
// window instead of being flattened to ErrTemporary.
func classifyTelegramError(err error) error {
	if err == nil {
		return nil
	}

	var apiErr *ta.Error
	if errors.As(err, &apiErr) {
		if apiErr.ErrorCode == http.StatusTooManyRequests {
			var retryAfter time.Duration
			if apiErr.Parameters != nil && apiErr.Parameters.RetryAfter > 0 {
				retryAfter = time.Duration(apiErr.Parameters.RetryAfter) * time.Second
			}
			return &channels.RateLimitError{RetryAfter: retryAfter, Err: err}
		}
		return channels.ClassifySendError(apiErr.ErrorCode, err)
	}

	return channels.ClassifyNetError(err)
}

// sendChunk sends a single HTML/MarkdownV2 message, falling back to the original
// markdown as plain text on parse failure so users never see raw HTML/MarkdownV2 tags.
func (c *TelegramChannel) sendChunk(
	ctx context.Context,
	params sendChunkParams,
) (string, error) {
	tgMsg := tu.Message(tu.ID(params.chatID), params.content)
	tgMsg.MessageThreadID = params.threadID
	if params.replyMarkup != nil {
		tgMsg.ReplyMarkup = params.replyMarkup
	}
	if params.useMarkdownV2 {
		tgMsg.WithParseMode(telego.ModeMarkdownV2)
	} else {
		tgMsg.WithParseMode(telego.ModeHTML)
	}

	if params.replyToID != "" {
		if mid, parseErr := strconv.Atoi(params.replyToID); parseErr == nil {
			tgMsg.ReplyParameters = &telego.ReplyParameters{
				MessageID: mid,
			}
		}
	}

	pMsg, err := c.bot.SendMessage(ctx, tgMsg)
	if err != nil {
		firstErr := classifyTelegramError(err)

		// Only retry as plain text when Telegram rejected the payload itself
		// (typically malformed HTML/MarkdownV2). Rate limits and transient
		// failures must keep their classification and retry window; an
		// immediate second call would just burn another token.
		if !errors.Is(firstErr, channels.ErrSendFailed) {
			return "", fmt.Errorf("telegram send: %w", firstErr)
		}

		logParseFailed(err, params.useMarkdownV2)

		tgMsg.Text = params.mdFallback
		tgMsg.ParseMode = ""
		pMsg, err = c.bot.SendMessage(ctx, tgMsg)
		if err != nil {
			return "", fmt.Errorf("telegram send: %w", classifyTelegramError(err))
		}
	}

	return strconv.Itoa(pMsg.MessageID), nil
}

// StartTyping implements channels.TypingCapable.
// It sends ChatAction(typing) immediately and then repeats every 4 seconds
// (Telegram's typing indicator expires after ~5s).
// The returned stop function is idempotent.
// The goroutine also exits automatically after 5 minutes if stop is never called.
func (c *TelegramChannel) StartTyping(ctx context.Context, chatID string) (func(), error) {
	cid, threadID, err := parseTelegramChatID(chatID)
	if err != nil {
		return func() {}, err
	}
	stop := channels.RunTyping(ctx, 4*time.Second, 5*time.Minute, func(sendCtx context.Context) {
		a := tu.ChatAction(tu.ID(cid), telego.ChatActionTyping)
		a.MessageThreadID = threadID
		_ = c.bot.SendChatAction(sendCtx, a)
	})
	return stop, nil
}

// EditMessage implements channels.MessageEditor.
func (c *TelegramChannel) EditMessage(ctx context.Context, chatID string, messageID string, content string) error {
	useMarkdownV2 := c.tgCfg.UseMarkdownV2
	cid, _, err := parseTelegramChatID(chatID)
	if err != nil {
		return err
	}
	mid, err := strconv.Atoi(messageID)
	if err != nil {
		return err
	}
	parsedContent := parseContent(content, useMarkdownV2)
	editMsg := tu.EditMessageText(tu.ID(cid), mid, parsedContent)
	// Command usage replies can be delivered by editing a placeholder instead
	// of Send. Keep the inline keyboard in that path too.
	if markup := telegramCommandMenuMarkup(content, c.commandDefinitions()); markup != nil {
		editMsg.ReplyMarkup = markup
	}
	if useMarkdownV2 {
		editMsg.WithParseMode(telego.ModeMarkdownV2)
	} else {
		editMsg.WithParseMode(telego.ModeHTML)
	}
	_, err = c.bot.EditMessageText(ctx, editMsg)
	if err != nil {
		// If it failed because it was already modified (likely from a previous
		// attempt that timed out on our end but landed on Telegram), we treat
		// it as success to prevent the Manager from sending a duplicate message.
		if strings.Contains(err.Error(), "message is not modified") {
			return nil
		}

		// Only fallback to plain text if the error looks like a parsing failure (Bad Request).
		// Network errors or timeouts should NOT trigger a retry with different content.
		if strings.Contains(err.Error(), "Bad Request") {
			logParseFailed(err, useMarkdownV2)
			fallback := tu.EditMessageText(tu.ID(cid), mid, content)
			fallback.ReplyMarkup = editMsg.ReplyMarkup
			_, err = c.bot.EditMessageText(ctx, fallback)
		}
	}

	if err != nil {
		if strings.Contains(err.Error(), "message is not modified") {
			return nil
		}

		if isPostConnectError(err) {
			logger.WarnCF(
				"telegram",
				"EditMessage likely landed but result is unknown; swallowing error to prevent duplicate",
				map[string]any{
					"chat_id": chatID,
					"mid":     mid,
					"error":   err.Error(),
				},
			)
			return nil // Swallow to prevent Manager fallback to a new SendMessage
		}
	}

	return err
}

// DeleteMessage implements channels.MessageDeleter.
func (c *TelegramChannel) DeleteMessage(ctx context.Context, chatID string, messageID string) error {
	cid, _, err := parseTelegramChatID(chatID)
	if err != nil {
		return err
	}
	mid, err := strconv.Atoi(messageID)
	if err != nil {
		return err
	}
	return c.bot.DeleteMessage(ctx, &telego.DeleteMessageParams{
		ChatID:    tu.ID(cid),
		MessageID: mid,
	})
}

// ReactToMessage implements channels.ReactionCapable.
// It adds the acknowledgment reaction (👀) to a message and returns an undo
// function that removes all reactions previously set by the bot. Telegram
// clears the bot's reactions when the reaction list is empty, so the undo
// call needs no extra API method. The undo function is idempotent.
func (c *TelegramChannel) ReactToMessage(ctx context.Context, chatID, messageID string) (func(), error) {
	cid, _, err := parseTelegramChatID(chatID)
	if err != nil {
		return func() {}, fmt.Errorf("invalid chat ID %s: %w", chatID, err)
	}
	mid, err := strconv.Atoi(messageID)
	if err != nil {
		return func() {}, fmt.Errorf("invalid message ID %s: %w", messageID, err)
	}

	err = c.bot.SetMessageReaction(ctx, &telego.SetMessageReactionParams{
		ChatID:    tu.ID(cid),
		MessageID: mid,
		Reaction: []telego.ReactionType{
			&telego.ReactionTypeEmoji{Type: telego.ReactionEmoji, Emoji: telegramAckReaction},
		},
	})
	if err != nil {
		return func() {}, fmt.Errorf("telegram react: %w", classifyTelegramError(err))
	}

	var undone atomic.Bool
	undo := func() {
		if !undone.CompareAndSwap(false, true) {
			return
		}
		undoCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.bot.SetMessageReaction(undoCtx, &telego.SetMessageReactionParams{
			ChatID:    tu.ID(cid),
			MessageID: mid,
		}); err != nil {
			logger.DebugCF("telegram", "Failed to remove reaction", map[string]any{
				"chat_id":    chatID,
				"message_id": messageID,
				"error":      err.Error(),
			})
		}
	}
	return undo, nil
}

func (c *TelegramChannel) currentToolFeedbackMessage(chatID string) (string, bool) {
	return c.CurrentToolFeedbackMessage(chatID)
}

func (c *TelegramChannel) finalizeTrackedToolFeedbackMessage(
	ctx context.Context,
	chatID string,
	content string,
	editFn func(context.Context, string, string, string) error,
) ([]string, bool) {
	ids, ok := c.FinalizeTracked(ctx, chatID, content, editFn)
	if ok {
		logger.InfoCF("telegram", "Finalized tracked tool feedback into reply", map[string]any{
			"chat_id":    chatID,
			"message_id": ids[0],
		})
	}
	return ids, ok
}

func (c *TelegramChannel) FinalizeToolFeedbackMessage(ctx context.Context, msg bus.OutboundMessage) ([]string, bool) {
	if bus.OutboundMessageIsToolFeedback(msg) {
		return nil, false
	}
	return c.finalizeToolFeedbackMessageForChat(ctx, telegramToolFeedbackChatKey(msg.ChatID, &msg.Context), msg)
}

func (c *TelegramChannel) finalizeToolFeedbackMessageForChat(
	ctx context.Context,
	chatID string,
	msg bus.OutboundMessage,
) ([]string, bool) {
	return c.finalizeTrackedToolFeedbackMessage(ctx, chatID, msg.Content, c.EditMessage)
}

// SendPlaceholder implements channels.PlaceholderCapable.
// It sends a placeholder message (e.g. "Thinking... 💭") that will later be
// edited to the actual response via EditMessage (channels.MessageEditor).
func (c *TelegramChannel) SendPlaceholder(ctx context.Context, chatID string) (string, error) {
	phCfg := c.bc.Placeholder
	if !phCfg.Enabled {
		return "", nil
	}

	text := phCfg.GetRandomText()

	cid, threadID, err := parseTelegramChatID(chatID)
	if err != nil {
		return "", err
	}

	phMsg := tu.Message(tu.ID(cid), text)
	phMsg.MessageThreadID = threadID
	pMsg, err := c.bot.SendMessage(ctx, phMsg)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%d", pMsg.MessageID), nil
}

// SendMedia implements the channels.MediaSender interface.
func (c *TelegramChannel) SendMedia(ctx context.Context, msg bus.OutboundMediaMessage) ([]string, error) {
	if !c.IsRunning() {
		return nil, channels.ErrNotRunning
	}
	trackedChatID := telegramToolFeedbackChatKey(msg.ChatID, &msg.Context)
	trackedMsgID, hasTrackedMsg := c.currentToolFeedbackMessage(trackedChatID)

	chatID, threadID, err := resolveTelegramOutboundTarget(msg.ChatID, &msg.Context)
	if err != nil {
		return nil, fmt.Errorf("invalid chat ID %s: %w", msg.ChatID, channels.ErrSendFailed)
	}

	store := c.GetMediaStore()
	if store == nil {
		return nil, fmt.Errorf("no media store available: %w", channels.ErrSendFailed)
	}

	var messageIDs []string
	leadingCaption := telegramLeadingCaption(msg.Parts)
	if len([]rune(leadingCaption)) > telegramCaptionLimit {
		leadingIDs, leadingErr := c.sendCaptionText(ctx, chatID, threadID, leadingCaption)
		if leadingErr != nil {
			return nil, leadingErr
		}
		messageIDs = append(messageIDs, leadingIDs...)
		msg = telegramClearMediaCaptions(msg)
	}

	if len(msg.Parts) > 1 && telegramCanSendMediaGroup(msg.Parts) {
		groupIDs, err := c.sendImageMediaGroups(ctx, chatID, threadID, store, msg.Parts)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to send media group", map[string]any{
				"count": len(msg.Parts),
				"error": err.Error(),
			})
			return nil, fmt.Errorf("telegram send media group: %w", classifyTelegramError(err))
		}
		if len(groupIDs) > 0 {
			messageIDs = append(messageIDs, groupIDs...)
			if hasTrackedMsg {
				c.DismissTracked(ctx, trackedChatID, trackedMsgID)
			}
			return messageIDs, nil
		}
	}

	for _, part := range msg.Parts {
		localPath, meta, err := store.ResolveWithMeta(part.Ref)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to resolve media ref", map[string]any{
				"ref":   part.Ref,
				"error": err.Error(),
			})
			continue
		}

		file, err := os.Open(localPath)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to open media file", map[string]any{
				"path":  localPath,
				"error": err.Error(),
			})
			continue
		}

		var tgResult *telego.Message
		switch part.Type {
		case "image":
			params := &telego.SendPhotoParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Photo:           telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			tgResult, err = c.bot.SendPhoto(ctx, params)
			if err != nil && strings.Contains(err.Error(), "PHOTO_INVALID_DIMENSIONS") {
				if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
					file.Close()
					return nil, fmt.Errorf(
						"telegram rewind media after photo failure: %w: %w",
						channels.ErrTemporary,
						seekErr,
					)
				}

				docParams := &telego.SendDocumentParams{
					ChatID:          tu.ID(chatID),
					MessageThreadID: threadID,
					Document:        telego.InputFile{File: file},
					Caption:         part.Caption,
				}
				tgResult, err = c.bot.SendDocument(ctx, docParams)
			}
		case "audio":
			// Deliver TTS replies and files explicitly named "voice" as voice
			// bubbles (SendVoice) instead of audio attachments (SendAudio).
			filename := part.Filename
			if filename == "" {
				filename = meta.Filename
			}
			if telegramShouldSendVoice(filename, meta.ContentType, meta.Source) {
				vparams := &telego.SendVoiceParams{
					ChatID:          tu.ID(chatID),
					MessageThreadID: threadID,
					Voice:           telego.InputFile{File: file},
					Caption:         part.Caption,
				}
				tgResult, err = c.bot.SendVoice(ctx, vparams)
				if err != nil && telegramCanFallbackToAudio(err) {
					logger.WarnCF("telegram", "Voice delivery rejected, retrying as audio", map[string]any{
						"error": err.Error(),
					})
					if _, seekErr := file.Seek(0, io.SeekStart); seekErr != nil {
						file.Close()
						return nil, fmt.Errorf(
							"telegram rewind media after voice failure: %w: %w",
							channels.ErrTemporary,
							seekErr,
						)
					}
					tgResult, err = c.sendAudioFile(ctx, chatID, threadID, file, part.Caption)
				}
			} else {
				tgResult, err = c.sendAudioFile(ctx, chatID, threadID, file, part.Caption)
			}
		case "video":
			params := &telego.SendVideoParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Video:           telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			tgResult, err = c.bot.SendVideo(ctx, params)
		default: // "file" or unknown types
			params := &telego.SendDocumentParams{
				ChatID:          tu.ID(chatID),
				MessageThreadID: threadID,
				Document:        telego.InputFile{File: file},
				Caption:         part.Caption,
			}
			tgResult, err = c.bot.SendDocument(ctx, params)
		}

		if tgResult != nil {
			messageIDs = append(messageIDs, strconv.Itoa(tgResult.MessageID))
		}
		file.Close()

		if err != nil {
			logger.ErrorCF("telegram", "Failed to send media", map[string]any{
				"type":  part.Type,
				"error": err.Error(),
			})
			return nil, fmt.Errorf("telegram send media: %w", classifyTelegramError(err))
		}
	}

	if hasTrackedMsg {
		c.DismissTracked(ctx, trackedChatID, trackedMsgID)
	}

	return messageIDs, nil
}

// sendAudioFile delivers an audio part as a regular Telegram audio attachment.
func (c *TelegramChannel) sendAudioFile(
	ctx context.Context,
	chatID int64,
	threadID int,
	file *os.File,
	caption string,
) (*telego.Message, error) {
	return c.bot.SendAudio(ctx, &telego.SendAudioParams{
		ChatID:          tu.ID(chatID),
		MessageThreadID: threadID,
		Audio:           telego.InputFile{File: file},
		Caption:         caption,
	})
}

// telegramCanFallbackToAudio reports whether a failed SendVoice call should be
// retried as a regular audio attachment. Telegram replies with 400 Bad Request
// when the recipient disabled voice messages or when the uploaded container
// cannot be rendered as a voice note; in both cases the same file can still be
// delivered as audio. Other 400s, such as an unknown chat, would fail the same
// way and are surfaced unchanged.
func telegramCanFallbackToAudio(err error) bool {
	var apiErr *ta.Error
	if !errors.As(err, &apiErr) || apiErr.ErrorCode != http.StatusBadRequest {
		return false
	}
	description := strings.ToLower(apiErr.Description)
	return strings.Contains(description, "voice_messages_forbidden") ||
		strings.Contains(description, "file type")
}

// telegramShouldSendVoice reports whether an audio part should be delivered as
// a Telegram voice note instead of an audio attachment. TTS replies (source
// "tool:send_tts") and files explicitly named "voice" become voice notes when
// their container is one Telegram accepts for sendVoice: OGG/OPUS, MP3, or M4A.
func telegramShouldSendVoice(filename, contentType, source string) bool {
	if source != "tool:send_tts" && !strings.Contains(strings.ToLower(filename), "voice") {
		return false
	}

	ext := strings.ToLower(filepath.Ext(filename))
	if ext == "" {
		ext = telegramAudioExtensionForContentType(contentType)
	}

	switch ext {
	case ".ogg", ".oga", ".mp3", ".m4a":
		return true
	default:
		return false
	}
}

func telegramAudioExtensionForContentType(contentType string) string {
	switch strings.ToLower(strings.TrimSpace(contentType)) {
	case "audio/ogg", "application/ogg":
		return ".ogg"
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/mp4", "audio/m4a", "audio/x-m4a":
		return ".m4a"
	default:
		return ""
	}
}

func telegramCanSendMediaGroup(parts []bus.MediaPart) bool {
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part.Type != "image" {
			return false
		}
	}
	return true
}

func (c *TelegramChannel) sendImageMediaGroups(
	ctx context.Context,
	chatID int64,
	threadID int,
	store media.MediaStore,
	parts []bus.MediaPart,
) ([]string, error) {
	const maxGroupSize = 10

	messageIDs := make([]string, 0, len(parts))
	for start := 0; start < len(parts); start += maxGroupSize {
		end := start + maxGroupSize
		if end > len(parts) {
			end = len(parts)
		}
		groupIDs, err := c.sendSingleImageMediaGroup(ctx, chatID, threadID, store, parts[start:end])
		if err != nil {
			return nil, err
		}
		messageIDs = append(messageIDs, groupIDs...)
	}
	return messageIDs, nil
}

func (c *TelegramChannel) sendSingleImageMediaGroup(
	ctx context.Context,
	chatID int64,
	threadID int,
	store media.MediaStore,
	parts []bus.MediaPart,
) ([]string, error) {
	opened := make([]*os.File, 0, len(parts))
	defer func() {
		for _, file := range opened {
			file.Close()
		}
	}()

	inputMedia := make([]telego.InputMedia, 0, len(parts))
	for i, part := range parts {
		localPath, err := store.Resolve(part.Ref)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to resolve media ref for media group", map[string]any{
				"ref":   part.Ref,
				"error": err.Error(),
			})
			return nil, err
		}

		file, err := os.Open(localPath)
		if err != nil {
			logger.ErrorCF("telegram", "Failed to open media file for media group", map[string]any{
				"path":  localPath,
				"error": err.Error(),
			})
			return nil, err
		}
		opened = append(opened, file)

		mediaItem := &telego.InputMediaPhoto{
			Type:  telego.MediaTypePhoto,
			Media: telego.InputFile{File: file},
		}
		if i == 0 {
			mediaItem.Caption = part.Caption
		}
		inputMedia = append(inputMedia, mediaItem)
	}

	results, err := c.bot.SendMediaGroup(ctx, &telego.SendMediaGroupParams{
		ChatID:          tu.ID(chatID),
		MessageThreadID: threadID,
		Media:           inputMedia,
	})
	if err != nil {
		return nil, err
	}

	messageIDs := make([]string, 0, len(results))
	for _, result := range results {
		messageIDs = append(messageIDs, strconv.Itoa(result.MessageID))
	}
	return messageIDs, nil
}

func (c *TelegramChannel) sendCaptionText(
	ctx context.Context,
	chatID int64,
	threadID int,
	text string,
) ([]string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	chunks := channels.SplitMessage(text, c.MaxMessageLength())
	messageIDs := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		msgID, err := c.sendChunk(ctx, sendChunkParams{
			chatID:        chatID,
			threadID:      threadID,
			content:       chunk,
			mdFallback:    chunk,
			useMarkdownV2: false,
		})
		if err != nil {
			return nil, err
		}
		messageIDs = append(messageIDs, msgID)
	}
	return messageIDs, nil
}

func telegramLeadingCaption(parts []bus.MediaPart) string {
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0].Caption)
}

func telegramClearMediaCaptions(msg bus.OutboundMediaMessage) bus.OutboundMediaMessage {
	if len(msg.Parts) == 0 {
		return msg
	}
	cloned := msg
	cloned.Parts = append([]bus.MediaPart(nil), msg.Parts...)
	for i := range cloned.Parts {
		cloned.Parts[i].Caption = ""
	}
	return cloned
}

func (c *TelegramChannel) handleCallbackQuery(ctx context.Context, query telego.CallbackQuery) error {
	if decision, token, ok := telegramApprovalCallback(query.Data); ok {
		return c.handleApprovalCallback(ctx, query, decision, token)
	}
	if kind, value, ok := telegramSkillCallback(query.Data); ok {
		if !c.commandAvailable("use") {
			c.answerCallbackQuery(ctx, query.ID, "Command not available.", true)
			return nil
		}
		return c.handleSkillCallback(ctx, query, kind, value)
	}
	if kind, value, ok := telegramModelCallback(query.Data); ok {
		if !c.commandAvailable("switch") {
			c.answerCallbackQuery(ctx, query.ID, "Command not available.", true)
			return nil
		}
		return c.handleModelCallback(ctx, query, kind, value)
	}

	commandText, ok := telegramCallbackCommand(query.Data)
	if !ok {
		c.answerCallbackQuery(ctx, query.ID, "", false)
		return nil
	}
	if !telegramCallbackCommandAllowed(commandText, c.commandDefinitions()) {
		c.answerCallbackQuery(ctx, query.ID, "Command not available.", true)
		return nil
	}
	return c.runCallbackCommand(ctx, query, commandText)
}

// runCallbackCommand answers the callback and injects the equivalent slash
// command into the normal inbound pipeline.
func (c *TelegramChannel) runCallbackCommand(
	ctx context.Context,
	query telego.CallbackQuery,
	commandText string,
) error {
	if query.Message == nil {
		c.answerCallbackQuery(ctx, query.ID, "", false)
		return nil
	}

	sender := telegramCallbackSender(query.From)
	if !c.IsAllowedSender(sender) {
		c.answerCallbackQuery(ctx, query.ID, "You are not allowed to use this command.", true)
		return nil
	}

	// Stop the client-side progress indicator before running the command.
	c.answerCallbackQuery(ctx, query.ID, "", false)

	chatID, inboundCtx := telegramCallbackInboundContext(c.Name(), query)

	logger.DebugCF("telegram", "Handling command callback", map[string]any{
		"command": commandText,
		"chat_id": chatID,
		"user_id": sender.PlatformID,
	})

	// A button press is an explicit interaction, so it bypasses the group
	// mention trigger while still passing through the channel allowlist.
	if err := c.HandleInboundContext(ctx, chatID, commandText, nil, inboundCtx, sender); err != nil {
		logger.WarnCF("telegram", "Failed to handle command callback", map[string]any{
			"command": commandText,
			"error":   err.Error(),
		})
	}
	return nil
}

// handleApprovalCallback answers an inline Approve/Deny tap. The decision is
// injected as the same "approve <token>"/"deny <token>" text a user would type,
// so the agent's existing approval path stays the single authority. The agent
// still checks that the tapping user owns the pending request, which means a
// visible keyboard in a group cannot approve another user's command.
func (c *TelegramChannel) handleApprovalCallback(
	ctx context.Context,
	query telego.CallbackQuery,
	decision telegramApprovalDecision,
	token string,
) error {
	if query.Message == nil {
		c.answerCallbackQuery(ctx, query.ID, "", false)
		return nil
	}

	sender := telegramCallbackSender(query.From)
	if !c.IsAllowedSender(sender) {
		c.answerCallbackQuery(ctx, query.ID, "You are not allowed to answer this approval.", true)
		return nil
	}

	// Acknowledge the tap immediately: the agent's confirmation arrives as a
	// separate message, and a late answer makes Telegram spin the button.
	c.answerCallbackQuery(ctx, query.ID, "Approval sent.", false)
	// Removing the keyboard prevents a second tap from sending a duplicate
	// decision for the same token.
	c.clearApprovalKeyboard(ctx, query)

	chatID, inboundCtx := telegramCallbackInboundContext(c.Name(), query)
	content := string(decision) + " " + token
	if err := c.HandleInboundContext(ctx, chatID, content, nil, inboundCtx, sender); err != nil {
		logger.WarnCF("telegram", "Failed to handle approval callback", map[string]any{
			"decision": string(decision),
			"error":    err.Error(),
		})
	}
	return nil
}

// clearApprovalKeyboard removes the inline keyboard after a decision. Telegram
// treats an empty inline keyboard as a request to remove the markup.
func (c *TelegramChannel) clearApprovalKeyboard(ctx context.Context, query telego.CallbackQuery) {
	chat := query.Message.GetChat()
	_, err := c.bot.EditMessageReplyMarkup(ctx, &telego.EditMessageReplyMarkupParams{
		ChatID:      tu.ID(chat.ID),
		MessageID:   query.Message.GetMessageID(),
		ReplyMarkup: &telego.InlineKeyboardMarkup{InlineKeyboard: [][]telego.InlineKeyboardButton{}},
	})
	if err != nil && !strings.Contains(err.Error(), "message is not modified") {
		logger.DebugCF("telegram", "Failed to clear approval keyboard", map[string]any{
			"chat_id":    chat.ID,
			"message_id": query.Message.GetMessageID(),
			"error":      err.Error(),
		})
	}
}

func (c *TelegramChannel) handleSkillCallback(
	ctx context.Context,
	query telego.CallbackQuery,
	kind telegramPickerCallbackKind,
	value int,
) error {
	if query.Message == nil {
		c.answerCallbackQuery(ctx, query.ID, "", false)
		return nil
	}

	sender := telegramCallbackSender(query.From)
	if !c.IsAllowedSender(sender) {
		c.answerCallbackQuery(ctx, query.ID, "You are not allowed to use this menu.", true)
		return nil
	}

	msg := query.Message.Message()
	if msg == nil || strings.TrimSpace(msg.Text) == "" {
		c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /use again.", true)
		return nil
	}

	skills := telegramSkillNames(msg.Text)
	if len(skills) == 0 {
		c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /use again.", true)
		return nil
	}

	switch kind {
	case telegramPickerSelect:
		if value < 0 || value >= len(skills) {
			c.answerCallbackQuery(ctx, query.ID, "Skill not available.", true)
			return nil
		}
		return c.runCallbackCommand(ctx, query, "/use "+skills[value])

	case telegramPickerPage:
		markup := telegramSkillMenuMarkup(skills, value)
		if markup == nil {
			c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /use again.", true)
			return nil
		}

		c.answerCallbackQuery(ctx, query.ID, "", false)
		chat := query.Message.GetChat()
		_, err := c.bot.EditMessageReplyMarkup(ctx, &telego.EditMessageReplyMarkupParams{
			ChatID:      tu.ID(chat.ID),
			MessageID:   query.Message.GetMessageID(),
			ReplyMarkup: markup,
		})
		if err != nil && !strings.Contains(err.Error(), "message is not modified") {
			logger.WarnCF("telegram", "Failed to edit skill menu", map[string]any{
				"chat_id":    chat.ID,
				"message_id": query.Message.GetMessageID(),
				"error":      err.Error(),
			})
		}
		return nil
	}

	c.answerCallbackQuery(ctx, query.ID, "", false)
	return nil
}

func (c *TelegramChannel) handleModelCallback(
	ctx context.Context,
	query telego.CallbackQuery,
	kind telegramPickerCallbackKind,
	value int,
) error {
	if query.Message == nil {
		c.answerCallbackQuery(ctx, query.ID, "", false)
		return nil
	}

	sender := telegramCallbackSender(query.From)
	if !c.IsAllowedSender(sender) {
		c.answerCallbackQuery(ctx, query.ID, "You are not allowed to use this menu.", true)
		return nil
	}

	msg := query.Message.Message()
	if msg == nil || strings.TrimSpace(msg.Text) == "" {
		c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /switch model again.", true)
		return nil
	}

	models := telegramModelOptions(msg.Text)
	if len(models) == 0 {
		c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /switch model again.", true)
		return nil
	}

	switch kind {
	case telegramPickerSelect:
		if value < 0 || value >= len(models) {
			c.answerCallbackQuery(ctx, query.ID, "Model not available.", true)
			return nil
		}
		return c.runCallbackCommand(ctx, query, fmt.Sprintf("/switch model %d", models[value].Index))

	case telegramPickerPage:
		markup := telegramModelMenuMarkup(models, value)
		if markup == nil {
			c.answerCallbackQuery(ctx, query.ID, "Menu expired. Send /switch model again.", true)
			return nil
		}

		c.answerCallbackQuery(ctx, query.ID, "", false)
		chat := query.Message.GetChat()
		_, err := c.bot.EditMessageReplyMarkup(ctx, &telego.EditMessageReplyMarkupParams{
			ChatID:      tu.ID(chat.ID),
			MessageID:   query.Message.GetMessageID(),
			ReplyMarkup: markup,
		})
		if err != nil && !strings.Contains(err.Error(), "message is not modified") {
			logger.WarnCF("telegram", "Failed to edit model menu", map[string]any{
				"chat_id":    chat.ID,
				"message_id": query.Message.GetMessageID(),
				"error":      err.Error(),
			})
		}
		return nil
	}

	c.answerCallbackQuery(ctx, query.ID, "", false)
	return nil
}

func (c *TelegramChannel) answerCallbackQuery(ctx context.Context, queryID, text string, alert bool) {
	params := &telego.AnswerCallbackQueryParams{
		CallbackQueryID: queryID,
	}
	if text != "" {
		params.Text = text
		params.ShowAlert = alert
	}
	if err := c.bot.AnswerCallbackQuery(ctx, params); err != nil {
		logger.DebugCF("telegram", "Failed to answer callback query", map[string]any{
			"error": err.Error(),
		})
	}
}

func telegramCallbackSender(user telego.User) bus.SenderInfo {
	platformID := strconv.FormatInt(user.ID, 10)
	return bus.SenderInfo{
		Platform:    "telegram",
		PlatformID:  platformID,
		CanonicalID: identity.BuildCanonicalID("telegram", platformID),
		Username:    user.Username,
		DisplayName: user.FirstName,
	}
}

func telegramCallbackInboundContext(channelName string, query telego.CallbackQuery) (string, bus.InboundContext) {
	chat := query.Message.GetChat()
	chatID := strconv.FormatInt(chat.ID, 10)
	threadID := 0
	if accessible := query.Message.Message(); accessible != nil {
		threadID = accessible.MessageThreadID
	}
	if chat.IsForum && threadID != 0 {
		chatID = fmt.Sprintf("%d/%d", chat.ID, threadID)
	}

	messageID := ""
	if id := query.Message.GetMessageID(); id != 0 {
		messageID = strconv.Itoa(id)
	}

	platformID := strconv.FormatInt(query.From.ID, 10)
	peerKind := "direct"
	if chat.Type != "private" {
		peerKind = "group"
	}

	inboundCtx := bus.InboundContext{
		Channel:          channelName,
		ChatID:           chatID,
		ChatType:         peerKind,
		SenderID:         platformID,
		ReplyToMessageID: messageID,
		Mentioned:        true,
		Raw: map[string]string{
			"user_id":             platformID,
			"username":            query.From.Username,
			"first_name":          query.From.FirstName,
			"is_group":            fmt.Sprintf("%t", chat.Type != "private"),
			"via":                 "callback",
			"callback_message_id": messageID,
		},
	}
	if chat.IsForum && threadID != 0 {
		inboundCtx.TopicID = strconv.Itoa(threadID)
	}
	return chatID, inboundCtx
}

func (c *TelegramChannel) handleMessage(ctx context.Context, message *telego.Message) error {
	if message != nil && strings.TrimSpace(message.MediaGroupID) != "" {
		return c.bufferMediaGroupMessage(ctx, message)
	}
	return c.handleMessages(ctx, []*telego.Message{message})
}

func (c *TelegramChannel) bufferMediaGroupMessage(ctx context.Context, message *telego.Message) error {
	if message == nil {
		return fmt.Errorf("message is nil")
	}
	groupID := strings.TrimSpace(message.MediaGroupID)
	if groupID == "" {
		return c.handleMessages(ctx, []*telego.Message{message})
	}

	msgCopy := *message
	msgCopy.Photo = append([]telego.PhotoSize(nil), message.Photo...)
	key := fmt.Sprintf("%d:%s", message.Chat.ID, groupID)

	c.mediaGroupMu.Lock()
	if c.mediaGroups == nil {
		c.mediaGroups = make(map[string]*telegramMediaGroup)
	}
	group := c.mediaGroups[key]
	if group == nil {
		group = &telegramMediaGroup{}
		c.mediaGroups[key] = group
	}
	group.messages = append(group.messages, &msgCopy)
	group.generation++
	generation := group.generation
	if group.timer != nil {
		group.timer.Stop()
	}
	delay := c.mediaGroupDelay
	if delay <= 0 {
		delay = defaultMediaGroupDelay
	}
	group.timer = time.AfterFunc(delay, func() {
		c.flushMediaGroup(c.ctx, key, generation)
	})
	c.mediaGroupMu.Unlock()

	logger.DebugCF("telegram", "Buffered media group message", map[string]any{
		"chat_id":        message.Chat.ID,
		"media_group_id": groupID,
		"message_id":     message.MessageID,
	})
	return nil
}

func (c *TelegramChannel) flushPendingMediaGroups(ctx context.Context) {
	c.mediaGroupMu.Lock()
	keys := make([]string, 0, len(c.mediaGroups))
	for key, group := range c.mediaGroups {
		if group.timer != nil {
			group.timer.Stop()
		}
		keys = append(keys, key)
	}
	c.mediaGroupMu.Unlock()

	for _, key := range keys {
		c.flushMediaGroup(ctx, key, 0)
	}
}

func (c *TelegramChannel) flushMediaGroup(ctx context.Context, key string, generation uint64) {
	c.mediaGroupMu.Lock()
	group := c.mediaGroups[key]
	if group == nil {
		c.mediaGroupMu.Unlock()
		return
	}
	if generation != 0 && group.generation != generation {
		c.mediaGroupMu.Unlock()
		return
	}
	delete(c.mediaGroups, key)
	if group.timer != nil {
		group.timer.Stop()
	}
	messages := append([]*telego.Message(nil), group.messages...)
	c.mediaGroupMu.Unlock()

	if len(messages) == 0 {
		return
	}
	slices.SortFunc(messages, func(a, b *telego.Message) int {
		switch {
		case a == nil && b == nil:
			return 0
		case a == nil:
			return -1
		case b == nil:
			return 1
		default:
			return a.MessageID - b.MessageID
		}
	})
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.handleMessages(ctx, messages); err != nil {
		logger.ErrorCF("telegram", "Failed to handle media group", map[string]any{
			"key":   key,
			"error": err.Error(),
		})
	}
}

func (c *TelegramChannel) handleMessages(ctx context.Context, messages []*telego.Message) error {
	if len(messages) == 0 {
		return nil
	}
	message := messages[0]
	for _, candidate := range messages {
		if candidate == nil {
			continue
		}
		if strings.TrimSpace(candidate.Text) != "" || strings.TrimSpace(candidate.Caption) != "" {
			message = candidate
			break
		}
	}
	if message == nil {
		return fmt.Errorf("message is nil")
	}

	user := message.From
	if user == nil {
		return fmt.Errorf("message sender (user) is nil")
	}

	platformID := fmt.Sprintf("%d", user.ID)
	sender := bus.SenderInfo{
		Platform:    "telegram",
		PlatformID:  platformID,
		CanonicalID: identity.BuildCanonicalID("telegram", platformID),
		Username:    user.Username,
		DisplayName: user.FirstName,
	}

	// check allowlist to avoid downloading attachments for rejected users
	if !c.IsAllowedSender(sender) {
		logger.DebugCF("telegram", "Message rejected by allowlist", map[string]any{
			"user_id": platformID,
		})
		return nil
	}

	chatID := message.Chat.ID
	c.chatIDsMu.Lock()
	c.chatIDs[platformID] = chatID
	c.chatIDsMu.Unlock()

	// In group chats, apply the unified group trigger filter before downloading
	// any attachment. Otherwise an allowed user could post media in a group
	// without addressing the bot and the channel would download it only to drop
	// the message afterwards: wasted bandwidth and disk, and a privacy concern
	// for attachments the bot was never meant to fetch.
	isMentioned := false
	if message.Chat.Type != "private" {
		isMentioned = c.isBotMentioned(message)
		// Replying directly to one of the bot's own messages is an implicit
		// mention: users expect the conversation to continue without having
		// to @mention the bot on every follow-up.
		if !isMentioned && c.isReplyToSelf(message) {
			isMentioned = true
		}
		triggerContent := telegramMessagesTextContent(messages)
		if isMentioned {
			triggerContent = c.stripBotMention(triggerContent)
		}
		if respond, _ := c.ShouldRespondInGroup(isMentioned, triggerContent); !respond {
			logger.DebugCF("telegram", "Group message ignored before media download", map[string]any{
				"chat_id":    chatID,
				"message_id": message.MessageID,
				"mentioned":  isMentioned,
			})
			c.observeUnmentionedGroupMessage(message, messages, sender)
			return nil
		}
	}

	content := ""
	mediaPaths := []string{}
	failedMedia := []string{}

	chatIDStr := fmt.Sprintf("%d", chatID)
	messageIDStr := fmt.Sprintf("%d", message.MessageID)
	scope := channels.BuildMediaScope("telegram", chatIDStr, messageIDStr)

	// Helper to register a local file with the media store
	storeMedia := func(localPath, filename string) string {
		if store := c.GetMediaStore(); store != nil {
			ref, err := store.Store(localPath, media.MediaMeta{
				Filename:      filename,
				Source:        "telegram",
				CleanupPolicy: media.CleanupPolicyDeleteOnCleanup,
			}, scope)
			if err == nil {
				return ref
			}
		}
		return localPath // fallback: use raw path
	}

	for i, msg := range messages {
		if msg == nil {
			continue
		}
		parts := c.collectTelegramMessageParts(ctx, msg, i, len(messages), storeMedia)
		for _, part := range parts.content {
			if content != "" {
				content += "\n"
			}
			content += part
		}
		mediaPaths = append(mediaPaths, parts.mediaPaths...)
		failedMedia = append(failedMedia, parts.failedMedia...)
	}

	hasPayload := content != "" || len(mediaPaths) > 0
	if !hasPayload && len(failedMedia) == 0 {
		return nil
	}

	if content == "" {
		content = "[media only]"
	}

	// Re-apply the group trigger filter to the complete content (which now
	// includes media markers) so configured prefixes are stripped from what the
	// agent receives. The check before the download loop already discarded the
	// messages the bot must ignore.
	if message.Chat.Type != "private" {
		if isMentioned {
			content = c.stripBotMention(content)
		}
		respond, cleaned := c.ShouldRespondInGroup(isMentioned, content)
		if !respond {
			c.observeUnmentionedGroupMessage(message, messages, sender)
			return nil
		}
		content = cleaned
	}

	if hasPayload && message.ReplyToMessage != nil {
		quotedMedia, quotedFailed := quotedTelegramMediaRefs(
			message.ReplyToMessage,
			func(fileID, ext, filename string) string {
				localPath := c.downloadFile(ctx, fileID, ext)
				if localPath == "" {
					return ""
				}
				return storeMedia(localPath, filename)
			},
		)
		if len(quotedMedia) > 0 {
			mediaPaths = append(quotedMedia, mediaPaths...)
		}
		failedMedia = append(failedMedia, quotedFailed...)
	}

	if len(failedMedia) > 0 {
		// Tell the user an attachment was dropped instead of silently ignoring
		// the message (e.g. a transient getFile/download failure that survived
		// the retries). This runs after the group trigger filter so the bot
		// never replies in groups where it is meant to stay silent.
		c.notifyMediaDownloadFailure(ctx, message, failedMedia)
	}

	if !hasPayload {
		return nil
	}

	if message.ReplyToMessage != nil {
		content = c.prependTelegramQuotedReply(content, message.ReplyToMessage)
	}

	// For forum topics, embed the thread ID as "chatID/threadID" so replies
	// route to the correct topic and each topic gets its own session.
	// Only forum groups (IsForum) are handled; regular group reply threads
	// must share one session per group.
	compositeChatID := fmt.Sprintf("%d", chatID)
	threadID := message.MessageThreadID
	if message.Chat.IsForum && threadID != 0 {
		compositeChatID = fmt.Sprintf("%d/%d", chatID, threadID)
	}

	logger.DebugCF("telegram", "Received message", map[string]any{
		"sender_id": sender.CanonicalID,
		"chat_id":   compositeChatID,
		"thread_id": threadID,
		"preview":   utils.Truncate(content, 50),
	})

	peerKind := "direct"
	if message.Chat.Type != "private" {
		peerKind = "group"
	}
	messageID := fmt.Sprintf("%d", message.MessageID)

	metadata := map[string]string{
		"user_id":    fmt.Sprintf("%d", user.ID),
		"username":   user.Username,
		"first_name": user.FirstName,
		"is_group":   fmt.Sprintf("%t", message.Chat.Type != "private"),
	}

	inboundCtx := bus.InboundContext{
		Channel:   c.Name(),
		ChatID:    compositeChatID,
		ChatType:  peerKind,
		SenderID:  platformID,
		MessageID: messageID,
		Mentioned: isMentioned,
		Raw:       metadata,
	}
	if message.Chat.IsForum && threadID != 0 {
		inboundCtx.TopicID = fmt.Sprintf("%d", threadID)
	}
	if message.ReplyToMessage != nil {
		inboundCtx.ReplyToMessageID = fmt.Sprintf("%d", message.ReplyToMessage.MessageID)
	}

	c.HandleInboundContext(
		c.ctx,
		compositeChatID,
		content,
		mediaPaths,
		inboundCtx,
		sender,
	)
	return nil
}

// telegramMediaDownloadFailureText builds the user-facing notice for attachments
// that could not be downloaded, de-duplicating repeated kinds. kinds must not be
// empty.
func telegramMediaDownloadFailureText(kinds []string) string {
	unique := make([]string, 0, len(kinds))
	seen := make(map[string]struct{}, len(kinds))
	for _, kind := range kinds {
		if _, ok := seen[kind]; ok {
			continue
		}
		seen[kind] = struct{}{}
		unique = append(unique, kind)
	}

	noun := "attachment"
	if len(unique) > 1 {
		noun = "attachments"
	}
	return fmt.Sprintf(
		"⚠️ I couldn't download the %s (%s). It may be a temporary network issue, or the file may exceed "+
			"the 20 MB limit Telegram enforces for bot downloads. Please try again or send a smaller file.",
		noun,
		strings.Join(unique, ", "),
	)
}

// notifyMediaDownloadFailure informs the user that one or more attachments were
// dropped because they could not be downloaded. Best-effort: failures are logged
// but never block message processing.
func (c *TelegramChannel) notifyMediaDownloadFailure(
	ctx context.Context,
	message *telego.Message,
	kinds []string,
) {
	if message == nil {
		return
	}
	text := telegramMediaDownloadFailureText(kinds)

	_, err := c.sendChunk(ctx, sendChunkParams{
		chatID:     message.Chat.ID,
		threadID:   message.MessageThreadID,
		content:    text,
		replyToID:  strconv.Itoa(message.MessageID),
		mdFallback: text,
	})
	if err != nil {
		logger.WarnCF("telegram", "Failed to notify user about media download failure", map[string]any{
			"chat_id": message.Chat.ID,
			"error":   err.Error(),
		})
	}
}

// telegramMessagesTextContent joins the textual portions (text, caption,
// location) of messages without downloading any attachment. It mirrors the
// textual part of collectTelegramMessageParts so that the group trigger filter
// can run before attachments are fetched.
func telegramMessagesTextContent(messages []*telego.Message) string {
	content := ""
	for _, msg := range messages {
		for _, part := range telegramMessageTextParts(msg) {
			if content != "" {
				content += "\n"
			}
			content += part
		}
	}
	return content
}

// telegramMessageTextParts returns the textual portions of a message without
// touching its attachments.
func telegramMessageTextParts(msg *telego.Message) []string {
	if msg == nil {
		return nil
	}

	var parts []string
	if text := strings.TrimSpace(msg.Text); text != "" {
		parts = append(parts, text)
	}
	if caption := strings.TrimSpace(msg.Caption); caption != "" {
		parts = append(parts, caption)
	}
	if msg.Location != nil {
		parts = append(parts, fmt.Sprintf(
			"[User location: lat=%.6f, lng=%.6f]",
			msg.Location.Latitude,
			msg.Location.Longitude,
		))
	}
	return parts
}

// observeUnmentionedGroupMessage forwards a group message that did not
// trigger a reply to the agent as background context. Attachments are never
// downloaded for observed messages: only text, captions and lightweight media
// markers are relevant to the conversation.
func (c *TelegramChannel) observeUnmentionedGroupMessage(
	message *telego.Message,
	messages []*telego.Message,
	sender bus.SenderInfo,
) {
	if c == nil || message == nil || message.From == nil || message.Chat.Type == "private" {
		return
	}
	if !c.ObserveUnmentionedGroupMessages() || message.From.IsBot {
		return
	}

	content := telegramObservationContent(messages)
	if content == "" || strings.HasPrefix(content, "/") {
		return
	}

	chatIDStr := fmt.Sprintf("%d", message.Chat.ID)
	compositeChatID := chatIDStr
	threadID := message.MessageThreadID
	if message.Chat.IsForum && threadID != 0 {
		compositeChatID = fmt.Sprintf("%d/%d", message.Chat.ID, threadID)
	}

	metadata := map[string]string{
		"user_id":    fmt.Sprintf("%d", message.From.ID),
		"username":   message.From.Username,
		"first_name": message.From.FirstName,
		"is_group":   "true",
		"observed":   "true",
	}
	inboundCtx := bus.InboundContext{
		Channel:   c.Name(),
		ChatID:    compositeChatID,
		ChatType:  "group",
		SenderID:  fmt.Sprintf("%d", message.From.ID),
		MessageID: fmt.Sprintf("%d", message.MessageID),
		Observe:   true,
		Raw:       metadata,
	}
	if message.Chat.IsForum && threadID != 0 {
		inboundCtx.TopicID = fmt.Sprintf("%d", threadID)
	}
	if message.ReplyToMessage != nil {
		inboundCtx.ReplyToMessageID = fmt.Sprintf("%d", message.ReplyToMessage.MessageID)
	}

	if err := c.HandleInboundContext(
		c.ctx,
		compositeChatID,
		content,
		nil,
		inboundCtx,
		sender,
	); err != nil {
		logger.DebugCF("telegram", "Failed to record observed group message", map[string]any{
			"chat_id":    compositeChatID,
			"message_id": message.MessageID,
			"error":      err.Error(),
		})
	}
}

// telegramObservationContent extracts the context worth keeping from an
// unaddressed message or album. It falls back to a short media marker when the
// message has no text.
func telegramObservationContent(messages []*telego.Message) string {
	content := strings.TrimSpace(telegramMessagesTextContent(messages))
	if content != "" {
		return content
	}
	for _, msg := range messages {
		if marker := telegramObservationMediaMarker(msg); marker != "" {
			return marker
		}
	}
	return ""
}

func telegramObservationMediaMarker(msg *telego.Message) string {
	if msg == nil {
		return ""
	}
	switch {
	case len(msg.Photo) > 0:
		return "[photo]"
	case msg.Voice != nil:
		return "[voice message]"
	case msg.Audio != nil:
		return "[audio]"
	case msg.Video != nil:
		return "[video]"
	case msg.VideoNote != nil:
		return "[video note]"
	case msg.Animation != nil:
		return "[animation]"
	case msg.Sticker != nil:
		return "[sticker]"
	case msg.Document != nil:
		if name := strings.TrimSpace(msg.Document.FileName); name != "" {
			return fmt.Sprintf("[document: %s]", name)
		}
		return "[document]"
	case msg.Contact != nil:
		return fmt.Sprintf("[contact: %s %s]", msg.Contact.FirstName, msg.Contact.PhoneNumber)
	case msg.Venue != nil:
		return fmt.Sprintf("[venue: %s]", msg.Venue.Title)
	case msg.Poll != nil:
		return fmt.Sprintf("[poll: %s]", msg.Poll.Question)
	}
	return ""
}

func (c *TelegramChannel) collectTelegramMessageParts(
	ctx context.Context,
	msg *telego.Message,
	index int,
	total int,
	storeMedia func(localPath, filename string) string,
) telegramMessageParts {
	parts := telegramMessageParts{content: telegramMessageTextParts(msg)}
	if msg == nil {
		return parts
	}
	if len(msg.Photo) > 0 {
		photo := msg.Photo[len(msg.Photo)-1]
		photoPath := c.downloadPhoto(ctx, photo.FileID)
		if photoPath != "" {
			photoNumber := index + 1
			parts.mediaPaths = append(parts.mediaPaths, storeMedia(photoPath, fmt.Sprintf("photo-%d.jpg", photoNumber)))
			parts.content = append(parts.content, fmt.Sprintf("[image: photo %d]", photoNumber))
		} else {
			parts.failedMedia = append(parts.failedMedia, "photo")
		}
	}
	if msg.Voice != nil {
		voicePath := c.downloadFile(ctx, msg.Voice.FileID, ".ogg")
		if voicePath != "" {
			parts.mediaPaths = append(
				parts.mediaPaths,
				storeMedia(voicePath, indexedMediaFilename("voice", ".ogg", index, total)),
			)
			parts.content = append(parts.content, "[voice]")
		} else {
			parts.failedMedia = append(parts.failedMedia, "voice")
		}
	}
	if msg.Audio != nil {
		audioPath := c.downloadFile(ctx, msg.Audio.FileID, ".mp3")
		if audioPath != "" {
			filename := msg.Audio.FileName
			if strings.TrimSpace(filename) == "" {
				filename = indexedMediaFilename("audio", ".mp3", index, total)
			}
			parts.mediaPaths = append(parts.mediaPaths, storeMedia(audioPath, filename))
			parts.content = append(parts.content, "[audio]")
		} else {
			parts.failedMedia = append(parts.failedMedia, "audio")
		}
	}
	if msg.Document != nil {
		docPath := c.downloadFile(ctx, msg.Document.FileID, "")
		if docPath != "" {
			filename := msg.Document.FileName
			if strings.TrimSpace(filename) == "" {
				filename = indexedMediaFilename("document", "", index, total)
			}
			parts.mediaPaths = append(parts.mediaPaths, storeMedia(docPath, filename))
			parts.content = append(parts.content, "[file]")
		} else {
			parts.failedMedia = append(parts.failedMedia, "file")
		}
	}
	return parts
}

func indexedMediaFilename(prefix, ext string, index int, total int) string {
	if total <= 1 {
		return prefix + ext
	}
	return fmt.Sprintf("%s-%d%s", prefix, index+1, ext)
}

func (c *TelegramChannel) prependTelegramQuotedReply(content string, reply *telego.Message) string {
	quoted := strings.TrimSpace(telegramQuotedContent(reply))
	if quoted == "" {
		return content
	}

	author := telegramQuotedAuthor(reply)
	role := c.telegramQuotedRole(reply)
	if strings.TrimSpace(content) == "" {
		return fmt.Sprintf("[quoted %s message from %s]: %s", role, author, quoted)
	}
	return fmt.Sprintf("[quoted %s message from %s]: %s\n\n%s", role, author, quoted, content)
}

func (c *TelegramChannel) telegramQuotedRole(message *telego.Message) string {
	if message == nil {
		return "unknown"
	}

	if message.From != nil {
		if !message.From.IsBot {
			return "user"
		}
		if c.isOwnBotUser(message.From) {
			return "assistant"
		}
		return "bot"
	}

	if message.SenderChat != nil {
		return "chat"
	}

	return "unknown"
}

func (c *TelegramChannel) isOwnBotUser(user *telego.User) bool {
	if c == nil || c.bot == nil || user == nil || !user.IsBot {
		return false
	}

	if botID := c.bot.ID(); botID != 0 && user.ID == botID {
		return true
	}

	botUsername := strings.TrimPrefix(strings.TrimSpace(c.bot.Username()), "@")
	if botUsername == "" {
		return false
	}
	return strings.EqualFold(strings.TrimPrefix(strings.TrimSpace(user.Username), "@"), botUsername)
}

func telegramQuotedAuthor(message *telego.Message) string {
	if message == nil || message.From == nil {
		return "unknown"
	}
	if username := strings.TrimSpace(message.From.Username); username != "" {
		return username
	}
	if firstName := strings.TrimSpace(message.From.FirstName); firstName != "" {
		return firstName
	}
	return "unknown"
}

func telegramQuotedContent(message *telego.Message) string {
	if message == nil {
		return ""
	}

	var parts []string
	if text := strings.TrimSpace(message.Text); text != "" {
		parts = append(parts, text)
	}
	if caption := strings.TrimSpace(message.Caption); caption != "" {
		parts = append(parts, caption)
	}
	switch {
	case len(message.Photo) > 0:
		parts = append(parts, "[image: photo]")
	}
	switch {
	case message.Voice != nil:
		parts = append(parts, "[voice]")
	case message.Audio != nil:
		parts = append(parts, "[audio]")
	}
	if message.Document != nil {
		parts = append(parts, "[file]")
	}

	return strings.Join(parts, "\n")
}

func quotedTelegramMediaRefs(
	message *telego.Message,
	resolve func(fileID, ext, filename string) string,
) (refs, failed []string) {
	if message == nil || resolve == nil {
		return nil, nil
	}

	if message.Voice != nil {
		if ref := resolve(message.Voice.FileID, ".ogg", "voice.ogg"); ref != "" {
			refs = append(refs, ref)
		} else {
			failed = append(failed, "voice")
		}
	}
	if message.Audio != nil {
		if ref := resolve(message.Audio.FileID, ".mp3", "audio.mp3"); ref != "" {
			refs = append(refs, ref)
		} else {
			failed = append(failed, "audio")
		}
	}
	if message.Document != nil {
		filename := strings.TrimSpace(message.Document.FileName)
		if filename == "" {
			filename = indexedMediaFilename("document", "", 0, 1)
		}
		if ref := resolve(message.Document.FileID, "", filename); ref != "" {
			refs = append(refs, ref)
		} else {
			failed = append(failed, "file")
		}
	}
	return refs, failed
}

const (
	// telegramGetFileMaxAttempts bounds how many times the Telegram getFile
	// metadata call is attempted (1 initial try + retries). Transient DNS and
	// network failures (e.g. "lookup api.telegram.org: i/o timeout") otherwise
	// drop the whole incoming message silently. The subsequent HTTP download
	// reuses the shared retry policy inside utils.DownloadFile
	// (utils.DoRequestWithRetry).
	telegramGetFileMaxAttempts = 3
	// telegramGetFileBackoff is the base delay multiplied by the attempt number
	// between getFile retries.
	telegramGetFileBackoff = 500 * time.Millisecond
)

// isTransientTelegramGetFileError reports whether a getFile error is worth
// retrying. Context cancellation is never retried. Structured Telegram API
// errors are classified by status code (5xx is transient, everything else is
// not); other errors fall back to matching known network failure messages.
func isTransientTelegramGetFileError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}

	var apiErr *ta.Error
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode >= http.StatusInternalServerError
	}

	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"i/o timeout",
		"timeout",
		"temporary failure in name resolution",
		"no such host",
		"connection reset",
		"connection refused",
		"connection closed",
		"broken pipe",
		"unexpected eof",
		"network is unreachable",
		"tls handshake timeout",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

// getFileWithRetry fetches Telegram file metadata, retrying transient network
// errors with linear backoff. It returns nil once retries are exhausted.
//
// The HTTP download that follows (downloadFileWithInfo) is retried by the shared
// HTTP retry policy inside utils.DownloadFile, so this loop only covers the
// telego getFile call, which cannot go through utils.DoRequestWithRetry.
func (c *TelegramChannel) getFileWithRetry(ctx context.Context, fileID string) *telego.File {
	var lastErr error
	attempts := 0

	for attempt := 1; attempt <= telegramGetFileMaxAttempts; attempt++ {
		attempts = attempt
		file, err := c.bot.GetFile(ctx, &telego.GetFileParams{FileID: fileID})
		if err == nil {
			if attempt > 1 {
				logger.InfoCF("telegram", "getFile succeeded after retry", map[string]any{
					"file_id": fileID,
					"attempt": attempt,
				})
			}
			return file
		}
		lastErr = err

		if ctx.Err() != nil || attempt == telegramGetFileMaxAttempts || !isTransientTelegramGetFileError(err) {
			break
		}

		backoff := time.Duration(attempt) * telegramGetFileBackoff
		logger.WarnCF("telegram", "Transient getFile error, retrying", map[string]any{
			"file_id":    fileID,
			"attempt":    attempt,
			"backoff_ms": backoff.Milliseconds(),
			"error":      err.Error(),
		})

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
	}

	// Do not log a shutdown as a hard failure.
	if ctx.Err() == nil && lastErr != nil {
		logger.ErrorCF("telegram", "Failed to get file", map[string]any{
			"file_id":  fileID,
			"attempts": attempts,
			"error":    lastErr.Error(),
		})
	}
	return nil
}

func (c *TelegramChannel) downloadPhoto(ctx context.Context, fileID string) string {
	file := c.getFileWithRetry(ctx, fileID)
	if file == nil {
		return ""
	}
	return c.downloadFileWithInfo(file, ".jpg")
}

func (c *TelegramChannel) downloadFileWithInfo(file *telego.File, ext string) string {
	if file == nil || file.FilePath == "" {
		return ""
	}

	url := c.bot.FileDownloadURL(file.FilePath)
	logger.DebugCF("telegram", "File URL", map[string]any{"url": url})

	// Use FilePath as filename for better identification. utils.DownloadFile
	// applies the shared HTTP retry policy (utils.DoRequestWithRetry) internally.
	filename := file.FilePath + ext
	var proxyURL string
	if c.tgCfg != nil {
		proxyURL = c.tgCfg.Proxy
	}
	return utils.DownloadFile(url, filename, utils.DownloadOptions{
		LoggerPrefix:        "telegram",
		ProxyURL:            proxyURL,
		BlockPrivateTargets: c.blockPrivateMediaDownloads(),
	})
}

// blockPrivateMediaDownloads keeps SSRF protection on for the public Bot API
// while allowing explicitly configured Bot API servers (typically self-hosted
// on a private network) to serve media.
func (c *TelegramChannel) blockPrivateMediaDownloads() bool {
	return c == nil || c.tgCfg == nil || strings.TrimSpace(c.tgCfg.BaseURL) == ""
}

func (c *TelegramChannel) downloadFile(ctx context.Context, fileID, ext string) string {
	file := c.getFileWithRetry(ctx, fileID)
	if file == nil {
		return ""
	}
	return c.downloadFileWithInfo(file, ext)
}

func parseContent(text string, useMarkdownV2 bool) string {
	if useMarkdownV2 {
		return markdownToTelegramMarkdownV2(text)
	}

	return markdownToTelegramHTML(text)
}

func fitToolFeedbackForTelegram(content string, useMarkdownV2 bool, maxParsedLen int) string {
	content = strings.TrimSpace(content)
	if content == "" || maxParsedLen <= 0 {
		return ""
	}
	animationSafeLen := maxParsedLen - channels.MaxToolFeedbackAnimationFrameLength()
	if animationSafeLen <= 0 {
		animationSafeLen = maxParsedLen
	}
	if len([]rune(parseContent(content, useMarkdownV2))) <= animationSafeLen {
		return content
	}

	low := 1
	high := len([]rune(content))
	best := utils.Truncate(content, 1)

	for low <= high {
		mid := (low + high) / 2
		candidate := utils.FitToolFeedbackMessage(content, mid)
		if candidate == "" {
			high = mid - 1
			continue
		}
		if len([]rune(parseContent(candidate, useMarkdownV2))) <= animationSafeLen {
			best = candidate
			low = mid + 1
			continue
		}
		high = mid - 1
	}

	return best
}

func (c *TelegramChannel) PrepareToolFeedbackMessageContent(content string) string {
	if c == nil || c.tgCfg == nil {
		return strings.TrimSpace(content)
	}
	return fitToolFeedbackForTelegram(content, c.tgCfg.UseMarkdownV2, 4096)
}

func telegramToolFeedbackChatKey(chatID string, outboundCtx *bus.InboundContext) string {
	resolvedChatID, threadID, err := resolveTelegramOutboundTarget(chatID, outboundCtx)
	if err != nil || threadID == 0 {
		return strings.TrimSpace(chatID)
	}
	return fmt.Sprintf("%d/%d", resolvedChatID, threadID)
}

func (c *TelegramChannel) ToolFeedbackMessageChatID(chatID string, outboundCtx *bus.InboundContext) string {
	return telegramToolFeedbackChatKey(chatID, outboundCtx)
}

// parseTelegramChatID splits "chatID/threadID" into its components.
// Returns threadID=0 when no "/" is present (non-forum messages).
func parseTelegramChatID(chatID string) (int64, int, error) {
	idx := strings.Index(chatID, "/")
	if idx == -1 {
		cid, err := strconv.ParseInt(chatID, 10, 64)
		return cid, 0, err
	}
	cid, err := strconv.ParseInt(chatID[:idx], 10, 64)
	if err != nil {
		return 0, 0, err
	}
	tid, err := strconv.Atoi(chatID[idx+1:])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid thread ID in chat ID %q: %w", chatID, err)
	}
	return cid, tid, nil
}

func resolveTelegramOutboundTarget(chatID string, outboundCtx *bus.InboundContext) (int64, int, error) {
	targetChatID := strings.TrimSpace(chatID)
	if targetChatID == "" && outboundCtx != nil {
		targetChatID = strings.TrimSpace(outboundCtx.ChatID)
	}
	resolvedChatID, resolvedThreadID, err := parseTelegramChatID(targetChatID)
	if err != nil {
		return 0, 0, err
	}
	if resolvedThreadID != 0 || outboundCtx == nil {
		return resolvedChatID, resolvedThreadID, nil
	}
	topicID := strings.TrimSpace(outboundCtx.TopicID)
	if topicID == "" {
		return resolvedChatID, resolvedThreadID, nil
	}
	if threadID, convErr := strconv.Atoi(topicID); convErr == nil {
		return resolvedChatID, threadID, nil
	}
	return resolvedChatID, resolvedThreadID, nil
}

func logParseFailed(err error, useMarkdownV2 bool) {
	parsingName := "HTML"
	if useMarkdownV2 {
		parsingName = "MarkdownV2"
	}

	logger.ErrorCF("telegram",
		fmt.Sprintf("%s parse failed, falling back to plain text", parsingName),
		map[string]any{
			"error": err.Error(),
		},
	)
}

// isReplyToSelf reports whether the message is a direct reply to one of the
// bot's own messages, which users treat as talking to the bot.
func (c *TelegramChannel) isReplyToSelf(message *telego.Message) bool {
	if message == nil || message.ReplyToMessage == nil {
		return false
	}
	return c.isOwnBotUser(message.ReplyToMessage.From)
}

// isBotMentioned checks if the bot is mentioned in the message via entities.
func (c *TelegramChannel) isBotMentioned(message *telego.Message) bool {
	text, entities := telegramEntityTextAndList(message)
	if text == "" || len(entities) == 0 {
		return false
	}

	botUsername := ""
	if c.bot != nil {
		botUsername = c.bot.Username()
	}
	runes := []rune(text)

	for _, entity := range entities {
		entityText, ok := telegramEntityText(runes, entity)
		if !ok {
			continue
		}

		switch entity.Type {
		case telego.EntityTypeMention:
			if botUsername != "" && strings.EqualFold(entityText, "@"+botUsername) {
				return true
			}
		case telego.EntityTypeTextMention:
			if botUsername != "" && entity.User != nil && strings.EqualFold(entity.User.Username, botUsername) {
				return true
			}
		case telego.EntityTypeBotCommand:
			if isBotCommandEntityForThisBot(entityText, botUsername) {
				return true
			}
		}
	}
	return false
}

func telegramEntityTextAndList(message *telego.Message) (string, []telego.MessageEntity) {
	if message.Text != "" {
		return message.Text, message.Entities
	}
	return message.Caption, message.CaptionEntities
}

func telegramEntityText(runes []rune, entity telego.MessageEntity) (string, bool) {
	if entity.Offset < 0 || entity.Length <= 0 {
		return "", false
	}
	end := entity.Offset + entity.Length
	if entity.Offset >= len(runes) || end > len(runes) {
		return "", false
	}
	return string(runes[entity.Offset:end]), true
}

func isBotCommandEntityForThisBot(entityText, botUsername string) bool {
	if !strings.HasPrefix(entityText, "/") {
		return false
	}
	command := strings.TrimPrefix(entityText, "/")
	if command == "" {
		return false
	}

	at := strings.IndexRune(command, '@')
	if at == -1 {
		// A bare /command delivered to this bot is intended for this bot.
		return true
	}

	mentionUsername := command[at+1:]
	if mentionUsername == "" || botUsername == "" {
		return false
	}
	return strings.EqualFold(mentionUsername, botUsername)
}

// stripBotMention removes the @bot mention from the content.
func (c *TelegramChannel) stripBotMention(content string) string {
	botUsername := c.bot.Username()
	if botUsername == "" {
		return content
	}
	// Case-insensitive replacement
	re := regexp.MustCompile(`(?i)@` + regexp.QuoteMeta(botUsername))
	content = re.ReplaceAllString(content, "")
	return strings.TrimSpace(content)
}

// BeginStream implements channels.StreamingCapable.
func (c *TelegramChannel) BeginStream(ctx context.Context, chatID string) (channels.Streamer, error) {
	if !c.tgCfg.Streaming.Enabled {
		return nil, fmt.Errorf("streaming disabled in config")
	}

	cid, threadID, err := parseTelegramChatID(chatID)
	if err != nil {
		return nil, err
	}

	streamCfg := c.tgCfg.Streaming.WithDefaults(3, 200)
	return &telegramStreamer{
		bot:              c.bot,
		chatID:           cid,
		threadID:         threadID,
		draftID:          cryptoRandInt(),
		throttleInterval: time.Duration(streamCfg.ThrottleSeconds) * time.Second,
		minGrowth:        streamCfg.MinGrowthChars,
	}, nil
}

// telegramStreamer streams partial LLM output via Telegram's sendMessageDraft API.
// Draft update failures are returned to the agent, which decides whether the
// stream was already visible enough to keep or should fall back to Chat().
type telegramStreamer struct {
	bot              *telego.Bot
	chatID           int64
	threadID         int
	draftID          int
	throttleInterval time.Duration
	minGrowth        int
	lastLen          int
	lastAt           time.Time
	failed           bool
	draftTouched     bool
	mu               sync.Mutex
}

func (s *telegramStreamer) Update(ctx context.Context, content string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.failed {
		return fmt.Errorf("telegram streaming disabled after previous draft failure")
	}

	// Throttle: skip if not enough time or content has passed
	now := time.Now()
	growth := len(content) - s.lastLen
	if s.lastLen > 0 && now.Sub(s.lastAt) < s.throttleInterval && growth < s.minGrowth {
		return nil
	}

	htmlContent := markdownToTelegramHTML(content)
	s.draftTouched = true

	err := s.bot.SendMessageDraft(ctx, &telego.SendMessageDraftParams{
		ChatID:          s.chatID,
		MessageThreadID: s.threadID,
		DraftID:         s.draftID,
		Text:            htmlContent,
		ParseMode:       telego.ModeHTML,
	})
	if err != nil {
		logger.WarnCF("telegram", "sendMessageDraft failed, disabling streaming", map[string]any{
			"error": err.Error(),
		})
		s.failed = true
		return fmt.Errorf("telegram draft update: %w", err)
	}

	s.lastLen = len(content)
	s.lastAt = now
	return nil
}

func (s *telegramStreamer) Finalize(ctx context.Context, content string) error {
	htmlContent := markdownToTelegramHTML(content)
	tgMsg := tu.Message(tu.ID(s.chatID), htmlContent)
	tgMsg.MessageThreadID = s.threadID
	tgMsg.ParseMode = telego.ModeHTML

	if _, err := s.bot.SendMessage(ctx, tgMsg); err != nil {
		// Fallback to plain text
		tgMsg.ParseMode = ""
		if _, err = s.bot.SendMessage(ctx, tgMsg); err != nil {
			logger.ErrorCF("telegram", "Finalize failed after HTML and plain-text attempts", map[string]any{
				"chat_id": s.chatID,
				"error":   err.Error(),
				"len":     len(content),
			})
			return fmt.Errorf("telegram finalize: %w", err)
		}
	}
	s.Cancel(ctx)
	return nil
}

func (s *telegramStreamer) Cancel(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearDraft(ctx)
}

func (s *telegramStreamer) clearDraft(ctx context.Context) {
	if !s.draftTouched {
		return
	}
	if err := s.bot.SendMessageDraft(ctx, &telego.SendMessageDraftParams{
		ChatID:          s.chatID,
		MessageThreadID: s.threadID,
		DraftID:         s.draftID,
		Text:            " ",
	}); err != nil {
		logger.DebugCF("telegram", "failed to clear streaming draft", map[string]any{
			"chat_id": s.chatID,
			"error":   err.Error(),
		})
	}
	s.lastLen = 0
	s.draftTouched = false
}

// cryptoRandInt returns a non-zero random int using crypto/rand.
func cryptoRandInt() int {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return int(binary.BigEndian.Uint32(b[:])) | 1 // ensure non-zero
}

// isPostConnectError identifies network errors that likely occurred after
// the request was transmitted to Telegram (e.g. dropped connection while
// waiting for response). Swallowing these for edits prevents duplicate
// fallbacks, at the small risk of leaving a stale placeholder if the
// edit never actually reached the server.
func isPostConnectError(err error) bool {
	if err == nil {
		return false
	}

	// Context errors (timeout/canceled) are too broad; they can be triggered
	// locally before any data is sent. Never swallow them.
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return false
	}

	msg := strings.ToLower(err.Error())
	// Narrowly target connection dropouts where the request likely landed.
	return strings.Contains(msg, "connection reset by peer") ||
		strings.Contains(msg, "unexpected eof") ||
		strings.Contains(msg, "connection closed by foreign host") ||
		strings.Contains(msg, "broken pipe")
}
