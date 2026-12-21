package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/handoff"
)

const (
	handoffToolName = "browser_handoff"

	maxServiceRunes      = 120
	maxSummaryRunes      = 500
	maxInstructionsRunes = 320
	maxAmountRunes       = 32

	tokenBytes = 16

	statusPending   = "pending"
	statusConfirmed = "confirmed"
	statusCanceled  = "canceled"
	statusExpired   = "expired"

	actionForwardURL = "forward_url"
	actionWait       = "wait_for_user"
	actionContinue   = "continue"
	actionStop       = "stop"

	recordRetention = 10 * time.Minute
)

var (
	// Up to three decimals: KWD, BHD, OMR, JOD and TND are minor-unit 1/1000.
	handoffAmountPattern   = regexp.MustCompile(`^[0-9]{1,9}([.,][0-9]{1,3})?$`)
	handoffCurrencyPattern = regexp.MustCompile(`^[A-Za-z]{3}$`)
)

const toolDescription = "Hand off a browser step that requires the user (payment/3-D Secure, sign-in/2FA/OTP, " +
	"CAPTCHA, identity verification, consent, or similar) to an isolated browser with a live private view.\n" +
	"action=start (default) requires kind, service, summary and optional instructions, amount, currency, page_url. " +
	"It launches a separate isolated browser, returns action=forward_url with a private url (valid until the handoff is decided or expires) and handoff_id, " +
	"and keeps the browser alive until confirmed, canceled, or expired.\n" +
	"Send the returned url to the intended user in the chat (do not post it in group chats). The handoff page streams " +
	"the isolated browser and provides Done/Cancel buttons. Only the user can confirm, with the Done button on that " +
	"page; there is no way to confirm from here. Use action=status with handoff_id to check the outcome, or " +
	"action=cancel with handoff_id to cancel. On confirmation, session state changes in the isolated browser are " +
	"copied back to the source browser when one is configured.\n" +
	"Never put passwords, OTP codes, card numbers, CVV, expiry dates, or other secrets in tool arguments; " +
	"the user enters them only in the isolated browser view."

// toolInput is the MCP input schema for browser_handoff.
type toolInput struct {
	Action       string `json:"action,omitempty"       jsonschema:"Action to perform: start (default), status, or cancel."`
	HandoffID    string `json:"handoff_id,omitempty"   jsonschema:"Handoff id returned by action=start; required for status and cancel."`
	Kind         string `json:"kind,omitempty"         jsonschema:"Required for action=start: payment, login, verification, consent, or other."`
	Service      string `json:"service,omitempty"      jsonschema:"Required for action=start: site, merchant, or organization shown in the handoff header."`
	Summary      string `json:"summary,omitempty"      jsonschema:"Required for action=start: concise description of the order or step; never include secrets or card data."`
	Instructions string `json:"instructions,omitempty" jsonschema:"Optional short instructions for the user in the handoff view."`
	Amount       string `json:"amount,omitempty"       jsonschema:"Optional payment total such as 17.00; required with currency when kind=payment."`
	Currency     string `json:"currency,omitempty"     jsonschema:"Optional three-letter ISO currency code such as EUR; required with amount when kind=payment."`
	PageURL      string `json:"page_url,omitempty"     jsonschema:"Optional HTTPS page URL when no source CDP endpoint is configured."`
}

// toolOutput is the JSON returned to the model for every browser_handoff call.
type toolOutput struct {
	Action       string `json:"action,omitempty"`
	Status       string `json:"status,omitempty"`
	HandoffID    string `json:"handoff_id,omitempty"`
	URL          string `json:"url,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Service      string `json:"service,omitempty"`
	Summary      string `json:"summary,omitempty"`
	Instructions string `json:"instructions,omitempty"`
	Amount       string `json:"amount,omitempty"`
	Currency     string `json:"currency,omitempty"`
	ExpiresAt    string `json:"expires_at,omitempty"`
	Message      string `json:"message,omitempty"`
}

type handoffController interface {
	Start(ctx context.Context, opts handoff.StartOptions) (string, error)
	SyncBack(ctx context.Context, token string) error
	Resolve(token string, confirmed bool) bool
	Close(token string)
	CloseAll()
}

type handoffRecord struct {
	mu sync.Mutex

	token        string
	kind         string
	service      string
	summary      string
	instructions string
	amount       string
	currency     string
	url          string
	expiresAt    time.Time
	status       string
	timer        *time.Timer
	// finishing is set while the outcome is being applied (syncing session state
	// back and closing the browser can take several seconds). Status stays
	// pending until then, but callers must not wait on it or race it.
	finishing bool
	// syncWarning is why session state could not be fully copied back to the
	// source browser after a confirmation.
	syncWarning string
}

type recordSnapshot struct {
	token        string
	kind         string
	service      string
	summary      string
	instructions string
	amount       string
	currency     string
	url          string
	expiresAt    time.Time
	status       string
	finishing    bool
	syncWarning  string
}

func (r *handoffRecord) snapshot() recordSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return recordSnapshot{
		token:        r.token,
		kind:         r.kind,
		service:      r.service,
		summary:      r.summary,
		instructions: r.instructions,
		amount:       r.amount,
		currency:     r.currency,
		url:          r.url,
		expiresAt:    r.expiresAt,
		status:       r.status,
		finishing:    r.finishing,
		syncWarning:  r.syncWarning,
	}
}

type handoffToolServer struct {
	controller handoffController
	cfg        serverConfig
	// baseURL returns the origin handoff links are built on. It binds the page
	// server on first use, so it can fail.
	baseURL func() (string, error)
	logf    func(format string, args ...any)

	mu      sync.Mutex
	records map[string]*handoffRecord
}

func newHandoffToolServer(
	controller handoffController,
	cfg serverConfig,
	baseURL func() (string, error),
	logf func(format string, args ...any),
) *handoffToolServer {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &handoffToolServer{
		controller: controller,
		cfg:        cfg,
		baseURL:    baseURL,
		logf:       logf,
		records:    make(map[string]*handoffRecord),
	}
}

func newMCPServer(toolSrv *handoffToolServer) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: serverVersion}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: handoffToolName, Description: toolDescription}, toolSrv.handleTool)
	return server
}

func (s *handoffToolServer) handleTool(
	ctx context.Context,
	_ *mcp.CallToolRequest,
	input toolInput,
) (*mcp.CallToolResult, any, error) {
	out, err := s.executeTool(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return nil, nil, fmt.Errorf("encode browser handoff result: %w", err)
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}},
	}, nil, nil
}

func (s *handoffToolServer) executeTool(ctx context.Context, input toolInput) (toolOutput, error) {
	action := strings.ToLower(strings.TrimSpace(input.Action))
	if action == "" {
		action = "start"
	}
	switch action {
	case "start":
		return s.startHandoff(ctx, input)
	case "status":
		id, err := requireHandoffID(input)
		if err != nil {
			return toolOutput{}, err
		}
		return s.statusHandoff(id)
	case "cancel":
		id, err := requireHandoffID(input)
		if err != nil {
			return toolOutput{}, err
		}
		return s.cancelHandoff(id)
	default:
		return toolOutput{}, fmt.Errorf("unknown action %q (use start, status, or cancel)", input.Action)
	}
}

func (s *handoffToolServer) startHandoff(ctx context.Context, input toolInput) (toolOutput, error) {
	if strings.TrimSpace(input.Kind) == "" {
		return toolOutput{}, errors.New("kind is required (payment, login, verification, consent, or other)")
	}
	kind, err := handoff.NormalizeHandoffKind(input.Kind)
	if err != nil {
		return toolOutput{}, err
	}
	service, ok := cleanHandoffText(input.Service, maxServiceRunes)
	if !ok {
		return toolOutput{}, errors.New("service must be a non-empty single-line string of at most 120 characters")
	}
	summary, ok := cleanHandoffText(input.Summary, maxSummaryRunes)
	if !ok {
		return toolOutput{}, errors.New("summary must be a non-empty single-line string of at most 500 characters")
	}
	instructions := ""
	if strings.TrimSpace(input.Instructions) != "" {
		instructions, ok = cleanHandoffText(input.Instructions, maxInstructionsRunes)
		if !ok {
			return toolOutput{}, errors.New("instructions must be a single-line string of at most 320 characters")
		}
	}
	amount := strings.TrimSpace(input.Amount)
	currency := strings.ToUpper(strings.TrimSpace(input.Currency))
	if (amount == "") != (currency == "") {
		return toolOutput{}, errors.New("amount and currency must be provided together")
	}
	if amount != "" {
		if len(amount) > maxAmountRunes || !handoffAmountPattern.MatchString(amount) {
			return toolOutput{}, errors.New(`amount must be a simple decimal value such as "17.00"`)
		}
		if !handoffCurrencyPattern.MatchString(currency) {
			return toolOutput{}, errors.New("currency must be a three-letter ISO code such as EUR")
		}
	}
	if kind == handoff.KindPayment && amount == "" {
		return toolOutput{}, errors.New("payment handoffs require amount and currency")
	}

	sourceCDP := strings.TrimSpace(s.cfg.SourceCDPEndpoint)
	targetURL := ""
	if sourceCDP == "" {
		if strings.TrimSpace(input.PageURL) == "" {
			return toolOutput{}, errors.New("page_url is required unless the server is configured with --source-cdp")
		}
		targetURL, err = handoff.ValidateTargetURL(input.PageURL, s.cfg.AllowedHosts)
		if err != nil {
			return toolOutput{}, fmt.Errorf("page_url: %w", err)
		}
	}

	baseURL, err := s.baseURL()
	if err != nil {
		return toolOutput{}, fmt.Errorf("start browser handoff: %w", err)
	}
	token, err := s.newToken()
	if err != nil {
		return toolOutput{}, err
	}
	deadline := time.Now().Add(s.cfg.Timeout)
	handoffURL, err := s.controller.Start(ctx, handoff.StartOptions{
		Token:             token,
		Kind:              kind,
		Service:           service,
		Summary:           summary,
		Instructions:      instructions,
		Amount:            amount,
		Currency:          currency,
		TargetURL:         targetURL,
		SourceCDPEndpoint: sourceCDP,
		BrowserPath:       s.cfg.BrowserPath,
		BrowserArgs:       append([]string(nil), s.cfg.BrowserArgs...),
		AllowedHosts:      append([]string(nil), s.cfg.AllowedHosts...),
		BaseURL:           baseURL,
		Timeout:           s.cfg.Timeout,
		MaxSessions:       s.cfg.MaxSessions,
		OnDecision: func(confirmed bool) {
			if confirmed {
				s.finishHandoff(token, statusConfirmed)
				return
			}
			s.finishHandoff(token, statusCanceled)
		},
	})
	if err != nil {
		return toolOutput{}, fmt.Errorf("start browser handoff: %w", err)
	}

	record := &handoffRecord{
		token:        token,
		kind:         kind,
		service:      service,
		summary:      summary,
		instructions: instructions,
		amount:       amount,
		currency:     currency,
		url:          handoffURL,
		expiresAt:    deadline,
		status:       statusPending,
	}
	s.mu.Lock()
	s.records[token] = record
	s.mu.Unlock()
	timer := time.AfterFunc(time.Until(deadline), func() {
		s.expireHandoff(token, record)
	})
	record.mu.Lock()
	if record.status == statusPending {
		record.timer = timer
	} else {
		timer.Stop()
	}
	record.mu.Unlock()

	return toolOutput{
		Action:       actionForwardURL,
		Status:       statusPending,
		HandoffID:    token,
		URL:          handoffURL,
		Kind:         kind,
		Service:      service,
		Summary:      summary,
		Instructions: instructions,
		Amount:       amount,
		Currency:     currency,
		ExpiresAt:    deadline.UTC().Format(time.RFC3339),
		Message: "Send url to the user in the chat, then wait for them to complete the step in the isolated browser view. " +
			"Call browser_handoff with action=status and this handoff_id to check the outcome; if the user says they are " +
			"done but the status is still pending, ask them to press the Done button on the page. Use action=cancel " +
			"when the user wants to stop.",
	}, nil
}

func (s *handoffToolServer) statusHandoff(token string) (toolOutput, error) {
	snap, ok := s.currentStatus(token)
	if !ok {
		return toolOutput{}, fmt.Errorf("unknown handoff_id %q", token)
	}
	return stateOutput(snap), nil
}

func (s *handoffToolServer) cancelHandoff(token string) (toolOutput, error) {
	snap, ok := s.currentStatus(token)
	if !ok {
		return toolOutput{}, fmt.Errorf("unknown handoff_id %q", token)
	}
	if snap.status == statusPending && !snap.finishing {
		if !s.controller.Resolve(token, false) {
			s.finishHandoff(token, statusCanceled)
		}
		snap, ok = s.currentStatus(token)
		if !ok {
			return toolOutput{}, fmt.Errorf("unknown handoff_id %q", token)
		}
	}
	out := stateOutput(snap)
	switch snap.status {
	case statusConfirmed:
		out.Action = actionContinue
		out.Message = "The browser handoff was already confirmed and cannot be canceled." +
			syncWarningMessage(snap.syncWarning)
	case statusCanceled:
		out.Action = actionStop
		out.Message = "The browser handoff was canceled and the isolated browser was closed."
	}
	return out, nil
}

func (s *handoffToolServer) currentStatus(token string) (recordSnapshot, bool) {
	s.mu.Lock()
	record := s.records[token]
	s.mu.Unlock()
	if record == nil {
		return recordSnapshot{}, false
	}
	snap := record.snapshot()
	if snap.status == statusPending && !snap.finishing && !time.Now().Before(snap.expiresAt) {
		s.finishHandoff(token, statusExpired)
		snap = record.snapshot()
	}
	return snap, true
}

func (s *handoffToolServer) finishHandoff(token, outcome string) {
	s.mu.Lock()
	record := s.records[token]
	s.mu.Unlock()
	if record == nil {
		return
	}
	record.mu.Lock()
	if record.status != statusPending || record.finishing {
		record.mu.Unlock()
		return
	}
	record.finishing = true
	record.mu.Unlock()

	// The lock is not held while syncing and closing: both can take seconds, and
	// status or cancel calls from the model must keep answering meanwhile.
	var syncErr error
	if outcome == statusConfirmed {
		syncCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if syncErr = s.controller.SyncBack(syncCtx, token); syncErr != nil {
			s.logf("handoff %s: failed to sync session state back: %v", token, syncErr)
		}
		cancel()
	}
	s.controller.Close(token)

	record.mu.Lock()
	if record.timer != nil {
		record.timer.Stop()
		record.timer = nil
	}
	record.status = outcome
	record.finishing = false
	if syncErr != nil {
		record.syncWarning = syncErr.Error()
	}
	record.mu.Unlock()
	time.AfterFunc(recordRetention, func() {
		s.deleteRecord(token, record)
	})
}

func (s *handoffToolServer) expireHandoff(token string, record *handoffRecord) {
	s.mu.Lock()
	current := s.records[token]
	s.mu.Unlock()
	if current != record {
		return
	}
	s.finishHandoff(token, statusExpired)
}

func (s *handoffToolServer) deleteRecord(token string, record *handoffRecord) {
	s.mu.Lock()
	if s.records[token] == record {
		delete(s.records, token)
	}
	s.mu.Unlock()
}

func (s *handoffToolServer) newToken() (string, error) {
	for range 4 {
		var raw [tokenBytes]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", fmt.Errorf("generate handoff id: %w", err)
		}
		token := hex.EncodeToString(raw[:])
		s.mu.Lock()
		_, exists := s.records[token]
		s.mu.Unlock()
		if !exists {
			return token, nil
		}
	}
	return "", errors.New("could not allocate a unique handoff id")
}

func stateOutput(snap recordSnapshot) toolOutput {
	out := toolOutput{
		Status:       snap.status,
		HandoffID:    snap.token,
		URL:          snap.url,
		Kind:         snap.kind,
		Service:      snap.service,
		Summary:      snap.summary,
		Instructions: snap.instructions,
		Amount:       snap.amount,
		Currency:     snap.currency,
		ExpiresAt:    snap.expiresAt.UTC().Format(time.RFC3339),
	}
	switch snap.status {
	case statusPending:
		out.Action = actionWait
		out.Message = "The handoff is still pending. Make sure the user has the url and is completing the step in the isolated browser view."
		if snap.finishing {
			out.Message = "The user responded and the handoff is being finalized. Check the status again in a few seconds."
		}
	case statusConfirmed:
		out.Action = actionContinue
		out.Message = "The user confirmed completing the step. Continue the task; if the source browser still shows the previous state, reload the page." +
			syncWarningMessage(
				snap.syncWarning,
			)
	case statusCanceled:
		out.Action = actionStop
		out.Message = "The user canceled the browser handoff. Do not retry or repeat the step automatically."
	case statusExpired:
		out.Action = actionStop
		out.Message = "The browser handoff expired without confirmation. Do not retry or repeat the step automatically; ask the user."
	default:
		out.Action = actionStop
	}
	return out
}

func requireHandoffID(input toolInput) (string, error) {
	id := strings.TrimSpace(input.HandoffID)
	if id == "" {
		return "", errors.New("handoff_id is required for action status or cancel")
	}
	return id, nil
}

func cleanHandoffText(raw string, maxRunes int) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	for _, r := range s {
		if r == utf8.RuneError || r == unicode.ReplacementChar {
			continue
		}
		if (unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t') || isInvisibleFormatRune(r) {
			return "", false
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" || utf8.RuneCountInString(s) > maxRunes {
		return "", false
	}
	return s, true
}

// isInvisibleFormatRune reports bidi controls and zero-width characters that
// let model-supplied text render as something other than what it contains (for
// example a right-to-left override reordering a merchant name or amount). The
// joiners U+200C/U+200D stay allowed: they are part of Persian, Indic and emoji
// text.
func isInvisibleFormatRune(r rune) bool {
	switch {
	case r == 0x200B, r == 0x200E, r == 0x200F, r == 0x061C, r == 0x2060, r == 0xFEFF:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// syncWarningMessage tells the model that confirmed session state did not
// (fully) reach the source browser, so it does not assume it is signed in.
func syncWarningMessage(warning string) string {
	if warning == "" {
		return ""
	}
	return " Warning: the session state from the handoff could not be fully copied back to the source browser (" +
		warning + "), so it may not be signed in; check before continuing and ask the user if it is not."
}
