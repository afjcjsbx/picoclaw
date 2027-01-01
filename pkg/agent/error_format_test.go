package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/providers/common"
)

func TestClassifyTurnFailure_InvalidAPIKey(t *testing.T) {
	err := errors.New(
		`LLM call failed after retries: API request failed: Status: 401 Body: {"error":{"message":"Incorrect API key provided: sk-secret"}}`,
	)

	got := classifyTurnFailure(err)
	if got.Outbound.Code != bus.OutboundErrorAuth {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorAuth)
	}
	if got.Outbound.Retryable {
		t.Fatal("auth failure marked retryable")
	}
	if !strings.Contains(got.Notice, "API key appears to be invalid") {
		t.Fatalf("notice missing friendly API key hint: %q", got.Notice)
	}
	for _, forbidden := range []string{"Original error", "sk-secret", "LLM call failed"} {
		if strings.Contains(got.Notice, forbidden) {
			t.Fatalf("notice leaked provider detail %q: %q", forbidden, got.Notice)
		}
	}
}

func TestClassifyTurnFailure_GenericAuthHTTPError(t *testing.T) {
	err := &common.HTTPError{
		StatusCode:  401,
		BodyPreview: `{"error":"unauthorized"}`,
		ContentType: "application/json",
		APIBase:     "https://api.example.com",
	}

	got := classifyTurnFailure(err)
	if got.Outbound.Code != bus.OutboundErrorAuth {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorAuth)
	}
	if !strings.Contains(got.Notice, "check the API key, token, OAuth login, or provider permissions") {
		t.Fatalf("notice missing generic auth hint: %q", got.Notice)
	}
	if strings.Contains(got.Notice, "api.example.com") ||
		strings.Contains(got.Notice, "unauthorized") {
		t.Fatalf("notice leaked provider detail: %q", got.Notice)
	}
}

func TestClassifyTurnFailure_RateLimit(t *testing.T) {
	err := errors.New(
		`LLM call failed after retries: API request failed: Status: 429 Body: {"error":"secret upstream body"}`,
	)

	got := classifyTurnFailure(err)
	if got.Outbound.Code != bus.OutboundErrorRateLimit {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorRateLimit)
	}
	if !got.Outbound.Retryable {
		t.Fatal("rate limit failure should be retryable")
	}
	if got.Notice != rateLimitFailureNotice {
		t.Fatalf("notice = %q, want %q", got.Notice, rateLimitFailureNotice)
	}
	if strings.Contains(got.Notice, "secret upstream body") {
		t.Fatalf("notice leaked provider detail: %q", got.Notice)
	}
}

func TestClassifyTurnFailure_Timeout(t *testing.T) {
	got := classifyTurnFailure(context.DeadlineExceeded)
	if got.Outbound.Code != bus.OutboundErrorTimeout {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorTimeout)
	}
	if !got.Outbound.Retryable {
		t.Fatal("timeout failure should be retryable")
	}
	if got.Notice != timeoutFailureNotice {
		t.Fatalf("notice = %q, want %q", got.Notice, timeoutFailureNotice)
	}
}

func TestClassifyTurnFailure_Network(t *testing.T) {
	got := classifyTurnFailure(errors.New("connection reset by peer"))
	if got.Outbound.Code != bus.OutboundErrorProvider {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorProvider)
	}
	if !got.Outbound.Retryable {
		t.Fatal("network failure should be retryable")
	}
	if got.Notice != networkFailureNotice {
		t.Fatalf("notice = %q, want %q", got.Notice, networkFailureNotice)
	}
}

func TestClassifyTurnFailure_UnknownError(t *testing.T) {
	got := classifyTurnFailure(errors.New("provider exploded with secret body"))
	if got.Outbound.Code != bus.OutboundErrorTurn {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorTurn)
	}
	if !got.Outbound.Retryable {
		t.Fatal("unclassified turn failure should be retryable")
	}
	if got.Notice != turnFailureNotice {
		t.Fatalf("notice = %q, want %q", got.Notice, turnFailureNotice)
	}
	if strings.Contains(got.Notice, "secret body") {
		t.Fatalf("notice leaked provider detail: %q", got.Notice)
	}
}

func TestClassifyTurnFailure_FallbackExhaustedUsesAttemptReason(t *testing.T) {
	err := &providers.FallbackExhaustedError{Attempts: []providers.FallbackAttempt{
		{Provider: "a", Model: "m", Reason: providers.FailoverTimeout},
		{
			Provider: "b",
			Model:    "m",
			Reason:   providers.FailoverRateLimit,
			Error:    errors.New("429 secret"),
		},
	}}

	got := classifyTurnFailure(err)
	if got.Outbound.Code != bus.OutboundErrorRateLimit {
		t.Fatalf("code = %q, want %q", got.Outbound.Code, bus.OutboundErrorRateLimit)
	}
	if got.Notice != rateLimitFailureNotice {
		t.Fatalf("notice = %q, want %q", got.Notice, rateLimitFailureNotice)
	}
}
