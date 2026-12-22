// Package server implements the PicoClaw process-hook protocol for the
// optional evolution plugin. It consumes agent.turn.end notifications, records
// a slim learning case, and runs the cold path when configured.
package server

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

const (
	maxMessageBytes = 16 << 20
	eventQueueSize  = 32
	// The hot path only needs the summary (160 chars) and final output
	// (1200 chars). Bound the event fields before they enter the queue so a
	// pathological turn cannot pin a large string in memory.
	maxEventText      = 4096
	maxToolExecutions = 128
	maxSkillSnapshots = 32
	maxSkillNames     = 32
)

type rpcMessage struct {
	ID     uint64          `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Options configures a Server. DataDir should be the plugin data directory
// (PLUGIN_DATA); state is written below it and never inside an agent
// workspace.
type Options struct {
	DataDir string
	Config  evolution.Config
	Now     func() time.Time
}

type Server struct {
	mu      sync.Mutex
	opts    Options
	cfg     evolution.Config
	runtime *evolution.Runtime
	runner  *evolution.ColdPathRunner
	cadence *evolutionCadence

	ctx             context.Context
	cancel          context.CancelFunc
	out             io.Writer
	writeMu         sync.Mutex
	events          chan evolution.TurnCaseInput
	workers         sync.WaitGroup
	startOnce       sync.Once
	closed          bool
	closeOnce       sync.Once
	schedulerCancel context.CancelFunc

	workspacesMu sync.Mutex
	workspaces   map[string]struct{}
	migrated     sync.Map
}

func New(opts Options) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		opts:       opts,
		cfg:        opts.Config,
		ctx:        ctx,
		cancel:     cancel,
		events:     make(chan evolution.TurnCaseInput, eventQueueSize),
		workspaces: make(map[string]struct{}),
	}
}

// Configure rebuilds the runtime from the host-supplied string map. It is
// called on hook.hello and replaces any previous configuration.
func (s *Server) Configure(values map[string]string) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return fmt.Errorf("server is closed")
	}
	if s.opts.DataDir == "" {
		s.mu.Unlock()
		return fmt.Errorf("plugin data directory is not configured")
	}
	cfg := evolution.ParseConfig(values)
	llmCfg := evolution.ParseLLMConfig(values)
	if err := cfg.Validate(); err != nil {
		s.mu.Unlock()
		return err
	}
	var schedule []evolution.ColdPathTime
	if cfg.RunsColdPathScheduled() {
		parsed, err := evolution.ParseColdPathTimes(cfg.EffectiveColdPathTimes())
		if err != nil {
			s.mu.Unlock()
			return err
		}
		schedule = parsed
	}

	llm := evolution.LLM(nil)
	if cfg.Enabled && llmCfg.Enabled() {
		client, err := evolution.NewOpenAICompatibleLLM(llmCfg)
		if err != nil {
			logger.WarnCF("evolution", "LLM configuration ignored", map[string]any{"error": err.Error()})
		} else {
			llm = client
		}
	}
	if llm != nil {
		llm = evolution.NewBoundedProvider(llm, cfg)
	}

	stateDir := s.stateDirForWorkspace
	var patternClusterer evolution.PatternClusterer = evolution.NewHeuristicPatternClusterer(
		cfg.EffectiveMinTaskCount(),
		s.opts.Now,
	)
	if llm != nil {
		patternClusterer = evolution.NewLLMPatternClusterer(
			llm,
			llmCfg.Model,
			patternClusterer,
			cfg.EffectiveMinTaskCount(),
			s.opts.Now,
		)
	}
	runtime, err := evolution.NewRuntime(evolution.RuntimeOptions{
		Config:           cfg,
		Now:              s.opts.Now,
		PatternClusterer: patternClusterer,
		GeneratorFactory: func(workspace string) evolution.DraftGenerator {
			return evolution.NewDraftGeneratorForWorkspace(workspace, llm, llmCfg.Model)
		},
		SuccessJudgeFactory: func(workspace string) evolution.SuccessJudge {
			return evolution.NewLLMTaskSuccessJudge(llm, llmCfg.Model, &evolution.HeuristicSuccessJudge{})
		},
		ApplierFactory: func(workspace string) *evolution.Applier {
			return evolution.NewApplier(evolution.NewPaths(workspace, stateDir(workspace)), nil)
		},
		StateDirForWorkspace: stateDir,
		MaxLLMCallsPerRun:    cfg.EffectiveMaxCallsPerRun(),
	})
	if err != nil {
		s.mu.Unlock()
		return err
	}

	oldRunner := s.runner
	oldCadence := s.cadence
	s.cfg = cfg
	s.runtime = runtime
	s.runner = nil
	s.cadence = nil
	if cfg.RunsColdPathAutomatically() {
		s.runner = evolution.NewColdPathRunnerWithErrorHandler(runtime, func(err error) {
			logger.WarnCF("evolution", "Cold path run failed", map[string]any{"error": err.Error()})
		})
	}
	if s.runner != nil && cfg.RunsColdPathAfterTurn() {
		s.cadence = newEvolutionCadence(cfg, s.stateDirForWorkspace, func(workspace string) {
			s.triggerColdPath(workspace)
		}, s.opts.Now)
	}
	s.stopSchedulerLocked()
	s.loadKnownWorkspaces()
	if len(schedule) > 0 {
		s.startSchedulerLocked(schedule)
	}
	s.mu.Unlock()

	if oldCadence != nil {
		oldCadence.Close()
	}
	if oldRunner != nil {
		_ = oldRunner.Close()
	}
	return nil
}

func (s *Server) triggerColdPath(workspace string) {
	s.mu.Lock()
	runner := s.runner
	closed := s.closed
	s.mu.Unlock()
	if closed || runner == nil {
		return
	}
	runner.Trigger(workspace)
}

func (s *Server) stateDirForWorkspace(workspace string) string {
	sum := sha1.Sum([]byte(workspace))
	stateDir := filepath.Join(s.opts.DataDir, "state", hex.EncodeToString(sum[:8]))
	onceAny, _ := s.migrated.LoadOrStore(workspace, &sync.Once{})
	onceAny.(*sync.Once).Do(func() {
		s.migrateLegacyWorkspaceState(workspace, stateDir)
	})
	return stateDir
}

// migrateLegacyWorkspaceState copies the old in-workspace evolution state into
// PLUGIN_DATA once. It is best-effort: a failed copy must never break a turn.
func (s *Server) migrateLegacyWorkspaceState(workspace, stateDir string) {
	legacyDir := filepath.Join(workspace, "state", "evolution")
	if filepath.Clean(legacyDir) == filepath.Clean(stateDir) {
		return
	}
	info, err := os.Stat(legacyDir)
	if err != nil || !info.IsDir() {
		return
	}
	if entries, err := os.ReadDir(stateDir); err == nil && len(entries) > 0 {
		return
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		logger.WarnCF("evolution", "Failed to prepare legacy state migration", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
		return
	}
	if err := os.CopyFS(stateDir, os.DirFS(legacyDir)); err != nil {
		logger.WarnCF("evolution", "Failed to migrate legacy evolution state", map[string]any{
			"workspace": workspace,
			"from":      legacyDir,
			"to":        stateDir,
			"error":     err.Error(),
		})
		return
	}
	logger.InfoCF("evolution", "Migrated legacy evolution state", map[string]any{
		"workspace": workspace,
		"from":      legacyDir,
		"to":        stateDir,
	})
}

// Run reads JSON-RPC lines until the input closes.
func (s *Server) Run(in io.Reader, out io.Writer) error {
	s.writeMu.Lock()
	s.out = out
	s.writeMu.Unlock()
	s.startWorker()

	reader := bufio.NewReaderSize(in, 64*1024)
	for {
		line, tooLarge, err := readBoundedLine(reader, maxMessageBytes)
		if tooLarge {
			logger.WarnCF("evolution", "Dropped oversized hook message", map[string]any{
				"max_bytes": maxMessageBytes,
			})
		} else if len(line) > 0 {
			s.handleLine(line)
		}
		if err != nil {
			if err == io.EOF {
				break
			}
			s.Close()
			return err
		}
	}
	s.Close()
	return nil
}

// readBoundedLine reads one newline-delimited message without ever growing the
// buffer past max. Oversized messages are discarded and reported to the caller
// instead of terminating the hook process.
func readBoundedLine(reader *bufio.Reader, limit int) ([]byte, bool, error) {
	var buf []byte
	tooLarge := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if !tooLarge {
			if len(buf)+len(fragment) > limit {
				tooLarge = true
				buf = nil
			} else {
				buf = append(buf, fragment...)
			}
		}
		switch err {
		case nil:
			return buf, tooLarge, nil
		case bufio.ErrBufferFull:
			continue
		default:
			return buf, tooLarge, err
		}
	}
}

// RunColdPathOnce performs a single cold-path pass. It is used by the
// evolution-hook --cold-path CLI mode for users who prefer manual runs.
func (s *Server) RunColdPathOnce(ctx context.Context, workspace string) error {
	s.mu.Lock()
	runtime := s.runtime
	s.mu.Unlock()
	if runtime == nil {
		return fmt.Errorf("evolution runtime is not configured")
	}
	return runtime.RunColdPathOnce(ctx, workspace)
}

func (s *Server) handleTriggerColdPath(id uint64, params json.RawMessage) {
	var request struct {
		Workspace string `json:"workspace"`
		Focus     string `json:"focus"`
	}
	if len(params) > 0 {
		_ = json.Unmarshal(params, &request)
	}
	workspace := strings.TrimSpace(request.Workspace)
	focus := strings.TrimSpace(request.Focus)
	if runes := []rune(focus); len(runes) > 2000 {
		focus = string(runes[:2000])
	}
	if workspace == "" {
		s.respondError(id, -32602, "workspace is required")
		return
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		s.respondError(id, -32000, "server is closed")
		return
	}
	cfg := s.cfg
	runtime := s.runtime
	if runtime == nil {
		s.mu.Unlock()
		s.respondError(id, -32000, "evolution runtime is not configured")
		return
	}
	if !cfg.Enabled {
		s.mu.Unlock()
		s.respondError(id, -32000, "evolution is disabled")
		return
	}
	mode := cfg.EffectiveMode()
	if mode != "draft" && mode != "apply" {
		s.mu.Unlock()
		s.respondError(
			id,
			-32000,
			fmt.Sprintf("evolution is in %s mode; set mode to draft or apply", mode),
		)
		return
	}
	s.workers.Add(1)
	s.mu.Unlock()

	go func() {
		defer s.workers.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Minute)
		defer cancel()
		if err := runtime.RunColdPathOnceWithFocus(ctx, workspace, focus); err != nil &&
			!errors.Is(err, context.Canceled) {
			logger.WarnCF("evolution", "Evolution learn run failed", map[string]any{
				"error":     err.Error(),
				"workspace": workspace,
			})
		}
	}()
	s.respond(id, map[string]any{"ok": true})
}

func (s *Server) handleLine(line []byte) {
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		logger.WarnCF("evolution", "Invalid hook message", map[string]any{"error": err.Error()})
		return
	}
	switch msg.Method {
	case "hook.hello":
		var params struct {
			Config map[string]string `json:"config"`
		}
		if len(msg.Params) > 0 {
			_ = json.Unmarshal(msg.Params, &params)
		}
		if err := s.Configure(params.Config); err != nil {
			s.respondError(msg.ID, -32000, err.Error())
			return
		}
		s.respond(msg.ID, map[string]any{"ok": true, "name": "evolution"})
	case "hook.runtime_event":
		s.handleRuntimeEvent(msg.Params)
	case "hook.trigger_cold_path":
		s.handleTriggerColdPath(msg.ID, msg.Params)
	case "hook.before_llm", "hook.after_llm", "hook.before_tool", "hook.after_tool":
		s.respond(msg.ID, map[string]any{"action": "continue"})
	case "hook.approve_tool":
		// The evolution hook is observe-only. Never approve tool calls on its
		// behalf if a host or a modified hooks.json invokes this stage.
		s.respondError(msg.ID, -32601, "evolution plugin does not approve tools")
	default:
		if msg.ID != 0 {
			s.respond(msg.ID, map[string]any{"ok": true})
		}
	}
}

func (s *Server) respond(id uint64, result any) {
	if id == 0 {
		return
	}
	s.writeMessage(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func (s *Server) respondError(id uint64, code int, message string) {
	if id == 0 {
		return
	}
	s.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error":   rpcError{Code: code, Message: message},
	})
}

func (s *Server) writeMessage(msg any) {
	body, err := json.Marshal(msg)
	if err != nil {
		return
	}
	body = append(body, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.out != nil {
		_, _ = s.out.Write(body)
	}
}

func (s *Server) startWorker() {
	s.startOnce.Do(func() {
		s.workers.Add(1)
		go func() {
			defer s.workers.Done()
			// Close closes events after the input loop stops, so ranging
			// drains every queued turn instead of dropping the last batch on
			// shutdown. A canceled context alone must not abandon the queue.
			for input := range s.events {
				s.process(input)
			}
		}()
	})
}

func (s *Server) process(input evolution.TurnCaseInput) {
	s.mu.Lock()
	runtime := s.runtime
	runner := s.runner
	cadence := s.cadence
	cfg := s.cfg
	s.mu.Unlock()
	if runtime == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := runtime.FinalizeTurn(ctx, input); err != nil {
		logger.WarnCF("evolution", "Finalize turn failed", map[string]any{
			"turn_id": input.TurnID,
			"error":   err.Error(),
		})
		return
	}
	if runner != nil && cfg.RunsColdPathAfterTurn() {
		if cadence != nil {
			cadence.RecordTurn(input.Workspace, len(input.ToolExecutions))
		} else {
			runner.Trigger(input.Workspace)
		}
	}
}

// Close stops the worker and any background cold-path work.
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		close(s.events)
		runner := s.runner
		s.runner = nil
		cadence := s.cadence
		s.cadence = nil
		s.mu.Unlock()
		s.cancel()
		if cadence != nil {
			cadence.Close()
		}
		if runner != nil {
			_ = runner.Close()
		}
		s.workers.Wait()
	})
}
