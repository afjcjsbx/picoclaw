package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type fakeHandoffBrowser struct {
	frameCh chan []byte
	urlCh   chan string
	closed  chan struct{}

	mu         sync.Mutex
	mouse      []MouseEvent
	wheels     int
	texts      []string
	keys       []string
	screencast bool

	mouseFailures int // next N Mouse calls fail, like a CDP call timing out

	exportedState *SourceState
	exportErr     error
	exportTarget  string
}

var _ Browser = (*fakeHandoffBrowser)(nil)

func newFakeHandoffBrowser() *fakeHandoffBrowser {
	return &fakeHandoffBrowser{
		frameCh: make(chan []byte, 1),
		urlCh:   make(chan string, 1),
		closed:  make(chan struct{}),
	}
}

func (f *fakeHandoffBrowser) StartScreencast() error {
	f.mu.Lock()
	f.screencast = true
	f.mu.Unlock()
	return nil
}

func (f *fakeHandoffBrowser) StopScreencast() {
	f.mu.Lock()
	f.screencast = false
	f.mu.Unlock()
}

func (f *fakeHandoffBrowser) Frames() <-chan []byte     { return f.frameCh }
func (f *fakeHandoffBrowser) URLUpdates() <-chan string { return f.urlCh }
func (f *fakeHandoffBrowser) CurrentURL() string        { return "https://shop.example.test/checkout" }

func (f *fakeHandoffBrowser) Mouse(_ context.Context, ev MouseEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mouseFailures > 0 {
		f.mouseFailures--
		return errors.New("CDP Input.dispatchMouseEvent: context deadline exceeded")
	}
	f.mouse = append(f.mouse, ev)
	return nil
}

func (f *fakeHandoffBrowser) Wheel(context.Context, float64, float64, float64, float64) error {
	f.mu.Lock()
	f.wheels++
	f.mu.Unlock()
	return nil
}

func (f *fakeHandoffBrowser) Text(_ context.Context, text string) error {
	f.mu.Lock()
	f.texts = append(f.texts, text)
	f.mu.Unlock()
	return nil
}

func (f *fakeHandoffBrowser) Key(_ context.Context, key string) error {
	f.mu.Lock()
	f.keys = append(f.keys, key)
	f.mu.Unlock()
	return nil
}

func (f *fakeHandoffBrowser) Close() {
	select {
	case <-f.closed:
	default:
		close(f.closed)
	}
}

func (f *fakeHandoffBrowser) ExportState(_ context.Context, targetURL string) (*SourceState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.exportTarget = targetURL
	if f.exportErr != nil {
		return nil, f.exportErr
	}
	if f.exportedState == nil {
		return &SourceState{}, nil
	}
	return f.exportedState, nil
}

type fakeLauncher struct {
	mu      sync.Mutex
	browser *fakeHandoffBrowser
	opts    LaunchOptions
	calls   int
}

func (l *fakeLauncher) Start(_ context.Context, opts LaunchOptions) (Browser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls++
	l.opts = opts
	if l.browser == nil {
		l.browser = newFakeHandoffBrowser()
	}
	return l.browser, nil
}

func testToken(seed byte) string {
	raw := make([]byte, 16)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	const hexdigits = "0123456789abcdef"
	out := make([]byte, 32)
	for i, b := range raw {
		out[i*2] = hexdigits[b>>4]
		out[i*2+1] = hexdigits[b&0x0f]
	}
	return string(out)
}

func dialTestWebSocket(t *testing.T, url string) *websocket.Conn {
	t.Helper()
	conn, resp, err := websocket.DefaultDialer.Dial(url, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	return conn
}

func TestServiceHandoffPageAndViewer(t *testing.T) {
	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	handler := svc.Handler()
	httpServer := httptest.NewServer(handler)
	defer httpServer.Close()

	token := testToken(1)
	decisions := make(chan bool, 1)
	handoffURL, err := svc.Start(context.Background(), StartOptions{
		Token:        token,
		Kind:         KindPayment,
		Service:      "Example <Cinema>",
		Summary:      "Example Film, 18:45",
		Amount:       "17.00",
		Currency:     "EUR",
		TargetURL:    "https://shop.example.test/checkout",
		AllowedHosts: []string{"shop.example.test"},
		BaseURL:      httpServer.URL,
		Timeout:      30 * time.Second,
		OnDecision:   func(ok bool) { decisions <- ok },
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if handoffURL != httpServer.URL+HandoffPathPrefix+token {
		t.Fatalf("handoffURL = %q", handoffURL)
	}
	if launcher.opts.URL != "https://shop.example.test/checkout" {
		t.Fatalf("launch target = %q", launcher.opts.URL)
	}

	resp, err := http.Get(handoffURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Security-Policy"); !strings.Contains(got, "default-src 'none'") {
		t.Fatalf("missing CSP: %q", got)
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("missing no-store: %q", got)
	}
	html := string(body)
	if !strings.Contains(html, "Example &lt;Cinema&gt;") {
		t.Fatalf("page did not escape service: %q", html)
	}
	if !strings.Contains(html, "Example Film, 18:45") || !strings.Contains(html, "17.00 EUR") {
		t.Fatalf("page missing summary/amount")
	}
	for _, marker := range []string{
		`class="pc-frame"`,
		`class="pc-head"`,
		`class="pc-eyebrow"`,
		`class="pc-title title"`,
		`--pc-bg:#fbfbf8`,
		`prefers-color-scheme: dark`,
		`class="pc-btn pc-btn--primary" id="paid"`,
		`class="pc-btn pc-btn--danger" id="cancel"`,
		`class="pc-btn__arrow"`,
		`I paid`,
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("page missing design marker %q", marker)
		}
	}

	// Second page for an unknown token is 404.
	notFound, err := http.Get(httpServer.URL + HandoffPathPrefix + testToken(9))
	if err != nil {
		t.Fatal(err)
	}
	_ = notFound.Body.Close()
	if notFound.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown token status = %d", notFound.StatusCode)
	}

	// Connect the live viewer.
	wsURL := "ws" + strings.TrimPrefix(handoffURL, "http") + "/ws"
	conn := dialTestWebSocket(t, wsURL)
	defer conn.Close()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var gotURL string
	for i := 0; i < 2; i++ {
		var msg []byte
		_, msg, err = conn.ReadMessage()
		if err != nil {
			t.Fatalf("read initial URL: %v", err)
		}
		if strings.HasPrefix(string(msg), "{") {
			var event struct {
				T    string `json:"t"`
				URL  string `json:"url"`
				Data string `json:"data"`
			}
			if json.Unmarshal(msg, &event) == nil && event.T == "url" {
				gotURL = event.URL
				break
			}
		}
	}
	if gotURL != "https://shop.example.test/checkout" {
		t.Fatalf("initial URL event = %q", gotURL)
	}

	// A frame arrives as binary.
	launcher.browser.frameCh <- []byte{0xff, 0xd8, 0x01}
	msgType, frame, err := conn.ReadMessage()
	if err != nil {
		t.Fatalf("read frame: %v", err)
	}
	if msgType != websocket.BinaryMessage || len(frame) != 3 || frame[0] != 0xff || frame[1] != 0xd8 {
		t.Fatalf("frame = (%d, %v)", msgType, frame)
	}

	// Input messages reach the fake browser.
	if err = conn.WriteJSON(map[string]any{"t": "m", "a": "down", "x": 12, "y": 34, "b": "left", "c": 1}); err != nil {
		t.Fatal(err)
	}
	if err = conn.WriteJSON(map[string]any{"t": "text", "text": "4242"}); err != nil {
		t.Fatal(err)
	}
	if err = conn.WriteJSON(map[string]any{"t": "key", "key": "Enter"}); err != nil {
		t.Fatal(err)
	}
	if err = conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-decisions:
		if !ok {
			t.Fatal("confirm resolved as false")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("confirm was not delivered")
	}
	// Give the viewer read loop a moment to handle earlier messages.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		launcher.browser.mu.Lock()
		gotText := len(launcher.browser.texts) == 1
		gotKey := len(launcher.browser.keys) == 1
		launcher.browser.mu.Unlock()
		if gotText && gotKey {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	launcher.browser.mu.Lock()
	if len(launcher.browser.mouse) != 1 || launcher.browser.texts[0] != "4242" || launcher.browser.keys[0] != "Enter" {
		t.Fatalf(
			"browser inputs = mouse %+v texts %v keys %v",
			launcher.browser.mouse,
			launcher.browser.texts,
			launcher.browser.keys,
		)
	}
	launcher.browser.mu.Unlock()

	svc.Close(token)
	select {
	case <-launcher.browser.closed:
	case <-time.After(time.Second):
		t.Fatal("browser was not closed with session")
	}
	afterClose, err := http.Get(handoffURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = afterClose.Body.Close()
	if afterClose.StatusCode != http.StatusNotFound {
		t.Fatalf("closed session status = %d, want 404", afterClose.StatusCode)
	}
}

func TestServiceResolveTriggersDecisionOnce(t *testing.T) {
	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	defer svc.CloseAll()
	token := testToken(70)
	decisions := make(chan bool, 2)
	if _, err := svc.Start(context.Background(), StartOptions{
		Token:        token,
		Kind:         KindOther,
		Service:      "Shop",
		Summary:      "Complete the step",
		TargetURL:    "https://shop.example.test/checkout",
		AllowedHosts: []string{"shop.example.test"},
		BaseURL:      "http://localhost:18790",
		Timeout:      30 * time.Second,
		OnDecision:   func(ok bool) { decisions <- ok },
	}); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if !svc.Resolve(token, true) {
		t.Fatal("Resolve() returned false for active session")
	}
	select {
	case ok := <-decisions:
		if !ok {
			t.Fatal("Resolve(confirmed) delivered false")
		}
	case <-time.After(time.Second):
		t.Fatal("Resolve(confirmed) did not call OnDecision")
	}
	// A second resolution is ignored: the session decides once.
	_ = svc.Resolve(token, false)
	select {
	case ok := <-decisions:
		t.Fatalf("second Resolve delivered unexpected decision %v", ok)
	case <-time.After(50 * time.Millisecond):
	}
	if svc.Resolve("not-a-token", true) {
		t.Fatal("Resolve() accepted a malformed token")
	}
	if svc.Resolve(testToken(71), true) {
		t.Fatal("Resolve() accepted an unknown token")
	}
}

func TestServiceRejectsConcurrentSessionsAndBadTokens(t *testing.T) {
	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	base := StartOptions{
		Kind: KindOther, Service: "M", Summary: "S", Amount: "1.00", Currency: "EUR",
		TargetURL:    "https://shop.example.test/checkout",
		AllowedHosts: []string{"shop.example.test"},
		BaseURL:      "http://localhost:18790",
		Timeout:      30 * time.Second,
		MaxSessions:  2,
	}
	for i, token := range []string{testToken(10), testToken(20)} {
		opts := base
		opts.Token = token
		if _, err := svc.Start(context.Background(), opts); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	third := base
	third.Token = testToken(30)
	if _, err := svc.Start(context.Background(), third); err == nil {
		t.Fatal("expected max session rejection")
	}
	svc.Close(testToken(10))
	third.Token = testToken(31)
	if _, err := svc.Start(context.Background(), third); err != nil {
		t.Fatalf("start after close: %v", err)
	}
	svc.CloseAll()

	bad := base
	bad.Token = "not-a-token"
	if _, err := svc.Start(context.Background(), bad); err == nil {
		t.Fatal("accepted malformed token")
	}
	bad.Token = testToken(40)
	bad.BaseURL = "http://user:pass@localhost:1"
	if _, err := svc.Start(context.Background(), bad); err == nil {
		t.Fatal("accepted base URL with credentials")
	}
	bad.BaseURL = "http://localhost:18790"
	bad.TargetURL = "http://example.com/checkout"
	if _, err := svc.Start(context.Background(), bad); err == nil {
		t.Fatal("accepted non-loopback HTTP target")
	}
}

func TestServiceExpiredSessionIsUnavailable(t *testing.T) {
	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	token := testToken(50)
	_, err := svc.Start(context.Background(), StartOptions{
		Token: token, Kind: KindOther, Service: "M", Summary: "S", Amount: "1.00", Currency: "EUR",
		TargetURL:    "https://shop.example.test/checkout",
		AllowedHosts: []string{"shop.example.test"},
		BaseURL:      "http://localhost:18790",
		Timeout:      time.Nanosecond,
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, HandoffPathPrefix+token, nil)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expired session status = %d, want 404", rec.Code)
	}
	svc.CloseAll()
}

func TestValidateTargetURL(t *testing.T) {
	allowed := []string{"cinema.example.test", "127.0.0.1", "localhost"}
	valid := []string{
		"https://cinema.example.test/checkout",
		"https://sub.cinema.example.test/pay",
		"http://127.0.0.1:8080/pay",
		"http://localhost:8080/pay",
	}
	for _, raw := range valid {
		if _, err := ValidateTargetURL(raw, allowed); err != nil {
			t.Errorf("ValidateTargetURL(%q) error = %v", raw, err)
		}
	}
	invalid := []string{
		"",
		"http://cinema.example.test/checkout",
		"http://192.168.1.2/pay",
		"javascript:alert(1)",
		"https://user:pass@cinema.example.test/checkout",
		"https://cinema.example.test/checkout with space",
		"https://cinema.example.test\\@evil.test/checkout",
		"https://evil.test/pay",
		"https://notcinema.example.test/pay",
	}
	for _, raw := range invalid {
		if _, err := ValidateTargetURL(raw, allowed); err == nil {
			t.Errorf("ValidateTargetURL(%q) accepted invalid URL", raw)
		}
	}
}

func TestValidateTargetURLFailsClosed(t *testing.T) {
	// No allowlist means no handoff, not "any host".
	for _, allowed := range [][]string{nil, {}, {" ", ""}} {
		if _, err := ValidateTargetURL("https://cinema.example.test/pay", allowed); err == nil {
			t.Errorf("ValidateTargetURL accepted a URL with allowlist %q", allowed)
		}
	}
	// Loopback HTTP exposes local services (including the agent browser's own
	// CDP port) through the public link, so it must be listed by name.
	if _, err := ValidateTargetURL("http://127.0.0.1:9222/", []string{"cinema.example.test"}); err == nil {
		t.Error("loopback http accepted without being listed")
	}
	if _, err := ValidateTargetURL("http://127.0.0.1:9222/", []string{AllowAnyHost}); err == nil {
		t.Error("wildcard allowed plain-http loopback")
	}
	if _, err := ValidateTargetURL("https://anything.example.test/pay", []string{AllowAnyHost}); err != nil {
		t.Errorf("wildcard rejected an https host: %v", err)
	}
	if _, err := ValidateTargetURL("http://127.0.0.1:8080/", []string{"127.0.0.1"}); err != nil {
		t.Errorf("listed loopback http rejected: %v", err)
	}
}

func TestLoopbackWSURL(t *testing.T) {
	if _, ok := loopbackWSURL("ws://127.0.0.1:9222/devtools/page/1"); !ok {
		t.Fatal("loopback ws URL rejected")
	}
	for _, raw := range []string{"ws://example.com/devtools/page/1", "http://127.0.0.1:9222", ""} {
		if _, ok := loopbackWSURL(raw); ok {
			t.Fatalf("non-loopback/non-ws %q accepted", raw)
		}
	}
}

func TestReadSourceStateCopiesCookiesAndStorage(t *testing.T) {
	var wsURL string
	sourceURL := "https://shop.example.test/checkout/session-9"
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]sourcePageTarget{{
			Type:                 "page",
			URL:                  sourceURL,
			WebSocketDebuggerURL: wsURL,
		}})
	})
	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/devtools/page/1", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(data, &req); err != nil {
				continue
			}
			var result any
			switch req.Method {
			case "Network.getCookies":
				result = map[string]any{
					"cookies": []map[string]any{{
						"name": "cart", "value": "abc", "domain": "shop.example.test",
						"path": "/", "secure": true, "httpOnly": true, "size": 12, "session": true,
					}},
				}
			case "Runtime.evaluate":
				payload, _ := json.Marshal(sourceStorageState{
					Origin: "https://shop.example.test",
					LS:     map[string]string{"cartId": "c-1"},
					SS:     map[string]string{"step": "2"},
				})
				result = map[string]any{"result": map[string]any{"type": "string", "value": string(payload)}}
			default:
				result = map[string]any{}
			}
			_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": result})
		}
	})
	wsURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/page/1"

	state, err := ReadSourceState(context.Background(), server.URL)
	if err != nil {
		t.Fatalf("ReadSourceState() error = %v", err)
	}
	if state.URL != sourceURL {
		t.Fatalf("URL = %q", state.URL)
	}
	if len(state.Cookies) != 1 {
		t.Fatalf("cookies = %d, want 1", len(state.Cookies))
	}
	var cookie map[string]any
	if err := json.Unmarshal(state.Cookies[0], &cookie); err != nil {
		t.Fatal(err)
	}
	if cookie["name"] != "cart" || cookie["value"] != "abc" {
		t.Fatalf("cookie = %#v", cookie)
	}
	if _, leaked := cookie["size"]; leaked {
		t.Fatalf("cookie response fields were not filtered: %#v", cookie)
	}
	if !strings.Contains(state.StorageScript, "cartId") || !strings.Contains(state.StorageScript, "c-1") {
		t.Fatalf("storage script missing localStorage: %q", state.StorageScript)
	}
	if !strings.Contains(state.StorageScript, "sessionStorage") {
		t.Fatalf("storage script missing sessionStorage: %q", state.StorageScript)
	}
}

func TestServiceStartsFromSourceCDPState(t *testing.T) {
	var wsURL string
	sourceURL := "https://shop.example.test/checkout/session-3"
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]sourcePageTarget{{
			Type:                 "page",
			URL:                  sourceURL,
			WebSocketDebuggerURL: wsURL,
		}})
	})
	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/devtools/page/1", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			if err := json.Unmarshal(data, &req); err != nil {
				continue
			}
			result := map[string]any{}
			switch req.Method {
			case "Network.getCookies":
				result["cookies"] = []map[string]any{{
					"name": "cart", "value": "abc", "domain": "shop.example.test",
					"path": "/", "secure": true,
				}}
			case "Runtime.evaluate":
				payload, _ := json.Marshal(sourceStorageState{
					Origin: "https://shop.example.test",
					LS:     map[string]string{"cartId": "c-3"},
				})
				result["result"] = map[string]any{"type": "string", "value": string(payload)}
			}
			_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": result})
		}
	})
	wsURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/page/1"

	launcher := &fakeLauncher{}
	svc := NewService(WithLauncher(launcher))
	token := testToken(60)
	_, err := svc.Start(context.Background(), StartOptions{
		Token: token, Kind: KindOther, Service: "M", Summary: "S", Amount: "1.00", Currency: "EUR",
		TargetURL:         "https://ignored.example/wrong",
		SourceCDPEndpoint: server.URL,
		AllowedHosts:      []string{"shop.example.test"},
		BaseURL:           "http://localhost:18790",
		Timeout:           30 * time.Second,
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer svc.CloseAll()
	if launcher.opts.URL != sourceURL {
		t.Fatalf("launched URL = %q, want %q", launcher.opts.URL, sourceURL)
	}
	if len(launcher.opts.Cookies) != 1 {
		t.Fatalf("launched cookies = %d, want 1", len(launcher.opts.Cookies))
	}
	if !strings.Contains(launcher.opts.StorageScript, "cartId") {
		t.Fatalf("storage script = %q", launcher.opts.StorageScript)
	}
}

func TestServiceSyncsStateBackOnConfirm(t *testing.T) {
	var wsURL string
	sourceURL := "https://shop.example.test/checkout/session-9"
	var mu sync.Mutex
	var setCookies []json.RawMessage
	var evalExprs []string
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]sourcePageTarget{{
			Type:                 "page",
			URL:                  sourceURL,
			WebSocketDebuggerURL: wsURL,
		}})
	})
	upgrader := websocket.Upgrader{}
	mux.HandleFunc("/devtools/page/1", func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req struct {
				ID     int64           `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			if err := json.Unmarshal(data, &req); err != nil {
				continue
			}
			mu.Lock()
			result := map[string]any{}
			switch req.Method {
			case "Network.setCookie":
				setCookies = append(setCookies, req.Params)
				result["success"] = true
			case "Runtime.evaluate":
				var p struct {
					Expression string `json:"expression"`
				}
				_ = json.Unmarshal(req.Params, &p)
				evalExprs = append(evalExprs, p.Expression)
				result["result"] = map[string]any{"type": "string", "value": storageApplied}
			}
			mu.Unlock()
			_ = conn.WriteJSON(map[string]any{"id": req.ID, "result": result})
		}
	})
	wsURL = "ws" + strings.TrimPrefix(server.URL, "http") + "/devtools/page/1"

	browser := newFakeHandoffBrowser()
	browser.exportedState = &SourceState{
		Cookies: []json.RawMessage{
			json.RawMessage(
				`{"name":"session","value":"fresh","domain":"shop.example.test","path":"/","secure":true,"httpOnly":true}`,
			),
		},
		StorageScript: buildStorageScript(sourceStorageState{
			Origin: "https://shop.example.test",
			LS:     map[string]string{"auth": "yes"},
		}),
	}
	launcher := &fakeLauncher{browser: browser}
	svc := NewService(WithLauncher(launcher))
	handlerServer := httptest.NewServer(svc.Handler())
	defer handlerServer.Close()

	token := testToken(61)
	decisions := make(chan bool, 1)
	handoffURL, err := svc.Start(context.Background(), StartOptions{
		Token:             token,
		Kind:              KindLogin,
		Service:           "Shop",
		Summary:           "Sign in",
		SourceCDPEndpoint: server.URL,
		AllowedHosts:      []string{"shop.example.test"},
		BaseURL:           handlerServer.URL,
		Timeout:           30 * time.Second,
		OnDecision:        func(ok bool) { decisions <- ok },
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer svc.CloseAll()

	viewerURL := "ws" + strings.TrimPrefix(handoffURL, "http") + "/ws"
	conn := dialTestWebSocket(t, viewerURL)
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-decisions:
		if !ok {
			t.Fatal("confirm resolved false")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("confirm not delivered")
	}
	if err := svc.SyncBack(context.Background(), token); err != nil {
		t.Fatalf("SyncBack() error = %v", err)
	}

	browser.mu.Lock()
	exportTarget := browser.exportTarget
	browser.mu.Unlock()
	if exportTarget != sourceURL {
		t.Fatalf("ExportState target = %q, want %q", exportTarget, sourceURL)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(setCookies) != 1 {
		t.Fatalf("synced cookies = %d, want 1", len(setCookies))
	}
	var cookie map[string]any
	if err := json.Unmarshal(setCookies[0], &cookie); err != nil {
		t.Fatal(err)
	}
	if cookie["name"] != "session" || cookie["value"] != "fresh" {
		t.Fatalf("synced cookie = %#v", cookie)
	}
	foundStorage := false
	for _, expr := range evalExprs {
		if strings.Contains(expr, "auth") && strings.Contains(expr, "localStorage.setItem") {
			foundStorage = true
			break
		}
	}
	if !foundStorage {
		t.Fatalf("storage sync script was not evaluated: %v", evalExprs)
	}
}

func TestFilterCookiesForRelatedHost(t *testing.T) {
	raw := []json.RawMessage{
		json.RawMessage(`{"name":"parent","value":"1","domain":".shop.example.test","path":"/","size":12}`),
		json.RawMessage(`{"name":"sub","value":"2","domain":"web.shop.example.test","path":"/","httpOnly":true}`),
		json.RawMessage(`{"name":"bare","value":"3","domain":"shop.example.test","path":"/"}`),
		json.RawMessage(`{"name":"evil","value":"4","domain":"evil-shop.example.test","path":"/"}`),
		json.RawMessage(`{"name":"other","value":"5","domain":"other.test","path":"/"}`),
	}
	got := filterCookiesForRelatedHost(raw, "https://shop.example.test/film/1")
	if len(got) != 3 {
		t.Fatalf("related cookies = %d, want 3: %s", len(got), got)
	}
	names := map[string]bool{}
	for _, item := range got {
		var fields map[string]any
		if err := json.Unmarshal(item, &fields); err != nil {
			t.Fatal(err)
		}
		if _, leaked := fields["size"]; leaked {
			t.Fatalf("cookie kept unsupported field: %#v", fields)
		}
		names[fields["name"].(string)] = true
	}
	for _, want := range []string{"parent", "sub", "bare"} {
		if !names[want] {
			t.Fatalf("missing related cookie %q in %v", want, names)
		}
	}
	subGot := filterCookiesForRelatedHost(raw, "https://www.shop.example.test/film/1")
	subNames := map[string]bool{}
	for _, item := range subGot {
		var fields map[string]any
		if err := json.Unmarshal(item, &fields); err != nil {
			t.Fatal(err)
		}
		subNames[fields["name"].(string)] = true
	}
	if !subNames["parent"] || !subNames["bare"] || subNames["sub"] || subNames["evil"] || subNames["other"] {
		t.Fatalf("www host related cookies = %v", subNames)
	}
}

func TestNormalizeLoopbackEndpoint(t *testing.T) {
	if got, err := normalizeLoopbackEndpoint("127.0.0.1:9222"); err != nil || got != "http://127.0.0.1:9222" {
		t.Fatalf("endpoint = (%q, %v)", got, err)
	}
	for _, raw := range []string{
		"", "http://example.com:9222", "https://127.0.0.1:9222",
		"http://127.0.0.1", "http://user:pass@127.0.0.1:9222",
		"http://127.0.0.1:9222/path", "http://127.0.0.1:9222?x=1",
	} {
		if _, err := normalizeLoopbackEndpoint(raw); err == nil {
			t.Fatalf("accepted invalid endpoint %q", raw)
		}
	}
}

func TestDefaultLauncherRealBrowserHandoff(t *testing.T) {
	if os.Getenv("PICOCLAW_REAL_BROWSER_TEST") != "1" {
		t.Skip("set PICOCLAW_REAL_BROWSER_TEST=1 to run the real Chromium handoff test")
	}
	if _, err := findBrowserBinary(""); err != nil {
		t.Skipf("no browser available: %v", err)
	}

	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<!doctype html><title>pay test</title>
<input id="card" autofocus autocomplete="off">
<script>document.getElementById('card').focus()</script>`)
	}))
	defer pageServer.Close()

	svc := NewService()
	server := httptest.NewServer(svc.Handler())
	defer server.Close()
	token := testToken(77)
	decisions := make(chan bool, 1)
	handoffURL, err := svc.Start(context.Background(), StartOptions{
		Token: token, Kind: KindPayment, Service: "Test", Summary: "Test order", Amount: "1.00", Currency: "EUR",
		TargetURL: pageServer.URL + "/pay", AllowedHosts: []string{"127.0.0.1"}, BaseURL: server.URL,
		Timeout: 20 * time.Second, MaxSessions: 1,
		OnDecision: func(ok bool) { decisions <- ok },
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer svc.Close(token)

	svc.mu.Lock()
	session := svc.sessions[token]
	svc.mu.Unlock()
	if session == nil {
		t.Fatal("session not registered")
	}
	realBrowser, ok := session.browser.(*browserSession)
	if !ok {
		t.Fatalf("browser type = %T", session.browser)
	}

	wsURL := "ws" + strings.TrimPrefix(handoffURL, "http") + "/ws"
	conn := dialTestWebSocket(t, wsURL)
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	sawFrame := false
	for !sawFrame {
		msgType, msg, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for screencast frame: %v", err)
		}
		if msgType == websocket.BinaryMessage && len(msg) > 2 && msg[0] == 0xff && msg[1] == 0xd8 {
			sawFrame = true
		}
	}

	if err := conn.WriteJSON(map[string]any{"t": "text", "text": "4242"}); err != nil {
		t.Fatal(err)
	}
	// The input element is focused by the test page; verify insertText reached it.
	deadline := time.Now().Add(5 * time.Second)
	var got string
	for time.Now().Before(deadline) {
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if err := realBrowser.cdp.Call(context.Background(), "Runtime.evaluate", map[string]any{
			"expression":    "document.getElementById('card').value",
			"returnByValue": true,
		}, &res); err == nil {
			got = res.Result.Value
			if got == "4242" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got != "4242" {
		t.Fatalf("input value = %q, want 4242", got)
	}
	if err := conn.WriteJSON(map[string]any{"t": "key", "key": "Backspace"}); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var res struct {
			Result struct {
				Value string `json:"value"`
			} `json:"result"`
		}
		if err := realBrowser.cdp.Call(context.Background(), "Runtime.evaluate", map[string]any{
			"expression":    "document.getElementById('card').value",
			"returnByValue": true,
		}, &res); err == nil {
			got = res.Result.Value
			if got == "424" {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if got != "424" {
		t.Fatalf("input value after Backspace = %q, want 424", got)
	}

	if err := conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-decisions:
		if !ok {
			t.Fatal("confirm resolved false")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("confirm not delivered")
	}
	svc.Close(token)
	select {
	case <-realBrowser.waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("browser process did not exit after close")
	}
}

// viewerHarness serves a handoff backed by a fake browser and reports the
// user's decisions.
type viewerHarness struct {
	svc       *Service
	launcher  *fakeLauncher
	token     string
	pageURL   string
	wsURL     string
	decisions chan bool
}

func startViewerHarness(t *testing.T, seed byte, opts ...ServiceOption) *viewerHarness {
	t.Helper()
	launcher := &fakeLauncher{}
	svc := NewService(append([]ServiceOption{WithLauncher(launcher)}, opts...)...)
	httpServer := httptest.NewServer(svc.Handler())
	t.Cleanup(func() {
		svc.CloseAll()
		httpServer.Close()
	})
	h := &viewerHarness{svc: svc, launcher: launcher, token: testToken(seed), decisions: make(chan bool, 4)}
	handoffURL, err := svc.Start(context.Background(), StartOptions{
		Token: h.token, Kind: KindOther, Service: "Shop", Summary: "Finish the step",
		TargetURL:    "https://shop.example.test/checkout",
		AllowedHosts: []string{"shop.example.test"},
		BaseURL:      httpServer.URL,
		Timeout:      30 * time.Second,
		OnDecision:   func(ok bool) { h.decisions <- ok },
	})
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	h.pageURL = handoffURL
	h.wsURL = "ws" + strings.TrimPrefix(handoffURL, "http") + "/ws"
	return h
}

// readReceived reads until the server's decision acknowledgement.
func readReceived(t *testing.T, conn *websocket.Conn) (decision string, accepted bool) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		msgType, data, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for decision acknowledgement: %v", err)
		}
		if msgType != websocket.TextMessage {
			continue
		}
		var ack struct {
			T        string `json:"t"`
			D        string `json:"d"`
			Accepted bool   `json:"accepted"`
		}
		if json.Unmarshal(data, &ack) == nil && ack.T == "received" {
			return ack.D, ack.Accepted
		}
	}
}

func TestViewerAcknowledgesDecisionBeforeItRuns(t *testing.T) {
	h := startViewerHarness(t, 80)
	conn := dialTestWebSocket(t, h.wsURL)
	defer conn.Close()

	if err := conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	decision, accepted := readReceived(t, conn)
	if decision != "confirm" || !accepted {
		t.Fatalf("ack = (%q, %v), want (confirm, true)", decision, accepted)
	}
	select {
	case ok := <-h.decisions:
		if !ok {
			t.Fatal("decision = canceled, want confirmed")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("decision was not delivered")
	}
}

func TestViewerReportsAlreadyDecidedHandoff(t *testing.T) {
	h := startViewerHarness(t, 81)
	conn := dialTestWebSocket(t, h.wsURL)
	defer conn.Close()

	// The agent canceled an instant before the user pressed Done.
	if !h.svc.Resolve(h.token, false) {
		t.Fatal("Resolve() reported no active session")
	}
	if ok := <-h.decisions; ok {
		t.Fatal("decision = confirmed, want canceled")
	}
	if err := conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	if _, accepted := readReceived(t, conn); accepted {
		t.Fatal("late confirm was reported as accepted")
	}
	select {
	case ok := <-h.decisions:
		t.Fatalf("late confirm delivered a second decision %v", ok)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestViewerSlotFreedWhenPeerStopsAnswering(t *testing.T) {
	h := startViewerHarness(t, 82, withViewerTiming(20*time.Millisecond, 150*time.Millisecond))
	// This client never reads, so it never answers the server's pings: a phone
	// that went to the background or a proxy that silently dropped the stream.
	dead := dialTestWebSocket(t, h.wsURL)
	defer dead.Close()

	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, resp, err := websocket.DefaultDialer.Dial(h.wsURL, nil)
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		if err == nil {
			_ = conn.Close()
			return
		}
		if resp == nil || resp.StatusCode != http.StatusConflict {
			t.Fatalf("reconnect error = %v (response %v), want 409 until the old viewer is dropped", err, resp)
		}
		if time.Now().After(deadline) {
			t.Fatal("dead viewer never released the viewer slot")
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestViewerSurvivesIsolatedInputFailures(t *testing.T) {
	h := startViewerHarness(t, 83)
	conn := dialTestWebSocket(t, h.wsURL)
	defer conn.Close()
	browser := h.launcher.browser
	browser.mu.Lock()
	browser.mouseFailures = viewerMaxInputFailures - 1
	browser.mu.Unlock()

	for i := 0; i < viewerMaxInputFailures; i++ {
		if err := conn.WriteJSON(map[string]any{"t": "m", "a": "move", "x": 1, "y": 1}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.WriteJSON(map[string]any{"t": "confirm"}); err != nil {
		t.Fatal(err)
	}
	if _, accepted := readReceived(t, conn); !accepted {
		t.Fatal("viewer was closed by transient input failures")
	}
}

func TestViewerClosesAfterRepeatedInputFailures(t *testing.T) {
	h := startViewerHarness(t, 84)
	conn := dialTestWebSocket(t, h.wsURL)
	defer conn.Close()
	browser := h.launcher.browser
	browser.mu.Lock()
	browser.mouseFailures = 100
	browser.mu.Unlock()

	for i := 0; i < viewerMaxInputFailures; i++ {
		if err := conn.WriteJSON(map[string]any{"t": "m", "a": "move", "x": 1, "y": 1}); err != nil {
			t.Fatal(err)
		}
	}
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if websocket.IsCloseError(err, websocket.CloseAbnormalClosure, websocket.CloseNormalClosure) ||
				errors.Is(err, io.EOF) || strings.Contains(err.Error(), "close") {
				return
			}
			t.Fatalf("read error = %v, want the viewer to be closed", err)
		}
	}
}

// The errors reach the model and the operator. This is a standalone server
// configured by flags, so they must name flags, not config keys that do not
// exist here.
func TestErrorMessagesNameFlagsNotConfigKeys(t *testing.T) {
	svc := NewService(WithLauncher(&fakeLauncher{}))
	_, noSource := svc.Start(context.Background(), StartOptions{
		Token: testToken(95), Kind: KindOther, Service: "S", Summary: "S",
		AllowedHosts: []string{"shop.example.test"}, BaseURL: "http://localhost:18790", Timeout: time.Second,
	})
	_, emptyEndpoint := normalizeLoopbackEndpoint("")
	_, remoteEndpoint := normalizeLoopbackEndpoint("http://example.com:9222")
	_, missingBrowser := findBrowserBinary("/nonexistent/chrome")
	_, hostDenied := ValidateTargetURL("https://x.example.test/", []string{"y.example.test"})
	_, noAllowlist := ValidateTargetURL("https://x.example.test/", nil)

	for name, tc := range map[string]struct {
		err  error
		flag string
	}{
		"no page source":   {noSource, "--source-cdp"},
		"empty endpoint":   {emptyEndpoint, "--source-cdp"},
		"remote endpoint":  {remoteEndpoint, "--source-cdp"},
		"missing browser":  {missingBrowser, "--browser-path"},
		"host not allowed": {hostDenied, "--allowed-hosts"},
		"no allowed hosts": {noAllowlist, "--allowed-hosts"},
	} {
		if tc.err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		msg := tc.err.Error()
		if !strings.Contains(msg, tc.flag) {
			t.Errorf("%s: %q does not name %s", name, msg, tc.flag)
		}
		for _, stale := range []string{"tools.browser_handoff", "source_cdp_endpoint", "browser_path", "allowed_hosts"} {
			if strings.Contains(msg, stale) {
				t.Errorf("%s: %q mentions the nonexistent config key %s", name, msg, stale)
			}
		}
	}
}

func TestViewerOriginCheck(t *testing.T) {
	const publicOrigin = "https://handoff.example.test"
	for _, tc := range []struct {
		name   string
		opts   []ServiceOption
		origin string
		want   bool
	}{
		{"no origin header", nil, "", true},
		{"same host", nil, "SELF", true},
		{"foreign page", nil, "https://evil.example.test", false},
		// A proxy that rewrites Host: the browser's Origin is the public origin,
		// the request's Host is the upstream address.
		{"public origin behind a host-rewriting proxy", []ServiceOption{WithPublicURL(publicOrigin)}, publicOrigin, true},
		{"public origin without the option", nil, publicOrigin, false},
		{"foreign page with a public url set", []ServiceOption{WithPublicURL(publicOrigin)}, "https://evil.example.test", false},
		{"public host on another port", []ServiceOption{WithPublicURL(publicOrigin)}, "https://handoff.example.test:8443", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startViewerHarness(t, 96, tc.opts...)
			header := http.Header{}
			switch tc.origin {
			case "":
			case "SELF":
				self, _ := url.Parse(h.wsURL)
				header.Set("Origin", "http://"+self.Host)
			default:
				header.Set("Origin", tc.origin)
			}
			conn, resp, err := websocket.DefaultDialer.Dial(h.wsURL, header)
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err == nil {
				_ = conn.Close()
			}
			if (err == nil) != tc.want {
				t.Fatalf("origin %q accepted = %v, want %v (err %v)", tc.origin, err == nil, tc.want, err)
			}
			if err != nil && (resp == nil || resp.StatusCode != http.StatusForbidden) {
				t.Fatalf("rejected with %v, want 403", resp)
			}
		})
	}
}
