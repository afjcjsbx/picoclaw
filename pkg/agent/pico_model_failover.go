package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

// modelFailoverPayload is the structured explanation attached to the
// "model_failover" activity card in the Web UI. It records which candidates
// failed, why, and which fallback model answered (if any).
type modelFailoverPayload struct {
	Failures            []modelFailoverFailure `json:"failures"`
	FallbackProvider    string                 `json:"fallback_provider,omitempty"`
	FallbackModel       string                 `json:"fallback_model,omitempty"`
	FallbackDisplayName string                 `json:"fallback_display_name,omitempty"`
	Exhausted           bool                   `json:"exhausted,omitempty"`
}

type modelFailoverFailure struct {
	Provider    string `json:"provider,omitempty"`
	Model       string `json:"model,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Status      int    `json:"status,omitempty"`
	Message     string `json:"message,omitempty"`
	Skipped     bool   `json:"skipped,omitempty"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
}

// publishPicoModelFailover reports a failed model candidate in the Web UI
// activity panel. Other channels keep their existing behavior: they already
// receive the final answer or the turn failure notice.
func (al *AgentLoop) publishPicoModelFailover(
	ctx context.Context,
	ts *turnState,
	candidates []providers.FallbackCandidate,
	attempts []providers.FallbackAttempt,
	fallbackProvider, fallbackModel string,
	exhausted bool,
) {
	if al == nil || al.bus == nil || ts == nil {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(ts.channel), "pico") || strings.TrimSpace(ts.chatID) == "" {
		return
	}

	payload := buildModelFailoverPayload(
		candidates,
		attempts,
		fallbackProvider,
		fallbackModel,
		exhausted,
	)
	if payload == nil {
		return
	}
	if !ts.markModelFailoverNotified(payload.signature()) {
		return
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		logger.WarnCF("agent", "Failed to encode model failover notice", map[string]any{
			"agent_id": ts.agentID,
			"error":    err.Error(),
		})
		return
	}

	msg := outboundMessageForTurnWithOptions(ts, payload.summary(), outboundTurnMessageOptions{
		kind: messageKindModelFailover,
		raw: map[string]string{
			metadataKeyModelFailover: string(rawPayload),
		},
	})

	pubCtx, pubCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer pubCancel()
	if err := al.bus.PublishOutbound(pubCtx, msg); err != nil {
		if !errors.Is(err, context.DeadlineExceeded) &&
			!errors.Is(err, context.Canceled) &&
			!errors.Is(err, bus.ErrBusClosed) {
			logger.WarnCF("agent", "Failed to publish model failover notice", map[string]any{
				"agent_id": ts.agentID,
				"error":    err.Error(),
			})
		}
		return
	}
	logger.InfoCF("agent", "Published model failover notice", map[string]any{
		"agent_id":          ts.agentID,
		"failed_candidates": len(payload.Failures),
		"fallback_model":    payload.fallbackLabel(),
		"exhausted":         payload.Exhausted,
	})
}

func buildModelFailoverPayload(
	candidates []providers.FallbackCandidate,
	attempts []providers.FallbackAttempt,
	fallbackProvider, fallbackModel string,
	exhausted bool,
) *modelFailoverPayload {
	payload := &modelFailoverPayload{
		FallbackProvider:    strings.TrimSpace(fallbackProvider),
		FallbackModel:       strings.TrimSpace(fallbackModel),
		FallbackDisplayName: candidateDisplayName(candidates, fallbackProvider, fallbackModel),
		Exhausted:           exhausted,
	}
	for _, attempt := range attempts {
		failure := modelFailoverFailure{
			Provider:    attempt.Provider,
			Model:       attempt.Model,
			DisplayName: candidateDisplayName(candidates, attempt.Provider, attempt.Model),
			Reason:      string(attempt.Reason),
			Skipped:     attempt.Skipped,
			DurationMS:  attempt.Duration.Milliseconds(),
		}
		var failErr *providers.FailoverError
		if errors.As(attempt.Error, &failErr) && failErr != nil {
			failure.Reason = string(failErr.Reason)
			failure.Status = failErr.Status
			failure.Message = modelFailoverDetail(failErr.Wrapped)
		} else if attempt.Error != nil {
			failure.Message = modelFailoverDetail(attempt.Error)
		}
		if failure.Reason == "" {
			failure.Reason = string(providers.FailoverUnknown)
		}
		payload.Failures = append(payload.Failures, failure)
	}
	if len(payload.Failures) == 0 {
		return nil
	}
	return payload
}

func fallbackAttemptsFromError(err error) []providers.FallbackAttempt {
	var exhausted *providers.FallbackExhaustedError
	if errors.As(err, &exhausted) && exhausted != nil {
		return exhausted.Attempts
	}
	var failErr *providers.FailoverError
	if errors.As(err, &failErr) && failErr != nil {
		return []providers.FallbackAttempt{{
			Provider: failErr.Provider,
			Model:    failErr.Model,
			Error:    failErr,
			Reason:   failErr.Reason,
		}}
	}
	return nil
}

func candidateDisplayName(
	candidates []providers.FallbackCandidate,
	provider, model string,
) string {
	provider = strings.TrimSpace(provider)
	model = strings.TrimSpace(model)
	for _, candidate := range candidates {
		if !strings.EqualFold(strings.TrimSpace(candidate.Provider), provider) ||
			!strings.EqualFold(strings.TrimSpace(candidate.Model), model) {
			continue
		}
		if name := strings.TrimSpace(candidate.DisplayName); name != "" {
			return name
		}
	}
	return ""
}

// modelFailoverDetail extracts the provider's own error message when possible,
// so the UI shows "Invalid credential" instead of a full HTTP error dump.
func modelFailoverDetail(err error) string {
	if err == nil {
		return ""
	}
	var httpErr *common.HTTPError
	if errors.As(err, &httpErr) && httpErr != nil {
		if message := findJSONErrorMessage(httpErr.BodyPreview); message != "" {
			return message
		}
		if body := compactFailoverText(httpErr.BodyPreview); body != "" {
			return body
		}
	}
	return compactFailoverText(err.Error())
}

func findJSONErrorMessage(body string) string {
	var root any
	if err := json.Unmarshal([]byte(body), &root); err != nil {
		return ""
	}
	return findMessageValue(root, 0)
}

func findMessageValue(value any, depth int) string {
	if depth > 4 {
		return ""
	}
	switch typed := value.(type) {
	case map[string]any:
		for _, key := range []string{"message", "detail", "error_description", "msg"} {
			if text, ok := typed[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
		if nested, ok := typed["error"]; ok {
			if message := findMessageValue(nested, depth+1); message != "" {
				return message
			}
		}
		for key, nested := range typed {
			if key == "type" || key == "code" {
				continue
			}
			if message := findMessageValue(nested, depth+1); message != "" {
				return message
			}
		}
	case []any:
		for _, nested := range typed {
			if message := findMessageValue(nested, depth+1); message != "" {
				return message
			}
		}
	}
	return ""
}

func compactFailoverText(value string) string {
	value = strings.Join(strings.Fields(strings.TrimSpace(value)), " ")
	runes := []rune(value)
	if len(runes) > 300 {
		return string(runes[:300]) + "…"
	}
	return value
}

func (p *modelFailoverPayload) fallbackLabel() string {
	if p == nil {
		return ""
	}
	if name := strings.TrimSpace(p.FallbackDisplayName); name != "" {
		return name
	}
	switch {
	case p.FallbackProvider != "" && p.FallbackModel != "":
		return p.FallbackProvider + "/" + p.FallbackModel
	case p.FallbackModel != "":
		return p.FallbackModel
	default:
		return p.FallbackProvider
	}
}

func modelFailoverFailureLabel(failure modelFailoverFailure) string {
	if name := strings.TrimSpace(failure.DisplayName); name != "" {
		return name
	}
	switch {
	case failure.Provider != "" && failure.Model != "":
		return failure.Provider + "/" + failure.Model
	case failure.Model != "":
		return failure.Model
	default:
		return failure.Provider
	}
}

func (p *modelFailoverPayload) signature() string {
	if p == nil {
		return ""
	}
	parts := make([]string, 0, len(p.Failures)+1)
	for _, failure := range p.Failures {
		parts = append(parts, strings.Join([]string{
			failure.Provider,
			failure.Model,
			failure.Reason,
			strconv.Itoa(failure.Status),
			strconv.FormatBool(failure.Skipped),
		}, "\x1f"))
	}
	parts = append(parts, strings.Join([]string{
		p.FallbackProvider,
		p.FallbackModel,
		strconv.FormatBool(p.Exhausted),
	}, "\x1f"))
	return strings.Join(parts, "\x1e")
}

func (p *modelFailoverPayload) summary() string {
	if p == nil || len(p.Failures) == 0 {
		return ""
	}
	parts := make([]string, 0, len(p.Failures))
	for _, failure := range p.Failures {
		label := modelFailoverFailureLabel(failure)
		if failure.Skipped {
			detail := strings.TrimSpace(failure.Message)
			if detail == "" {
				detail = "in cooldown"
			}
			parts = append(parts, fmt.Sprintf("%s skipped: %s", label, detail))
			continue
		}
		detail := strings.TrimSpace(failure.Message)
		if failure.Status > 0 && !strings.Contains(detail, strconv.Itoa(failure.Status)) {
			if detail == "" {
				detail = strconv.Itoa(failure.Status)
			} else {
				detail = fmt.Sprintf("%s (%d)", detail, failure.Status)
			}
		}
		if detail == "" {
			detail = "unknown error"
		}
		if failure.Reason != "" {
			parts = append(parts, fmt.Sprintf("%s failed (%s): %s", label, failure.Reason, detail))
		} else {
			parts = append(parts, fmt.Sprintf("%s failed: %s", label, detail))
		}
	}
	text := "Model fallback: " + strings.Join(parts, "; ")
	if p.Exhausted {
		return text + ". No fallback model succeeded."
	}
	if fallback := p.fallbackLabel(); fallback != "" {
		return text + ". Switched to " + fallback + "."
	}
	return text + "."
}
