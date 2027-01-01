// PicoClaw - Ultra-lightweight personal AI agent
// License: MIT
//
// Copyright (c) 2026 PicoClaw contributors

package protocoltypes

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
)

// NormalizeToolCallArguments canonicalizes tool-call arguments for fallback id
// derivation. Every spelling of "no arguments" hashes as "{}" so all paths
// agree on the same id.
func NormalizeToolCallArguments(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" || raw == "{}" {
		return "{}"
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
		if len(parsed) == 0 {
			return "{}"
		}
		if canonical, err := json.Marshal(parsed); err == nil {
			return string(canonical)
		}
	}
	return raw
}

// DeterministicCallID derives the stable fallback id for an id-less tool call
// from its name, normalized arguments and position in the turn. The result
// keeps the "call_<name>_<suffix>" shape that InferToolNameFromCallID
// understands, and never uses randomness or the clock so prompt-cache prefixes
// survive replay.
func DeterministicCallID(name, arguments string, index int) string {
	args := NormalizeToolCallArguments(arguments)
	sum := sha256.Sum256([]byte(name + "\x00" + args + "\x00" + strconv.Itoa(index)))
	return "call_" + name + "_" + hex.EncodeToString(sum[:6])
}

// FallbackToolCallID returns the deterministic fallback id for tc. Every path
// that needs an id for an id-less call must go through this function.
func FallbackToolCallID(tc ToolCall, index int) string {
	name := tc.Name
	if fc := tc.Function; fc != nil && name == "" {
		name = fc.Name
	}
	args := ""
	if len(tc.Arguments) > 0 {
		if raw, err := json.Marshal(tc.Arguments); err == nil {
			args = string(raw)
		}
	}
	if args == "" && tc.Function != nil {
		args = tc.Function.Arguments
	}
	return DeterministicCallID(name, args, index)
}

// EnsureToolCallIDs gives every id-less call its deterministic fallback id and
// renames duplicate ids within the same turn with a deterministic "<id>_d<n>"
// suffix. It mutates calls in place and is idempotent.
func EnsureToolCallIDs(calls []ToolCall) {
	seen := make(map[string]struct{}, len(calls))
	for i := range calls {
		id := strings.TrimSpace(calls[i].ID)
		if id == "" {
			id = FallbackToolCallID(calls[i], i)
		}
		if _, exists := seen[id]; exists {
			base := id
			for n := 1; ; n++ {
				candidate := base + "_d" + strconv.Itoa(n)
				if _, used := seen[candidate]; !used {
					id = candidate
					break
				}
			}
		}
		calls[i].ID = id
		seen[id] = struct{}{}
	}
}
