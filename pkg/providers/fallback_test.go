package providers

import (
	"context"
	"errors"
	"testing"
	"time"
)

func makeCandidate(provider, model string) FallbackCandidate {
	return FallbackCandidate{Provider: provider, Model: model}
}

func successRun(content string) func(ctx context.Context, candidate FallbackCandidate) (*LLMResponse, error) {
	return func(ctx context.Context, _ FallbackCandidate) (*LLMResponse, error) {
		return &LLMResponse{Content: content, FinishReason: "stop"}, nil
	}
}

// runWrap adapts a (provider, model) run function for use with ExecuteCandidate.
func runWrap(
	fn func(ctx context.Context, provider, model string) (*LLMResponse, error),
) func(context.Context, FallbackCandidate) (*LLMResponse, error) {
	return func(ctx context.Context, c FallbackCandidate) (*LLMResponse, error) {
		return fn(ctx, c.Provider, c.Model)
	}
}

func TestFallback_SingleCandidate_Success(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{makeCandidate("openai", "gpt-4")}
	result, err := fc.ExecuteCandidate(context.Background(), candidates, successRun("hello"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response.Content != "hello" {
		t.Errorf("content = %q, want hello", result.Response.Content)
	}
	if result.Provider != "openai" || result.Model != "gpt-4" {
		t.Errorf("provider/model = %s/%s, want openai/gpt-4", result.Provider, result.Model)
	}
}

func TestFallback_SecondCandidateSuccess(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude-opus"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New("rate limit exceeded")
		}
		return &LLMResponse{Content: "from claude", FinishReason: "stop"}, nil
	}

	result, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Provider != "anthropic" {
		t.Errorf("provider = %q, want anthropic", result.Provider)
	}
	if result.Response.Content != "from claude" {
		t.Errorf("content = %q, want 'from claude'", result.Response.Content)
	}
	if len(result.Attempts) != 1 {
		t.Errorf("attempts = %d, want 1 (failed attempt recorded)", len(result.Attempts))
	}
}

func TestFallback_AllFail(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
		makeCandidate("groq", "llama"),
	}

	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		return nil, errors.New("rate limit exceeded")
	}

	_, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err == nil {
		t.Fatal("expected error when all candidates fail")
	}
	var exhausted *FallbackExhaustedError
	if !errors.As(err, &exhausted) {
		t.Errorf("expected FallbackExhaustedError, got %T: %v", err, err)
	}
	if len(exhausted.Attempts) != 3 {
		t.Errorf("attempts = %d, want 3", len(exhausted.Attempts))
	}
}

func TestFallback_ContextCanceled(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	ctx, cancel := context.WithCancel(context.Background())
	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			cancel() // cancel context
			return nil, context.Canceled
		}
		t.Error("should not reach second candidate after cancel")
		return nil, nil
	}

	_, err := fc.ExecuteCandidate(ctx, candidates, runWrap(run))
	if err != context.Canceled {
		t.Errorf("expected context.Canceled, got %v", err)
	}
}

func TestFallback_NonRetriableError(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		return nil, errors.New("string should match pattern")
	}

	_, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err == nil {
		t.Fatal("expected error for non-retriable")
	}
	var fe *FailoverError
	if !errors.As(err, &fe) {
		t.Fatalf("expected FailoverError, got %T", err)
	}
	if fe.Reason != FailoverFormat {
		t.Errorf("reason = %q, want format", fe.Reason)
	}
	if attempt != 1 {
		t.Errorf("attempt = %d, want 1 (non-retriable should not try next)", attempt)
	}
}

func TestFallback_Billing400ContinuesToNextCandidate(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("anthropic-messages", "claude-sonnet-5-5"),
		makeCandidate("openai", "gpt-4"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New(
				`bad request (400): {"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`,
			)
		}
		return &LLMResponse{Content: "fallback", FinishReason: "stop"}, nil
	}

	result, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempt != 2 {
		t.Fatalf("attempts = %d, want 2", attempt)
	}
	if result.Provider != "openai" {
		t.Fatalf("provider = %q, want openai", result.Provider)
	}
	if len(result.Attempts) != 1 || result.Attempts[0].Reason != FailoverBilling {
		t.Fatalf("attempts = %#v, want one billing failure", result.Attempts)
	}
}

func TestFallback_AmbiguousBillingUsesStandardCooldown(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("anthropic", "claude-sonnet-5-5"),
		makeCandidate("openai", "gpt-4"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New(
				`bad request (400): {"type":"error","error":{"type":"invalid_request_error","message":"You're out of extra usage. Add more at claude.ai/settings/usage and keep going."}}`,
			)
		}
		return &LLMResponse{Content: "fallback", FinishReason: "stop"}, nil
	}

	if _, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Ambiguous billing uses the standard cooldown, not the multi-hour billing bench.
	*current = now.Add(2 * time.Minute)
	if !ct.IsAvailable(ModelKey("anthropic", "claude-sonnet-5-5")) {
		t.Fatal("ambiguous billing should not trigger the billing cooldown")
	}
}

func TestFallback_ConfirmedBillingUsesBillingCooldown(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("anthropic", "claude-sonnet-5-5"),
		makeCandidate("openai", "gpt-4"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New(
				`bad request (400): {"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`,
			)
		}
		return &LLMResponse{Content: "fallback", FinishReason: "stop"}, nil
	}

	if _, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	*current = now.Add(2 * time.Minute)
	if ct.IsAvailable(ModelKey("anthropic", "claude-sonnet-5-5")) {
		t.Fatal("confirmed billing should keep the billing cooldown")
	}
}

func TestFallback_CooldownSkip(t *testing.T) {
	now := time.Now()
	ct, _ := newTestTracker(now)
	fc := NewFallbackChain(ct, nil)

	// Put openai/gpt-4 in cooldown (using ModelKey now)
	ct.MarkFailure(ModelKey("openai", "gpt-4"), FailoverRateLimit)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		if provider == "openai" {
			t.Error("should not call openai (in cooldown)")
		}
		return &LLMResponse{Content: "claude response", FinishReason: "stop"}, nil
	}

	result, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Provider != "anthropic" {
		t.Errorf("provider = %q, want anthropic", result.Provider)
	}
	// Should have 1 skipped attempt
	skipped := 0
	for _, a := range result.Attempts {
		if a.Skipped {
			skipped++
		}
	}
	if skipped != 1 {
		t.Errorf("skipped = %d, want 1", skipped)
	}
	for _, attempt := range result.Attempts {
		if attempt.Skipped && attempt.Reason != FailoverRateLimit {
			t.Errorf("skipped reason = %q, want rate_limit", attempt.Reason)
		}
	}
}

func TestFallback_CooldownSkipPreservesAuthReason(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	ct.MarkFailure(ModelKey("openai", "gpt-4"), FailoverAuth)
	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	result, err := fc.ExecuteCandidate(context.Background(), candidates, successRun("ok"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.Attempts) != 1 || !result.Attempts[0].Skipped {
		t.Fatalf("attempts = %#v, want one skipped", result.Attempts)
	}
	if result.Attempts[0].Reason != FailoverAuth {
		t.Fatalf("skipped reason = %q, want auth", result.Attempts[0].Reason)
	}
}

func TestFallback_AllInCooldown(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	// Put all models in cooldown (using ModelKey now)
	ct.MarkFailure(ModelKey("openai", "gpt-4"), FailoverRateLimit)
	ct.MarkFailure(ModelKey("anthropic", "claude"), FailoverBilling)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	_, err := fc.ExecuteCandidate(context.Background(), candidates,
		func(ctx context.Context, c FallbackCandidate) (*LLMResponse, error) {
			t.Error("should not call any provider (all in cooldown)")
			return nil, nil
		})

	if err == nil {
		t.Fatal("expected error when all in cooldown")
	}
	var exhausted *FallbackExhaustedError
	if !errors.As(err, &exhausted) {
		t.Fatalf("expected FallbackExhaustedError, got %T", err)
	}
}

func TestFallback_NoCandidates(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	_, err := fc.ExecuteCandidate(context.Background(), nil, successRun("ok"))
	if err == nil {
		t.Error("expected error for empty candidates")
	}
}

func TestFallback_EmptyFallbacks(t *testing.T) {
	// Single primary, no fallbacks: should work like direct call
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{makeCandidate("openai", "gpt-4")}
	result, err := fc.ExecuteCandidate(context.Background(), candidates, successRun("ok"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response.Content != "ok" {
		t.Error("expected success with single candidate")
	}
}

func TestFallback_UnclassifiedError(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4"),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		return nil, errors.New("completely unknown internal error")
	}

	_, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err == nil {
		t.Fatal("expected error for unclassified error")
	}
	if attempt != 1 {
		t.Errorf("attempt = %d, want 1 (should not fallback on unclassified)", attempt)
	}
}

func assertFallbackErrorFallsBack(
	t *testing.T,
	primaryProvider string,
	primaryModel string,
	initialErr error,
	successContent string,
	expectedReason FailoverReason,
) {
	t.Helper()

	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate(primaryProvider, primaryModel),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, initialErr
		}
		return &LLMResponse{Content: successContent, FinishReason: "stop"}, nil
	}

	result, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("expected fallback success, got error: %v", err)
	}
	if attempt != 2 {
		t.Fatalf("attempt = %d, want 2", attempt)
	}
	if result.Provider != "anthropic" || result.Model != "claude" {
		t.Fatalf("result = %s/%s, want anthropic/claude", result.Provider, result.Model)
	}
	if len(result.Attempts) != 1 {
		t.Fatalf("attempts = %d, want 1 failed attempt recorded", len(result.Attempts))
	}
	if result.Attempts[0].Reason != expectedReason {
		t.Fatalf("attempt reason = %q, want %s", result.Attempts[0].Reason, expectedReason)
	}
}

func TestFallback_NetworkErrorFallsBack(t *testing.T) {
	assertFallbackErrorFallsBack(
		t,
		"minimax",
		"minimax-m2.7",
		errors.New(
			`failed to send request: Post "https://opencode.ai/zen/go/v1/chat/completions": tls: bad record MAC`,
		),
		"fallback ok",
		FailoverNetwork,
	)
}

func TestFallback_TimeoutErrorFallsBack(t *testing.T) {
	assertFallbackErrorFallsBack(
		t,
		"openai",
		"gpt-4",
		errors.New("failed to send request: Post \"https://example.com\": i/o timeout"),
		"timeout fallback ok",
		FailoverTimeout,
	)
}

func TestFallback_SuccessResetsCooldown(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{makeCandidate("openai", "gpt-4")}
	modelKey := ModelKey("openai", "gpt-4")

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			ct.MarkFailure(modelKey, FailoverRateLimit) // simulate failure tracked elsewhere
		}
		return &LLMResponse{Content: "ok", FinishReason: "stop"}, nil
	}

	_, err := fc.ExecuteCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ct.IsAvailable(modelKey) {
		t.Error("success should reset cooldown")
	}
}

func assertLocalRateLimitSkipsToHealthyFallback(
	t *testing.T,
	primaryKey string,
	fallbackKey string,
	fallbackProvider string,
	fallbackModel string,
	responseContent string,
) {
	t.Helper()

	ct := NewCooldownTracker()
	rl := NewRateLimiterRegistry()
	rl.Register(primaryKey, 1)
	if err := rl.Wait(context.Background(), primaryKey); err != nil {
		t.Fatalf("failed to pre-drain primary limiter: %v", err)
	}

	fc := NewFallbackChain(ct, rl)
	candidates := []FallbackCandidate{
		{Provider: "openai", Model: "gpt-4o", IdentityKey: primaryKey},
		{Provider: fallbackProvider, Model: fallbackModel, IdentityKey: fallbackKey},
	}

	run := func(ctx context.Context, c FallbackCandidate) (*LLMResponse, error) {
		if c.Provider != fallbackProvider || c.Model != fallbackModel {
			t.Fatalf("expected fallback candidate to run, got %s/%s", c.Provider, c.Model)
		}
		return &LLMResponse{Content: responseContent, FinishReason: "stop"}, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	result, err := fc.ExecuteCandidate(ctx, candidates, run)
	if err != nil {
		t.Fatalf("expected fallback success, got error: %v", err)
	}
	if result.Provider != fallbackProvider || result.Model != fallbackModel {
		t.Fatalf("result = %s/%s, want %s/%s", result.Provider, result.Model, fallbackProvider, fallbackModel)
	}
	if len(result.Attempts) != 1 || !result.Attempts[0].Skipped {
		t.Fatalf("expected one skipped primary attempt, got %+v", result.Attempts)
	}
}

func TestFallback_LocalRateLimitSkipsToHealthyFallback(t *testing.T) {
	assertLocalRateLimitSkipsToHealthyFallback(
		t,
		"model_name:primary",
		"model_name:fallback",
		"anthropic",
		"claude",
		"fallback ok",
	)
}

// --- Image Fallback Tests ---

func TestImageFallback_Success(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{makeCandidate("openai", "gpt-4o")}
	result, err := fc.ExecuteImageCandidate(context.Background(), candidates, successRun("image result"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Response.Content != "image result" {
		t.Error("expected image result")
	}
}

func TestImageFallback_DimensionError(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4o"),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		return nil, errors.New("image dimensions exceed max 4096x4096")
	}

	_, err := fc.ExecuteImageCandidate(context.Background(), candidates, runWrap(run))
	if err == nil {
		t.Fatal("expected error for image dimension error")
	}
	if attempt != 1 {
		t.Errorf("attempt = %d, want 1 (image dimension error should not retry)", attempt)
	}
}

func TestImageFallback_SizeError(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4o"),
		makeCandidate("anthropic", "claude"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		return nil, errors.New("image exceeds 20 mb")
	}

	_, err := fc.ExecuteImageCandidate(context.Background(), candidates, runWrap(run))
	if err == nil {
		t.Fatal("expected error for image size error")
	}
	if attempt != 1 {
		t.Errorf("attempt = %d, want 1 (image size error should not retry)", attempt)
	}
}

func TestImageFallback_RetryOnOtherErrors(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4o"),
		makeCandidate("anthropic", "claude-sonnet"),
	}

	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New("rate limit exceeded")
		}
		return &LLMResponse{Content: "image ok", FinishReason: "stop"}, nil
	}

	result, err := fc.ExecuteImageCandidate(context.Background(), candidates, runWrap(run))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Provider != "anthropic" {
		t.Errorf("provider = %q, want anthropic", result.Provider)
	}
}

func TestImageFallback_LocalRateLimitSkipsToHealthyFallback(t *testing.T) {
	assertLocalRateLimitSkipsToHealthyFallback(
		t,
		"model_name:primary-image",
		"model_name:fallback-image",
		"anthropic",
		"claude-sonnet",
		"image fallback ok",
	)
}

func TestImageFallback_IgnoresCooldown(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidate := makeCandidate("openai", "gpt-4o")
	ct.MarkFailure(candidate.StableKey(), FailoverBilling)

	result, err := fc.ExecuteImageCandidate(
		context.Background(),
		[]FallbackCandidate{candidate},
		successRun("image result"),
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Provider != candidate.Provider || result.Model != candidate.Model {
		t.Fatalf("result = %s/%s, want the cooled-down candidate to run", result.Provider, result.Model)
	}
}

func TestImageFallback_DoesNotCoolDownCandidate(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	candidates := []FallbackCandidate{
		makeCandidate("openai", "gpt-4o"),
		makeCandidate("anthropic", "claude-sonnet"),
	}
	attempt := 0
	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		attempt++
		if attempt == 1 {
			return nil, errors.New("rate limit exceeded")
		}
		return &LLMResponse{Content: "image ok", FinishReason: "stop"}, nil
	}

	if _, err := fc.ExecuteImageCandidate(context.Background(), candidates, runWrap(run)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ct.IsAvailable(candidates[0].StableKey()) {
		t.Fatal("image failures must not put a candidate into cooldown")
	}
}

func TestImageFallback_NoCandidates(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)

	_, err := fc.ExecuteImageCandidate(context.Background(), nil, successRun("ok"))
	if err == nil {
		t.Error("expected error for empty candidates")
	}
}

func TestImageFallbackCandidate_PreservesConfigIdentity(t *testing.T) {
	fc := NewFallbackChain(NewCooldownTracker(), nil)
	candidates := []FallbackCandidate{
		{Provider: "openai", Model: "vision", IdentityKey: "model_name:first", ConfigKey: "config:first"},
		{Provider: "openai", Model: "vision", IdentityKey: "model_name:second", ConfigKey: "config:second"},
	}
	var seen []string
	result, err := fc.ExecuteImageCandidate(
		context.Background(),
		candidates,
		func(_ context.Context, candidate FallbackCandidate) (*LLMResponse, error) {
			seen = append(seen, candidate.ConfigKey)
			if candidate.ConfigKey == "config:first" {
				return nil, errors.New("retry")
			}
			return &LLMResponse{Content: "ok"}, nil
		},
	)
	if err != nil {
		t.Fatalf("ExecuteImageCandidate() error = %v", err)
	}
	if len(seen) != 2 || seen[0] != "config:first" || seen[1] != "config:second" {
		t.Fatalf("candidate identities = %v, want [config:first config:second]", seen)
	}
	if result.IdentityKey != candidates[1].StableKey() {
		t.Fatalf("IdentityKey = %q, want %q", result.IdentityKey, candidates[1].StableKey())
	}
}

func TestFallbackCandidateStableKeyIncludesConfigIdentity(t *testing.T) {
	first := FallbackCandidate{IdentityKey: "model_name:shared", ConfigKey: "config:first"}
	second := FallbackCandidate{IdentityKey: "model_name:shared", ConfigKey: "config:second"}
	if first.StableKey() == second.StableKey() {
		t.Fatalf("StableKey() = %q for distinct configurations", first.StableKey())
	}
}

func TestFallbackExhaustedError_Message(t *testing.T) {
	e := &FallbackExhaustedError{
		Attempts: []FallbackAttempt{
			{
				Provider: "openai",
				Model:    "gpt-4",
				Error:    errors.New("rate limited"),
				Reason:   FailoverRateLimit,
				Duration: 500 * time.Millisecond,
			},
			{Provider: "anthropic", Model: "claude", Skipped: true},
		},
	}
	msg := e.Error()
	if msg == "" {
		t.Error("expected non-empty error message")
	}
}

func TestFallbackChain_AcquireEnforcesSingleCandidateRPM(t *testing.T) {
	ct := NewCooldownTracker()
	rl := NewRateLimiterRegistry()
	rl.Register("model_name:solo", 1)
	fc := NewFallbackChain(ct, rl)

	// The first acquire consumes the only burst token.
	if err := fc.Acquire(context.Background(), "model_name:solo"); err != nil {
		t.Fatalf("first Acquire() error = %v", err)
	}

	// The second acquire must block; a short deadline surfaces the cancellation.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := fc.Acquire(ctx, "model_name:solo"); err == nil {
		t.Fatal("expected Acquire() to block when the local RPM token is exhausted")
	}

	// Keys without a registered limiter are unrestricted.
	if err := fc.Acquire(context.Background(), "model_name:unlimited"); err != nil {
		t.Fatalf("Acquire() for unregistered key error = %v", err)
	}
}

func TestFallbackChain_AcquireNilChainIsNoop(t *testing.T) {
	var fc *FallbackChain
	if err := fc.Acquire(context.Background(), "any"); err != nil {
		t.Fatalf("nil chain Acquire() error = %v, want nil", err)
	}
}

func TestFallback_UnusableResponseFallsBack(t *testing.T) {
	assertFallbackErrorFallsBack(
		t,
		"openai",
		"gpt-4",
		&FailoverError{Reason: FailoverUnusable, Wrapped: errors.New("empty content")},
		"fallback ok",
		FailoverUnusable,
	)
}

func TestFallback_UnusableResponseDoesNotCooldownCandidate(t *testing.T) {
	ct := NewCooldownTracker()
	fc := NewFallbackChain(ct, nil)
	candidate := makeCandidate("openai", "gpt-4")

	run := func(ctx context.Context, provider, model string) (*LLMResponse, error) {
		return nil, &FailoverError{Reason: FailoverUnusable, Wrapped: errors.New("empty content")}
	}
	if _, err := fc.ExecuteCandidate(context.Background(), []FallbackCandidate{candidate}, runWrap(run)); err == nil {
		t.Fatal("expected the chain to report exhaustion")
	}
	// A provider that answered but produced nothing usable is still healthy:
	// the next request must try it again instead of skipping it on cooldown.
	if !ct.IsAvailable(candidate.StableKey()) {
		t.Fatal("unusable response must not put the candidate into cooldown")
	}
}
