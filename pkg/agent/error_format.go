package agent

import (
	"context"
	"errors"
	"fmt"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
)

const (
	providerFailureNotice  = "The model provider could not complete the request. Please try again."
	networkFailureNotice   = "Could not reach the model provider. Please try again."
	rateLimitFailureNotice = "The model provider is rate limiting requests. Please try again shortly."
	timeoutFailureNotice   = "The model request timed out. Please try again."
	billingFailureNotice   = "The model provider rejected the request because the account has no available quota or credits."
	formatFailureNotice    = "The model provider rejected the request. Check the model configuration or shorten the request."
	turnFailureNotice      = "Error processing message. Please try again."
)

// turnFailure is the channel-agnostic presentation of a failed turn. Notice is
// safe to show to users; Cause stays server-side for logging.
type turnFailure struct {
	Outbound bus.OutboundError
	Notice   string
	Cause    error
}

// classifyTurnFailure maps an internal turn error to a stable public
// classification and a safe notice. Raw provider error text must never be
// placed in Notice.
func classifyTurnFailure(err error) turnFailure {
	if err == nil {
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorTurn, Retryable: true},
			Notice:   turnFailureNotice,
		}
	}

	if kind, ok := providers.ClassifyAuthError(err); ok {
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorAuth, Retryable: false},
			Notice:   authErrorFriendlyMessage(kind),
			Cause:    err,
		}
	}

	if errors.Is(err, context.DeadlineExceeded) {
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorTimeout, Retryable: true},
			Notice:   timeoutFailureNotice,
			Cause:    err,
		}
	}

	switch providerFailureReason(err) {
	case providers.FailoverAuth:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorAuth, Retryable: false},
			Notice:   authErrorFriendlyMessage(providers.AuthErrorGeneric),
			Cause:    err,
		}
	case providers.FailoverRateLimit, providers.FailoverOverloaded:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorRateLimit, Retryable: true},
			Notice:   rateLimitFailureNotice,
			Cause:    err,
		}
	case providers.FailoverTimeout:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorTimeout, Retryable: true},
			Notice:   timeoutFailureNotice,
			Cause:    err,
		}
	case providers.FailoverNetwork:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorProvider, Retryable: true},
			Notice:   networkFailureNotice,
			Cause:    err,
		}
	case providers.FailoverBilling:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorProvider, Retryable: false},
			Notice:   billingFailureNotice,
			Cause:    err,
		}
	case providers.FailoverFormat, providers.FailoverContextOverflow:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorProvider, Retryable: false},
			Notice:   formatFailureNotice,
			Cause:    err,
		}
	case providers.FailoverUnknown, "":
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorTurn, Retryable: true},
			Notice:   turnFailureNotice,
			Cause:    err,
		}
	default:
		return turnFailure{
			Outbound: bus.OutboundError{Code: bus.OutboundErrorProvider, Retryable: true},
			Notice:   providerFailureNotice,
			Cause:    err,
		}
	}
}

func providerFailureReason(err error) providers.FailoverReason {
	if failErr := providers.ClassifyError(err, "", ""); failErr != nil {
		return failErr.Reason
	}

	var exhausted *providers.FallbackExhaustedError
	if errors.As(err, &exhausted) && exhausted != nil {
		for i := len(exhausted.Attempts) - 1; i >= 0; i-- {
			attempt := exhausted.Attempts[i]
			if attempt.Skipped {
				continue
			}
			if attempt.Reason != "" {
				return attempt.Reason
			}
			if attempt.Error != nil {
				if failErr := providers.ClassifyError(attempt.Error, "", ""); failErr != nil {
					return failErr.Reason
				}
			}
			return providers.FailoverUnknown
		}
	}
	return providers.FailoverUnknown
}

func newPanicTurnFailure(r any) turnFailure {
	return turnFailure{
		Outbound: bus.OutboundError{Code: bus.OutboundErrorInternal, Retryable: true},
		Notice:   panicNoticeMessage,
		Cause:    fmt.Errorf("panic: %v", r),
	}
}

func authErrorFriendlyMessage(kind providers.AuthErrorKind) string {
	switch kind {
	case providers.AuthErrorInvalidAPIKey:
		return "Authentication failed: the API key appears to be invalid. Check the API key configured for this model or provider."
	case providers.AuthErrorMissingAPIKey:
		return "Authentication failed: no API key is configured for this model or provider. Add an API key in the model settings or config."
	case providers.AuthErrorExpiredToken:
		return "Authentication failed: the saved login or token appears to be expired. Re-authenticate the provider."
	default:
		return "Authentication failed: check the API key, token, OAuth login, or provider permissions for this model."
	}
}
