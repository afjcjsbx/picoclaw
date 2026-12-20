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
	dynamic bool
}

// A2AHub is the state shared by the a2a_* tools: the configured peers, peers
// registered at runtime (forked PicoClaw children), and the async watcher
// slots. Nothing is persisted.
type A2AHub struct {
	mu    sync.RWMutex
	peers map[string]*a2aPeer
	watch chan struct{}
	http  *http.Client // per-call deadlines come from contexts
}

// NewA2AHub builds the hub for the configured remote agents. Invalid entries
// are skipped with a warning; the hub still exists so runtime peers can be
// added later.
func NewA2AHub(agents config.A2AAgents) *A2AHub {
	h := &A2AHub{
		peers: map[string]*a2aPeer{},
		watch: make(chan struct{}, a2aMaxWatch),
		http:  &http.Client{},
	}
	for name, c := range agents {
		if c == nil {
			continue
		}
		peer, err := newA2APeer(name, *c, h.http)
		if err != nil {
			logger.WarnCF("a2a", "Skipping agent", map[string]any{"agent": name, "reason": err.Error()})
			continue
		}
		h.peers[name] = peer
	}
	return h
}

func newA2APeer(name string, c config.A2AAgentConfig, hc *http.Client) (*a2aPeer, error) {
	if u, err := url.Parse(c.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("url must be http(s)")
	}
	if t := strings.ToLower(c.Auth.Type); t != "" && t != "bearer" {
		return nil, fmt.Errorf("only bearer auth is supported")
	}
	timeout := a2aDefaultTimeout
	if c.Timeout > 0 {
		timeout = time.Duration(c.Timeout) * time.Second
	}
	return &a2aPeer{
		name: name, cfg: c, timeout: timeout,
		cl: &a2a.Client{HTTP: hc, BaseURL: c.URL, Token: c.Auth.Token.String()},
	}, nil
}

// NewA2ATools builds the a2a_* tools for the configured remote agents, or nil
// when none are usable.
func NewA2ATools(agents config.A2AAgents) []toolshared.Tool {
	h := NewA2AHub(agents)
	if !h.HasPeers() {
		return nil
	}
	return h.Tools()
}

// Tools returns the four a2a_* tools backed by this hub.
func (h *A2AHub) Tools() []toolshared.Tool {
	return []toolshared.Tool{
		&a2aDiscoverTool{h}, &a2aCallTool{h}, &a2aPollTool{h}, &a2aCancelTool{h},
	}
}

// HasPeers reports whether the hub currently knows at least one peer.
func (h *A2AHub) HasPeers() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.peers) > 0
}

// AddPeer registers a runtime A2A peer (for example a forked child). It fails
// when the name is already in use or the URL/auth is invalid.
func (h *A2AHub) AddPeer(name, peerURL, token string, timeout time.Duration) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("a2a peer name is required")
	}
	cfg := config.A2AAgentConfig{URL: strings.TrimSpace(peerURL)}
	if token != "" {
		cfg.Auth = config.A2AAuthConfig{Type: "bearer", Token: *config.NewSecureString(token)}
	}
	if timeout > 0 {
		secs := int(timeout / time.Second)
		if secs <= 0 {
			secs = 1
		}
		cfg.Timeout = secs
	}
	peer, err := newA2APeer(name, cfg, h.http)
	if err != nil {
		return err
	}
	peer.dynamic = true

	h.mu.Lock()
	defer h.mu.Unlock()
	if _, exists := h.peers[name]; exists {
		return fmt.Errorf("a2a peer %q already exists", name)
	}
	h.peers[name] = peer
	return nil
}

// RemovePeer removes a runtime peer previously added with AddPeer. Static
// configured peers cannot be removed.
func (h *A2AHub) RemovePeer(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	peer, ok := h.peers[name]
	if !ok || !peer.dynamic {
		return false
	}
	delete(h.peers, name)
	return true
}

func (h *A2AHub) names() string {
	h.mu.RLock()
	names := make([]string, 0, len(h.peers))
	for n := range h.peers {
		names = append(names, n)
	}
	h.mu.RUnlock()
	if len(names) == 0 {
		return "(none)"
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func (h *A2AHub) peer(args map[string]any) (*a2aPeer, *toolshared.ToolResult) {
	name, _ := args["agent"].(string)
	name = strings.TrimSpace(name)
	h.mu.RLock()
	p := h.peers[name]
	h.mu.RUnlock()
	if p == nil {
		return nil, toolshared.ErrorResult(fmt.Sprintf("unknown agent %q; available agents: %s", name, h.names()))
	}
	return p, nil
}

func (h *A2AHub) snapshotPeers() []*a2aPeer {
	h.mu.RLock()
	out := make([]*a2aPeer, 0, len(h.peers))
	for _, p := range h.peers {
		out = append(out, p)
	}
	h.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// target resolves the agent and task_id arguments shared by poll and cancel.
func (h *A2AHub) target(args map[string]any) (*a2aPeer, string, *toolshared.ToolResult) {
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
func (h *A2AHub) ask(ctx context.Context, p *a2aPeer, contextID, msg string) (*a2a.Task, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	return p.cl.Ask(ctx, contextID, msg)
}

// startAsync submits a task and returns at once; a watcher reports the outcome
// through cb. Cost per pending task: one goroutine and one idle SSE socket (or
// a 1-5 s poll against peers that cannot stream), capped at a2aMaxWatch.
func (h *A2AHub) startAsync(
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
		return toolshared.ErrorResult(fmt.Sprintf("a2a call to %s failed: %v", p.name, err))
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
			out = toolshared.ErrorResult(
				fmt.Sprintf("[%s] async task_id=%s not finished (%v); it may still be running: "+
					"check with a2a_poll, stop it with a2a_cancel", p.name, task.ID, err),
			)
		}
		cb(wctx, out)
	}()
	return toolshared.AsyncResult(
		fmt.Sprintf("[%s] task_id=%s started (state=%s). Its outcome will arrive as a new message; "+
			"meanwhile use a2a_poll or a2a_cancel with this task_id.",
			p.name, task.ID, strings.ToLower(strings.TrimPrefix(task.Status.State, "TASK_STATE_"))),
	)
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
	if a2a.IsTerminal(t.Status.State) && t.Status.State != a2a.StateCompleted {
		return toolshared.ErrorResult(p.format(t))
	}
	return toolshared.NewToolResult(p.format(t))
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

type a2aDiscoverTool struct{ h *A2AHub }

func (t *a2aDiscoverTool) Name() string { return "a2a_discover" }
func (t *a2aDiscoverTool) Description() string {
	return "Fetch the Agent Card of remote A2A agents to learn their skills before delegating. " +
		"Omit agent to inspect all. Configured agents: " + t.h.names() +
		". Forked children are added at runtime; use the agent name returned by fork."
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
		peers = t.h.snapshotPeers()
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
	return toolshared.NewToolResult(strings.Join(out, "\n"))
}

// ---- a2a_call ----

type a2aCallTool struct{ h *A2AHub }

var _ toolshared.AsyncExecutor = (*a2aCallTool)(nil)

func (t *a2aCallTool) Name() string { return "a2a_call" }
func (t *a2aCallTool) Description() string {
	return "Send a task to a remote A2A agent and wait for its answer. Pass the context_id from a previous " +
		"answer to continue that conversation. For long tasks set async=true: it returns a task_id at once and " +
		"the answer arrives later as a new message. Configured agents: " + t.h.names() +
		". Forked children are added at runtime; use the agent name returned by fork."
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
		return toolshared.ErrorResult(fmt.Sprintf("a2a call to %s failed: %v", p.name, err))
	}
	return p.result(task)
}

// ---- a2a_poll ----

type a2aPollTool struct{ h *A2AHub }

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
		return toolshared.ErrorResult(fmt.Sprintf("a2a poll of %s failed: %v", p.name, err))
	}
	res := p.format(task)
	if !a2a.IsSettled(task.Status.State) {
		res += "\n(still running)"
	}
	return toolshared.NewToolResult(res)
}

// ---- a2a_cancel ----

type a2aCancelTool struct{ h *A2AHub }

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
		return toolshared.ErrorResult(fmt.Sprintf("a2a cancel on %s failed: %v", p.name, err))
	}
	return toolshared.NewToolResult(p.format(task))
}
