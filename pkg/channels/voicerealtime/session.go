package voicerealtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/wsutil"
)

// OpenAI spells this response status with a double "l"; keep the wire value
// intact while using US spelling in Go identifiers.
const responseStatusCancelled = "cancelled" //nolint:misspell // provider status value

const (
	realtimeSampleRate     = 24000
	maxClientAudioBase64   = 1 << 20 // ~768 KiB PCM per frame, far above normal chunks
	maxToolOutputRunes     = 24000
	maxToolPreviewRunes    = 4000
	upstreamHandshakeLimit = 20 * time.Second
)

type clientMessage struct {
	Type  string `json:"type"`
	Audio string `json:"audio"`
	Text  string `json:"text"`
}

type serverEvent struct {
	Type       string `json:"type"`
	Delta      string `json:"delta"`
	Transcript string `json:"transcript"`
	CallID     string `json:"call_id"`
	Name       string `json:"name"`
	Arguments  string `json:"arguments"`
	Error      *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
	Response *struct {
		Status string `json:"status"`
		Output []struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"output"`
	} `json:"response"`
	Session *struct {
		Model string `json:"model"`
	} `json:"session"`
}

type voiceSession struct {
	channel *Channel
	id      string
	chatID  string
	client  *wsutil.Conn
	model   *realtimeModel

	ctx    context.Context
	cancel context.CancelFunc

	upstreamMu sync.RWMutex
	upstream   *wsutil.Conn

	closeOnce sync.Once

	stateMu            sync.Mutex
	responseInProgress bool
	followUpPending    bool
	processedCalls     map[string]struct{}
	readySent          bool
	toolCount          int
}

func (s *voiceSession) close() {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		s.upstreamMu.RLock()
		upstream := s.upstream
		s.upstreamMu.RUnlock()
		if upstream != nil {
			_ = upstream.Close()
		}
		if s.client != nil {
			_ = s.client.Close()
		}
	})
}

func (s *voiceSession) setUpstream(conn *wsutil.Conn) {
	s.upstreamMu.Lock()
	s.upstream = conn
	s.upstreamMu.Unlock()
}

func (s *voiceSession) currentUpstream() *wsutil.Conn {
	s.upstreamMu.RLock()
	defer s.upstreamMu.RUnlock()
	return s.upstream
}

func (s *voiceSession) sendClient(payload map[string]any) error {
	if s.client == nil {
		return fmt.Errorf("client connection is unavailable")
	}
	return s.client.WriteJSON(payload)
}

func (s *voiceSession) sendError(message string) {
	_ = s.sendClient(map[string]any{"type": "error", "message": message})
}

func (s *voiceSession) writeUpstream(payload map[string]any) error {
	upstream := s.currentUpstream()
	if upstream == nil {
		return fmt.Errorf("realtime provider is not connected")
	}
	if err := upstream.WriteJSON(payload); err != nil {
		s.close()
		return err
	}
	return nil
}

func (s *voiceSession) run() {
	defer func() {
		s.channel.removeSession(s.id)
		s.close()
		logger.InfoCF("voice-realtime", "Session closed", map[string]any{"session_id": s.id})
	}()

	model, err := resolveRealtimeModel(s.channel.cfg, s.channel.settings)
	if err != nil {
		s.sendError("realtime voice is not configured: " + err.Error())
		return
	}
	s.model = model

	upstream, err := s.dialUpstream(model)
	if err != nil {
		logger.WarnCF("voice-realtime", "Failed to connect to realtime provider", map[string]any{
			"session_id": s.id,
			"error":      err.Error(),
		})
		s.sendError("failed to connect to realtime provider: " + err.Error())
		return
	}
	s.setUpstream(upstream)

	if err := s.sendSessionUpdate(); err != nil {
		s.sendError("failed to configure realtime session: " + err.Error())
		return
	}

	clientDone := make(chan struct{})
	go func() {
		defer close(clientDone)
		s.readClient()
		s.close()
	}()

	s.readUpstream()
	s.close()
	<-clientDone
}

func (s *voiceSession) dialUpstream(model *realtimeModel) (*wsutil.Conn, error) {
	dialer := *websocket.DefaultDialer
	if model.Proxy != "" {
		proxyURL, err := url.Parse(model.Proxy)
		if err != nil {
			return nil, fmt.Errorf("invalid proxy URL: %w", err)
		}
		dialer.Proxy = http.ProxyURL(proxyURL)
	}
	dialCtx, cancel := context.WithTimeout(s.ctx, upstreamHandshakeLimit)
	defer cancel()

	ws, resp, err := dialer.DialContext(dialCtx, model.URL, model.Headers)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		if resp != nil {
			return nil, fmt.Errorf("websocket handshake failed (HTTP %d): %w", resp.StatusCode, err)
		}
		return nil, err
	}
	conn := wsutil.New(ws)
	conn.SetReadLimit(16 << 20)
	conn.SetWriteTimeout(15 * time.Second)
	return conn, nil
}

func (s *voiceSession) buildToolDefinitions() []map[string]any {
	if s.model == nil || !s.model.ToolsEnabled {
		return nil
	}
	executor := s.channel.toolExecutor()
	if executor == nil {
		return nil
	}
	defs := executor.RealtimeToolDefinitions("")
	if len(defs) == 0 {
		return nil
	}
	tools := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		name := strings.TrimSpace(def.Function.Name)
		if name == "" {
			continue
		}
		params := def.Function.Parameters
		if params == nil {
			params = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tool := map[string]any{
			"type":        "function",
			"name":        name,
			"description": def.Function.Description,
			"parameters":  params,
		}
		tools = append(tools, tool)
	}
	return tools
}

func (s *voiceSession) sendSessionUpdate() error {
	tools := s.buildToolDefinitions()
	inputAudio := map[string]any{
		"format": map[string]any{"type": "audio/pcm", "rate": realtimeSampleRate},
		"turn_detection": map[string]any{
			"type":                "server_vad",
			"threshold":           0.5,
			"prefix_padding_ms":   300,
			"silence_duration_ms": 500,
			"create_response":     true,
			"interrupt_response":  true,
		},
	}
	if s.model.TranscriptionModel != "" {
		inputAudio["transcription"] = map[string]any{"model": s.model.TranscriptionModel}
	}

	session := map[string]any{
		"type":              "realtime",
		"model":             s.model.ModelID,
		"instructions":      s.model.Instructions,
		"output_modalities": []string{"audio"},
		"audio": map[string]any{
			"input": inputAudio,
			"output": map[string]any{
				"format": map[string]any{"type": "audio/pcm", "rate": realtimeSampleRate},
				"voice":  s.model.Voice,
			},
		},
	}
	s.toolCount = len(tools)
	if s.toolCount > 0 {
		session["tools"] = tools
		session["tool_choice"] = "auto"
	} else {
		session["tool_choice"] = "none"
	}
	return s.writeUpstream(map[string]any{
		"type":    "session.update",
		"session": session,
	})
}

func (s *voiceSession) readClient() {
	for {
		_, data, err := s.client.ReadMessage()
		if err != nil {
			return
		}
		var msg clientMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			s.sendError("invalid client message")
			continue
		}
		switch msg.Type {
		case "audio":
			if msg.Audio == "" {
				continue
			}
			if len(msg.Audio) > maxClientAudioBase64 {
				s.sendError("audio chunk is too large")
				continue
			}
			if err := s.writeUpstream(map[string]any{
				"type":  "input_audio_buffer.append",
				"audio": msg.Audio,
			}); err != nil {
				return
			}
		case "text":
			text := strings.TrimSpace(msg.Text)
			if text == "" {
				continue
			}
			if looksLikeApprovalReply(text) && s.publishApprovalReply(text) {
				continue
			}
			if err := s.writeUpstream(map[string]any{
				"type": "conversation.item.create",
				"item": map[string]any{
					"type": "message",
					"role": "user",
					"content": []map[string]any{
						{"type": "input_text", "text": text},
					},
				},
			}); err != nil {
				return
			}
			if err := s.requestResponse(); err != nil {
				return
			}
		case "interrupt":
			if err := s.writeUpstream(map[string]any{"type": "response.cancel"}); err != nil {
				return
			}
		case "ping":
			_ = s.sendClient(map[string]any{"type": "pong"})
		case "stop":
			return
		default:
			_ = s.sendClient(map[string]any{"type": "error", "message": "unknown client message type"})
		}
	}
}

func (s *voiceSession) readUpstream() {
	upstream := s.currentUpstream()
	if upstream == nil {
		return
	}
	for {
		_, data, err := upstream.ReadMessage()
		if err != nil {
			if s.ctx.Err() == nil {
				s.sendError("realtime provider connection closed")
			}
			return
		}
		var ev serverEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			logger.DebugCF("voice-realtime", "Ignoring malformed provider event", map[string]any{
				"session_id": s.id,
				"error":      err.Error(),
			})
			continue
		}
		if !s.handleServerEvent(&ev) {
			return
		}
	}
}

func (s *voiceSession) handleServerEvent(ev *serverEvent) bool {
	switch ev.Type {
	case "session.updated":
		model := ""
		if ev.Session != nil {
			model = ev.Session.Model
		}
		if model == "" && s.model != nil {
			model = s.model.ModelID
		}
		s.stateMu.Lock()
		alreadyReady := s.readySent
		s.readySent = true
		s.stateMu.Unlock()
		if !alreadyReady {
			_ = s.sendClient(map[string]any{
				"type":  "ready",
				"model": model,
				"voice": s.model.Voice,
				"tools": s.toolCount,
			})
			logger.InfoCF("voice-realtime", "Realtime session ready", map[string]any{
				"session_id": s.id,
				"model":      model,
				"tools":      s.toolCount,
			})
		}
	case "input_audio_buffer.speech_started":
		_ = s.sendClient(map[string]any{"type": "speech_started"})
	case "input_audio_buffer.speech_stopped":
		_ = s.sendClient(map[string]any{"type": "speech_stopped"})
	case "response.created":
		s.stateMu.Lock()
		s.responseInProgress = true
		s.stateMu.Unlock()
		_ = s.sendClient(map[string]any{"type": "response_started"})
	case "response.output_audio.delta":
		if ev.Delta != "" {
			_ = s.sendClient(map[string]any{"type": "audio", "audio": ev.Delta})
		}
	case "response.output_audio.done":
		_ = s.sendClient(map[string]any{"type": "audio_done"})
	case "response.output_audio_transcript.delta":
		if ev.Delta != "" {
			_ = s.sendClient(map[string]any{
				"type":  "transcript",
				"role":  "assistant",
				"text":  ev.Delta,
				"final": false,
			})
		}
	case "response.output_audio_transcript.done":
		_ = s.sendClient(map[string]any{
			"type":  "transcript",
			"role":  "assistant",
			"text":  ev.Transcript,
			"final": true,
		})
	case "conversation.item.input_audio_transcription.delta":
		if ev.Delta != "" {
			_ = s.sendClient(map[string]any{
				"type":  "transcript",
				"role":  "user",
				"text":  ev.Delta,
				"final": false,
			})
		}
	case "conversation.item.input_audio_transcription.completed":
		_ = s.sendClient(map[string]any{
			"type":  "transcript",
			"role":  "user",
			"text":  ev.Transcript,
			"final": true,
		})
	case "conversation.item.input_audio_transcription.failed":
		// Transcription is a convenience for the UI; the voice model still
		// hears the audio, so a transcription failure is not fatal.
	case "response.function_call_arguments.done":
		s.startToolCall(ev.CallID, ev.Name, ev.Arguments)
	case "response.done":
		if ev.Response != nil {
			for _, item := range ev.Response.Output {
				if item.Type == "function_call" {
					s.startToolCall(item.CallID, item.Name, item.Arguments)
				}
			}
			if ev.Response.Status == "failed" {
				_ = s.sendClient(map[string]any{
					"type":    "error",
					"message": "realtime response failed",
				})
			}
		}
		canceled := ev.Response != nil &&
			(ev.Response.Status == responseStatusCancelled || ev.Response.Status == "incomplete")
		s.finishResponse(canceled)
	case "error":
		message := "realtime provider error"
		if ev.Error != nil && strings.TrimSpace(ev.Error.Message) != "" {
			message = ev.Error.Message
		}
		logger.WarnCF("voice-realtime", "Realtime provider error", map[string]any{
			"session_id": s.id,
			"message":    message,
		})
		_ = s.sendClient(map[string]any{"type": "error", "message": message})
		s.stateMu.Lock()
		ready := s.readySent
		s.stateMu.Unlock()
		if !ready {
			return false
		}
	default:
		// Ignore rate_limits.updated and other informational events.
	}
	return true
}

func (s *voiceSession) finishResponse(canceled bool) {
	if canceled {
		_ = s.sendClient(map[string]any{"type": "response_canceled"})
	}
	s.stateMu.Lock()
	s.responseInProgress = false
	shouldFollowUp := s.followUpPending
	if shouldFollowUp {
		s.followUpPending = false
		s.responseInProgress = true
	}
	s.stateMu.Unlock()
	if shouldFollowUp {
		_ = s.requestResponse()
	}
	_ = s.sendClient(map[string]any{"type": "response_done", "canceled": canceled})
}

func (s *voiceSession) requestResponse() error {
	return s.writeUpstream(map[string]any{
		"type": "response.create",
		"response": map[string]any{
			"output_modalities": []string{"audio"},
		},
	})
}

func (s *voiceSession) startToolCall(callID, name, arguments string) {
	callID = strings.TrimSpace(callID)
	if callID == "" {
		callID = fmt.Sprintf("call_%d", time.Now().UnixNano())
	}
	s.stateMu.Lock()
	if s.processedCalls == nil {
		s.processedCalls = make(map[string]struct{})
	}
	if _, seen := s.processedCalls[callID]; seen {
		s.stateMu.Unlock()
		return
	}
	s.processedCalls[callID] = struct{}{}
	s.stateMu.Unlock()

	go s.executeToolCall(callID, name, arguments)
}

func (s *voiceSession) executeToolCall(callID, name, arguments string) {
	args := map[string]any{}
	if trimmed := strings.TrimSpace(arguments); trimmed != "" {
		if err := json.Unmarshal([]byte(trimmed), &args); err != nil {
			s.completeToolCall(callID, name, "", fmt.Sprintf("invalid tool arguments: %v", err), true)
			return
		}
	}

	_ = s.sendClient(map[string]any{
		"type":      "tool_call",
		"call_id":   callID,
		"name":      name,
		"arguments": arguments,
	})

	if s.model == nil || !s.model.ToolsEnabled {
		s.completeToolCall(callID, name, "", "tools are disabled for this voice session", true)
		return
	}
	executor := s.channel.toolExecutor()
	if executor == nil {
		s.completeToolCall(callID, name, "", "tool executor is not configured", true)
		return
	}

	result := executor.ExecuteRealtimeTool(s.ctx, "", s.channel.Name(), s.chatID, "", name, args)
	if result == nil {
		s.completeToolCall(callID, name, "", "tool returned no result", true)
		return
	}
	output := result.ContentForLLM()
	if strings.TrimSpace(output) == "" {
		if result.IsError {
			output = "tool execution failed"
		} else {
			output = "ok"
		}
	}
	output = truncateRunes(output, maxToolOutputRunes)
	s.completeToolCall(callID, name, output, output, result.IsError)
}

func (s *voiceSession) completeToolCall(callID, name, modelOutput, displayOutput string, isError bool) {
	if strings.TrimSpace(modelOutput) == "" {
		modelOutput = "tool execution failed"
	}
	if err := s.writeUpstream(map[string]any{
		"type": "conversation.item.create",
		"item": map[string]any{
			"type":    "function_call_output",
			"call_id": callID,
			"output":  modelOutput,
		},
	}); err != nil {
		return
	}
	_ = s.sendClient(map[string]any{
		"type":     "tool_result",
		"call_id":  callID,
		"name":     name,
		"output":   truncateRunes(displayOutput, maxToolPreviewRunes),
		"is_error": isError,
	})

	s.stateMu.Lock()
	s.followUpPending = true
	shouldFollowUp := false
	if !s.responseInProgress {
		s.followUpPending = false
		s.responseInProgress = true
		shouldFollowUp = true
	}
	s.stateMu.Unlock()
	if shouldFollowUp {
		if err := s.requestResponse(); err != nil {
			s.close()
		}
	}
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return value
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "\n…[truncated]"
}

// looksLikeApprovalReply reports whether text is an exec approval command
// (approve/deny with an optional 32-hex-character token). Only these exact
// shapes are diverted away from the realtime model.
func looksLikeApprovalReply(text string) bool {
	parts := strings.Fields(strings.TrimSpace(text))
	if len(parts) == 0 {
		return false
	}
	action := strings.ToLower(parts[len(parts)-1])
	if len(parts) == 1 {
		return action == "approve" || action == "deny" || action == "/approve" || action == "/deny"
	}
	action = strings.ToLower(parts[len(parts)-2])
	token := strings.ToLower(parts[len(parts)-1])
	if action != "approve" && action != "deny" && action != "/approve" && action != "/deny" {
		return false
	}
	if len(token) != 32 {
		return false
	}
	for _, r := range token {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func (s *voiceSession) publishApprovalReply(text string) bool {
	if s.channel.bus == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	err := s.channel.bus.PublishInbound(ctx, bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  s.channel.Name(),
			ChatID:   s.chatID,
			ChatType: "direct",
			SenderID: "voice-user",
		},
		Content: text,
	})
	if err != nil {
		s.sendError("failed to deliver approval reply: " + err.Error())
		return true
	}
	_ = s.sendClient(map[string]any{"type": "message", "content": "Approval reply sent."})
	return true
}
