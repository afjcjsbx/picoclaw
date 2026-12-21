package handoff

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

const (
	// HandoffPathPrefix is the HTTP path that serves the per-handoff browser
	// handoff page and its live view WebSocket.
	HandoffPathPrefix = "/browser/handoff/"
	// DefaultMaxSessions bounds concurrent isolated browser sessions.
	DefaultMaxSessions = 2
)

const (
	KindPayment      = "payment"
	KindLogin        = "login"
	KindVerification = "verification"
	KindConsent      = "consent"
	KindOther        = "other"
)

// NormalizeHandoffKind validates the handoff purpose. Empty defaults to other.
func NormalizeHandoffKind(raw string) (string, error) {
	kind := strings.ToLower(strings.TrimSpace(raw))
	if kind == "" {
		return KindOther, nil
	}
	switch kind {
	case KindPayment, KindLogin, KindVerification, KindConsent, KindOther:
		return kind, nil
	default:
		return "", errors.New("handoff kind must be payment, login, verification, consent or other")
	}
}

func TitleForKind(kind string) string {
	switch kind {
	case KindPayment:
		return "Payment required"
	case KindLogin:
		return "Sign-in required"
	case KindVerification:
		return "Verification required"
	case KindConsent:
		return "Consent required"
	default:
		return "Action required"
	}
}

func ConfirmLabelForKind(kind string) string {
	switch kind {
	case KindPayment:
		return "I paid"
	case KindLogin:
		return "I signed in"
	case KindVerification:
		return "I completed verification"
	case KindConsent:
		return "I agree"
	default:
		return "I completed this step"
	}
}

var handoffTemplate = template.Must(template.New("browser-handoff").Parse(handoffPageTemplate))

// Service owns live isolated browser sessions and serves their
// per-handoff pages.
type Service struct {
	mu          sync.Mutex
	sessions    map[string]*handoffSession
	launching   int
	maxSessions int
	launcher    Launcher

	viewerPingPeriod time.Duration
	viewerPongWait   time.Duration

	// publicHost is the host (and port) of the externally reachable URL, accepted
	// as a WebSocket origin besides the request's own host.
	publicHost string
}

type ServiceOption func(*Service)

// WithLauncher swaps the browser launcher (used by tests).
func WithLauncher(launcher Launcher) ServiceOption {
	return func(s *Service) {
		if launcher != nil {
			s.launcher = launcher
		}
	}
}

// WithPublicURL names the externally reachable origin the handoff pages are
// served from. A reverse proxy that rewrites the Host header (nginx's default
// forwards the upstream address) would otherwise make the viewer WebSocket's
// origin check fail, because the browser's Origin is this public origin while
// the request arrives with the rewritten Host.
func WithPublicURL(raw string) ServiceOption {
	return func(s *Service) {
		if parsed, err := url.Parse(strings.TrimSpace(raw)); err == nil && parsed != nil {
			s.publicHost = parsed.Host
		}
	}
}

// withViewerTiming shortens the viewer keepalive (used by tests).
func withViewerTiming(ping, pongWait time.Duration) ServiceOption {
	return func(s *Service) {
		s.viewerPingPeriod = ping
		s.viewerPongWait = pongWait
	}
}

func NewService(opts ...ServiceOption) *Service {
	s := &Service{
		sessions:    make(map[string]*handoffSession),
		maxSessions: DefaultMaxSessions,
		launcher:    DefaultLauncher{},

		viewerPingPeriod: defaultViewerPingPeriod,
		viewerPongWait:   defaultViewerPongWait,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// StartOptions describes one handoff session.
type StartOptions struct {
	Token        string
	Kind         string
	Service      string
	Summary      string
	Instructions string
	Amount       string
	Currency     string
	TargetURL    string
	// SourceCDPEndpoint, when set, provides the current page URL and session
	// state (cookies/storage) from the agent's browser; TargetURL is ignored.
	SourceCDPEndpoint string
	BrowserPath       string
	BrowserArgs       []string
	AllowedHosts      []string
	BaseURL           string
	// RelativeHandoff returns a same-origin path instead of an absolute URL
	// (for callers that proxy /browser/handoff/ under their own origin).
	// BaseURL is ignored when this is true.
	RelativeHandoff bool
	Timeout         time.Duration
	MaxSessions     int
	OnDecision      func(bool)
}

type handoffSession struct {
	token        string
	kind         string
	service      string
	summary      string
	instructions string
	amount       string
	currency     string
	expires      time.Time
	browser      Browser
	onDecide     func(bool)
	done         chan struct{}
	closeOnce    sync.Once
	decided      atomic.Bool

	targetURL         string
	sourceCDPEndpoint string
	sourceTargetID    string

	viewerMu     sync.Mutex
	viewerActive bool
}

func validHandoffToken(token string) bool {
	if len(token) != 32 {
		return false
	}
	_, err := hex.DecodeString(token)
	return err == nil
}

// Start launches an isolated browser for the current page, registers the
// private handoff URL and returns it. The caller owns the session and must
// call Close(token) when done.
func (s *Service) Start(ctx context.Context, opts StartOptions) (string, error) {
	if s == nil {
		return "", errors.New("browser handoff service is unavailable")
	}
	if !validHandoffToken(opts.Token) {
		return "", errors.New("invalid browser handoff token")
	}
	var (
		handoffBase string
		err         error
	)
	if !opts.RelativeHandoff {
		handoffBase, err = normalizeBaseURL(opts.BaseURL)
		if err != nil {
			return "", err
		}
	}
	if opts.Timeout <= 0 {
		return "", errors.New("browser handoff timeout must be positive")
	}

	var (
		targetURL      string
		sourceTargetID string
		cookies        []json.RawMessage
		storageScript  string
	)
	if strings.TrimSpace(opts.SourceCDPEndpoint) != "" {
		state, readErr := ReadSourceState(ctx, opts.SourceCDPEndpoint)
		if readErr != nil {
			return "", fmt.Errorf("read current page from agent browser: %w", readErr)
		}
		targetURL = state.URL
		sourceTargetID = state.TargetID
		cookies = state.Cookies
		storageScript = state.StorageScript
	} else if strings.TrimSpace(opts.TargetURL) != "" {
		targetURL = strings.TrimSpace(opts.TargetURL)
	} else {
		return "", errors.New(
			"no handoff page source configured (set --source-cdp or provide page_url)",
		)
	}
	targetURL, err = ValidateTargetURL(targetURL, opts.AllowedHosts)
	if err != nil {
		return "", err
	}
	kind, err := NormalizeHandoffKind(opts.Kind)
	if err != nil {
		return "", err
	}
	service := strings.TrimSpace(opts.Service)
	summary := strings.TrimSpace(opts.Summary)
	if service == "" || summary == "" {
		return "", errors.New("handoff service and summary are required")
	}
	amount := strings.TrimSpace(opts.Amount)
	currency := strings.TrimSpace(opts.Currency)
	if (amount == "") != (currency == "") {
		return "", errors.New("handoff amount and currency must be provided together")
	}
	if kind == KindPayment && amount == "" {
		return "", errors.New("payment handoffs require amount and currency")
	}

	limit := opts.MaxSessions
	if limit <= 0 {
		limit = DefaultMaxSessions
	}
	s.mu.Lock()
	if s.launcher == nil {
		s.launcher = DefaultLauncher{}
	}
	s.maxSessions = limit
	if len(s.sessions)+s.launching >= s.maxSessions {
		s.mu.Unlock()
		return "", errors.New("too many active browser handoff sessions; wait for one to finish")
	}
	s.launching++
	launcher := s.launcher
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.launching--
		s.mu.Unlock()
	}()

	browser, err := launcher.Start(ctx, LaunchOptions{
		URL:           targetURL,
		Cookies:       cookies,
		StorageScript: storageScript,
		BrowserPath:   opts.BrowserPath,
		BrowserArgs:   opts.BrowserArgs,
	})
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		browser.Close()
		return "", err
	}
	session := &handoffSession{
		token:             opts.Token,
		kind:              kind,
		service:           service,
		summary:           summary,
		instructions:      strings.TrimSpace(opts.Instructions),
		amount:            amount,
		currency:          currency,
		expires:           time.Now().Add(opts.Timeout),
		browser:           browser,
		onDecide:          opts.OnDecision,
		done:              make(chan struct{}),
		targetURL:         targetURL,
		sourceCDPEndpoint: strings.TrimSpace(opts.SourceCDPEndpoint),
		sourceTargetID:    sourceTargetID,
	}
	s.mu.Lock()
	if _, exists := s.sessions[opts.Token]; exists {
		s.mu.Unlock()
		browser.Close()
		return "", errors.New("browser handoff token already exists")
	}
	s.sessions[opts.Token] = session
	s.mu.Unlock()
	return handoffBase + HandoffPathPrefix + opts.Token, nil
}

func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("browser handoff base URL is empty")
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed == nil || parsed.Host == "" || parsed.User != nil {
		return "", errors.New("browser handoff base URL is invalid")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "https" && scheme != "http" {
		return "", errors.New("browser handoff base URL must use http or https")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", errors.New("browser handoff base URL must not contain query or fragment")
	}
	return strings.TrimRight(raw, "/"), nil
}

// Close terminates a handoff session and its isolated browser.
func (s *Service) Close(token string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	session := s.sessions[token]
	delete(s.sessions, token)
	s.mu.Unlock()
	if session != nil {
		session.close()
	}
}

// CloseAll terminates every handoff session (service shutdown).
func (s *Service) CloseAll() {
	if s == nil {
		return
	}
	s.mu.Lock()
	sessions := make([]*handoffSession, 0, len(s.sessions))
	for token, session := range s.sessions {
		sessions = append(sessions, session)
		delete(s.sessions, token)
	}
	s.mu.Unlock()
	for _, session := range sessions {
		session.close()
	}
}

func (s *Service) session(token string) *handoffSession {
	if s == nil || !validHandoffToken(token) {
		return nil
	}
	s.mu.Lock()
	session := s.sessions[token]
	s.mu.Unlock()
	if session == nil {
		return nil
	}
	if time.Now().After(session.expires) {
		s.Close(token)
		return nil
	}
	return session
}

// claim reserves the session's single decision. Only the caller that gets true
// may report it; everyone else (a second click, the model canceling at the same
// moment) is told the handoff is already decided without waiting for it.
func (sess *handoffSession) claim() bool { return sess.decided.CompareAndSwap(false, true) }

func (sess *handoffSession) notify(confirmed bool) {
	if sess.onDecide != nil {
		sess.onDecide(confirmed)
	}
}

func (sess *handoffSession) resolve(confirmed bool) {
	if sess.claim() {
		sess.notify(confirmed)
	}
}

// Resolve confirms or cancels a pending handoff as if the user had pressed the
// matching button in the live view. It reports whether the handoff session was
// still active; the registered OnDecision callback runs at most once.
func (s *Service) Resolve(token string, confirmed bool) bool {
	if s == nil || !validHandoffToken(token) {
		return false
	}
	sess := s.session(token)
	if sess == nil {
		return false
	}
	sess.resolve(confirmed)
	return true
}

// SyncBack copies session state changed during a handoff (for example a login
// cookie set in the isolated view) back into the agent browser. Callers invoke
// it after explicit user confirmation and before Close. It is a no-op when the
// handoff did not originate from a loopback CDP source browser.
func (s *Service) SyncBack(ctx context.Context, token string) error {
	if s == nil || !validHandoffToken(token) {
		return nil
	}
	sess := s.session(token)
	if sess == nil {
		return nil
	}
	return sess.syncBack(ctx)
}

// stateExporter is implemented by isolated browsers that can return their
// origin-scoped session state to the agent browser.
type stateExporter interface {
	ExportState(ctx context.Context, targetURL string) (*SourceState, error)
}

// syncBack copies session state changed during the handoff (for example a
// login cookie set in the isolated view) back into the agent browser. It is
// best-effort; failures never leak state to the model or block confirmation.
func (sess *handoffSession) syncBack(ctx context.Context) error {
	if sess == nil || sess.sourceCDPEndpoint == "" || sess.targetURL == "" {
		return nil
	}
	exporter, ok := sess.browser.(stateExporter)
	if !ok {
		return nil
	}
	syncCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, err := exporter.ExportState(syncCtx, sess.targetURL)
	if err != nil {
		return err
	}
	return ApplySourceState(syncCtx, sess.sourceCDPEndpoint, sess.sourceTargetID, state)
}

func (sess *handoffSession) close() {
	sess.closeOnce.Do(func() {
		close(sess.done)
		if sess.browser != nil {
			sess.browser.Close()
		}
	})
}

// Handler serves the handoff pages and live view WebSockets. Mount it at
// HandoffPathPrefix on an HTTP mux.
func (s *Service) Handler() http.Handler {
	return http.HandlerFunc(s.handleHTTP)
}

func (s *Service) handleHTTP(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, HandoffPathPrefix)
	if rest == r.URL.Path || rest == "" {
		http.NotFound(w, r)
		return
	}
	if strings.HasSuffix(rest, "/ws") {
		token := strings.TrimSuffix(rest, "/ws")
		if strings.Contains(token, "/") {
			http.NotFound(w, r)
			return
		}
		s.handleViewer(w, r, token)
		return
	}
	if strings.Contains(rest, "/") {
		http.NotFound(w, r)
		return
	}
	s.handlePage(w, r, rest)
}

func (s *Service) handlePage(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	session := s.session(token)
	if session == nil {
		http.Error(w, "browser handoff not found or expired", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store, max-age=0")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	w.Header().Set("Content-Security-Policy",
		"default-src 'none'; connect-src 'self' ws: wss:; img-src 'self' blob: data:; "+
			"style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'")
	if r.Method == http.MethodHead {
		return
	}
	data := handoffPageData{
		Kind:         session.kind,
		Title:        TitleForKind(session.kind),
		ConfirmLabel: ConfirmLabelForKind(session.kind),
		Service:      session.service,
		Summary:      session.summary,
		Instructions: session.instructions,
		Amount:       session.amount,
		Currency:     session.currency,
	}
	if err := handoffTemplate.Execute(w, data); err != nil {
		log.Printf("handoff: failed to render page: %v", err)
	}
}

// checkOrigin rejects WebSocket upgrades started by another site's page. A
// request with no Origin (not a browser page) is allowed; otherwise the origin
// must be this server's own host or the configured public origin.
func (s *Service) checkOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed == nil || parsed.Host == "" {
		return false
	}
	return strings.EqualFold(parsed.Host, r.Host) ||
		(s.publicHost != "" && strings.EqualFold(parsed.Host, s.publicHost))
}

const (
	viewerWriteTimeout = 5 * time.Second
	viewerInputTimeout = 5 * time.Second
	viewerMaxMessage   = 64 << 10
	// viewerMaxInputFailures bounds consecutive failed input dispatches. A single
	// slow CDP call on a busy page must not end the session, but a browser that
	// keeps failing is gone.
	viewerMaxInputFailures = 3
)

// A viewer that vanishes without a close frame (a phone switching to the SMS app
// for an OTP, a proxy dropping an idle connection) is detected by missing
// pongs, which frees the single viewer slot so the page can reconnect.
const (
	defaultViewerPingPeriod = 10 * time.Second
	defaultViewerPongWait   = 25 * time.Second
)

func (s *Service) handleViewer(w http.ResponseWriter, r *http.Request, token string) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	session := s.session(token)
	if session == nil {
		http.Error(w, "browser handoff not found or expired", http.StatusNotFound)
		return
	}
	if !websocket.IsWebSocketUpgrade(r) {
		http.Error(w, "websocket required", http.StatusUpgradeRequired)
		return
	}
	session.viewerMu.Lock()
	if session.viewerActive {
		session.viewerMu.Unlock()
		http.Error(w, "browser handoff is already open in another view", http.StatusConflict)
		return
	}
	session.viewerActive = true
	session.viewerMu.Unlock()
	defer func() {
		session.viewerMu.Lock()
		session.viewerActive = false
		session.viewerMu.Unlock()
	}()

	upgrader := websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 32 << 10,
		CheckOrigin:     s.checkOrigin,
	}
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	conn := wsutil.New(ws)
	conn.SetWriteTimeout(viewerWriteTimeout)
	defer conn.Close()
	conn.SetReadLimit(viewerMaxMessage)
	extendReadDeadline := func() error { return conn.SetReadDeadline(time.Now().Add(s.viewerPongWait)) }
	_ = extendReadDeadline()
	conn.SetPongHandler(func(string) error { return extendReadDeadline() })

	if err := session.browser.StartScreencast(); err != nil {
		log.Printf("handoff: failed to start screencast: %v", err)
		return
	}
	defer session.browser.StopScreencast()

	viewCtx, cancel := context.WithCancel(r.Context())
	defer cancel()
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		if current := session.browser.CurrentURL(); current != "" {
			if err := conn.WriteJSON(map[string]any{"t": "url", "url": current}); err != nil {
				return
			}
		}
		frames := session.browser.Frames()
		updates := session.browser.URLUpdates()
		ping := time.NewTicker(s.viewerPingPeriod)
		defer ping.Stop()
		for {
			select {
			case <-viewCtx.Done():
				return
			case <-session.done:
				return
			case <-ping.C:
				if err := conn.WriteControl(
					websocket.PingMessage, nil, time.Now().Add(viewerWriteTimeout),
				); err != nil {
					return
				}
			case frame := <-frames:
				if frame == nil {
					continue
				}
				if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
					return
				}
			case pageURL := <-updates:
				if pageURL == "" {
					continue
				}
				if err := conn.WriteJSON(map[string]any{"t": "url", "url": pageURL}); err != nil {
					return
				}
			}
		}
	}()
	go func() {
		select {
		case <-writeDone:
			_ = conn.Close()
		case <-session.done:
			_ = conn.Close()
		}
	}()

	failures := 0
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		_ = extendReadDeadline()
		var input viewerInput
		if err := json.Unmarshal(data, &input); err != nil {
			continue
		}
		var run func(context.Context) error
		switch input.T {
		case "m":
			ev := MouseEvent{
				Kind:       input.A,
				X:          input.X,
				Y:          input.Y,
				Button:     input.B,
				Buttons:    input.Buttons,
				ClickCount: input.C,
			}
			run = func(ctx context.Context) error { return session.browser.Mouse(ctx, ev) }
		case "w":
			run = func(ctx context.Context) error {
				return session.browser.Wheel(ctx, input.X, input.Y, input.DX, input.DY)
			}
		case "text":
			run = func(ctx context.Context) error { return session.browser.Text(ctx, input.Text) }
		case "key":
			run = func(ctx context.Context) error { return session.browser.Key(ctx, input.Key) }
		case "confirm":
			session.decideFromViewer(conn, true)
			return
		case "cancel":
			session.decideFromViewer(conn, false)
			return
		}
		if run == nil {
			continue
		}
		if err := dispatchViewerInput(viewCtx, run); err != nil {
			if failures++; failures >= viewerMaxInputFailures {
				log.Printf("handoff: closing viewer after repeated input failures: %v", err)
				return
			}
			continue
		}
		failures = 0
	}
}

// decideFromViewer records the user's Done/Cancel press. The page is told the
// message arrived before the decision runs, because finishing the handoff
// closes the session and with it this connection; until the page sees that
// acknowledgement it does not claim the step was completed.
func (sess *handoffSession) decideFromViewer(conn *wsutil.Conn, confirmed bool) {
	accepted := sess.claim()
	decision := "cancel"
	if confirmed {
		decision = "confirm"
	}
	_ = conn.WriteJSON(map[string]any{"t": "received", "d": decision, "accepted": accepted})
	if accepted {
		sess.notify(confirmed)
	}
}

func dispatchViewerInput(parent context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(parent, viewerInputTimeout)
	defer cancel()
	return fn(ctx)
}

type viewerInput struct {
	T       string  `json:"t"`
	A       string  `json:"a"`
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	DX      float64 `json:"dx"`
	DY      float64 `json:"dy"`
	B       string  `json:"b"`
	Buttons int     `json:"buttons"`
	C       int     `json:"c"`
	Text    string  `json:"text"`
	Key     string  `json:"key"`
}
