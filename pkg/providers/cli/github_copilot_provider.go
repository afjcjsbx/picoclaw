package cliprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
)

type GitHubCopilotProvider struct {
	uri         string
	connectMode string // "stdio" or "grpc"

	client    *copilotRPCClient
	sessionID string

	chatMu sync.Mutex
	mu     sync.Mutex
}

func NewGitHubCopilotProvider(uri string, connectMode string, model string) (*GitHubCopilotProvider, error) {
	if connectMode == "" {
		connectMode = "grpc"
	}

	switch connectMode {
	case "stdio":
		// TODO: Implement stdio mode for GitHub Copilot provider
		// See https://github.com/github/copilot-sdk/blob/main/docs/getting-started.md for details
		return nil, fmt.Errorf("stdio mode not implemented for GitHub Copilot provider; please use 'grpc' mode instead")
	case "grpc":
		ctx, cancel := context.WithTimeout(context.Background(), copilotStartupTimeout)
		defer cancel()

		client, err := dialCopilotRPC(ctx, uri)
		if err != nil {
			return nil, fmt.Errorf(
				"can't connect to Github Copilot: %w; see https://github.com/github/copilot-sdk/blob/main/docs/getting-started.md#connecting-to-an-external-cli-server for details",
				err,
			)
		}

		sessionID, err := client.createSession(ctx, model)
		if err != nil {
			client.close()
			return nil, fmt.Errorf("create session failed: %w", err)
		}

		return &GitHubCopilotProvider{
			uri:         uri,
			connectMode: connectMode,
			client:      client,
			sessionID:   sessionID,
		}, nil
	default:
		return nil, fmt.Errorf("unknown connect mode: %s", connectMode)
	}
}

func (p *GitHubCopilotProvider) Close() {
	p.mu.Lock()
	client := p.client
	sessionID := p.sessionID
	p.client = nil
	p.sessionID = ""
	p.mu.Unlock()

	if client == nil {
		return
	}

	client.detach(sessionID)
	client.close()
}

func (p *GitHubCopilotProvider) Chat(
	ctx context.Context,
	messages []Message,
	tools []ToolDefinition,
	model string,
	options map[string]any,
) (*LLMResponse, error) {
	type tempMessage struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	out := make([]tempMessage, 0, len(messages))
	for _, msg := range messages {
		out = append(out, tempMessage{
			Role:    msg.Role,
			Content: msg.Content,
		})
	}

	fullcontent, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("marshal messages: %w", err)
	}

	p.chatMu.Lock()
	defer p.chatMu.Unlock()

	p.mu.Lock()
	client := p.client
	sessionID := p.sessionID
	p.mu.Unlock()

	if client == nil || sessionID == "" {
		return nil, fmt.Errorf("provider closed")
	}

	content, err := client.sendAndWait(ctx, sessionID, string(fullcontent))
	if err != nil {
		return nil, fmt.Errorf("failed to send message to copilot: %w", err)
	}

	return &LLMResponse{
		FinishReason: "stop",
		Content:      content,
	}, nil
}

func (p *GitHubCopilotProvider) GetDefaultModel() string {
	return "gpt-4.1"
}
