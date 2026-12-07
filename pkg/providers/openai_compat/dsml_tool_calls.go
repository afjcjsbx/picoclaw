package openai_compat

import (
	"encoding/json"
	"fmt"
	"html"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/providers/protocoltypes"
)

// TODO(deepseek-dsml): remove this recovery shim once OpenCode Go converts
// DeepSeek's native DSML output into structured tool_calls upstream
// (anomalyco/opencode#50206). Keep ErrToolCallMarkup and the agent-side
// finish_reason guard: they protect every provider from silently dropping a
// promised tool call.
//
// DeepSeek V4.1 Flash served through OpenCode Go can put its native DSML
// tool-call markup in delta.content instead of the structured tool_calls field.
// The client then sees prose, no call, and the turn ends without doing the work
// (anomalyco/opencode#50206, #66088).
//
// The markup is not valid XML: it may miss its outer wrapper, use full-width or
// ASCII pipes, and repeat the pipes. This parser recovers the complete invokes
// and turns an unrecoverable block into a protocol error instead of treating it
// as a final answer.

const (
	dsmlTagInvoke    = "invoke"
	dsmlTagParameter = "parameter"
)

type dsmlTag struct {
	start      int
	end        int
	closing    bool
	selfClose  bool
	name       string
	nameAttr   string
	stringAttr string
}

// shouldRecoverDSML limits recovery to the model family known to leak DSML
// tool calls. Other models keep the previous parser behavior.
func shouldRecoverDSML(model string, toolsDeclared bool) bool {
	return toolsDeclared && strings.Contains(strings.ToLower(model), "deepseek")
}

// recoverDSMLToolCalls converts complete DSML invokes in resp.Content into
// structured tool calls. If markup is present but no complete call can be
// recovered, it returns ErrToolCallMarkup so the agent can surface the failure
// instead of ending the turn silently.
func recoverDSMLToolCalls(
	resp *LLMResponse,
	model string,
	toolsDeclared bool,
) (*LLMResponse, error) {
	if resp == nil || !shouldRecoverDSML(model, toolsDeclared) {
		return resp, nil
	}

	calls, cleaned, sawMarkup, incomplete := parseDSMLToolCalls(resp.Content)
	if len(calls) == 0 {
		// A valid structured call is still usable even if the model also
		// leaked an unparseable fragment.
		if len(resp.ToolCalls) > 0 {
			if sawMarkup {
				clone := *resp
				clone.Content = cleaned
				return &clone, nil
			}
			return resp, nil
		}
		if containsDSMLMarker(resp.Content) || (sawMarkup && incomplete) {
			return nil, fmt.Errorf(
				"%w: no complete tool call could be recovered",
				protocoltypes.ErrToolCallMarkup,
			)
		}
		return resp, nil
	}

	clone := *resp
	clone.Content = cleaned
	if len(clone.ToolCalls) == 0 {
		clone.ToolCalls = calls
		if clone.FinishReason == "" || strings.EqualFold(clone.FinishReason, "stop") {
			clone.FinishReason = "tool_calls"
		}
	}

	logger.WarnCF("openai_compat", "recovered tool calls leaked into response text", map[string]any{
		"model":       model,
		"tool_calls":  len(calls),
		"incomplete":  incomplete,
		"content_len": len(clone.Content),
	})
	return &clone, nil
}

// parseDSMLToolCalls extracts complete invokes from content and returns the
// calls plus the content with the markup removed. sawMarkup reports whether any
// DSML-like tag was seen; incomplete reports an unclosed tag or invoke. When
// complete calls exist, incomplete blocks are dropped as well so a truncated
// call cannot leave a half-written command in the text.
func parseDSMLToolCalls(content string) (
	calls []ToolCall,
	cleaned string,
	sawMarkup bool,
	incomplete bool,
) {
	tags := scanDSMLTags(content)
	if len(tags) == 0 {
		marker := containsDSMLMarker(content)
		return nil, content, marker, marker
	}
	sawMarkup = true

	var sb strings.Builder
	last := 0
	for i := 0; i < len(tags); {
		tag := tags[i]
		if tag.closing || tag.name != dsmlTagInvoke {
			sb.WriteString(content[last:tag.start])
			last = tag.end
			i++
			continue
		}

		closeIdx := findDSMLClosingTag(tags, i, dsmlTagInvoke)
		if closeIdx < 0 {
			incomplete = true
			sb.WriteString(content[last:tag.start])
			last = len(content)
			break
		}
		closeTag := tags[closeIdx]
		args, paramsIncomplete := parseDSMLParameters(content, tags[i+1:closeIdx])
		if paramsIncomplete {
			incomplete = true
		}
		if len(args) == 0 && strings.TrimSpace(content[tag.end:closeTag.start]) != "" {
			// The invoke body is not empty but no parameter was recovered.
			// Executing it with empty arguments would be worse than failing.
			incomplete = true
		} else if tag.nameAttr != "" && !paramsIncomplete {
			calls = append(calls, newDSMLToolCall(tag.nameAttr, args))
		} else {
			incomplete = true
		}

		sb.WriteString(content[last:tag.start])
		last = closeTag.end
		i = closeIdx + 1
	}
	sb.WriteString(content[last:])
	cleaned = strings.TrimSpace(sb.String())
	if len(calls) == 0 {
		incomplete = true
	}
	return calls, cleaned, sawMarkup, incomplete
}

// parseDSMLParameters extracts parameter name/value pairs from the tags inside
// one invoke. The value runs from the end of the parameter opener to the start
// of its closing tag; string="false" values are decoded as JSON.
func parseDSMLParameters(content string, tags []dsmlTag) (map[string]any, bool) {
	args := make(map[string]any)
	incomplete := false

	for i := 0; i < len(tags); i++ {
		tag := tags[i]
		if tag.closing || tag.name != dsmlTagParameter {
			continue
		}
		if tag.nameAttr == "" {
			incomplete = true
			continue
		}
		if tag.selfClose {
			args[tag.nameAttr] = ""
			continue
		}

		closeIdx := findDSMLClosingTag(tags, i, dsmlTagParameter)
		if closeIdx < 0 {
			incomplete = true
			break
		}
		args[tag.nameAttr] = decodeDSMLValue(content[tag.end:tags[closeIdx].start], tag.stringAttr)
		i = closeIdx
	}

	return args, incomplete
}

func decodeDSMLValue(raw, stringAttr string) any {
	raw = strings.TrimSpace(html.UnescapeString(raw))
	if strings.EqualFold(strings.TrimSpace(stringAttr), "false") {
		var decoded any
		if err := json.Unmarshal([]byte(raw), &decoded); err == nil {
			return decoded
		}
	}
	return raw
}

func newDSMLToolCall(name string, args map[string]any) ToolCall {
	if args == nil {
		args = map[string]any{}
	}
	argsJSON, _ := json.Marshal(args)
	return ToolCall{
		ID:        newDSMLToolCallID(),
		Type:      "function",
		Name:      name,
		Arguments: args,
		Function: &FunctionCall{
			Name:      name,
			Arguments: string(argsJSON),
		},
	}
}

var dsmlToolCallSeq atomic.Uint64

func newDSMLToolCallID() string {
	return fmt.Sprintf("dsml_%d_%d", time.Now().UnixNano(), dsmlToolCallSeq.Add(1))
}

func findDSMLClosingTag(tags []dsmlTag, openIdx int, name string) int {
	depth := 1
	for i := openIdx + 1; i < len(tags); i++ {
		if !strings.EqualFold(tags[i].name, name) {
			continue
		}
		if tags[i].closing {
			depth--
			if depth == 0 {
				return i
			}
		} else {
			depth++
		}
	}
	return -1
}

var (
	dsmlTagRe = regexp.MustCompile(
		`(?i)<\s*(/?)\s*(?:[｜|]*\s*DSML\s*[｜|]*\s*)?(invoke|parameter|calls|tool_calls|function_calls)\b([^>]*)>`,
	)
	dsmlAttrRe = regexp.MustCompile(
		`(?i)\b(name|string)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))`,
	)
)

func scanDSMLTags(content string) []dsmlTag {
	matches := dsmlTagRe.FindAllStringSubmatchIndex(content, -1)
	tags := make([]dsmlTag, 0, len(matches))
	for _, match := range matches {
		tag := dsmlTag{
			start:   match[0],
			end:     match[1],
			closing: match[2] >= 0 && match[3] > match[2],
			name:    strings.ToLower(content[match[4]:match[5]]),
		}
		attrs := ""
		if match[6] >= 0 && match[7] >= match[6] {
			attrs = content[match[6]:match[7]]
		}
		tag.selfClose = strings.HasSuffix(strings.TrimSpace(attrs), "/")
		tag.nameAttr, tag.stringAttr = parseDSMLAttrs(attrs)
		tags = append(tags, tag)
	}
	return tags
}

func parseDSMLAttrs(attrs string) (name, stringAttr string) {
	for _, match := range dsmlAttrRe.FindAllStringSubmatch(attrs, -1) {
		value := match[2]
		if value == "" {
			if match[3] != "" {
				value = match[3]
			} else {
				value = match[4]
			}
		}
		value = html.UnescapeString(value)
		switch strings.ToLower(match[1]) {
		case "name":
			name = value
		case "string":
			stringAttr = value
		}
	}
	return name, stringAttr
}

func containsDSMLMarker(content string) bool {
	lower := strings.ToLower(content)
	for _, marker := range []string{
		"<dsml", "</dsml", "<|dsml", "</|dsml",
		"<\uFF5Cdsml", "</\uFF5Cdsml", "\uFF5Cdsml\uFF5C", "|dsml|",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
