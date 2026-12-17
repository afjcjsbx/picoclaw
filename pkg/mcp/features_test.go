//go:build !no_mcp

package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

type featureTestOriginKey struct{}

func newFeatureTestManager(
	t *testing.T,
	server *sdkmcp.Server,
	workspace string,
	handler ElicitationHandler,
) *Manager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		cancel()
		t.Fatalf("server.Connect() error = %v", err)
	}
	tracker := newElicitationState("srv", handler)
	dialed, err := dialServer(ctx, "picoclaw-test", clientTransport, "srv", dialSetup{
		workspace:   workspace,
		elicitation: tracker,
	})
	if err != nil {
		_ = serverSession.Close()
		cancel()
		t.Fatalf("dialServer() error = %v", err)
	}
	mgr := NewManager()
	mgr.mu.Lock()
	mgr.servers["srv"] = &ServerConnection{
		Config:             config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
		Session:            dialed.Session,
		Tools:              dialed.Tools,
		Prompts:            dialed.Prompts,
		ResourcesSupported: dialed.ResourcesSupported,
		elicitation:        tracker,
	}
	mgr.mu.Unlock()
	t.Cleanup(func() {
		_ = mgr.CloseWithTimeout(2 * time.Second)
		_ = serverSession.Close()
		cancel()
	})
	return mgr
}

func newFeatureTestServer() *sdkmcp.Server {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "feature-server", Version: "1"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "roots", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *sdkmcp.CallToolRequest, _ map[string]any) (*sdkmcp.CallToolResult, any, error) {
			if len(req.Params.InputResponses) == 0 {
				return &sdkmcp.CallToolResult{
					InputRequests: sdkmcp.InputRequestMap{"roots": &sdkmcp.ListRootsParams{}},
				}, nil, nil
			}
			res, _ := req.Params.InputResponses["roots"].(*sdkmcp.ListRootsResult)
			var uris []string
			if res != nil {
				for _, root := range res.Roots {
					uris = append(uris, root.URI)
				}
			}
			return &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: strings.Join(uris, ",")}},
			}, nil, nil
		})
	server.AddPrompt(&sdkmcp.Prompt{
		Name:        "review",
		Description: "Review one file",
		Arguments: []*sdkmcp.PromptArgument{
			{Name: "file", Description: "File path", Required: true},
		},
	}, func(_ context.Context, req *sdkmcp.GetPromptRequest) (*sdkmcp.GetPromptResult, error) {
		return &sdkmcp.GetPromptResult{
			Messages: []*sdkmcp.PromptMessage{{
				Role:    "user",
				Content: &sdkmcp.TextContent{Text: "Review " + req.Params.Arguments["file"]},
			}},
		}, nil
	})
	server.AddResource(&sdkmcp.Resource{
		URI:         "memory://doc",
		Name:        "doc",
		Description: "A document",
		MIMEType:    "text/plain",
	}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{
			Contents: []*sdkmcp.ResourceContents{{
				URI:      req.Params.URI,
				MIMEType: "text/plain",
				Text:     "hello resource",
			}},
		}, nil
	})
	server.AddResourceTemplate(&sdkmcp.ResourceTemplate{
		URITemplate: "memory://item/{id}",
		Name:        "item",
		MIMEType:    "text/plain",
	}, func(_ context.Context, req *sdkmcp.ReadResourceRequest) (*sdkmcp.ReadResourceResult, error) {
		return &sdkmcp.ReadResourceResult{
			Contents: []*sdkmcp.ResourceContents{{
				URI:  req.Params.URI,
				Text: "item",
			}},
		}, nil
	})
	return server
}

func TestWorkspaceRootURI(t *testing.T) {
	if _, ok := workspaceRoot(""); ok {
		t.Fatal("empty workspace must not produce a root")
	}
	workspace := t.TempDir()
	root, ok := workspaceRoot(workspace)
	if !ok {
		t.Fatal("workspaceRoot() returned no root")
	}
	if root.Name != "workspace" || !strings.HasPrefix(root.URI, "file:///") {
		t.Fatalf("root = %#v", root)
	}
	if !strings.HasSuffix(root.URI, strings.TrimPrefix(workspace, "/")) &&
		!strings.Contains(root.URI, strings.TrimPrefix(workspace, "/")) {
		t.Fatalf("root URI %q does not contain workspace %q", root.URI, workspace)
	}
}

func TestMCPClientAdvertisesWorkspaceRoot(t *testing.T) {
	workspace := t.TempDir()
	mgr := newFeatureTestManager(t, newFeatureTestServer(), workspace, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := mgr.CallTool(ctx, "srv", "roots", nil)
	if err != nil {
		t.Fatalf("CallTool(roots) error = %v", err)
	}
	text, _ := result.Content[0].(*sdkmcp.TextContent)
	if text == nil || !strings.Contains(text.Text, "file:///") ||
		!strings.Contains(text.Text, strings.TrimPrefix(workspace, "/")) {
		t.Fatalf("roots result = %#v, want workspace root for %q", result.Content, workspace)
	}
}

func TestMCPPromptsAndResources(t *testing.T) {
	mgr := newFeatureTestManager(t, newFeatureTestServer(), t.TempDir(), nil)
	conn, ok := mgr.GetServer("srv")
	if !ok {
		t.Fatal("server not registered")
	}
	if len(conn.Prompts) != 1 || conn.Prompts[0].Name != "review" ||
		conn.Prompts[0].Description != "Review one file" || len(conn.Prompts[0].Arguments) != 1 {
		t.Fatalf("cached prompts = %#v", conn.Prompts)
	}
	if !conn.ResourcesSupported {
		t.Fatal("ResourcesSupported = false, want true")
	}
	if got := mgr.ResourceCapableServers(); len(got) != 1 || got[0] != "srv" {
		t.Fatalf("ResourceCapableServers() = %v", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := mgr.GetPrompt(ctx, "srv", "review", nil); err == nil ||
		!strings.Contains(err.Error(), "missing required prompt argument") {
		t.Fatalf("GetPrompt() without required arg error = %v", err)
	}
	result, err := mgr.GetPrompt(ctx, "srv", "review", map[string]string{"file": "main.go"})
	if err != nil {
		t.Fatalf("GetPrompt() error = %v", err)
	}
	if got := FormatPromptResult(result); got != "Review main.go" {
		t.Fatalf("FormatPromptResult() = %q", got)
	}

	resources, templates, err := mgr.ListResources(ctx, "srv")
	if err != nil {
		t.Fatalf("ListResources() error = %v", err)
	}
	if len(resources) != 1 || resources[0].URI != "memory://doc" {
		t.Fatalf("resources = %#v", resources)
	}
	if len(templates) != 1 || templates[0].URITemplate != "memory://item/{id}" {
		t.Fatalf("templates = %#v", templates)
	}
	resource, err := mgr.ReadResource(ctx, "srv", "memory://doc")
	if err != nil {
		t.Fatalf("ReadResource() error = %v", err)
	}
	if len(resource.Contents) != 1 || resource.Contents[0].Text != "hello resource" {
		t.Fatalf("ReadResource() = %#v", resource)
	}
}

func TestToolCacheStoresPromptsAndResourcesCapability(t *testing.T) {
	m := newLazyTestManager(t)
	cfg := lazyTestConfig(0)
	m.saveToolCache("lazy", &ServerConnection{
		Config: cfg,
		Tools:  []*sdkmcp.Tool{{Name: "echo", InputSchema: map[string]any{"type": "object"}}},
		Prompts: []*sdkmcp.Prompt{{
			Name:        "review",
			Description: "Review",
			Arguments:   []*sdkmcp.PromptArgument{{Name: "file", Required: true}},
		}},
		ResourcesSupported: true,
	})
	cache := m.loadServerCache("lazy", cfg)
	if cache == nil {
		t.Fatal("loadServerCache() = nil")
	}
	if len(cache.Prompts) != 1 || cache.Prompts[0].Name != "review" {
		t.Fatalf("cached prompts = %#v", cache.Prompts)
	}
	if !cache.ResourcesSupported {
		t.Fatal("ResourcesSupported lost in cache round trip")
	}
}

func TestMCPElicitationTracksActiveCallContext(t *testing.T) {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "elicit-server", Version: "1"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ask", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *sdkmcp.CallToolRequest, _ map[string]any) (*sdkmcp.CallToolResult, any, error) {
			if len(req.Params.InputResponses) == 0 {
				return &sdkmcp.CallToolResult{
					InputRequests: sdkmcp.InputRequestMap{"input": &sdkmcp.ElicitParams{
						Message: "Your name?",
						RequestedSchema: map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name": map[string]any{
									"type":        "string",
									"title":       "Name",
									"description": "Your name",
								},
							},
							"required": []string{"name"},
						},
					}},
				}, nil, nil
			}
			res, _ := req.Params.InputResponses["input"].(*sdkmcp.ElicitResult)
			if res == nil {
				return &sdkmcp.CallToolResult{Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "nil"}}}, nil, nil
			}
			name, _ := res.Content["name"].(string)
			return &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: res.Action + ":" + name}},
			}, nil, nil
		})

	var (
		gotOrigin string
		gotReq    ElicitationRequest
	)
	mgr := newFeatureTestManager(
		t,
		server,
		t.TempDir(),
		func(ctx context.Context, req ElicitationRequest) (ElicitationResult, error) {
			gotOrigin, _ = ctx.Value(featureTestOriginKey{}).(string)
			gotReq = req
			return ElicitationResult{Action: "accept", Content: map[string]any{"name": "pico"}}, nil
		},
	)
	ctx := context.WithValue(context.Background(), featureTestOriginKey{}, "origin-1")
	result, err := mgr.CallTool(ctx, "srv", "ask", nil)
	if err != nil {
		t.Fatalf("CallTool(ask) error = %v", err)
	}
	text, _ := result.Content[0].(*sdkmcp.TextContent)
	if text == nil || text.Text != "accept:pico" {
		t.Fatalf("CallTool(ask) = %#v", result.Content)
	}
	if gotOrigin != "origin-1" {
		t.Fatalf("handler context origin = %q, want origin-1", gotOrigin)
	}
	if gotReq.Server != "srv" || gotReq.Message != "Your name?" || len(gotReq.Fields) != 1 {
		t.Fatalf("elicitation request = %#v", gotReq)
	}
	field := gotReq.Fields[0]
	if field.Name != "name" || field.Type != "string" || !field.Required ||
		field.Title != "Name" || field.Description != "Your name" {
		t.Fatalf("elicitation field = %#v", field)
	}
}

func TestMCPElicitationResultSchemaTypesAccepted(t *testing.T) {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "types-server", Version: "1"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ask", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, req *sdkmcp.CallToolRequest, _ map[string]any) (*sdkmcp.CallToolResult, any, error) {
			if len(req.Params.InputResponses) == 0 {
				return &sdkmcp.CallToolResult{
					InputRequests: sdkmcp.InputRequestMap{"input": &sdkmcp.ElicitParams{
						Message: "Types",
						RequestedSchema: map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":  map[string]any{"type": "string"},
								"count": map[string]any{"type": "integer"},
								"ratio": map[string]any{"type": "number"},
								"flag":  map[string]any{"type": "boolean"},
								"tags": map[string]any{
									"type":  "array",
									"items": map[string]any{"type": "string", "enum": []any{"a", "b"}},
								},
							},
							"required": []string{"name", "count", "ratio", "flag", "tags"},
						},
					}},
				}, nil, nil
			}
			if _, ok := req.Params.InputResponses["input"].(*sdkmcp.ElicitResult); !ok {
				return &sdkmcp.CallToolResult{
					Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "invalid-response"}},
				}, nil, nil
			}
			return &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: "ok"}},
			}, nil, nil
		})

	mgr := newFeatureTestManager(
		t,
		server,
		t.TempDir(),
		func(context.Context, ElicitationRequest) (ElicitationResult, error) {
			return ElicitationResult{
				Action: "accept",
				Content: map[string]any{
					"name":  "alice",
					"count": int64(3),
					"ratio": float64(1.5),
					"flag":  true,
					"tags":  []any{"a", "b"},
				},
			}, nil
		},
	)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := mgr.CallTool(ctx, "srv", "ask", nil)
	if err != nil {
		t.Fatalf("CallTool() error = %v", err)
	}
	text, _ := result.Content[0].(*sdkmcp.TextContent)
	if text == nil || text.Text != "ok" {
		t.Fatalf("CallTool() = %#v", result.Content)
	}
}

func TestMCPElicitationLegacyProtocolUsesActiveCallContext(t *testing.T) {
	server := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "legacy-elicit", Version: "1"}, nil)
	sdkmcp.AddTool(server, &sdkmcp.Tool{Name: "ask", InputSchema: map[string]any{"type": "object"}},
		func(ctx context.Context, req *sdkmcp.CallToolRequest, _ map[string]any) (*sdkmcp.CallToolResult, any, error) {
			res, err := req.Session.Elicit(ctx, &sdkmcp.ElicitParams{
				Message: "Legacy?",
				RequestedSchema: map[string]any{
					"type":       "object",
					"properties": map[string]any{"value": map[string]any{"type": "string"}},
				},
			})
			if err != nil {
				return nil, nil, err
			}
			value, _ := res.Content["value"].(string)
			return &sdkmcp.CallToolResult{
				Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: res.Action + ":" + value}},
			}, nil, nil
		})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	clientTransport, serverTransport := sdkmcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect() error = %v", err)
	}
	defer serverSession.Close()

	var gotOrigin string
	tracker := newElicitationState(
		"legacy",
		func(ctx context.Context, _ ElicitationRequest) (ElicitationResult, error) {
			gotOrigin, _ = ctx.Value(featureTestOriginKey{}).(string)
			return ElicitationResult{Action: "accept", Content: map[string]any{"value": "ok"}}, nil
		},
	)
	client := newMCPClient("picoclaw-test", dialSetup{elicitation: tracker})
	session, err := client.Connect(ctx, clientTransport, &sdkmcp.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
	if err != nil {
		t.Fatalf("client.Connect() error = %v", err)
	}
	defer session.Close()
	mgr := NewManager()
	mgr.mu.Lock()
	mgr.servers["legacy"] = &ServerConnection{
		Config:      config.MCPServerConfig{Enabled: true, Type: "http", URL: "https://example.invalid/mcp"},
		Session:     session,
		Tools:       []*sdkmcp.Tool{{Name: "ask", InputSchema: map[string]any{"type": "object"}}},
		elicitation: tracker,
	}
	mgr.mu.Unlock()

	callCtx := context.WithValue(ctx, featureTestOriginKey{}, "legacy-origin")
	result, err := mgr.CallTool(callCtx, "legacy", "ask", nil)
	if err != nil {
		t.Fatalf("CallTool() error = %v", err)
	}
	text, _ := result.Content[0].(*sdkmcp.TextContent)
	if text == nil || text.Text != "accept:ok" {
		t.Fatalf("CallTool() = %#v", result.Content)
	}
	if gotOrigin != "legacy-origin" {
		t.Fatalf("elicitation handler context origin = %q, want legacy-origin", gotOrigin)
	}
}
