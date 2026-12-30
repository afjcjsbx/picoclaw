package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

// LLMClient wraps the production provider layer for OpenAI-compatible chat
// completion endpoints used by the judge.
type LLMClient struct {
	provider   providers.LLMProvider
	model      string
	noThinking bool
	maxRetries int // max retry attempts for transient errors (0 = no retry)
}

// LLMClientOptions configures the LLM client.
type LLMClientOptions struct {
	BaseURL    string
	Model      string
	APIKey     string
	Provider   string // provider protocol (default openai)
	Timeout    time.Duration
	NoThinking bool
	MaxRetries int // max retry attempts (default 3)
}

// NewLLMClient creates a client backed by the same provider implementation
// used by the agent loop, so protocol routing and model-ID normalization match
// the answer model.
func NewLLMClient(opts LLMClientOptions) (*LLMClient, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = 120 * time.Second
	}
	maxRetries := opts.MaxRetries
	if maxRetries < 0 {
		maxRetries = 3
	}
	cfg := benchModelConfigNamed("membench-judge", opts)
	provider, modelID, err := providers.CreateProviderFromConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("create judge provider: %w", err)
	}
	return &LLMClient{
		provider:   provider,
		model:      modelID,
		noThinking: opts.NoThinking,
		maxRetries: maxRetries,
	}, nil
}

// Complete sends a chat completion request with the legacy defaults (512 max
// tokens, temperature 0.1) and returns the assistant's reply.
func (c *LLMClient) Complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	return c.CompleteWithOptions(ctx, systemPrompt, userPrompt, 512, 0.1)
}

// CompleteWithOptions sends a chat completion request with an explicit output
// budget and sampling temperature. It is used by the evaluation judge.
func (c *LLMClient) CompleteWithOptions(
	ctx context.Context,
	systemPrompt, userPrompt string,
	maxTokens int,
	temperature float64,
) (string, error) {
	if maxTokens <= 0 {
		maxTokens = 512
	}
	sysContent := systemPrompt
	if c.noThinking {
		// Prepend /no_think tag — works with Ollama /v1 endpoint and
		// Qwen chat templates where the JSON think field is ignored.
		if sysContent == "" {
			sysContent = "/no_think"
		} else {
			sysContent = "/no_think\n" + sysContent
		}
	}
	messages := make([]providers.Message, 0, 2)
	if sysContent != "" {
		messages = append(messages, providers.Message{Role: "system", Content: sysContent})
	}
	messages = append(messages, providers.Message{Role: "user", Content: userPrompt})

	options := map[string]any{
		"max_tokens":  maxTokens,
		"temperature": temperature,
	}

	var lastErr error
	for attempt := 0; attempt <= c.maxRetries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<(attempt-1)) * time.Second // 1s, 2s, 4s, ...
			log.Printf("LLM retry %d/%d after %v: %v", attempt, c.maxRetries, backoff, lastErr)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
			}
		}

		resp, err := c.provider.Chat(ctx, messages, nil, c.model, options)
		if err != nil {
			lastErr = err
			if !isTransientJudgeError(err) {
				return "", err
			}
			continue
		}
		if resp == nil {
			return "", fmt.Errorf("empty LLM response")
		}
		content := strings.TrimSpace(resp.Content)
		// Strip any residual thinking blocks.
		thinkEnd := "</" + "think>"
		if idx := strings.Index(content, thinkEnd); idx >= 0 {
			content = strings.TrimSpace(content[idx+len(thinkEnd):])
		}
		// Fallback: GLM/DeepSeek put thinking output in reasoning_content when thinking is enabled.
		if content == "" && resp.ReasoningContent != "" {
			content = strings.TrimSpace(resp.ReasoningContent)
		}
		if content == "" {
			return "", fmt.Errorf("empty LLM response")
		}
		return content, nil
	}
	if lastErr != nil {
		if c.maxRetries > 0 {
			return "", fmt.Errorf("after %d retries: %w", c.maxRetries, lastErr)
		}
		return "", lastErr
	}
	return "", fmt.Errorf("empty LLM response")
}

func isTransientJudgeError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	classified := providers.ClassifyError(err, "", "")
	if classified == nil {
		return false
	}
	switch classified.Reason {
	case providers.FailoverRateLimit, providers.FailoverTimeout, providers.FailoverOverloaded, providers.FailoverNetwork:
		return true
	default:
		return false
	}
}
