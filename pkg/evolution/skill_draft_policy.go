package evolution

import (
	"strings"
	"unicode"
)

func skillDraftPromptInstructions() []string {
	return []string{
		"body_or_patch must contain the complete draft body or patch content as plain text.",
		"body_or_patch is an internal draft and review artifact, so it may include concise learning provenance, source task evidence, and source skill summaries when useful for human review.",
		"If change_kind is create, body_or_patch must be a complete SKILL.md file with exactly two parts: YAML frontmatter and a Markdown body.",
		"The YAML frontmatter must contain only name and description fields.",
		"The description field must and only describe what this skill can do and when to use it.",
		"The deployable Markdown body should only contain what the skill is useful for and how to use it.",
		"The Markdown body is loaded only after the skill triggers, so focus on concise usage guidance and the execution steps needed to complete the task.",
		"When describing an operation process in the body, do not use vague summaries; provide detailed step-by-step instructions for the exact operation or execution process.",
		"When creating a combined shortcut skill, summarize the functional purpose and result of the provided SKILL.md inputs; do not copy or directly include other skills' instructions.",
		"Extract only the necessary operations from source skills and evidence, such as formulas, ordered transformations, commands, inputs, outputs, and boundary conditions.",
		"The operational part of the generated skill must be directly usable by a future agent without reading the original task records or source skills.",
		"Keep operational instructions separable from audit/provenance notes because the final deployed SKILL.md will be rendered without learning traces.",
		"Never copy ellipses, truncated sentences, or partial links from the evidence into body_or_patch; write complete prose only.",
	}
}

// skillDoNotCaptureInstructions lists the lessons that must not become
// persistent skill content. Capturing them creates self-imposed constraints
// that outlive the environment problem that produced them.
func skillDoNotCaptureInstructions() []string {
	return []string{
		"Do NOT capture as a skill:",
		"- Environment-dependent failures: missing binaries, fresh-install errors, post-migration path mismatches, 'command not found', unconfigured credentials, and uninstalled packages. Capture the FIX (install command, config step, environment variable) under an existing setup or troubleshooting skill, never as a standalone 'tool is broken' constraint.",
		"- Negative claims about tools or features ('browser tools do not work', 'X is broken', 'cannot use Y from execute_code'). These harden into refusals that are still repeated long after the actual problem is fixed.",
		"- Session-specific transient errors that resolved before the conversation ended. If retrying worked, capture the retry pattern, not the original failure.",
		"- One-off task narratives: 'summarize today's market', 'analyze this PR', or 'fix issue #123' is not a class of work that warrants a skill.",
		"- Unresolved failures: if the session ended without a working method, do not present the attempts as a reliable workflow or recommended approach. Say nothing, or capture only an independently verified alternative.",
	}
}

// skillLessonLayerInstructions shapes the draft as reusable procedural memory,
// not as a transcript of the session that produced it. The failure modes this
// prevents are incident narration, PR/date references, duplicate rules, and
// narrow one-session skills that pollute the catalog.
func skillLessonLayerInstructions() []string {
	return []string{
		"What a skill IS: the instructions for doing a class of task the most efficient and correct way for this user. A future session must be able to follow it and produce the expected result on the first try.",
		"Prefer a class-level umbrella skill with labeled subsections over a narrow skill that only fits this one session.",
		"Procedure first: write the steps in the order they are executed, with the concrete commands, tool calls, inputs, outputs, and decision points. Attach each pitfall to the step it affects.",
		"A pitfall must be a generalizable imperative rule plus one clause explaining WHY (the mechanism). Do not narrate what happened in this session.",
		"No PR or issue numbers, ticket IDs, dates, commit hashes, or quoted user text as skill content. The rule must stand without the incident behind it; keep a short quote only when the quote itself is the clearest statement of the rule.",
		"The same lesson learned twice is ONE rule. Before adding a rule, search the existing skill and its references for the same rule and strengthen or clarify it instead of appending a duplicate.",
		"Do not restate what the environment already teaches (AGENTS.md, tool descriptions, always-loaded context). A skill carries the workflow and the pitfalls, not a codebase map or a parameter list.",
		"Always-on rules belong in SKILL.md. references/ is only for depth needed sometimes, named by topic; never create one reference file per session or per incident.",
		"Fix a wrong skill in place: edit the sentence that misled. Do not append 'UPDATE: actually ...' below it.",
	}
}

func skillDraftPromptText() string {
	instructions := append(skillDraftPromptInstructions(), skillLessonLayerInstructions()...)
	instructions = append(instructions, skillDoNotCaptureInstructions()...)
	return strings.Join(instructions, "\n")
}

func learningTraceReplacer() *strings.Replacer {
	return strings.NewReplacer(
		"## Learned Shortcut Update", "## Shortcut Update",
		"## Learned Evolution", "## Usage Notes",
		"## Learned Pattern", "## Usage Pattern",
		"## Learned Context", "## Procedure Notes",
		"## Source Evidence", "## Validation",
		"## Source Skills", "## Procedure Details",
		"### Source Skills", "### Procedure Details",
		"## Learned Shortcut", "## Shortcut",
		"### Learned Shortcut", "### Shortcut",
		"Learned workflow for ", "Workflow for ",
		"learned workflow for ", "workflow for ",
		"from learned pattern: ", "for: ",
		"Learned task:", "Task:",
		"learned task:", "task:",
		"Learned pattern:", "Pattern:",
		"learned pattern:", "pattern:",
		"Learned from", "Based on",
		"learned from", "based on",
		"Source evidence", "Validation",
		"source evidence", "validation",
		"task records", "validated examples",
		"Task records", "Validated examples",
	)
}

func renderDeployableSkillBody(body string) string {
	body = strings.TrimSpace(body)
	if body == "" {
		return body
	}
	frontmatter, markdownBody := splitSkillFrontmatter(body)
	if frontmatter != "" {
		body = "---\n" + frontmatter + "\n---\n" + learningTraceReplacer().Replace(strings.TrimLeft(markdownBody, "\n"))
	} else {
		body = learningTraceReplacer().Replace(body)
	}
	body = normalizeDeployableDescription(body)
	return removeDeployOnlyProvenanceLines(body)
}

func normalizeDeployableDescription(body string) string {
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return body
	}

	frontmatterEnd := len(lines)
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			frontmatterEnd = i
			break
		}
	}

	descIndex := -1
	for i := 1; i < frontmatterEnd; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "description:") {
			descIndex = i
			break
		}
	}
	if descIndex < 0 {
		return body
	}

	rawValue := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[descIndex]), "description:"))
	blockScalar := isYAMLBlockScalarHeader(rawValue)
	parts := make([]string, 0, 2)
	if rawValue != "" && !blockScalar {
		parts = append(parts, rawValue)
	}
	valueEnd := descIndex + 1
	for valueEnd < frontmatterEnd {
		line := lines[valueEnd]
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			next := valueEnd + 1
			for next < frontmatterEnd && strings.TrimSpace(lines[next]) == "" {
				next++
			}
			if next < frontmatterEnd && isIndentedYAMLLine(lines[next]) {
				valueEnd = next
				continue
			}
			break
		}
		if !isIndentedYAMLLine(line) {
			break
		}
		parts = append(parts, trimmed)
		valueEnd++
	}

	value := cleanDeployableDescription(strings.Join(parts, " "))
	updated := make([]string, 0, len(lines)-(valueEnd-descIndex)+1)
	updated = append(updated, lines[:descIndex]...)
	updated = append(updated, "description: "+yamlScalar(value))
	updated = append(updated, lines[valueEnd:]...)
	return strings.Join(updated, "\n")
}

func isIndentedYAMLLine(line string) bool {
	return len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
}

func isYAMLBlockScalarHeader(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || (value[0] != '|' && value[0] != '>') {
		return false
	}
	rest := value[1:]
	if idx := strings.IndexByte(rest, '#'); idx >= 0 {
		rest = strings.TrimSpace(rest[:idx])
	}
	for _, r := range rest {
		if r != '-' && r != '+' && (r < '1' || r > '9') {
			return false
		}
	}
	return true
}

func cleanDeployableDescription(description string) string {
	description = collapseWhitespace(strings.TrimSpace(strings.Trim(description, `"'`)))
	for _, marker := range []string{
		" for: ",
		" from learned pattern: ",
		" for learned pattern: ",
	} {
		if idx := strings.Index(strings.ToLower(description), marker); idx >= 0 {
			description = strings.TrimSpace(description[idx+len(marker):])
			break
		}
	}
	description = strings.TrimPrefix(description, "Create combined shortcut ")
	description = strings.TrimPrefix(description, "Refresh combined shortcut ")
	description = strings.TrimPrefix(description, "Create shortcut ")
	description = strings.TrimPrefix(description, "Refresh shortcut ")
	description = strings.TrimSpace(description)
	if description == "" {
		return "Use this skill when the task matches its documented workflow."
	}
	return description
}

func sentenceFragment(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return "complete the documented workflow"
	}
	runes := []rune(text)
	if len(runes) > 0 && runes[0] >= 'A' && runes[0] <= 'Z' {
		runes[0] = runes[0] + ('a' - 'A')
	}
	return string(runes)
}

func trimAtReadableBoundary(content string, maxLen int) string {
	content = strings.TrimSpace(content)
	if content == "" || maxLen <= 0 {
		return content
	}
	runes := []rune(content)
	if len(runes) <= maxLen {
		return content
	}
	limit := maxLen
	if limit > len(runes) {
		limit = len(runes)
	}
	cut := -1
	for i := 0; i < limit; i++ {
		switch runes[i] {
		case '\n':
			if isParagraphBreak(runes, i) {
				cut = i
			}
		case '.', '!', '?':
			if i+1 >= len(runes) || unicode.IsSpace(runes[i+1]) {
				cut = i + 1
			}
		case '。', '！', '？':
			cut = i + 1
		}
	}
	if cut > 0 {
		return strings.TrimSpace(string(runes[:cut]))
	}
	cut = lastReadableFallbackCut(runes, limit)
	if cut <= 0 {
		cut = limit
	}
	result := strings.TrimSpace(string(runes[:cut]))
	if trimmed := strings.TrimRight(result, ".,;:，。；："); trimmed != "" {
		result = trimmed
	}
	return result
}

func lastReadableFallbackCut(runes []rune, limit int) int {
	cut := -1
	for i := 0; i < limit && i < len(runes); i++ {
		r := runes[i]
		isBoundary := unicode.IsSpace(r) ||
			r == ';' || r == ':' || r == '，' || r == '；' || r == '：'
		if isBoundary && strings.TrimSpace(string(runes[:i])) != "" {
			cut = i
		}
	}
	return cut
}

func removeDeployOnlyProvenanceLines(body string) string {
	lines := strings.Split(body, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "- evidence:") {
			continue
		}
		if strings.HasPrefix(lower, "- validated examples:") {
			continue
		}
		if strings.Contains(lower, "source_record_id") || strings.Contains(lower, "source record") {
			continue
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
