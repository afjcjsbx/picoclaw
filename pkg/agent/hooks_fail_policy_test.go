package agent

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	runtimeevents "github.com/afjcjsbx/picoclaw/pkg/events"
	"github.com/afjcjsbx/picoclaw/pkg/providers"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

type policyTestHook struct {
	beforeTool func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error)
	beforeLLM  func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error)
	afterTool  func(ctx context.Context, result *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error)
	afterLLM   func(ctx context.Context, resp *LLMHookResponse) (*LLMHookResponse, HookDecision, error)
	approve    func(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error)
}

func (h *policyTestHook) BeforeTool(
	ctx context.Context,
	call *ToolCallHookRequest,
) (*ToolCallHookRequest, HookDecision, error) {
	if h.beforeTool != nil {
		return h.beforeTool(ctx, call)
	}
	return call, HookDecision{Action: HookActionContinue}, nil
}

func (h *policyTestHook) BeforeLLM(
	ctx context.Context,
	req *LLMHookRequest,
) (*LLMHookRequest, HookDecision, error) {
	if h.beforeLLM != nil {
		return h.beforeLLM(ctx, req)
	}
	return req, HookDecision{Action: HookActionContinue}, nil
}

func (h *policyTestHook) AfterTool(
	ctx context.Context,
	result *ToolResultHookResponse,
) (*ToolResultHookResponse, HookDecision, error) {
	if h.afterTool != nil {
		return h.afterTool(ctx, result)
	}
	return result, HookDecision{Action: HookActionContinue}, nil
}

func (h *policyTestHook) AfterLLM(
	ctx context.Context,
	resp *LLMHookResponse,
) (*LLMHookResponse, HookDecision, error) {
	if h.afterLLM != nil {
		return h.afterLLM(ctx, resp)
	}
	return resp, HookDecision{Action: HookActionContinue}, nil
}

func (h *policyTestHook) ApproveTool(
	ctx context.Context,
	req *ToolApprovalRequest,
) (ApprovalDecision, error) {
	if h.approve != nil {
		return h.approve(ctx, req)
	}
	return ApprovalDecision{Approved: true}, nil
}

func toolFailureHook(
	err error,
	block bool,
) func(context.Context, *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
	return func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
		if block {
			<-ctx.Done()
			return call, HookDecision{}, ctx.Err()
		}
		return call, HookDecision{}, err
	}
}

func llmFailureHook(
	err error,
	block bool,
) func(context.Context, *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
	return func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
		if block {
			<-ctx.Done()
			return req, HookDecision{}, ctx.Err()
		}
		return req, HookDecision{}, err
	}
}

func TestHookManager_BeforeTool_FailsClosedOnErrorAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		block       bool
		timeout     time.Duration
		wantOutcome HookOutcome
		wantReason  string
	}{
		{
			name:        "error",
			err:         errors.New("policy engine crashed"),
			wantOutcome: HookOutcomeHookError,
			wantReason:  `before_tool hook "policy-guard" failed: policy engine crashed`,
		},
		{
			name:        "timeout",
			block:       true,
			timeout:     20 * time.Millisecond,
			wantOutcome: HookOutcomeHookTimeout,
			wantReason:  `before_tool hook "policy-guard" timed out after 20ms`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			defer hm.Close()
			if tc.timeout > 0 {
				hm.ConfigureTimeouts(0, tc.timeout, 0)
			}
			if err := hm.Mount(NamedHook("policy-guard", &policyTestHook{
				beforeTool: toolFailureHook(tc.err, tc.block),
			})); err != nil {
				t.Fatalf("Mount() error = %v", err)
			}

			got, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
			if got == nil || got.Tool != "bash" {
				t.Fatalf("BeforeTool() request = %+v, want original tool preserved", got)
			}
			if decision.Action != HookActionDenyTool {
				t.Fatalf("BeforeTool() action = %q, want %q", decision.Action, HookActionDenyTool)
			}
			if decision.Outcome != tc.wantOutcome {
				t.Fatalf("BeforeTool() outcome = %q, want %q", decision.Outcome, tc.wantOutcome)
			}
			if decision.Reason != tc.wantReason {
				t.Fatalf("BeforeTool() reason = %q, want %q", decision.Reason, tc.wantReason)
			}
		})
	}
}

func TestHookManager_BeforeTool_FailedGuardBlocksEvenIfLaterHookAllows(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()

	var laterCalled atomic.Bool
	if err := hm.Mount(HookRegistration{
		Name:     "policy-guard",
		Priority: 0,
		Hook: &policyTestHook{
			beforeTool: toolFailureHook(errors.New("boom"), false),
		},
	}); err != nil {
		t.Fatalf("Mount(guard) error = %v", err)
	}
	if err := hm.Mount(HookRegistration{
		Name:     "later-allow",
		Priority: 10,
		Hook: &policyTestHook{
			beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
				laterCalled.Store(true)
				return call, HookDecision{Action: HookActionContinue}, nil
			},
		},
	}); err != nil {
		t.Fatalf("Mount(allow) error = %v", err)
	}

	_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
	if decision.Action != HookActionDenyTool || decision.Outcome != HookOutcomeHookError {
		t.Fatalf("BeforeTool() = %+v, want fail-closed deny", decision)
	}
	if laterCalled.Load() {
		t.Fatal("later hook ran after an earlier guard failed; a failing guard must decide immediately")
	}
}

func TestHookManager_BeforeTool_FailOpenOptIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		block   bool
		timeout time.Duration
	}{
		{name: "error", err: errors.New("boom")},
		{name: "timeout", block: true, timeout: 20 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("alone_continues", func(t *testing.T) {
				hm := NewHookManager(nil)
				defer hm.Close()
				if tc.timeout > 0 {
					hm.ConfigureTimeouts(0, tc.timeout, 0)
				}
				if err := hm.Mount(HookRegistration{
					Name:     "optional-guard",
					FailOpen: true,
					Hook: &policyTestHook{
						beforeTool: toolFailureHook(tc.err, tc.block),
					},
				}); err != nil {
					t.Fatalf("Mount() error = %v", err)
				}

				got, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
				if got == nil || got.Tool != "bash" {
					t.Fatalf("BeforeTool() request = %+v, want original tool preserved", got)
				}
				if decision.Action != HookActionContinue {
					t.Fatalf("BeforeTool() = %+v, want continue with fail_open", decision)
				}
			})

			t.Run("later_deny_still_applies", func(t *testing.T) {
				hm := NewHookManager(nil)
				defer hm.Close()
				if tc.timeout > 0 {
					hm.ConfigureTimeouts(0, tc.timeout, 0)
				}
				if err := hm.Mount(HookRegistration{
					Name:     "optional-guard",
					Priority: 0,
					FailOpen: true,
					Hook: &policyTestHook{
						beforeTool: toolFailureHook(tc.err, tc.block),
					},
				}); err != nil {
					t.Fatalf("Mount(optional) error = %v", err)
				}
				if err := hm.Mount(HookRegistration{
					Name:     "hard-deny",
					Priority: 10,
					Hook: &policyTestHook{
						beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
							return call, HookDecision{Action: HookActionDenyTool, Reason: "denied by later hook"}, nil
						},
					},
				}); err != nil {
					t.Fatalf("Mount(deny) error = %v", err)
				}

				_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
				if decision.Action != HookActionDenyTool {
					t.Fatalf("BeforeTool() action = %q, want %q", decision.Action, HookActionDenyTool)
				}
				if decision.Outcome != HookOutcomeDenied {
					t.Fatalf("BeforeTool() outcome = %q, want %q", decision.Outcome, HookOutcomeDenied)
				}
				if decision.Reason != "denied by later hook" {
					t.Fatalf("BeforeTool() reason = %q", decision.Reason)
				}
			})
		})
	}
}

func TestHookManager_BeforeTool_ExplicitDenyHasPolicyOutcome(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()

	if err := hm.Mount(NamedHook("deny-hook", &denyToolHook{
		denyTools: map[string]bool{"bash": true},
	})); err != nil {
		t.Fatalf("Mount() error = %v", err)
	}

	_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
	if decision.Action != HookActionDenyTool {
		t.Fatalf("BeforeTool() action = %q, want %q", decision.Action, HookActionDenyTool)
	}
	if decision.Outcome != HookOutcomeDenied {
		t.Fatalf("BeforeTool() outcome = %q, want %q", decision.Outcome, HookOutcomeDenied)
	}
}

func TestHookManager_HealthyPolicyDecisionsCarryDeniedOutcome(t *testing.T) {
	for _, tc := range []struct {
		name string
		hook *policyTestHook
		call func(*HookManager) HookDecision
	}{
		{
			name: "before_tool_deny_tool",
			hook: &policyTestHook{
				beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
					return call, HookDecision{Action: HookActionDenyTool, Reason: "policy says no"}, nil
				},
			},
			call: func(hm *HookManager) HookDecision {
				_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
				return decision
			},
		},
		{
			name: "before_tool_abort_turn",
			hook: &policyTestHook{
				beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
					return call, HookDecision{Action: HookActionAbortTurn, Reason: "policy says no"}, nil
				},
			},
			call: func(hm *HookManager) HookDecision {
				_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
				return decision
			},
		},
		{
			name: "before_tool_hard_abort",
			hook: &policyTestHook{
				beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
					return call, HookDecision{Action: HookActionHardAbort, Reason: "policy says no"}, nil
				},
			},
			call: func(hm *HookManager) HookDecision {
				_, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
				return decision
			},
		},
		{
			name: "before_llm_abort_turn",
			hook: &policyTestHook{
				beforeLLM: func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
					return req, HookDecision{Action: HookActionAbortTurn, Reason: "policy says no"}, nil
				},
			},
			call: func(hm *HookManager) HookDecision {
				_, decision := hm.BeforeLLM(context.Background(), &LLMHookRequest{Model: "test-model"})
				return decision
			},
		},
		{
			name: "before_llm_hard_abort",
			hook: &policyTestHook{
				beforeLLM: func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
					return req, HookDecision{Action: HookActionHardAbort, Reason: "policy says no"}, nil
				},
			},
			call: func(hm *HookManager) HookDecision {
				_, decision := hm.BeforeLLM(context.Background(), &LLMHookRequest{Model: "test-model"})
				return decision
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			defer hm.Close()
			if err := hm.Mount(NamedHook("policy-hook", tc.hook)); err != nil {
				t.Fatalf("Mount() error = %v", err)
			}
			decision := tc.call(hm)
			if decision.Outcome != HookOutcomeDenied {
				t.Fatalf("decision = %+v, want outcome %q", decision, HookOutcomeDenied)
			}
			if decision.Reason != "policy says no" {
				t.Fatalf("decision reason = %q, want hook reason preserved", decision.Reason)
			}
		})
	}
}

func TestHookManager_BeforeLLM_FailsClosedOnErrorAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		block       bool
		timeout     time.Duration
		wantOutcome HookOutcome
		wantReason  string
	}{
		{
			name:        "error",
			err:         errors.New("policy offline"),
			wantOutcome: HookOutcomeHookError,
			wantReason:  `before_llm hook "llm-guard" failed: policy offline`,
		},
		{
			name:        "timeout",
			block:       true,
			timeout:     20 * time.Millisecond,
			wantOutcome: HookOutcomeHookTimeout,
			wantReason:  `before_llm hook "llm-guard" timed out after 20ms`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			defer hm.Close()
			if tc.timeout > 0 {
				hm.ConfigureTimeouts(0, tc.timeout, 0)
			}
			if err := hm.Mount(NamedHook("llm-guard", &policyTestHook{
				beforeLLM: llmFailureHook(tc.err, tc.block),
			})); err != nil {
				t.Fatalf("Mount() error = %v", err)
			}

			req, decision := hm.BeforeLLM(context.Background(), &LLMHookRequest{Model: "test-model"})
			if req == nil {
				t.Fatal("BeforeLLM() returned nil request, want current request")
			}
			if decision.Action != HookActionAbortTurn {
				t.Fatalf("BeforeLLM() action = %q, want %q", decision.Action, HookActionAbortTurn)
			}
			if decision.Outcome != tc.wantOutcome {
				t.Fatalf("BeforeLLM() outcome = %q, want %q", decision.Outcome, tc.wantOutcome)
			}
			if decision.Reason != tc.wantReason {
				t.Fatalf("BeforeLLM() reason = %q, want %q", decision.Reason, tc.wantReason)
			}
		})
	}
}

func TestHookManager_BeforeLLM_FailedGuardBlocksEvenIfLaterHookModifies(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()

	var laterCalled atomic.Bool
	if err := hm.Mount(HookRegistration{
		Name:     "llm-guard",
		Priority: 0,
		Hook: &policyTestHook{
			beforeLLM: llmFailureHook(errors.New("boom"), false),
		},
	}); err != nil {
		t.Fatalf("Mount(guard) error = %v", err)
	}
	if err := hm.Mount(HookRegistration{
		Name:     "later-modify",
		Priority: 10,
		Hook: &policyTestHook{
			beforeLLM: func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
				laterCalled.Store(true)
				next := req.Clone()
				next.Model = "modified-model"
				return next, HookDecision{Action: HookActionModify}, nil
			},
		},
	}); err != nil {
		t.Fatalf("Mount(modify) error = %v", err)
	}

	_, decision := hm.BeforeLLM(context.Background(), &LLMHookRequest{Model: "test-model"})
	if decision.Action != HookActionAbortTurn || decision.Outcome != HookOutcomeHookError {
		t.Fatalf("BeforeLLM() = %+v, want fail-closed abort", decision)
	}
	if laterCalled.Load() {
		t.Fatal("later hook ran after an earlier guard failed; a failing guard must decide immediately")
	}
}

func TestHookManager_BeforeLLM_FailOpenOptIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		err     error
		block   bool
		timeout time.Duration
	}{
		{name: "error", err: errors.New("boom")},
		{name: "timeout", block: true, timeout: 20 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			defer hm.Close()
			if tc.timeout > 0 {
				hm.ConfigureTimeouts(0, tc.timeout, 0)
			}
			if err := hm.Mount(HookRegistration{
				Name:     "optional-llm-guard",
				Priority: 0,
				FailOpen: true,
				Hook: &policyTestHook{
					beforeLLM: llmFailureHook(tc.err, tc.block),
				},
			}); err != nil {
				t.Fatalf("Mount(optional) error = %v", err)
			}
			if err := hm.Mount(HookRegistration{
				Name:     "later-modify",
				Priority: 10,
				Hook: &policyTestHook{
					beforeLLM: func(ctx context.Context, req *LLMHookRequest) (*LLMHookRequest, HookDecision, error) {
						next := req.Clone()
						next.Model = "modified-model"
						return next, HookDecision{Action: HookActionModify}, nil
					},
				},
			}); err != nil {
				t.Fatalf("Mount(modify) error = %v", err)
			}

			req, decision := hm.BeforeLLM(context.Background(), &LLMHookRequest{Model: "test-model"})
			if decision.Action != HookActionContinue {
				t.Fatalf("BeforeLLM() action = %q, want %q", decision.Action, HookActionContinue)
			}
			if req == nil || req.Model != "modified-model" {
				t.Fatalf("BeforeLLM() request = %+v, want later hook modification to apply", req)
			}
		})
	}
}

func TestHookManager_AfterStagesFailOpenOnErrorAndTimeout(t *testing.T) {
	afterHook := func(err error, block bool) *policyTestHook {
		return &policyTestHook{
			afterLLM: func(ctx context.Context, resp *LLMHookResponse) (*LLMHookResponse, HookDecision, error) {
				if block {
					<-ctx.Done()
					return nil, HookDecision{}, ctx.Err()
				}
				return nil, HookDecision{}, err
			},
			afterTool: func(ctx context.Context, result *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error) {
				if block {
					<-ctx.Done()
					return nil, HookDecision{}, ctx.Err()
				}
				return nil, HookDecision{}, err
			},
		}
	}

	for _, tc := range []struct {
		name    string
		err     error
		block   bool
		timeout time.Duration
	}{
		{name: "error", err: errors.New("after boom")},
		{name: "timeout", block: true, timeout: 20 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("after_llm_keeps_response", func(t *testing.T) {
				hm := NewHookManager(nil)
				defer hm.Close()
				if tc.timeout > 0 {
					hm.ConfigureTimeouts(0, tc.timeout, 0)
				}
				if err := hm.Mount(NamedHook("after-llm", afterHook(tc.err, tc.block))); err != nil {
					t.Fatalf("Mount() error = %v", err)
				}

				resp, decision := hm.AfterLLM(context.Background(), &LLMHookResponse{
					Model:    "test-model",
					Response: &providers.LLMResponse{Content: "original"},
				})
				if decision.Action != HookActionContinue {
					t.Fatalf("AfterLLM() decision = %+v, want continue", decision)
				}
				if resp == nil || resp.Response == nil || resp.Response.Content != "original" {
					t.Fatalf("AfterLLM() response = %+v, want original content preserved", resp)
				}
			})

			t.Run("after_tool_keeps_result", func(t *testing.T) {
				hm := NewHookManager(nil)
				defer hm.Close()
				if tc.timeout > 0 {
					hm.ConfigureTimeouts(0, tc.timeout, 0)
				}
				if err := hm.Mount(NamedHook("after-tool", afterHook(tc.err, tc.block))); err != nil {
					t.Fatalf("Mount() error = %v", err)
				}

				result, decision := hm.AfterTool(context.Background(), &ToolResultHookResponse{
					Tool:   "echo",
					Result: &toolshared.ToolResult{ForLLM: "original"},
				})
				if decision.Action != HookActionContinue {
					t.Fatalf("AfterTool() decision = %+v, want continue", decision)
				}
				if result == nil || result.Result == nil || result.Result.ForLLM != "original" {
					t.Fatalf("AfterTool() result = %+v, want original result preserved", result)
				}
			})
		})
	}
}

func TestHookManager_AfterTool_FailedHookContinuesToNextHook(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()

	if err := hm.Mount(HookRegistration{
		Name:     "failing-after-tool",
		Priority: 0,
		Hook: &policyTestHook{
			afterTool: func(ctx context.Context, result *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error) {
				return nil, HookDecision{}, errors.New("boom")
			},
		},
	}); err != nil {
		t.Fatalf("Mount(failing) error = %v", err)
	}
	if err := hm.Mount(HookRegistration{
		Name:     "modifying-after-tool",
		Priority: 10,
		Hook: &policyTestHook{
			afterTool: func(ctx context.Context, result *ToolResultHookResponse) (*ToolResultHookResponse, HookDecision, error) {
				next := result.Clone()
				next.Result.ForLLM = "modified"
				return next, HookDecision{Action: HookActionModify}, nil
			},
		},
	}); err != nil {
		t.Fatalf("Mount(modifying) error = %v", err)
	}

	result, decision := hm.AfterTool(context.Background(), &ToolResultHookResponse{
		Tool:   "echo",
		Result: &toolshared.ToolResult{ForLLM: "original"},
	})
	if decision.Action != HookActionContinue {
		t.Fatalf("AfterTool() decision = %+v, want continue", decision)
	}
	if result == nil || result.Result == nil || result.Result.ForLLM != "modified" {
		t.Fatalf("AfterTool() result = %+v, want later hook modification applied", result)
	}
}

func TestHookManager_ApproveTool_FailsClosedOnErrorAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name       string
		approve    func(context.Context, *ToolApprovalRequest) (ApprovalDecision, error)
		timeout    time.Duration
		wantReason string
	}{
		{
			name: "error",
			approve: func(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error) {
				return ApprovalDecision{Approved: true}, errors.New("approval backend down")
			},
			wantReason: `tool approval hook "approval-guard" failed`,
		},
		{
			name: "timeout",
			approve: func(ctx context.Context, req *ToolApprovalRequest) (ApprovalDecision, error) {
				<-ctx.Done()
				return ApprovalDecision{Approved: true}, ctx.Err()
			},
			timeout:    20 * time.Millisecond,
			wantReason: `tool approval hook "approval-guard" timed out`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			defer hm.Close()
			if tc.timeout > 0 {
				hm.ConfigureTimeouts(0, 0, tc.timeout)
			}
			if err := hm.Mount(NamedHook("approval-guard", &policyTestHook{approve: tc.approve})); err != nil {
				t.Fatalf("Mount() error = %v", err)
			}

			decision := hm.ApproveTool(context.Background(), &ToolApprovalRequest{Tool: "bash"})
			if decision.Approved {
				t.Fatalf("ApproveTool() = %+v, want fail-closed denial", decision)
			}
			if decision.Reason != tc.wantReason {
				t.Fatalf("ApproveTool() reason = %q, want %q", decision.Reason, tc.wantReason)
			}
		})
	}
}

func TestHookManager_InterceptorFailureErrorsAreTyped(t *testing.T) {
	hm := NewHookManager(nil)
	defer hm.Close()
	hm.ConfigureTimeouts(0, 20*time.Millisecond, 0)

	cause := errors.New("boom")
	_, _, err := hm.callBeforeTool(context.Background(), "failing-hook", &policyTestHook{
		beforeTool: toolFailureHook(cause, false),
	}, &ToolCallHookRequest{Tool: "bash"})
	if !errors.Is(err, ErrHookFailed) {
		t.Fatalf("callBeforeTool() error = %v, want ErrHookFailed", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("callBeforeTool() error = %v, want original cause wrapped", err)
	}

	_, _, err = hm.callBeforeLLM(context.Background(), "slow-hook", &policyTestHook{
		beforeLLM: llmFailureHook(nil, true),
	}, &LLMHookRequest{Model: "test-model"})
	if !errors.Is(err, ErrHookTimeout) {
		t.Fatalf("callBeforeLLM() error = %v, want ErrHookTimeout", err)
	}
	if errors.Is(err, ErrHookFailed) {
		t.Fatalf("callBeforeLLM() error = %v, must not match ErrHookFailed", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("callBeforeLLM() error = %v, want context deadline cause", err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = hm.callBeforeTool(canceledCtx, "canceled-hook", &policyTestHook{
		beforeTool: toolFailureHook(nil, true),
	}, &ToolCallHookRequest{Tool: "bash"})
	if !errors.Is(err, ErrHookCanceled) {
		t.Fatalf("callBeforeTool() error = %v, want ErrHookCanceled", err)
	}
	if errors.Is(err, ErrHookTimeout) || errors.Is(err, ErrHookFailed) {
		t.Fatalf("callBeforeTool() error = %v, cancellation must not match timeout or failure", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("callBeforeTool() error = %v, want context cancellation cause", err)
	}
}

func TestHookManager_CallerCancellationOutcomeIsNotTimeout(t *testing.T) {
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	t.Run("before_tool", func(t *testing.T) {
		hm := NewHookManager(nil)
		defer hm.Close()
		hm.ConfigureTimeouts(0, time.Second, 0)
		if err := hm.Mount(NamedHook("policy-guard", &policyTestHook{
			beforeTool: toolFailureHook(nil, true),
		})); err != nil {
			t.Fatalf("Mount() error = %v", err)
		}

		_, decision := hm.BeforeTool(canceledCtx, &ToolCallHookRequest{Tool: "bash"})
		if decision.Action != HookActionDenyTool {
			t.Fatalf("BeforeTool() action = %q, want %q", decision.Action, HookActionDenyTool)
		}
		if decision.Outcome != HookOutcomeHookCanceled {
			t.Fatalf("BeforeTool() outcome = %q, want %q", decision.Outcome, HookOutcomeHookCanceled)
		}
		if decision.Reason != `before_tool hook "policy-guard" canceled` {
			t.Fatalf("BeforeTool() reason = %q, want canceled reason", decision.Reason)
		}
	})

	t.Run("before_llm", func(t *testing.T) {
		hm := NewHookManager(nil)
		defer hm.Close()
		hm.ConfigureTimeouts(0, time.Second, 0)
		if err := hm.Mount(NamedHook("llm-guard", &policyTestHook{
			beforeLLM: llmFailureHook(nil, true),
		})); err != nil {
			t.Fatalf("Mount() error = %v", err)
		}

		_, decision := hm.BeforeLLM(canceledCtx, &LLMHookRequest{Model: "test-model"})
		if decision.Action != HookActionAbortTurn {
			t.Fatalf("BeforeLLM() action = %q, want %q", decision.Action, HookActionAbortTurn)
		}
		if decision.Outcome != HookOutcomeHookCanceled {
			t.Fatalf("BeforeLLM() outcome = %q, want %q", decision.Outcome, HookOutcomeHookCanceled)
		}
		if decision.Reason != `before_llm hook "llm-guard" canceled` {
			t.Fatalf("BeforeLLM() reason = %q, want canceled reason", decision.Reason)
		}
	})
}

type trackedEchoTool struct {
	executed atomic.Int32
}

func (t *trackedEchoTool) Name() string { return "echo_text" }

func (t *trackedEchoTool) Description() string { return "echo a text argument" }

func (t *trackedEchoTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"text": map[string]any{"type": "string"},
		},
	}
}

func (t *trackedEchoTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	t.executed.Add(1)
	text, _ := args["text"].(string)
	return toolshared.SilentResult(text)
}

func TestAgentLoop_Hooks_BeforeToolPolicyFailureDeniesExecution(t *testing.T) {
	for _, tc := range []struct {
		name        string
		hook        *policyTestHook
		timeout     time.Duration
		wantContent string
		wantOutcome HookOutcome
	}{
		{
			name: "error",
			hook: &policyTestHook{
				beforeTool: toolFailureHook(errors.New("policy engine unavailable"), false),
			},
			wantContent: `Tool execution denied by hook: before_tool hook "policy-guard" failed: policy engine unavailable`,
			wantOutcome: HookOutcomeHookError,
		},
		{
			name: "timeout",
			hook: &policyTestHook{
				beforeTool: toolFailureHook(nil, true),
			},
			timeout:     20 * time.Millisecond,
			wantContent: `Tool execution denied by hook: before_tool hook "policy-guard" timed out after 20ms`,
			wantOutcome: HookOutcomeHookTimeout,
		},
		{
			name: "denied",
			hook: &policyTestHook{
				beforeTool: func(ctx context.Context, call *ToolCallHookRequest) (*ToolCallHookRequest, HookDecision, error) {
					return call, HookDecision{Action: HookActionDenyTool, Reason: "policy blocked the call"}, nil
				},
			},
			wantContent: `Tool execution denied by hook: policy blocked the call`,
			wantOutcome: HookOutcomeDenied,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &toolHookProvider{}
			al, agent, cleanup := newHookTestLoop(t, provider)
			defer cleanup()

			tool := &trackedEchoTool{}
			al.RegisterTool(tool)
			if tc.timeout > 0 {
				al.hooks.ConfigureTimeouts(0, tc.timeout, 0)
			}
			if err := al.MountHook(NamedHook("policy-guard", tc.hook)); err != nil {
				t.Fatalf("MountHook failed: %v", err)
			}
			runtimeCh, closeRuntimeEvents := subscribeRuntimeEventsForTest(
				t,
				al,
				16,
				runtimeevents.KindAgentToolExecSkipped,
			)
			defer closeRuntimeEvents()

			resp, err := al.runAgentLoop(context.Background(), agent, processOptions{
				Dispatch:        DispatchRequest{SessionKey: "session-fail-closed-" + tc.name, UserMessage: "run tool"},
				DefaultResponse: defaultResponse,
				EnableSummary:   false,
				SendResponse:    false,
			})
			if err != nil {
				t.Fatalf("runAgentLoop failed: %v", err)
			}
			if !strings.HasPrefix(resp, tc.wantContent) || !strings.Contains(resp, "[Denied]") {
				t.Fatalf("response = %q, want prefix %q with denial notice", resp, tc.wantContent)
			}
			if got := tool.executed.Load(); got != 0 {
				t.Fatalf("tool executed %d times, want 0 after fail-closed deny", got)
			}

			events := collectRuntimeEventStream(runtimeCh)
			skippedEvt, ok := findRuntimeEvent(events, runtimeevents.KindAgentToolExecSkipped)
			if !ok {
				t.Fatal("expected tool skipped event")
			}
			payload, ok := skippedEvt.Payload.(ToolExecSkippedPayload)
			if !ok {
				t.Fatalf("expected ToolExecSkippedPayload, got %T", skippedEvt.Payload)
			}
			if payload.Tool != "echo_text" {
				t.Fatalf("skipped event tool = %q, want echo_text", payload.Tool)
			}
			if payload.HookOutcome != tc.wantOutcome {
				t.Fatalf("skipped event hook outcome = %q, want %q", payload.HookOutcome, tc.wantOutcome)
			}
		})
	}
}

func TestAgentLoop_Hooks_BeforeLLMPolicyFailureAbortsTurn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		hook    *policyTestHook
		timeout time.Duration
	}{
		{
			name: "error",
			hook: &policyTestHook{
				beforeLLM: llmFailureHook(errors.New("policy offline"), false),
			},
		},
		{
			name: "timeout",
			hook: &policyTestHook{
				beforeLLM: llmFailureHook(nil, true),
			},
			timeout: 20 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &toolHookProvider{}
			al, agent, cleanup := newHookTestLoop(t, provider)
			defer cleanup()

			if tc.timeout > 0 {
				al.hooks.ConfigureTimeouts(0, tc.timeout, 0)
			}
			if err := al.MountHook(NamedHook("llm-guard", tc.hook)); err != nil {
				t.Fatalf("MountHook failed: %v", err)
			}

			_, err := al.runAgentLoop(context.Background(), agent, processOptions{
				Dispatch: DispatchRequest{
					SessionKey:  "session-llm-fail-closed-" + tc.name,
					UserMessage: "hello",
				},
				DefaultResponse: defaultResponse,
				EnableSummary:   false,
				SendResponse:    false,
			})
			if err == nil || !strings.Contains(err.Error(), "hook requested turn abort") {
				t.Fatalf("runAgentLoop error = %v, want hook abort error", err)
			}
			provider.mu.Lock()
			calls := provider.calls
			provider.mu.Unlock()
			if calls != 0 {
				t.Fatalf("provider Chat called %d times, want 0 after fail-closed BeforeLLM abort", calls)
			}
		})
	}
}

func TestHookManager_ProcessHookBeforeToolFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		timeout     time.Duration
		wantOutcome HookOutcome
		wantReason  string
	}{
		{
			name:        "error",
			mode:        "error_before_tool",
			wantOutcome: HookOutcomeHookError,
			wantReason:  `failed: boom`,
		},
		{
			name:        "timeout",
			mode:        "hang_before_tool",
			timeout:     30 * time.Millisecond,
			wantOutcome: HookOutcomeHookTimeout,
			wantReason:  `timed out after 30ms`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hm := NewHookManager(nil)
			if tc.timeout > 0 {
				hm.ConfigureTimeouts(0, tc.timeout, 0)
			}
			processHook, err := NewProcessHook(context.Background(), "ipc-guard", ProcessHookOptions{
				Command:         processHookHelperCommand(),
				Env:             processHookHelperEnv(tc.mode, ""),
				InterceptStages: []string{"before_tool", "after_tool"},
			})
			if err != nil {
				hm.Close()
				t.Fatalf("NewProcessHook() error = %v", err)
			}
			if err := hm.Mount(HookRegistration{
				Name:   "ipc-guard",
				Source: HookSourceProcess,
				Hook:   processHook,
			}); err != nil {
				_ = processHook.Close()
				hm.Close()
				t.Fatalf("Mount() error = %v", err)
			}
			defer hm.Close()

			req, decision := hm.BeforeTool(context.Background(), &ToolCallHookRequest{Tool: "bash"})
			if req == nil || req.Tool != "bash" {
				t.Fatalf("BeforeTool() request = %+v, want original tool preserved", req)
			}
			if decision.Action != HookActionDenyTool {
				t.Fatalf("BeforeTool() action = %q, want %q", decision.Action, HookActionDenyTool)
			}
			if decision.Outcome != tc.wantOutcome {
				t.Fatalf("BeforeTool() outcome = %q, want %q", decision.Outcome, tc.wantOutcome)
			}
			if !strings.Contains(decision.Reason, `before_tool hook "ipc-guard"`) ||
				!strings.Contains(decision.Reason, tc.wantReason) {
				t.Fatalf("BeforeTool() reason = %q, want hook/stage and %q", decision.Reason, tc.wantReason)
			}
		})
	}
}
