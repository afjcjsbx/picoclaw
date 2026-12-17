package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/mcp"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

func TestParseApprovalReplySupportsElicitationPayloads(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef"
	tests := []struct {
		name      string
		content   string
		wantOK    bool
		wantAct   string
		wantToken string
		wantPay   string
		short     bool
	}{
		{name: "classic approve", content: "approve " + token, wantOK: true, wantAct: "approve", wantToken: token},
		{name: "leading mention", content: "@picoclaw deny " + token, wantOK: true, wantAct: "deny", wantToken: token},
		{
			name:      "leading field lines",
			content:   "name=alice\ncount=3\napprove " + token,
			wantOK:    true,
			wantAct:   "approve",
			wantToken: token,
			wantPay:   "name=alice\ncount=3",
		},
		{
			name:      "trailing json",
			content:   "approve " + token + "\n{\"name\":\"alice\"}",
			wantOK:    true,
			wantAct:   "approve",
			wantToken: token,
			wantPay:   "{\"name\":\"alice\"}",
		},
		{name: "short form", content: "/approve", wantOK: true, wantAct: "approve", short: true},
		{name: "malformed token", content: "approve 1234", wantOK: false},
		{name: "ordinary chat", content: "please approve", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseApprovalReply(tt.content)
			if ok != tt.wantOK {
				t.Fatalf("parseApprovalReply() ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				return
			}
			if got.action != tt.wantAct || got.token != tt.wantToken || got.payload != tt.wantPay ||
				got.shortForm != tt.short {
				t.Fatalf("parseApprovalReply() = %#v", got)
			}
		})
	}
}

func TestMCPElicitationApprovalWithFields(t *testing.T) {
	al, mgr, origin, cleanup := newExecApprovalTestLoop(t)
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	callCtx := toolshared.WithToolInboundOrigin(ctx, &origin)
	done := make(chan mcp.ElicitationResult, 1)
	go func() {
		res, _ := al.handleMCPElicitation(callCtx, mcp.ElicitationRequest{
			Server:  "svc",
			Mode:    "form",
			Message: "Need details",
			Fields: []mcp.ElicitationField{
				{Name: "name", Type: "string", Title: "Name", Description: "Your name", Required: true},
				{Name: "count", Type: "integer"},
				{Name: "flag", Type: "boolean"},
				{Name: "tags", Type: "array", Enum: []string{"a", "b"}},
			},
		})
		done <- res
	}()

	prompt := waitExecApprovalPromptMessage(t, mgr)
	if !strings.Contains(prompt.Content, "MCP server \"svc\" requests input") ||
		!strings.Contains(prompt.Content, "`name` (string, required)") {
		t.Fatalf("prompt = %q", prompt.Content)
	}
	token := execApprovalToken(t, prompt.Content)
	raw := prompt.Context.Raw
	if raw[metadataKeyApprovalKind] != approvalKindMCPElicitation ||
		raw[metadataKeyApprovalServer] != "svc" ||
		!strings.Contains(raw[metadataKeyApprovalFields], `"name"`) {
		t.Fatalf("approval metadata = %#v", raw)
	}

	// Missing required field keeps the request pending and returns a notice.
	if !al.tryHandleExecApproval(ctx, bus.InboundMessage{
		Context: origin,
		Content: "approve " + token,
	}) {
		t.Fatal("incomplete approval reply was not intercepted")
	}
	select {
	case notice := <-mgr.sent:
		if !strings.Contains(notice.Content, "Invalid input") ||
			!strings.Contains(notice.Content, "missing required field") {
			t.Fatalf("invalid input notice = %q", notice.Content)
		}
	case <-ctx.Done():
		t.Fatal("missing invalid input notice")
	}
	select {
	case res := <-done:
		t.Fatalf("incomplete reply completed the request: %#v", res)
	default:
	}

	if !al.tryHandleExecApproval(ctx, bus.InboundMessage{
		Context: origin,
		Content: "name=alice\ncount=3\nflag=yes\ntags=a,b\napprove " + token,
	}) {
		t.Fatal("field-value approval reply was not intercepted")
	}
	select {
	case res := <-done:
		if res.Action != "accept" {
			t.Fatalf("result action = %q, want accept", res.Action)
		}
		if res.Content["name"] != "alice" || res.Content["count"] != int64(3) ||
			res.Content["flag"] != true {
			t.Fatalf("result content = %#v", res.Content)
		}
		tags, ok := res.Content["tags"].([]any)
		if !ok || len(tags) != 2 || tags[0] != "a" || tags[1] != "b" {
			t.Fatalf("result tags = %#v", res.Content["tags"])
		}
	case <-ctx.Done():
		t.Fatal("elicitation did not complete")
	}
	select {
	case notice := <-mgr.sent:
		if notice.Content != "Approval response received." {
			t.Fatalf("notice = %q", notice.Content)
		}
	case <-ctx.Done():
		t.Fatal("missing approval notice")
	}
}

func TestMCPElicitationJSONReplyAndDeny(t *testing.T) {
	al, mgr, origin, cleanup := newExecApprovalTestLoop(t)
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	callCtx := toolshared.WithToolInboundOrigin(ctx, &origin)

	done := make(chan mcp.ElicitationResult, 1)
	go func() {
		res, _ := al.handleMCPElicitation(callCtx, mcp.ElicitationRequest{
			Server: "svc",
			Mode:   "url",
			URL:    "https://example.com/input",
		})
		done <- res
	}()
	prompt := waitExecApprovalPromptMessage(t, mgr)
	if !strings.Contains(prompt.Content, "https://example.com/input") {
		t.Fatalf("URL prompt = %q", prompt.Content)
	}
	token := execApprovalToken(t, prompt.Content)
	if !al.tryHandleExecApproval(ctx, bus.InboundMessage{
		Context: origin,
		Content: "deny " + token,
	}) {
		t.Fatal("deny reply was not intercepted")
	}
	select {
	case res := <-done:
		if res.Action != "decline" {
			t.Fatalf("deny result = %#v", res)
		}
	case <-ctx.Done():
		t.Fatal("deny did not complete")
	}
	<-mgr.sent // response notice

	done = make(chan mcp.ElicitationResult, 1)
	go func() {
		res, _ := al.handleMCPElicitation(callCtx, mcp.ElicitationRequest{
			Server: "svc",
			Mode:   "form",
			Fields: []mcp.ElicitationField{{Name: "name", Type: "string", Required: true}},
		})
		done <- res
	}()
	prompt = waitExecApprovalPromptMessage(t, mgr)
	token = execApprovalToken(t, prompt.Content)
	if !al.tryHandleExecApproval(ctx, bus.InboundMessage{
		Context: origin,
		Content: "approve " + token + "\n{\"name\":\"bob\"}",
	}) {
		t.Fatal("JSON approval reply was not intercepted")
	}
	select {
	case res := <-done:
		if res.Action != "accept" || res.Content["name"] != "bob" {
			t.Fatalf("JSON reply result = %#v", res)
		}
	case <-ctx.Done():
		t.Fatal("JSON reply did not complete")
	}
}

func TestMCPElicitationFailsClosedWithoutInteractiveOrigin(t *testing.T) {
	al, mgr, origin, cleanup := newExecApprovalTestLoop(t)
	defer cleanup()
	ctx := context.Background()
	req := mcp.ElicitationRequest{Server: "svc", Mode: "form", Message: "Need input"}

	if res, _ := al.handleMCPElicitation(ctx, req); res.Action != "decline" {
		t.Fatalf("missing origin result = %#v", res)
	}
	noOriginCtx := toolshared.WithToolInboundOrigin(ctx, &origin)
	cronOrigin := origin
	cronOrigin.SenderID = "cron"
	if res, _ := al.handleMCPElicitation(
		toolshared.WithToolInboundOrigin(ctx, &cronOrigin), req,
	); res.Action != "decline" {
		t.Fatalf("cron origin result = %#v", res)
	}
	cliOrigin := origin
	cliOrigin.Channel = "cli"
	if res, _ := al.handleMCPElicitation(
		toolshared.WithToolInboundOrigin(ctx, &cliOrigin), req,
	); res.Action != "decline" {
		t.Fatalf("cli origin result = %#v", res)
	}
	al.running.Store(false)
	if res, _ := al.handleMCPElicitation(noOriginCtx, req); res.Action != "decline" {
		t.Fatalf("stopped loop result = %#v", res)
	}
	noExecApprovalPrompt(t, mgr)
}

func TestMCPElicitationTimeoutDeclines(t *testing.T) {
	al, mgr, origin, cleanup := newExecApprovalTestLoop(t)
	defer cleanup()
	al.cfg.Tools.MCP.ElicitationTimeoutSeconds = 1
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	callCtx := toolshared.WithToolInboundOrigin(ctx, &origin)
	done := make(chan mcp.ElicitationResult, 1)
	go func() {
		res, _ := al.handleMCPElicitation(callCtx, mcp.ElicitationRequest{
			Server: "svc", Mode: "form", Message: "Need input",
		})
		done <- res
	}()
	prompt := waitExecApprovalPromptMessage(t, mgr)
	if !strings.Contains(prompt.Content, "expires in 1s") {
		t.Fatalf("prompt timeout = %q", prompt.Content)
	}
	select {
	case res := <-done:
		if res.Action != "decline" {
			t.Fatalf("timeout result = %#v", res)
		}
	case <-ctx.Done():
		t.Fatal("elicitation did not time out")
	}
	select {
	case notice := <-mgr.sent:
		if !strings.Contains(notice.Content, "expired") {
			t.Fatalf("expiry notice = %q", notice.Content)
		}
	case <-ctx.Done():
		t.Fatal("missing expiry notice")
	}
}
