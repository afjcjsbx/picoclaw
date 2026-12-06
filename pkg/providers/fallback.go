package providers

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// FallbackChain orchestrates model fallback across multiple candidates.
type FallbackChain struct {
	cooldown *CooldownTracker
	rl       *RateLimiterRegistry
}

// FallbackCandidate represents one model/provider to try.
type FallbackCandidate struct {
	Provider    string
	Model       string
	DisplayName string // optional configured alias/raw model label for persistence/UI
	RPM         int    // requests per minute; 0 means unrestricted
	IdentityKey string // optional stable config identity for cooldown/rate limiting
	ConfigIndex int    // optional 1-based model_list index selected during resolution
	ConfigKey   string // optional hashed model_list identity, stable across reordering
}

// StableKey returns the candidate's config-level identity when available,
// otherwise it falls back to the runtime provider/model key.
func (c FallbackCandidate) StableKey() string {
	if configKey := strings.TrimSpace(c.ConfigKey); configKey != "" {
		if identityKey := strings.TrimSpace(c.IdentityKey); identityKey != "" {
			return identityKey + "|" + configKey
		}
		return configKey
	}
	if key := strings.TrimSpace(c.IdentityKey); key != "" {
		return key
	}
	return ModelKey(c.Provider, c.Model)
}

// FallbackResult contains the successful response and metadata about all attempts.
type FallbackResult struct {
	Response    *LLMResponse
	Provider    string
	Model       string
	IdentityKey string
	Attempts    []FallbackAttempt
}

// FallbackAttempt records one attempt in the fallback chain.
type FallbackAttempt struct {
	Provider string
	Model    string
	Error    error
	Reason   FailoverReason
	Duration time.Duration
	Skipped  bool // true if skipped due to cooldown
}

// NewFallbackChain creates a new fallback chain with the given cooldown tracker
// and rate limiter registry.
func NewFallbackChain(cooldown *CooldownTracker, rl *RateLimiterRegistry) *FallbackChain {
	return &FallbackChain{cooldown: cooldown, rl: rl}
}

// Acquire enforces the local rate limit for a candidate identity. It blocks
// until a token is available or ctx is canceled, and is a no-op when no limiter
// is registered for the key (RPM == 0).
//
// ExecuteCandidate already acquires a token per candidate for multi-candidate
// configs. Callers use Acquire for the single-candidate path, where the fallback
// chain is not otherwise involved, so a configured RPM limit is honored even
// without fallbacks and while streaming.
func (fc *FallbackChain) Acquire(ctx context.Context, key string) error {
	if fc == nil || fc.rl == nil {
		return nil
	}
	return fc.rl.Wait(ctx, key)
}

// tryRL enforces the per-candidate local rate limit.
// Returns (skip=true, nil) when the caller should skip to the next candidate,
// or (skip=true, err) when ctx was canceled and the chain must abort.
// Returns (false, nil) when a token was acquired and execution can proceed.
func (fc *FallbackChain) tryRL(ctx context.Context, key string, isLast bool) (skip bool, waitErr error) {
	if fc.rl == nil {
		return false, nil
	}
	if fc.rl.TryAcquire(key) {
		return false, nil
	}
	if !isLast {
		return true, nil
	}
	return true, fc.rl.Wait(ctx, key)
}

// callPolicy describes how one class of fallback calls treats failures. The
// candidate loop, rate limiting and attempt bookkeeping are shared; text and
// image calls differ only in error classification and cooldown involvement.
type callPolicy struct {
	kind              string
	useCooldown       bool
	abortUnclassified bool
	classify          func(error, FallbackCandidate) *FailoverError
}

var textCallPolicy = callPolicy{
	kind:              "fallback",
	useCooldown:       true,
	abortUnclassified: true,
	classify: func(err error, candidate FallbackCandidate) *FailoverError {
		return ClassifyError(err, candidate.Provider, candidate.Model)
	},
}

var imageCallPolicy = callPolicy{
	kind:        "image fallback",
	useCooldown: false,
	classify: func(err error, candidate FallbackCandidate) *FailoverError {
		msg := strings.ToLower(err.Error())
		if IsImageDimensionError(msg) || IsImageSizeError(msg) {
			return &FailoverError{
				Reason:   FailoverFormat,
				Provider: candidate.Provider,
				Model:    candidate.Model,
				Wrapped:  err,
			}
		}
		return nil
	},
}

// ExecuteCandidate runs the text fallback chain. The complete candidate is
// passed to the caller so model-list identity metadata remains available.
func (fc *FallbackChain) ExecuteCandidate(
	ctx context.Context,
	candidates []FallbackCandidate,
	run func(ctx context.Context, candidate FallbackCandidate) (*LLMResponse, error),
) (*FallbackResult, error) {
	return fc.runCandidates(ctx, candidates, run, textCallPolicy)
}

// ExecuteImageCandidate runs the image fallback chain, preserving model-list
// identity metadata for each attempt.
func (fc *FallbackChain) ExecuteImageCandidate(
	ctx context.Context,
	candidates []FallbackCandidate,
	run func(ctx context.Context, candidate FallbackCandidate) (*LLMResponse, error),
) (*FallbackResult, error) {
	return fc.runCandidates(ctx, candidates, run, imageCallPolicy)
}

func (fc *FallbackChain) runCandidates(
	ctx context.Context,
	candidates []FallbackCandidate,
	run func(ctx context.Context, candidate FallbackCandidate) (*LLMResponse, error),
	policy callPolicy,
) (*FallbackResult, error) {
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%s: no candidates configured", policy.kind)
	}

	result := &FallbackResult{
		Attempts: make([]FallbackAttempt, 0, len(candidates)),
	}
	last := len(candidates) - 1

	for i, candidate := range candidates {
		// Check context before each attempt.
		if ctx.Err() == context.Canceled {
			return nil, context.Canceled
		}

		// Check cooldown per stable candidate identity, not just provider/model.
		// This allows aliases and multi-key configs to fail over independently.
		// Image calls skip the tracker entirely: they must not bench a model
		// because of a request-specific image failure.
		key := candidate.StableKey()
		if policy.useCooldown && !fc.cooldown.IsAvailable(key) {
			remaining := fc.cooldown.CooldownRemaining(key)
			skipReason := fc.cooldown.CooldownReason(key)
			if skipReason == "" {
				skipReason = FailoverRateLimit
			}
			result.Attempts = append(result.Attempts, FallbackAttempt{
				Provider: candidate.Provider,
				Model:    candidate.Model,
				Skipped:  true,
				Reason:   skipReason,
				Error: fmt.Errorf(
					"%s in cooldown (%s remaining): %s",
					key,
					remaining.Round(time.Second),
					skipReason,
				),
			})
			continue
		}

		// Enforce per-candidate rate limit before calling the provider.
		// If this candidate is locally saturated, try other candidates first.
		if skip, waitErr := fc.tryRL(ctx, key, i == last); skip {
			errVal := waitErr
			if errVal == nil {
				errVal = fmt.Errorf("%s waiting for local rate limit token", key)
			}
			result.Attempts = append(result.Attempts, FallbackAttempt{
				Provider: candidate.Provider,
				Model:    candidate.Model,
				Skipped:  true,
				Reason:   FailoverRateLimit,
				Error:    errVal,
			})
			if waitErr != nil {
				return nil, waitErr
			}
			continue
		}

		start := time.Now()
		resp, err := run(ctx, candidate)
		elapsed := time.Since(start)

		if err == nil {
			if policy.useCooldown {
				fc.cooldown.MarkSuccess(key)
			}
			result.Response = resp
			result.Provider = candidate.Provider
			result.Model = candidate.Model
			result.IdentityKey = key
			return result, nil
		}

		// Context cancellation: abort immediately, no fallback.
		if ctx.Err() == context.Canceled {
			result.Attempts = append(result.Attempts, FallbackAttempt{
				Provider: candidate.Provider,
				Model:    candidate.Model,
				Error:    err,
				Duration: elapsed,
			})
			return nil, context.Canceled
		}

		failErr := policy.classify(err, candidate)
		if failErr == nil {
			result.Attempts = append(result.Attempts, FallbackAttempt{
				Provider: candidate.Provider,
				Model:    candidate.Model,
				Error:    err,
				Duration: elapsed,
			})
			if policy.abortUnclassified {
				// Unclassifiable text error: do not fallback, return immediately.
				return nil, fmt.Errorf("%s: unclassified error from %s/%s: %w",
					policy.kind, candidate.Provider, candidate.Model, err)
			}
			if i == last {
				return nil, &FallbackExhaustedError{Attempts: result.Attempts}
			}
			continue
		}

		result.Attempts = append(result.Attempts, FallbackAttempt{
			Provider: candidate.Provider,
			Model:    candidate.Model,
			Error:    failErr,
			Reason:   failErr.Reason,
			Duration: elapsed,
		})

		// Non-retriable error: abort immediately.
		if !failErr.IsRetriable() {
			return nil, failErr
		}

		// Retriable error: mark failure and continue to next candidate.
		// An unusable response means the provider answered but produced nothing
		// we can use, so it is not put into cooldown: the next request should
		// try it again instead of silently skipping it for a while.
		if policy.useCooldown && failErr.Reason != FailoverUnusable {
			if failErr.Reason == FailoverBilling && failErr.BillingUnverified {
				fc.cooldown.MarkFailureWithoutBillingCooldown(key, failErr.Reason)
			} else {
				fc.cooldown.MarkFailure(key, failErr.Reason)
			}
		}

		if i == last {
			return nil, &FallbackExhaustedError{Attempts: result.Attempts}
		}
	}

	// All candidates were skipped (all in cooldown).
	return nil, &FallbackExhaustedError{Attempts: result.Attempts}
}

// FallbackExhaustedError indicates all fallback candidates were tried and failed.
type FallbackExhaustedError struct {
	Attempts []FallbackAttempt
}

func (e *FallbackExhaustedError) Error() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("fallback: all %d candidates failed:", len(e.Attempts)))
	for i, a := range e.Attempts {
		if a.Skipped {
			sb.WriteString(fmt.Sprintf("\n  [%d] %s/%s: skipped (cooldown)", i+1, a.Provider, a.Model))
		} else {
			sb.WriteString(fmt.Sprintf("\n  [%d] %s/%s: %v (reason=%s, %s)",
				i+1, a.Provider, a.Model, a.Error, a.Reason, a.Duration.Round(time.Millisecond)))
		}
	}
	return sb.String()
}
