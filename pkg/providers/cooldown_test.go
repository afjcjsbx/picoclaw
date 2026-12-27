package providers

import (
	"sync"
	"testing"
	"time"
)

func newTestTracker(now time.Time) (*CooldownTracker, *time.Time) {
	current := now
	ct := NewCooldownTracker()
	ct.nowFunc = func() time.Time { return current }
	return ct, &current
}

func TestCooldown_InitiallyAvailable(t *testing.T) {
	ct := NewCooldownTracker()
	if !ct.IsAvailable("openai") {
		t.Error("new provider should be available")
	}
	if ct.entries["openai"] != nil && ct.entries["openai"].ErrorCount != 0 {
		t.Error("new provider should have 0 errors")
	}
}

func TestCooldown_Reason(t *testing.T) {
	ct := NewCooldownTracker()
	ct.MarkFailure("openai", FailoverAuth)
	if got := ct.CooldownReason("openai"); got != FailoverAuth {
		t.Fatalf("CooldownReason(openai) = %q, want auth", got)
	}
	ct.MarkFailure("anthropic", FailoverBilling)
	if got := ct.CooldownReason("anthropic"); got != FailoverBilling {
		t.Fatalf("CooldownReason(anthropic) = %q, want billing", got)
	}
	if got := ct.CooldownReason("missing"); got != "" {
		t.Fatalf("CooldownReason(missing) = %q, want empty", got)
	}
}

func TestCooldown_StandardEscalation(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	// 1st error → 1 min cooldown
	ct.MarkFailure("openai", FailoverRateLimit)
	if ct.IsAvailable("openai") {
		t.Error("should be in cooldown after 1st error")
	}

	// Advance 61 seconds → available
	*current = now.Add(61 * time.Second)
	if !ct.IsAvailable("openai") {
		t.Error("should be available after 1 min cooldown")
	}

	// 2nd error → 5 min cooldown
	ct.MarkFailure("openai", FailoverRateLimit)
	*current = now.Add(61*time.Second + 4*time.Minute)
	if ct.IsAvailable("openai") {
		t.Error("should be in cooldown (5 min) after 2nd error")
	}
	*current = now.Add(61*time.Second + 6*time.Minute)
	if !ct.IsAvailable("openai") {
		t.Error("should be available after 5 min cooldown")
	}
}

func TestCooldown_StandardCap(t *testing.T) {
	// Verify formula: 1m, 5m, 25m, 1h, 1h, 1h...
	expected := []time.Duration{
		1 * time.Minute,
		5 * time.Minute,
		25 * time.Minute,
		1 * time.Hour,
		1 * time.Hour,
	}

	for i, want := range expected {
		got := calculateStandardCooldown(i + 1)
		if got != want {
			t.Errorf("calculateStandardCooldown(%d) = %v, want %v", i+1, got, want)
		}
	}
}

func TestCooldown_BillingEscalation(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	// 1st billing error → 5h cooldown
	ct.MarkFailure("openai", FailoverBilling)
	if ct.IsAvailable("openai") {
		t.Error("should be disabled after billing error")
	}

	// Advance 4h → still disabled
	*current = now.Add(4 * time.Hour)
	if ct.IsAvailable("openai") {
		t.Error("should still be disabled (5h cooldown)")
	}

	// Advance 5h + 1s → available
	*current = now.Add(5*time.Hour + 1*time.Second)
	if !ct.IsAvailable("openai") {
		t.Error("should be available after 5h billing cooldown")
	}
}

func TestCooldown_BillingCap(t *testing.T) {
	expected := []time.Duration{
		5 * time.Hour,
		10 * time.Hour,
		20 * time.Hour,
		24 * time.Hour,
		24 * time.Hour,
	}

	for i, want := range expected {
		got := calculateBillingCooldown(i + 1)
		if got != want {
			t.Errorf("calculateBillingCooldown(%d) = %v, want %v", i+1, got, want)
		}
	}
}

func TestCooldown_AmbiguousBillingDoesNotEscalateBillingCooldown(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	ct.MarkFailureWithoutBillingCooldown("anthropic", FailoverBilling)
	if got := ct.entries["anthropic"].FailureCounts[FailoverBilling]; got != 0 {
		t.Fatalf("billing failure count = %d, want 0 for an ambiguous verdict", got)
	}
	if ct.IsAvailable("anthropic") {
		t.Fatal("ambiguous billing should set the standard cooldown")
	}

	*current = now.Add(2 * time.Minute)
	if !ct.IsAvailable("anthropic") {
		t.Fatal("standard cooldown should expire after 2 minutes")
	}

	ct.MarkFailure("anthropic", FailoverBilling)
	if got := ct.CooldownRemaining("anthropic"); got != 5*time.Hour {
		t.Fatalf("confirmed billing cooldown = %v, want 5h", got)
	}
}

func TestCooldown_SuccessReset(t *testing.T) {
	ct := NewCooldownTracker()

	ct.MarkFailure("openai", FailoverRateLimit)
	ct.MarkFailure("openai", FailoverBilling)
	if ct.entries["openai"].ErrorCount != 2 {
		t.Errorf("error count = %d, want 2", ct.entries["openai"].ErrorCount)
	}

	ct.MarkSuccess("openai")
	if ct.entries["openai"].ErrorCount != 0 {
		t.Errorf("error count after success = %d, want 0", ct.entries["openai"].ErrorCount)
	}
	if !ct.IsAvailable("openai") {
		t.Error("should be available after success")
	}
	if ct.entries["openai"].FailureCounts[FailoverRateLimit] != 0 {
		t.Error("failure counts should be reset after success")
	}
	if ct.entries["openai"].FailureCounts[FailoverBilling] != 0 {
		t.Error("billing failure count should be reset after success")
	}
}

func TestCooldown_FailureWindowReset(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	// 4 errors → 1h cooldown
	for range 4 {
		ct.MarkFailure("openai", FailoverRateLimit)
		*current = current.Add(2 * time.Second) // small advance between errors
	}
	if ct.entries["openai"].ErrorCount != 4 {
		t.Errorf("error count = %d, want 4", ct.entries["openai"].ErrorCount)
	}

	// Advance 25 hours (past 24h failure window)
	*current = now.Add(25 * time.Hour)

	// Next error should reset counters first, then increment to 1
	ct.MarkFailure("openai", FailoverRateLimit)
	if ct.entries["openai"].ErrorCount != 1 {
		t.Errorf("error count after window reset = %d, want 1 (reset + 1)", ct.entries["openai"].ErrorCount)
	}
}

func TestCooldown_PerReasonTracking(t *testing.T) {
	ct := NewCooldownTracker()

	ct.MarkFailure("openai", FailoverRateLimit)
	ct.MarkFailure("openai", FailoverRateLimit)
	ct.MarkFailure("openai", FailoverBilling)
	ct.MarkFailure("openai", FailoverAuth)

	if ct.entries["openai"].FailureCounts[FailoverRateLimit] != 2 {
		t.Errorf("rate_limit count = %d, want 2", ct.entries["openai"].FailureCounts[FailoverRateLimit])
	}
	if ct.entries["openai"].FailureCounts[FailoverBilling] != 1 {
		t.Errorf("billing count = %d, want 1", ct.entries["openai"].FailureCounts[FailoverBilling])
	}
	if ct.entries["openai"].FailureCounts[FailoverAuth] != 1 {
		t.Errorf("auth count = %d, want 1", ct.entries["openai"].FailureCounts[FailoverAuth])
	}
	if ct.entries["openai"].ErrorCount != 4 {
		t.Errorf("total error count = %d, want 4", ct.entries["openai"].ErrorCount)
	}
}

func TestCooldown_BillingTakesPrecedence(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	// Standard cooldown (1 min) + billing disable (5h)
	ct.MarkFailure("openai", FailoverRateLimit) // 1 min cooldown
	ct.MarkFailure("openai", FailoverBilling)   // 5h disable

	// After 2 min: standard cooldown expired but billing still active
	*current = now.Add(2 * time.Minute)
	if ct.IsAvailable("openai") {
		t.Error("billing disable should take precedence over standard cooldown")
	}

	// After 5h + 1s: both expired
	*current = now.Add(5*time.Hour + 1*time.Second)
	if !ct.IsAvailable("openai") {
		t.Error("should be available after all cooldowns expire")
	}
}

func TestCooldown_CooldownRemaining(t *testing.T) {
	now := time.Now()
	ct, current := newTestTracker(now)

	// No failures → 0 remaining
	if ct.CooldownRemaining("openai") != 0 {
		t.Error("expected 0 remaining for new provider")
	}

	ct.MarkFailure("openai", FailoverRateLimit)

	*current = now.Add(30 * time.Second)
	remaining := ct.CooldownRemaining("openai")
	if remaining <= 0 || remaining > 1*time.Minute {
		t.Errorf("remaining = %v, expected ~30s", remaining)
	}
}

func TestCooldown_SuccessOnUnknownProvider(t *testing.T) {
	ct := NewCooldownTracker()
	// Should not panic
	ct.MarkSuccess("nonexistent")
	if !ct.IsAvailable("nonexistent") {
		t.Error("nonexistent provider should be available")
	}
}

func TestCooldown_ConcurrentAccess(t *testing.T) {
	ct := NewCooldownTracker()
	var wg sync.WaitGroup

	for range 100 {
		wg.Add(3)
		go func() {
			defer wg.Done()
			ct.MarkFailure("openai", FailoverRateLimit)
		}()
		go func() {
			defer wg.Done()
			ct.IsAvailable("openai")
		}()
		go func() {
			defer wg.Done()
			ct.MarkSuccess("openai")
		}()
	}

	wg.Wait()
	// If we got here without panic, concurrent access is safe
}

func TestCooldown_MultipleProviders(t *testing.T) {
	ct := NewCooldownTracker()

	ct.MarkFailure("openai", FailoverRateLimit)
	ct.MarkFailure("anthropic", FailoverBilling)

	if ct.IsAvailable("openai") {
		t.Error("openai should be in cooldown")
	}
	if ct.IsAvailable("anthropic") {
		t.Error("anthropic should be in cooldown")
	}
	// groq was never touched
	if !ct.IsAvailable("groq") {
		t.Error("groq should be available")
	}
}
