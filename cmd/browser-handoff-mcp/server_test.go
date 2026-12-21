package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/handoff"
)

type fakeController struct {
	mu           sync.Mutex
	startErr     error
	syncErr      error
	startOpts    []handoff.StartOptions
	decisions    map[string]func(bool)
	active       map[string]bool
	resolveCalls []fakeResolveCall
	syncCalls    []string
	closed       []string

	// syncGate, when set, holds SyncBack until it is closed; syncEntered is
	// closed as soon as SyncBack starts.
	syncGate    chan struct{}
	syncEntered chan struct{}
}

type fakeResolveCall struct {
	token     string
	confirmed bool
}

func newFakeController() *fakeController {
	return &fakeController{
		decisions: make(map[string]func(bool)),
		active:    make(map[string]bool),
	}
}

func (f *fakeController) Start(_ context.Context, opts handoff.StartOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return "", f.startErr
	}
	f.startOpts = append(f.startOpts, opts)
	f.decisions[opts.Token] = opts.OnDecision
	f.active[opts.Token] = true
	return strings.TrimRight(opts.BaseURL, "/") + handoff.HandoffPathPrefix + opts.Token, nil
}

func (f *fakeController) SyncBack(_ context.Context, token string) error {
	f.mu.Lock()
	f.syncCalls = append(f.syncCalls, token)
	gate, entered, err := f.syncGate, f.syncEntered, f.syncErr
	f.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if gate != nil {
		<-gate
	}
	return err
}

func (f *fakeController) Resolve(token string, confirmed bool) bool {
	f.mu.Lock()
	callback := f.decisions[token]
	active := f.active[token]
	f.resolveCalls = append(f.resolveCalls, fakeResolveCall{token: token, confirmed: confirmed})
	if active && callback != nil {
		delete(f.decisions, token)
	}
	f.mu.Unlock()
	if !active || callback == nil {
		return false
	}
	callback(confirmed)
	return true
}

func (f *fakeController) pageDecision(token string, confirmed bool) bool {
	return f.Resolve(token, confirmed)
}

func (f *fakeController) Close(token string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, token)
	delete(f.active, token)
}

func (f *fakeController) CloseAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = make(map[string]bool)
	f.decisions = make(map[string]func(bool))
}

func (f *fakeController) lastStart(t *testing.T) handoff.StartOptions {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.startOpts) == 0 {
		t.Fatal("no Start call recorded")
	}
	return f.startOpts[len(f.startOpts)-1]
}

func (f *fakeController) snapshotCalls() (syncCalls, closed []string, resolveCalls []fakeResolveCall) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append(
			[]string(nil),
			f.syncCalls...), append(
			[]string(nil),
			f.closed...), append(
			[]fakeResolveCall(nil),
			f.resolveCalls...)
}

const testBaseURL = "http://127.0.0.1:18791"

func testToolServer(cfg serverConfig) (*handoffToolServer, *fakeController) {
	fake := newFakeController()
	return newHandoffToolServer(fake, cfg, func() (string, error) { return testBaseURL, nil }, nil), fake
}

func defaultTestConfig() serverConfig {
	return serverConfig{
		SourceCDPEndpoint: "http://127.0.0.1:19222",
		Timeout:           30 * time.Second,
		MaxSessions:       2,
	}
}

func TestToolStartReturnsActionAndURL(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	out, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind:         "login",
		Service:      "Example Cinema",
		Summary:      "Sign in to finish the order",
		Instructions: "Complete sign-in in the isolated view",
		PageURL:      "https://ignored.example.test/home",
	})
	if err != nil {
		t.Fatalf("executeTool() error = %v", err)
	}
	if out.Action != actionForwardURL || out.Status != statusPending {
		t.Fatalf("output action/status = %q/%q", out.Action, out.Status)
	}
	if len(out.HandoffID) != 32 {
		t.Fatalf("handoff_id length = %d", len(out.HandoffID))
	}
	if _, decodeErr := hex.DecodeString(out.HandoffID); decodeErr != nil {
		t.Fatalf("handoff_id is not hex: %v", decodeErr)
	}
	wantURL := testBaseURL + handoff.HandoffPathPrefix + out.HandoffID
	if out.URL != wantURL {
		t.Fatalf("url = %q, want %q", out.URL, wantURL)
	}
	if out.Kind != handoff.KindLogin || out.Service != "Example Cinema" {
		t.Fatalf("output fields = %+v", out)
	}
	expires, err := time.Parse(time.RFC3339, out.ExpiresAt)
	if err != nil || !expires.After(time.Now()) {
		t.Fatalf("expires_at = %q, err = %v", out.ExpiresAt, err)
	}
	if out.Message == "" {
		t.Fatal("start message is empty")
	}

	opts := fake.lastStart(t)
	if opts.Token != out.HandoffID {
		t.Fatalf("token = %q, want %q", opts.Token, out.HandoffID)
	}
	if opts.TargetURL != "" {
		t.Fatalf("TargetURL = %q, want empty when source CDP is configured", opts.TargetURL)
	}
	if opts.SourceCDPEndpoint != "http://127.0.0.1:19222" || opts.BaseURL != testBaseURL {
		t.Fatalf("endpoints = source %q base %q", opts.SourceCDPEndpoint, opts.BaseURL)
	}
	if opts.Service != "Example Cinema" || opts.Summary != "Sign in to finish the order" {
		t.Fatalf("start fields = %+v", opts)
	}
	if opts.Instructions != "Complete sign-in in the isolated view" {
		t.Fatalf("instructions = %q", opts.Instructions)
	}
	if opts.Timeout != 30*time.Second || opts.MaxSessions != 2 {
		t.Fatalf("limits = timeout %v max %d", opts.Timeout, opts.MaxSessions)
	}
	if opts.OnDecision == nil {
		t.Fatal("OnDecision callback is nil")
	}

	statusOut, err := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: out.HandoffID})
	if err != nil {
		t.Fatalf("status error = %v", err)
	}
	if statusOut.Action != actionWait || statusOut.Status != statusPending {
		t.Fatalf("status output = %+v", statusOut)
	}
}

func TestToolStartValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		cfg     serverConfig
		input   toolInput
		wantSub string
	}{
		{
			name:    "missing kind",
			cfg:     defaultTestConfig(),
			input:   toolInput{Service: "Example", Summary: "Summary"},
			wantSub: "kind",
		},
		{
			name:    "invalid kind",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "unknown", Service: "Example", Summary: "Summary"},
			wantSub: "kind",
		},
		{
			name:    "missing service",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "login", Summary: "Summary"},
			wantSub: "service",
		},
		{
			name:    "missing summary",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "login", Service: "Example"},
			wantSub: "summary",
		},
		{
			name:    "payment missing amount",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "payment", Service: "Example", Summary: "Pay"},
			wantSub: "amount",
		},
		{
			name:    "amount without currency",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "login", Service: "Example", Summary: "Sign in", Amount: "17.00"},
			wantSub: "currency",
		},
		{
			name:    "invalid amount",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "payment", Service: "Example", Summary: "Pay", Amount: "abc", Currency: "EUR"},
			wantSub: "amount",
		},
		{
			name:    "invalid currency",
			cfg:     defaultTestConfig(),
			input:   toolInput{Kind: "payment", Service: "Example", Summary: "Pay", Amount: "17.00", Currency: "EURO"},
			wantSub: "currency",
		},
		{
			name:    "missing page url without source cdp",
			cfg:     serverConfig{Timeout: 30 * time.Second, MaxSessions: 2},
			input:   toolInput{Kind: "login", Service: "Example", Summary: "Sign in"},
			wantSub: "page_url",
		},
		{
			name: "invalid page url without source cdp",
			cfg:  serverConfig{Timeout: 30 * time.Second, MaxSessions: 2},
			input: toolInput{
				Kind:    "login",
				Service: "Example",
				Summary: "Sign in",
				PageURL: "http://example.test/path",
			},
			wantSub: "page_url",
		},
		{
			name: "host not allowed",
			cfg: serverConfig{
				AllowedHosts: []string{"cinema.example.test"},
				Timeout:      30 * time.Second,
				MaxSessions:  2,
			},
			input: toolInput{
				Kind:    "login",
				Service: "Example",
				Summary: "Sign in",
				PageURL: "https://other.example.test/path",
			},
			wantSub: "page_url",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			toolSrv, _ := testToolServer(tc.cfg)
			if _, err := toolSrv.executeTool(
				context.Background(),
				tc.input,
			); err == nil ||
				!strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantSub)
			}
		})
	}
}

func TestToolStartUsesPageURLWithoutSourceCDP(t *testing.T) {
	t.Parallel()
	cfg := serverConfig{
		AllowedHosts: []string{"cinema.example.test"},
		BrowserArgs:  []string{"--no-sandbox", "--disable-gpu"},
		Timeout:      30 * time.Second,
		MaxSessions:  1,
	}
	toolSrv, fake := testToolServer(cfg)
	out, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind:    "consent",
		Service: "Example",
		Summary: "Accept terms",
		PageURL: "https://cinema.example.test/consent?step=2",
	})
	if err != nil {
		t.Fatalf("executeTool() error = %v", err)
	}
	opts := fake.lastStart(t)
	if opts.TargetURL != "https://cinema.example.test/consent?step=2" {
		t.Fatalf("TargetURL = %q", opts.TargetURL)
	}
	if opts.SourceCDPEndpoint != "" {
		t.Fatalf("SourceCDPEndpoint = %q, want empty", opts.SourceCDPEndpoint)
	}
	if len(opts.AllowedHosts) != 1 || opts.AllowedHosts[0] != "cinema.example.test" {
		t.Fatalf("AllowedHosts = %v", opts.AllowedHosts)
	}
	if len(opts.BrowserArgs) != 2 || opts.BrowserArgs[0] != "--no-sandbox" || opts.BrowserArgs[1] != "--disable-gpu" {
		t.Fatalf("BrowserArgs = %v", opts.BrowserArgs)
	}
	if out.Kind != handoff.KindConsent {
		t.Fatalf("kind = %q", out.Kind)
	}
}

func TestToolStartPropagatesControllerError(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	fake.startErr = errors.New("source browser unavailable")
	if _, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example", Summary: "Sign in",
	}); err == nil || !strings.Contains(err.Error(), "source browser unavailable") {
		t.Fatalf("error = %v", err)
	}
}

func TestToolUnknownActionAndMissingID(t *testing.T) {
	t.Parallel()
	toolSrv, _ := testToolServer(defaultTestConfig())
	if _, err := toolSrv.executeTool(
		context.Background(),
		toolInput{Action: "bogus"},
	); err == nil ||
		!strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("unknown action error = %v", err)
	}
	for _, action := range []string{"status", "cancel"} {
		if _, err := toolSrv.executeTool(
			context.Background(),
			toolInput{Action: action},
		); err == nil ||
			!strings.Contains(err.Error(), "handoff_id") {
			t.Fatalf("%s missing id error = %v", action, err)
		}
		if _, err := toolSrv.executeTool(
			context.Background(),
			toolInput{Action: action, HandoffID: "does-not-exist"},
		); err == nil ||
			!strings.Contains(err.Error(), "unknown handoff_id") {
			t.Fatalf("%s unknown id error = %v", action, err)
		}
	}
}

func TestPageDecisionConfirmsSyncsAndCloses(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	if !fake.pageDecision(start.HandoffID, true) {
		t.Fatal("page confirm was not delivered")
	}
	syncCalls, closed, resolveCalls := fake.snapshotCalls()
	if len(syncCalls) != 1 || syncCalls[0] != start.HandoffID {
		t.Fatalf("syncCalls = %v", syncCalls)
	}
	if len(closed) != 1 || closed[0] != start.HandoffID {
		t.Fatalf("closed = %v", closed)
	}
	if len(resolveCalls) != 1 || !resolveCalls[0].confirmed {
		t.Fatalf("resolveCalls = %+v", resolveCalls)
	}
	statusOut, err := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
	if err != nil {
		t.Fatalf("status error = %v", err)
	}
	if statusOut.Status != statusConfirmed || statusOut.Action != actionContinue {
		t.Fatalf("status output = %+v", statusOut)
	}
	syncCalls, closed, _ = fake.snapshotCalls()
	if len(syncCalls) != 1 || len(closed) != 1 {
		t.Fatalf("status changed calls: sync=%v closed=%v", syncCalls, closed)
	}
}

// Confirmation must come from a human pressing the page button. The model holds
// the handoff_id, so a tool action that confirmed would let it attest for the
// user.
func TestToolCannotConfirm(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "payment", Service: "Example Cinema", Summary: "Pay 17.00 EUR", Amount: "17.00", Currency: "EUR",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	_, err = toolSrv.executeTool(context.Background(), toolInput{Action: "confirm", HandoffID: start.HandoffID})
	if err == nil || !strings.Contains(err.Error(), "unknown action") {
		t.Fatalf("confirm error = %v, want unknown action", err)
	}
	if !strings.Contains(toolDescription, "Only the user can confirm") {
		t.Fatalf("tool description does not say confirmation is user-only: %q", toolDescription)
	}
	syncCalls, closed, resolveCalls := fake.snapshotCalls()
	if len(syncCalls) != 0 || len(closed) != 0 || len(resolveCalls) != 0 {
		t.Fatalf("confirm attempt had effects: sync=%v closed=%v resolve=%+v", syncCalls, closed, resolveCalls)
	}
	status, err := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
	if err != nil || status.Status != statusPending {
		t.Fatalf("status = %+v, %v; want pending", status, err)
	}
}

func TestPageDecisionCancelDoesNotSync(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "payment", Service: "Example Cinema", Summary: "Pay 17.00 EUR", Amount: "17.00", Currency: "EUR",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	if !fake.pageDecision(start.HandoffID, false) {
		t.Fatal("page cancel was not delivered")
	}
	syncCalls, closed, _ := fake.snapshotCalls()
	if len(syncCalls) != 0 {
		t.Fatalf("cancel synced state: %v", syncCalls)
	}
	if len(closed) != 1 || closed[0] != start.HandoffID {
		t.Fatalf("closed = %v", closed)
	}
	statusOut, err := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
	if err != nil {
		t.Fatalf("status error = %v", err)
	}
	if statusOut.Status != statusCanceled || statusOut.Action != actionStop {
		t.Fatalf("status output = %+v", statusOut)
	}
}

func TestToolCancelAction(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	if !fake.pageDecision(start.HandoffID, true) {
		t.Fatal("page confirm was not delivered")
	}
	// Canceling after the user confirmed keeps the confirmed status.
	cancelAfterConfirm, err := toolSrv.executeTool(
		context.Background(),
		toolInput{Action: "cancel", HandoffID: start.HandoffID},
	)
	if err != nil {
		t.Fatalf("cancel after confirm error = %v", err)
	}
	if cancelAfterConfirm.Status != statusConfirmed || cancelAfterConfirm.Action != actionContinue {
		t.Fatalf("cancel after confirm output = %+v", cancelAfterConfirm)
	}
	if !strings.Contains(cancelAfterConfirm.Message, "already confirmed") {
		t.Fatalf("message = %q", cancelAfterConfirm.Message)
	}

	start2, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Second sign in",
	})
	if err != nil {
		t.Fatalf("second start error = %v", err)
	}
	cancelOut, err := toolSrv.executeTool(
		context.Background(),
		toolInput{Action: "cancel", HandoffID: start2.HandoffID},
	)
	if err != nil {
		t.Fatalf("cancel error = %v", err)
	}
	if cancelOut.Status != statusCanceled || cancelOut.Action != actionStop {
		t.Fatalf("cancel output = %+v", cancelOut)
	}
	syncCalls, closed, _ := fake.snapshotCalls()
	if len(syncCalls) != 1 {
		t.Fatalf("cancel affected sync calls: %v", syncCalls)
	}
	if len(closed) != 2 {
		t.Fatalf("closed = %v", closed)
	}
}

func TestToolCancelMissingSession(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	fake.mu.Lock()
	fake.active[start.HandoffID] = false
	fake.mu.Unlock()
	out, err := toolSrv.executeTool(context.Background(), toolInput{Action: "cancel", HandoffID: start.HandoffID})
	if err != nil {
		t.Fatalf("cancel error = %v", err)
	}
	if out.Status != statusCanceled || out.Action != actionStop {
		t.Fatalf("cancel output = %+v", out)
	}
	syncCalls, closed, _ := fake.snapshotCalls()
	if len(syncCalls) != 0 || len(closed) != 1 {
		t.Fatalf("sync=%v closed=%v", syncCalls, closed)
	}
}

func TestToolHandoffExpires(t *testing.T) {
	t.Parallel()
	cfg := defaultTestConfig()
	cfg.Timeout = 30 * time.Millisecond
	toolSrv, fake := testToolServer(cfg)
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var out toolOutput
	for time.Now().Before(deadline) {
		out, err = toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
		if err != nil {
			t.Fatalf("status error = %v", err)
		}
		if out.Status == statusExpired {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out.Status != statusExpired || out.Action != actionStop {
		t.Fatalf("expired output = %+v", out)
	}
	syncCalls, closed, _ := fake.snapshotCalls()
	if len(syncCalls) != 0 {
		t.Fatalf("expiry synced state: %v", syncCalls)
	}
	if len(closed) != 1 || closed[0] != start.HandoffID {
		t.Fatalf("closed = %v", closed)
	}
}

func TestMCPServerExposesAndCallsTool(t *testing.T) {
	t.Parallel()
	toolSrv, _ := testToolServer(defaultTestConfig())
	mcpServer := newMCPServer(toolSrv)
	ctx := context.Background()

	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := mcpServer.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server Connect() error = %v", err)
	}
	defer serverSession.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client Connect() error = %v", err)
	}
	defer session.Close()

	tools, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools() error = %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != handoffToolName {
		t.Fatalf("tools = %+v", tools.Tools)
	}
	if !strings.Contains(tools.Tools[0].Description, "forward_url") {
		t.Fatalf("tool description missing action guidance: %q", tools.Tools[0].Description)
	}
	rawSchema, err := json.Marshal(tools.Tools[0].InputSchema)
	if err != nil {
		t.Fatalf("marshal input schema: %v", err)
	}
	for _, field := range []string{"action", "handoff_id", "kind", "service", "summary", "page_url"} {
		if !strings.Contains(string(rawSchema), `"`+field+`"`) {
			t.Fatalf("input schema missing %q: %s", field, rawSchema)
		}
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: handoffToolName,
		Arguments: map[string]any{
			"kind":    "login",
			"service": "Example Cinema",
			"summary": "Sign in to continue",
		},
	})
	if err != nil {
		t.Fatalf("CallTool(start) error = %v", err)
	}
	if result.IsError || len(result.Content) != 1 {
		t.Fatalf("CallTool(start) result = %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content type = %T", result.Content[0])
	}
	var out toolOutput
	if unmarshalErr := json.Unmarshal([]byte(text.Text), &out); unmarshalErr != nil {
		t.Fatalf("decode tool output %q: %v", text.Text, unmarshalErr)
	}
	if out.Action != actionForwardURL || out.Status != statusPending || out.URL == "" || out.HandoffID == "" {
		t.Fatalf("tool output = %+v", out)
	}

	badResult, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      handoffToolName,
		Arguments: map[string]any{"action": "start"},
	})
	if err != nil {
		t.Fatalf("CallTool(invalid) protocol error = %v", err)
	}
	if !badResult.IsError {
		t.Fatalf("invalid call result = %+v, want IsError", badResult)
	}
	if len(badResult.Content) == 0 {
		t.Fatal("invalid call returned no error content")
	}
}

func TestCleanHandoffTextRejectsSpoofingCharacters(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"right-to-left override": "Pay \u202eEUR 1.00",
		"bidi isolate":           "Example \u2066Bank",
		"zero-width space":       "Exam\u200bple",
		"byte order mark":        "\ufeffExample",
		"C1 control":             "Example\u0085Bank",
		"NUL":                    "Example\x00Bank",
	} {
		if got, ok := cleanHandoffText(raw, 100); ok {
			t.Errorf("%s: accepted %q", name, got)
		}
	}
	// Joiners are part of Persian, Indic and emoji text.
	for _, raw := range []string{"\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645", "\U0001F469\u200d\U0001F4BB Cafe", "  Example   Cinema  "} {
		if _, ok := cleanHandoffText(raw, 100); !ok {
			t.Errorf("rejected legitimate text %q", raw)
		}
	}
}

func TestToolStartAcceptsThreeDecimalAmounts(t *testing.T) {
	t.Parallel()
	toolSrv, _ := testToolServer(defaultTestConfig())
	for _, amount := range []string{"17", "17.5", "17.00", "5,250", "1.234"} {
		if _, err := toolSrv.executeTool(context.Background(), toolInput{
			Kind: "payment", Service: "Example", Summary: "Pay", Amount: amount, Currency: "KWD",
		}); err != nil {
			t.Errorf("amount %q: %v", amount, err)
		}
	}
	if _, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "payment", Service: "Example", Summary: "Pay", Amount: "1.2345", Currency: "KWD",
	}); err == nil {
		t.Error("four decimals accepted")
	}
}

// Syncing state back and closing the browser takes seconds. During that window
// the model's status and cancel calls must answer immediately, not queue behind
// the record lock or race the decision that is already running.
func TestToolStatusAnswersWhileHandoffIsFinishing(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	gate, entered := make(chan struct{}), make(chan struct{})
	fake.mu.Lock()
	fake.syncGate, fake.syncEntered = gate, entered
	fake.mu.Unlock()

	decided := make(chan struct{})
	go func() {
		defer close(decided)
		fake.pageDecision(start.HandoffID, true)
	}()
	<-entered

	answered := make(chan toolOutput, 2)
	go func() {
		status, _ := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
		cancel, _ := toolSrv.executeTool(context.Background(), toolInput{Action: "cancel", HandoffID: start.HandoffID})
		answered <- status
		answered <- cancel
	}()
	for i := 0; i < 2; i++ {
		select {
		case out := <-answered:
			if out.Status != statusPending || !strings.Contains(out.Message, "finalized") {
				t.Fatalf("call %d during finalization = %+v", i, out)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("status/cancel blocked behind the finishing handoff")
		}
	}
	if _, _, resolveCalls := fake.snapshotCalls(); len(resolveCalls) != 1 {
		t.Fatalf("cancel raced the running decision: %+v", resolveCalls)
	}

	close(gate)
	<-decided
	out, err := toolSrv.executeTool(context.Background(), toolInput{Action: "status", HandoffID: start.HandoffID})
	if err != nil || out.Status != statusConfirmed || out.Action != actionContinue {
		t.Fatalf("final status = %+v, %v", out, err)
	}
	if strings.Contains(out.Message, "Warning") {
		t.Fatalf("clean sync reported a warning: %q", out.Message)
	}
}

func TestToolReportsIncompleteSessionSync(t *testing.T) {
	t.Parallel()
	toolSrv, fake := testToolServer(defaultTestConfig())
	fake.syncErr = errors.New("1 of 2 cookies were rejected by the source browser")
	start, err := toolSrv.executeTool(context.Background(), toolInput{
		Kind: "login", Service: "Example Cinema", Summary: "Sign in",
	})
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	fake.pageDecision(start.HandoffID, true)
	for _, action := range []string{"status", "cancel"} {
		out, err := toolSrv.executeTool(context.Background(), toolInput{Action: action, HandoffID: start.HandoffID})
		if err != nil {
			t.Fatalf("%s error = %v", action, err)
		}
		if out.Status != statusConfirmed || out.Action != actionContinue {
			t.Fatalf("%s output = %+v", action, out)
		}
		if !strings.Contains(out.Message, "Warning") || !strings.Contains(out.Message, "1 of 2 cookies") {
			t.Fatalf("%s message does not surface the failed sync: %q", action, out.Message)
		}
	}
}
