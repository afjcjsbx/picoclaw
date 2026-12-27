package integrationtools

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/a2a"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	a2aDefaultTimeout = 120 * time.Second
	a2aMaxResult      = 16 << 10 // bytes of remote text handed back to the model per call
	a2aMaxParallel    = 4        // concurrent remote calls in discover-all
	a2aMaxWatch       = 8        // async tasks watched at once (one goroutine + idle socket each)
)

type a2aPeer struct {
	name    string
	cfg     config.A2AAgentConfig
	cl      *a2a.Client
	timeout time.Duration
	hub     *a2aHub
}

// a2aHub is the state shared by the a2a_* tools: the configured peers and the
// async watcher slots. Nothing is persisted.
type a2aHub struct {
	peers           map[string]*a2aPeer
	watch           chan struct{}
	promptInjection config.PromptInjectionConfig
}

// NewA2ATools builds the a2a_* tools for the configured remote agents, or nil
// when none are usable.
func NewA2ATools(agents config.A2AAgents, promptInjection ...config.PromptInjectionConfig) []toolshared.Tool {
	h := &a2aHub{peers: map[string]*a2aPeer{}, watch: make(chan struct{}, a2aMaxWatch)}
	if len(promptInjection) > 0 {
		h.promptInjection = promptInjection[0]
	}
	hc := &http.Client{} // per-call deadlines come from contexts
	for name, c := range agents {
		if c == nil {
			continue
		}
		if u, err := url.Parse(c.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			logger.WarnCF("a2a", "Skipping agent: url must be http(s)", map[string]any{"agent": name})
			continue
		}
		if t := strings.ToLower(c.Auth.Type); t != "" && t != "bearer" {
			logger.WarnCF("a2a", "Skipping agent: only bearer auth is supported", map[string]any{"agent": name})
			continue
		}
		timeout := a2aDefaultTimeout
		if c.Timeout > 0 {
			timeout = time.Duration(c.Timeout) * time.Second
		}
		h.peers[name] = &a2aPeer{
			name: name, cfg: *c, timeout: timeout, hub: h,
			cl: &a2a.Client{HTTP: hc, BaseURL: c.URL, Token: c.Auth.Token.String()},
		}
	}
	if len(h.peers) == 0 {
		return nil
	}
	return []toolshared.Tool{
		&a2aDiscoverTool{h}, &a2aCallTool{h}, &a2aPollTool{h}, &a2aCancelTool{h},
	}
}

func (h *a2aHub) names() string {
	names := make([]string, 0, len(h.peers))
	for n := range h.peers {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (h *a2aHub) peer(args map[string]any) (*a2aPeer, *toolshared.ToolResult) {
	name, _ := args["agent"].(string)
	p := h.peers[strings.TrimSpace(name)]
	if p == nil {
		return nil, toolshared.ErrorResult(fmt.Sprintf("unknown agent %q; configured agents: %s", name, h.names()))
	}
	return p, nil
}

// target resolves the agent and task_id arguments shared by poll and cancel.
func (h *a2aHub) target(args map[string]any) (*a2aPeer, string, *toolshared.ToolResult) {
	p, errRes := h.peer(args)
	if errRes != nil {
		return nil, "", errRes
	}
	id, _ := args["task_id"].(string)
	if id = strings.TrimSpace(id); id == "" {
		return nil, "", toolshared.ErrorResult("task_id is required")
	}
	return p, id, nil
}

// ask runs one blocking exchange under the peer's deadline.
func (h *a2aHub) ask(ctx context.Context, p *a2aPeer, contextID, msg string) (*a2a.Task, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	return p.cl.Ask(ctx, contextID, msg)
}

// startAsync submits a task and returns at once; a watcher reports the outcome
// through cb. Cost per pending task: one goroutine and one idle SSE socket (or
// a 1-5 s poll against peers that cannot stream), capped at a2aMaxWatch.
func (h *a2aHub) startAsync(
	ctx context.Context,
	p *a2aPeer,
	cid, msg string,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	select {
	case h.watch <- struct{}{}:
	default:
		return toolshared.ErrorResult(
			fmt.Sprintf("too many async a2a tasks pending (max %d): wait for one, or use a2a_call", a2aMaxWatch),
		)
	}
	sctx, cancel := context.WithTimeout(ctx, p.timeout)
	res, err := p.cl.Send(sctx, cid, msg, &a2a.SendConfig{
		AcceptedOutputModes: []string{"text/plain"}, ReturnImmediately: true,
	})
	cancel()
	if err != nil {
		<-h.watch
		return toolshared.ErrorResult(h.wrapExternalContent(fmt.Sprintf("a2a call to %s failed: %v", p.name, err)))
	}
	task := res.Task
	if task == nil { // plain message reply: nothing to wait for
		task = &a2a.Task{ContextID: cid, Status: a2a.TaskStatus{State: a2a.StateCompleted, Message: res.Message}}
	}
	if a2a.IsSettled(task.Status.State) {
		<-h.watch
		return p.result(task)
	}
	go func() {
		defer func() { <-h.watch }()
		// The turn that started the task may be over: only the peer deadline bounds the wait.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.timeout)
		defer cancel()
		final, err := p.cl.Wait(wctx, task)
		out := p.result(final)
		if err != nil {
			out = toolshared.ErrorResult(h.wrapExternalContent(
				fmt.Sprintf("[%s] async task_id=%s not finished (%v); it may still be running: "+
					"check with a2a_poll, stop it with a2a_cancel", p.name, task.ID, err),
			))
		}
		cb(wctx, out)
	}()
	return toolshared.AsyncResult(
		fmt.Sprintf("[%s] task_id=%s started (state=%s). Its outcome will arrive as a new message; "+
			"meanwhile use a2a_poll or a2a_cancel with this task_id.",
			p.name, task.ID, strings.ToLower(strings.TrimPrefix(task.Status.State, "TASK_STATE_"))),
	)
}

func (h *a2aHub) wrapExternalContent(content string) string {
	pi := h.promptInjection
	if !pi.Enabled || !pi.WrapA2A {
		return content
	}
	if pi.LogSuspicious {
		if hits := security.DetectSuspiciousPatterns(content); len(hits) > 0 {
			logger.WarnCF("security", "suspicious pattern in A2A content", map[string]any{
				"source": security.SourceA2A, "patterns": hits,
			})
		}
	}
	content = security.TruncateSanitizedExternalContent(content, pi.MaxWrappedChars)
	return security.WrapSanitizedExternalContent(content, security.WrapOptions{
		Source: security.SourceA2A, IncludeWarning: true,
	})
}

// format renders a task for the model.
func (p *a2aPeer) format(t *a2a.Task) string {
	state := strings.ToLower(strings.TrimPrefix(t.Status.State, "TASK_STATE_"))
	head := fmt.Sprintf("[%s] state=%s", p.name, state)
	if t.ContextID != "" {
		head += " context_id=" + t.ContextID
	}
	if t.ID != "" {
		head += " task_id=" + t.ID
	}
	if a2a.IsInterrupted(t.Status.State) {
		head += " (the agent needs more input: answer with a2a_call using the same context_id)"
	}
	return head + "\n" + a2aClipBytes(t.Text(), a2aMaxResult)
}

// result renders a settled task: failures and rejections are errors for the model.
func (p *a2aPeer) result(t *a2a.Task) *toolshared.ToolResult {
	content := p.format(t)
	if p.hub != nil {
		content = p.hub.wrapExternalContent(content)
	}
	if a2a.IsTerminal(t.Status.State) && t.Status.State != a2a.StateCompleted {
		return toolshared.ErrorResult(content)
	}
	return toolshared.NewToolResult(content)
}

func a2aClipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return textutil.TruncateBytes(s, n) + "\n[truncated]"
}

// a2aFanOut runs f(0..n-1) with at most a2aMaxParallel in flight.
func a2aFanOut(n int, f func(i int)) {
	sem := make(chan struct{}, a2aMaxParallel)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			f(i)
		}()
	}
	wg.Wait()
}

func a2aSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var (
	a2aTaskProp  = map[string]any{"type": "string", "description": "task_id from a2a_call"}
	a2aAgentProp = map[string]any{"type": "string", "description": "Name of a configured remote agent"}
	a2aMsgProp   = map[string]any{"type": "string", "description": "The task or question, self-contained"}
)

// ---- a2a_discover ----

type a2aDiscoverTool struct{ h *a2aHub }

func (t *a2aDiscoverTool) Name() string { return "a2a_discover" }
func (t *a2aDiscoverTool) Description() string {
	return "Fetch the Agent Card of remote A2A agents to learn their skills before delegating. " +
		"Omit agent to inspect all. Configured agents: " + t.h.names()
}

func (t *a2aDiscoverTool) Parameters() map[string]any {
	return a2aSchema(map[string]any{"agent": a2aAgentProp})
}

func (t *a2aDiscoverTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	var peers []*a2aPeer
	if name, _ := args["agent"].(string); strings.TrimSpace(name) != "" {
		p, errRes := t.h.peer(args)
		if errRes != nil {
			return errRes
		}
		peers = []*a2aPeer{p}
	} else {
		for _, p := range t.h.peers {
			peers = append(peers, p)
		}
		sort.Slice(peers, func(i, j int) bool { return peers[i].name < peers[j].name })
	}
	out := make([]string, len(peers))
	a2aFanOut(len(peers), func(i int) {
		p := peers[i]
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		card, err := p.cl.Card(cctx)
		if err != nil {
			out[i] = fmt.Sprintf("[%s] unreachable: %v", p.name, err)
			return
		}
		var b strings.Builder
		fmt.Fprintf(
			&b,
			"[%s] %s v%s — %s\n",
			p.name, card.Name, card.Version,
			textutil.TruncateRunes(card.Description, 300),
		)
		fmt.Fprintf(&b, "  streaming=%v input=%s output=%s\n", card.Capabilities.Streaming,
			strings.Join(card.DefaultInputModes, ","), strings.Join(card.DefaultOutputModes, ","))
		for _, s := range card.Skills {
			fmt.Fprintf(&b, "  skill %s: %s — %s\n", s.ID, s.Name, textutil.TruncateRunes(s.Description, 200))
		}
		if len(p.cfg.Capabilities) > 0 {
			fmt.Fprintf(&b, "  configured capabilities: %s\n", strings.Join(p.cfg.Capabilities, ", "))
		}
		out[i] = strings.TrimRight(b.String(), "\n")
	})
	return toolshared.NewToolResult(t.h.wrapExternalContent(strings.Join(out, "\n")))
}

// ---- a2a_call ----

type a2aCallTool struct{ h *a2aHub }

var _ toolshared.AsyncExecutor = (*a2aCallTool)(nil)

func (t *a2aCallTool) Name() string { return "a2a_call" }
func (t *a2aCallTool) Description() string {
	return "Send a task to a remote A2A agent and wait for its answer. Pass the context_id from a previous " +
		"answer to continue that conversation. For long tasks set async=true: it returns a task_id at once and " +
		"the answer arrives later as a new message. Configured agents: " + t.h.names()
}

func (t *a2aCallTool) Parameters() map[string]any {
	return a2aSchema(map[string]any{
		"agent":      a2aAgentProp,
		"message":    a2aMsgProp,
		"context_id": map[string]any{"type": "string", "description": "Continue an earlier conversation (optional)"},
		"async": map[string]any{
			"type":        "boolean",
			"description": "Do not wait: return a task_id now and get the answer as a later message",
		},
	}, "agent", "message")
}

func (t *a2aCallTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	return t.ExecuteAsync(ctx, args, nil)
}

func (t *a2aCallTool) ExecuteAsync(
	ctx context.Context,
	args map[string]any,
	cb toolshared.AsyncCallback,
) *toolshared.ToolResult {
	p, errRes := t.h.peer(args)
	if errRes != nil {
		return errRes
	}
	msg, _ := args["message"].(string)
	if strings.TrimSpace(msg) == "" {
		return toolshared.ErrorResult("message is required")
	}
	cid, _ := args["context_id"].(string)
	cid = strings.TrimSpace(cid)
	if async, _ := args["async"].(bool); async && cb != nil {
		return t.h.startAsync(ctx, p, cid, msg, cb)
	}
	task, err := t.h.ask(ctx, p, cid, msg)
	if err != nil {
		return toolshared.ErrorResult(t.h.wrapExternalContent(fmt.Sprintf("a2a call to %s failed: %v", p.name, err)))
	}
	return p.result(task)
}

// ---- a2a_poll ----

type a2aPollTool struct{ h *a2aHub }

func (t *a2aPollTool) Name() string { return "a2a_poll" }
func (t *a2aPollTool) Description() string {
	return "Check once on a remote task (e.g. one started with a2a_call async): returns its state and the answer so " +
		"far, without waiting."
}

func (t *a2aPollTool) Parameters() map[string]any {
	return a2aSchema(map[string]any{"agent": a2aAgentProp, "task_id": a2aTaskProp}, "agent", "task_id")
}

func (t *a2aPollTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	p, id, errRes := t.h.target(args)
	if errRes != nil {
		return errRes
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	task, err := p.cl.GetTask(ctx, id, 0)
	if err != nil {
		return toolshared.ErrorResult(t.h.wrapExternalContent(fmt.Sprintf("a2a poll of %s failed: %v", p.name, err)))
	}
	res := p.format(task)
	if !a2a.IsSettled(task.Status.State) {
		res += "\n(still running)"
	}
	return toolshared.NewToolResult(t.h.wrapExternalContent(res))
}

// ---- a2a_cancel ----

type a2aCancelTool struct{ h *a2aHub }

func (t *a2aCancelTool) Name() string { return "a2a_cancel" }
func (t *a2aCancelTool) Description() string {
	return "Ask a remote A2A agent to stop a running task by task_id. Fails if the task already finished."
}

func (t *a2aCancelTool) Parameters() map[string]any {
	return a2aSchema(map[string]any{"agent": a2aAgentProp, "task_id": a2aTaskProp}, "agent", "task_id")
}

func (t *a2aCancelTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	p, id, errRes := t.h.target(args)
	if errRes != nil {
		return errRes
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	task, err := p.cl.CancelTask(ctx, id)
	if err != nil {
		return toolshared.ErrorResult(t.h.wrapExternalContent(fmt.Sprintf("a2a cancel on %s failed: %v", p.name, err)))
	}
	return toolshared.NewToolResult(t.h.wrapExternalContent(p.format(task)))
}
