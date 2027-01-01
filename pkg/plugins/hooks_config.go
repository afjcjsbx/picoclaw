//go:build !no_mcp

package plugins

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Portable Agent Plugins 1.1.0 hook event names.
const (
	HookEventSessionStart     = "SessionStart"
	HookEventUserPromptSubmit = "UserPromptSubmit"
	HookEventPreToolUse       = "PreToolUse"
	HookEventPostToolUse      = "PostToolUse"
	HookEventStop             = "Stop"
)

var portableHookEventOrder = []string{
	HookEventSessionStart,
	HookEventUserPromptSubmit,
	HookEventPreToolUse,
	HookEventPostToolUse,
	HookEventStop,
}

// PortableHook is one resolved handler from the package root hooks.json.
// Command is already resolved (absolute plugin-relative path or PATH lookup),
// Args have ${PLUGIN_ROOT}/${PLUGIN_DATA} expanded, and Env contains
// PLUGIN_ROOT and PLUGIN_DATA as required by Agent Plugins §9.1.
type PortableHook struct {
	PluginID   string
	Event      string
	Index      int
	Command    string
	Args       []string
	Dir        string
	Env        []string
	Extensions map[string]json.RawMessage
}

// DiscoveryName identifies a handler in validation reports.
func (h PortableHook) DiscoveryName() string {
	return fmt.Sprintf("%s:%s#%d", h.PluginID, h.Event, h.Index+1)
}

// discoverPortableHooks loads the package root hooks.json defined by Agent
// Plugins 1.1.0 §7.3. Outer configuration failure disables only the portable
// hooks component; invalid event members and handlers are skipped
// independently.
func discoverPortableHooks(manifest PluginManifest, pc PluginContext) ([]PortableHook, []Diagnostic) {
	// hooks.json is a 1.1.0 component. A 1.0.0 package keeps its 1.0.0
	// behavior: fixed locations are skills/ and mcp.json, and an unrelated
	// root hooks.json file is ignored.
	pluginVersion, supported := PluginSchemaVersion(manifest.Schema)
	if !supported || pluginVersion != SpecVersion110 {
		return nil, nil
	}
	if !componentExists(pc.Root, "hooks.json") {
		return nil, nil
	}
	var diagnostics []Diagnostic
	report := func(err error) {
		diagnostics = append(diagnostics, Diagnostic{Plugin: pc.ID, Component: "portable-hooks", Message: err.Error()})
	}
	data, err := ReadPackageFile(pc.Root, "hooks.json")
	if err != nil {
		report(err)
		return nil, diagnostics
	}
	fields, err := object(data)
	if err != nil {
		report(err)
		return nil, diagnostics
	}
	for key := range fields {
		if key != "$schema" && key != "hooks" {
			report(fmt.Errorf("unknown hooks field %q", key))
			return nil, diagnostics
		}
	}
	rawSchema, ok := fields["$schema"]
	if !ok {
		report(fmt.Errorf("missing hooks $schema"))
		return nil, diagnostics
	}
	var schema string
	if err = decodeField(rawSchema, &schema); err != nil {
		report(fmt.Errorf("$schema: %w", err))
		return nil, diagnostics
	}
	expected, ok := hooksSchemaForVersion(pluginVersion)
	if !ok {
		report(fmt.Errorf(
			"hooks.json requires Agent Plugins 1.1.0 but plugin.json targets %s", pluginVersion,
		))
		return nil, diagnostics
	}
	if schema != expected {
		report(fmt.Errorf("missing or unsupported hooks $schema %q", schema))
		return nil, diagnostics
	}
	rawHooks, ok := fields["hooks"]
	if !ok {
		report(fmt.Errorf("missing hooks field"))
		return nil, diagnostics
	}
	hooksObj, err := object(rawHooks)
	if err != nil {
		report(fmt.Errorf("hooks: %w", err))
		return nil, diagnostics
	}

	byEvent := map[string][]json.RawMessage{}
	seenEvents := map[string]bool{}
	for _, event := range sortedKeys(hooksObj) {
		raw := hooksObj[event]
		if !validPortableHookEvent(event) {
			report(fmt.Errorf("unknown hook event %q", event))
			continue
		}
		var handlers []json.RawMessage
		if err := decodeField(raw, &handlers); err != nil {
			report(fmt.Errorf("hooks.%s: %w", event, err))
			continue
		}
		if len(handlers) == 0 {
			report(fmt.Errorf("hooks.%s must be a nonempty array", event))
			continue
		}
		byEvent[event] = handlers
		seenEvents[event] = true
	}

	var result []PortableHook
	for _, event := range portableHookEventOrder {
		if !seenEvents[event] {
			continue
		}
		for index, raw := range byEvent[event] {
			handler, err := parsePortableHandler(pc, event, index, raw)
			if err != nil {
				report(fmt.Errorf("hooks.%s[%d]: %w", event, index, err))
				continue
			}
			result = append(result, handler)
		}
	}
	return result, diagnostics
}

func validPortableHookEvent(event string) bool {
	for _, candidate := range portableHookEventOrder {
		if event == candidate {
			return true
		}
	}
	return false
}

func parsePortableHandler(pc PluginContext, event string, index int, raw []byte) (PortableHook, error) {
	handler := PortableHook{PluginID: pc.ID, Event: event, Index: index}
	fields, err := object(raw)
	if err != nil {
		return handler, err
	}
	for key := range fields {
		switch key {
		case "command", "args", "extensions":
		default:
			return handler, fmt.Errorf("unknown handler field %q", key)
		}
	}
	rawCommand, ok := fields["command"]
	if !ok {
		return handler, fmt.Errorf("command is required")
	}
	if err := decodeField(rawCommand, &handler.Command); err != nil {
		return handler, fmt.Errorf("command: %w", err)
	}
	if err := validateCommand(handler.Command); err != nil {
		return handler, err
	}
	if rawArgs, ok := fields["args"]; ok {
		var args []json.RawMessage
		if err := decodeField(rawArgs, &args); err != nil {
			return handler, fmt.Errorf("args: %w", err)
		}
		for _, arg := range args {
			var value string
			if err := decodeField(arg, &value); err != nil {
				return handler, fmt.Errorf("args: %w", err)
			}
			handler.Args = append(handler.Args, value)
		}
	}
	if rawExtensions, ok := fields["extensions"]; ok {
		extensions, err := parseExtensionsField(rawExtensions)
		if err != nil {
			return handler, fmt.Errorf("extensions: %w", err)
		}
		handler.Extensions = extensions
	}
	if pc.DataDir == "" {
		return handler, fmt.Errorf("plugin data directory is unavailable")
	}
	if strings.HasPrefix(handler.Command, "./") {
		resolved, err := ResolvePath(pc.Root, handler.Command)
		if err != nil {
			return handler, err
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return handler, fmt.Errorf("command must be a regular file: %s", handler.Command)
		}
		handler.Command = resolved
	} else {
		resolved, err := exec.LookPath(handler.Command)
		if err != nil {
			return handler, fmt.Errorf("resolve command %q: %w", handler.Command, err)
		}
		handler.Command = resolved
	}
	for i := range handler.Args {
		handler.Args[i] = Expand(handler.Args[i], pc.Root, pc.DataDir)
	}
	handler.Dir = pc.Root
	handler.Env = Environment(pc.Root, pc.DataDir, nil)
	return handler, nil
}
