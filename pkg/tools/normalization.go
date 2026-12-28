package tools

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/media"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	inlineMediaStoredMessage = "[Tool returned inline media content (%s); omitted from model context and registered as a media attachment.]"

	// largeResultSpillSentinel prefixes a ForLLM value that has been reduced to a
	// bounded artifact preview, so the model and logs can recognize it. It is
	// informational only: idempotency is tracked by toolshared.ToolResult.LargeResultSpilled,
	// because tool output could contain this text.
	largeResultSpillSentinel = "[picoclaw-large-tool-result]"

	// largeResultPreviewHeadRunes and largeResultPreviewTailRunes bound the
	// inline head/tail preview kept for a spilled result. Together they stay
	// within the intended ~2-4KB preview budget: the model usually has enough
	// content to answer without re-reading the artifact, which would otherwise
	// re-spill and loop.
	largeResultPreviewHeadRunes = 2048
	largeResultPreviewTailRunes = 1024
)

func normalizeToolResult(
	result *toolshared.ToolResult,
	toolName string,
	store media.MediaStore,
	channel string,
	chatID string,
	workspace string,
	maxInlineResultRunes int,
	paging artifactPaging,
	promptInjection config.PromptInjectionConfig,
) *toolshared.ToolResult {
	if result == nil {
		return nil
	}

	// Work on a shallow copy so the tool-owned result is never mutated in
	// place. A tool that returns a cached/shared *toolshared.ToolResult would otherwise
	// accumulate media refs and re-emit them on subsequent calls.
	normalized := *result
	if len(result.Media) > 0 {
		normalized.Media = append([]string(nil), result.Media...)
	}
	if len(result.ArtifactTags) > 0 {
		normalized.ArtifactTags = append([]string(nil), result.ArtifactTags...)
	}
	result = &normalized

	notes := make([]string, 0, 2)
	seen := make(map[string]struct{})

	// A fetched page is untrusted content, not tool-produced media: a data: URL
	// in it is a decorative asset. Registering it would send the image to the
	// user and switch the whole turn to the image model, so it is only stripped
	// below by SanitizeToolLLMContent.
	if store != nil && channel != "" && chatID != "" && toolName != "web_fetch" {
		var refs []string
		var extractedNotes []string

		result.ForLLM, refs, extractedNotes = extractInlineMediaRefs(
			result.ForLLM,
			toolName,
			store,
			channel,
			chatID,
			seen,
		)
		result.Media = append(result.Media, refs...)
		notes = append(notes, extractedNotes...)

		result.ForUser, refs, extractedNotes = extractInlineMediaRefs(
			result.ForUser,
			toolName,
			store,
			channel,
			chatID,
			seen,
		)
		result.Media = append(result.Media, refs...)
		notes = append(notes, extractedNotes...)
	}

	// A self-paged result (read_file) echoes file content: a long base64-like run
	// in it (hex, DNA, low-entropy blobs; random base64 is already masked by the
	// tool) is text the model asked for, not an inline media payload. Its size is
	// bounded by the read limits. The tool sets the flag on its own output, so a
	// result a hook builds, or an MCP tool of the same name, does not get this.
	if result.SelfPaged {
		result.ForLLM = toolshared.SanitizeToolLLMContentAllowLargeBase64Like(result.ForLLM)
	} else {
		result.ForLLM = toolshared.SanitizeToolLLMContent(result.ForLLM)
	}

	if len(result.Media) > 0 && len(notes) > 0 {
		if strings.TrimSpace(result.ForLLM) == "" {
			result.ForLLM = strings.Join(notes, "\n")
		} else {
			result.ForLLM = strings.TrimSpace(result.ForLLM) + "\n" + strings.Join(notes, "\n")
		}
	}
	if len(result.Media) > 0 && strings.TrimSpace(result.ForLLM) == "" {
		result.ForLLM = "[Tool returned media content; omitted from model context and registered as a media attachment.]"
	}

	persistLargeResultArtifactMode(
		result, toolName, workspace, maxInlineResultRunes, false, maxInlineResultRunes, paging,
		promptInjection.Enabled && result.UntrustedSource != "",
	)
	if result.UntrustedSource != "" {
		if promptInjection.Enabled && result.ForLLM != "" {
			result.ForLLM = security.WrapExternalContent(result.ForLLM, security.WrapOptions{
				Enabled:  true,
				Source:   result.UntrustedSource,
				MaxChars: promptInjection.MaxWrappedChars,
			})
		}
		result.UntrustedSource = ""
	}

	return result
}

// persistLargeResultArtifact spills an oversized tool result to a workspace
// artifact so the full payload does not consume model context. Unlike a plain
// pointer, ForLLM keeps a bounded head+tail preview plus an honest, front-loaded
// truncation notice. The artifact path is exposed once, via ArtifactTags, which
// ContentForLLM renders for the model. Keeping useful content inline means the
// model can usually answer from the preview instead of re-reading the artifact
// — which for content tools such as read_file would spill again and loop. It is
// a no-op when the result is small, already spilled, or there is no text to
// spill; a forced truncated preview still gets a warning when the workspace is
// unknown or persistence is disabled.
//
// When a tool cut its own output before returning (result.FullText is set),
// that pre-truncation text is spilled and previewed instead of the truncated
// view, so the omitted middle stays readable from the artifact.
//
// A tool that was explicitly asked for a smaller preview (web_fetch's maxChars)
// sets ForceArtifact: the full text is persisted even when it fits under the
// inline budget, and the tool's own preview stays inline as long as it fits the
// budget itself. When the forced preview is already as large as the budget, the
// generic bounded head+tail preview is used instead, so the spill still bounds
// model context. An ArtifactMaxRunes cap bounds the stored text; when the cap
// applies, the model is told the artifact itself was truncated and how to
// recover.
//
// Security note: this runs before the sensitive-data filter is applied, so the
// artifact file on disk keeps the unredacted tool output verbatim (or as
// pageable text for a recognized MCP envelope). Only the content injected into
// the model context is filtered. Treat workspace artifacts as sensitive data.
// See docs/security/sensitive_data_filtering.md.
func persistLargeResultArtifact(
	result *toolshared.ToolResult,
	toolName, workspace string,
	maxRunes int,
	paging artifactPaging,
) {
	persistLargeResultArtifactMode(result, toolName, workspace, maxRunes, false, maxRunes, paging, false)
}

// persistLargeResultArtifactForced reduces a result to a bounded preview even
// when it is below the per-result cap. The per-turn aggregate budget uses it to
// spill the largest results first until the turn fits. It can bypass the
// self-paged pin, but the agent's turn batch never selects a self-paged result:
// those already page their source and must not become numbered artifact copies.
func persistLargeResultArtifactForced(
	result *toolshared.ToolResult,
	toolName, workspace string,
	previewRunes, readBudgetRunes int,
	paging artifactPaging,
) bool {
	if result == nil {
		return false
	}
	before := result.LargeResultSpilled
	persistLargeResultArtifactMode(result, toolName, workspace, previewRunes, true, readBudgetRunes, paging, false)
	return !before && result.LargeResultSpilled
}

func persistLargeResultArtifactMode(
	result *toolshared.ToolResult,
	toolName, workspace string,
	maxRunes int,
	force bool,
	readBudgetRunes int,
	paging artifactPaging,
	markUntrusted bool,
) {
	if result == nil {
		return
	}

	// Consume the one-shot request fields first: even when persistence is
	// unavailable or skipped, they must not leak into a later spill.
	forceArtifact := result.ForceArtifact
	artifactMaxRunes := result.ArtifactMaxRunes
	result.ForceArtifact = false
	result.ArtifactMaxRunes = 0

	// Capture the side channel and release its backing memory before any early
	// return, so a skipped spill cannot pin a multi-megabyte page.
	fullText := strings.TrimSpace(result.FullText)
	// The preview offsets were taken on the untrimmed text; shift them past any
	// leading whitespace the artifact will not contain.
	lead := len(result.FullText) - len(strings.TrimLeftFunc(result.FullText, unicode.IsSpace))
	previewHeadEnd := max(result.FullTextHeadEnd-lead, 0)
	previewTailStart := min(max(result.FullTextTailStart-lead, 0), len(fullText))
	result.FullText = ""
	result.FullTextHeadEnd, result.FullTextTailStart = 0, 0

	// A self-paged result (read_file) pages the original file itself and is
	// bounded by its own byte budget. Spilling it would write a formatted copy
	// and send the model back to that copy, where every oversized page spills
	// again: the loop Hermes avoids with a pinned threshold.
	if !force && result.SelfPaged {
		return
	}

	// Discovery payloads (tool_search/tool_describe) are machine-consumed and
	// already bounded by the tool. A preview would hide the exact schema the
	// model needs, and the artifact round trip defeats the point of the
	// discovery call.
	if result.NoSpill {
		return
	}

	if result.ResponseHandled {
		// The tool already delivered its payload to the user; the model only
		// needs the short confirmation.
		return
	}
	if result.LargeResultSpilled {
		// Already reduced to a bounded preview: never spill a preview again.
		return
	}

	text := strings.TrimSpace(result.ForLLM)
	if fullText != "" {
		// The tool truncated its own output before returning it (exec,
		// web_fetch). Spill and preview the pre-truncation text so the omitted
		// middle is not lost together with the tool's notice.
		text = fullText
	}

	if text == "" {
		return
	}
	if markUntrusted && result.UntrustedSource != "" &&
		!strings.HasPrefix(text, security.ExternalArtifactMarker) {
		marker := security.ExternalArtifactMarker
		text = marker + text
		if fullText != "" {
			previewHeadEnd += len(marker)
			previewTailStart += len(marker)
		}
	}
	size := utf8.RuneCountInString(text)
	if maxRunes <= 0 {
		if forceArtifact && fullText != "" {
			result.ForLLM = artifactSpillWarning(
				toolName, size, artifactMaxRunes, false, true, false,
			) + "\n\n" + result.ForLLM
		}
		return
	}
	if workspace == "" {
		if force {
			// The aggregate budget cannot be enforced through an artifact, so
			// keep a bounded preview rather than letting the turn overflow.
			if pageable := pageableToolResultText(text, toolName); pageable != text {
				text = pageable
				size = utf8.RuneCountInString(text)
			}
			if size > maxRunes {
				preview, omitted, _, _ := buildLargeResultPreview(text, size, maxRunes)
				result.ForLLM = fmt.Sprintf(
					"%s [Tool result reduced to fit the turn budget (%d chars, %d omitted); "+
						"artifact persistence is disabled.]\n\n%s",
					largeResultSpillSentinel, size, omitted, preview,
				)
				result.LargeResultSpilled = true
			}
			return
		}
		if forceArtifact && fullText != "" {
			result.ForLLM = artifactSpillWarning(
				toolName, size, artifactMaxRunes, false, true, false,
			) + "\n\n" + result.ForLLM
		}
		return
	}
	if size <= maxRunes && !forceArtifact {
		return
	}

	// A forced artifact keeps the tool's own preview — the view the caller
	// explicitly asked for — and persists the full text separately. This runs
	// both when the page fits the inline budget (where the omitted part was
	// previously unreachable) and when it does not: a small per-call maxChars
	// must not be replaced by the generic head+tail preview.
	//
	// Keep the tool preview only while it fits the inline budget. A forced
	// result truncated at the default budget has an envelope roughly as large
	// as that budget; keeping it would undo the spill's job of keeping model
	// context small, so those fall through to the generic preview below.
	if forceArtifact && utf8.RuneCountInString(result.ForLLM) <= maxRunes {
		path, artifactTruncated, err := persistSpillArtifact(
			toolName, workspace, text, artifactMaxRunes,
		)
		if err != nil {
			logger.WarnCF("tool", "Failed to persist forced tool result artifact", map[string]any{
				"tool":  toolName,
				"chars": size,
				"error": err.Error(),
			})
			result.ForLLM = artifactSpillWarning(
				toolName, size, artifactMaxRunes, false, true, false,
			) + "\n\n" + result.ForLLM
			return
		}

		// Exact offsets only exist when the tool said where its preview cut the
		// text and the artifact holds that text whole; otherwise stay offset-less
		// rather than point the model past content it has never seen.
		guidance := artifactReadInstructions(readBudgetRunes, paging, artifactTruncated, 0, 0, 0)
		if !artifactTruncated && previewHeadEnd > 0 {
			guidance = artifactReadInstructions(
				readBudgetRunes, paging, false,
				len(text), previewHeadEnd, previewTailStart,
			)
		}
		result.ArtifactTags = append(result.ArtifactTags, "[file:"+path+"]")
		result.ForLLM = artifactSpillWarning(
			toolName, size, artifactMaxRunes, artifactTruncated, true, true,
		) + guidance + "\n\n" + result.ForLLM
		result.LargeResultSpilled = true
		return
	}

	// An MCP tool's JSON text payload ({"result": <text>, ...}) is spilled as
	// the pageable text it wraps. The size decision above stays on the raw
	// result — that is what would have cost context — but the artifact and
	// preview both carry real newlines instead of one escaped line.
	if pageable := pageableToolResultText(text, toolName); pageable != text {
		text = pageable
		size = utf8.RuneCountInString(text)
		if size <= maxRunes {
			// Unwrapping, not truncation, brought the result back under the
			// inline budget: keep it whole and artifact-free.
			result.ForLLM = text
			return
		}
	}

	window := buildLargeResultPreviewWindow(text, size, maxRunes)

	path, artifactTruncated, err := persistSpillArtifact(
		toolName, workspace, text, artifactMaxRunes,
	)
	if err != nil {
		logger.WarnCF("tool", "Failed to persist large tool result artifact", map[string]any{
			"tool":  toolName,
			"chars": size,
			"error": err.Error(),
		})
		// Keep a bounded preview even when the full output could not be saved:
		// dropping everything would hide actionable content and can make the
		// model retry identically.
		result.ForLLM = fmt.Sprintf(
			"%s [Tool returned a large result (%d chars, %d omitted); "+
				"showing a bounded preview because artifact persistence failed.]\n\n%s",
			largeResultSpillSentinel, size, window.omitted, window.text,
		)
		if forceArtifact {
			result.ForLLM = artifactSpillWarning(
				toolName, size, artifactMaxRunes, false, true, false,
			) + "\n\n" + result.ForLLM
		}
		result.LargeResultSpilled = true
		return
	}

	result.ForLLM = fmt.Sprintf(
		"%s [Tool returned a large result (%d chars, %d omitted); "+
			"showing first %d and last %d characters.]\n\n%s\n\n"+
			"💾 [Full output saved as a local artifact (path listed below).]",
		largeResultSpillSentinel, size, window.omitted, window.headRunes, window.tailRunes, window.text,
	)
	if forceArtifact {
		result.ForLLM = artifactSpillWarning(
			toolName, size, artifactMaxRunes, artifactTruncated, true, true,
		) + "\n\n" + result.ForLLM
	} else if artifactTruncated {
		result.ForLLM = artifactSpillWarning(
			toolName, size, artifactMaxRunes, true, false, true,
		) + "\n\n" + result.ForLLM
	}
	if artifactTruncated {
		result.ForLLM += artifactReadInstructions(readBudgetRunes, paging, true, 0, 0, 0)
	} else {
		result.ForLLM += artifactReadInstructions(
			readBudgetRunes, paging, false,
			len(text), window.headEnd, window.tailStart,
		)
	}
	result.ArtifactTags = append(result.ArtifactTags, "[file:"+path+"]")
	result.LargeResultSpilled = true
}

// persistSpillArtifact writes the full spill text, applying the tool's artifact
// cap when set. It returns whether the artifact itself was truncated.
func persistSpillArtifact(toolName, workspace, text string, artifactMaxRunes int) (string, bool, error) {
	dir := filepath.Join(workspace, ".artifacts", "tool")
	pattern := toolshared.SanitizeIdentifierComponent(toolName) + "_*.txt"
	return toolshared.PersistTextArtifactWindow(dir, pattern, text, artifactMaxRunes, "ARTIFACT")
}

// artifactSpillWarning is a front-loaded, plain-text warning prepended to a
// spilled preview. Benchmark runs showed the model answering from a truncated
// web_fetch preview even when the complete page was already in the artifact,
// so the recovery step is stated before the content instead of only in a JSON
// field. previewTruncated distinguishes a tool-cut preview from an artifact
// that hit its server-side cap.
func artifactSpillWarning(
	toolName string,
	fullRunes int,
	artifactMaxRunes int,
	artifactTruncated bool,
	previewTruncated bool,
	saved bool,
) string {
	switch {
	case previewTruncated && !saved:
		return fmt.Sprintf(
			"WARNING: %s preview truncated; the full result is %d chars and could not be "+
				"saved as an artifact. Re-fetch to retry, or use a structured endpoint for "+
				"the rest.",
			toolName, fullRunes,
		)
	case previewTruncated && !artifactTruncated:
		return fmt.Sprintf(
			"WARNING: %s preview truncated; the full result is %d chars and was saved as a "+
				"local artifact (path listed below). Page it as described under HOW TO READ THE "+
				"ARTIFACT before answering from the preview.",
			toolName, fullRunes,
		)
	case previewTruncated:
		return fmt.Sprintf(
			"WARNING: %s preview truncated; the full result is %d chars and the artifact was "+
				"truncated at %d chars. Use a structured endpoint or a narrower source to read "+
				"the rest.",
			toolName, fullRunes, artifactMaxRunes,
		)
	case artifactTruncated:
		return fmt.Sprintf(
			"WARNING: %s artifact truncated at %d chars; the full result is %d chars. "+
				"Use a structured endpoint or a narrower source to read the rest.",
			toolName, artifactMaxRunes, fullRunes,
		)
	default:
		return fmt.Sprintf(
			"WARNING: %s result is larger than the inline budget; the full result is %d chars "+
				"and was saved as a local artifact (path listed below).",
			toolName, fullRunes,
		)
	}
}

const (
	// largeResultSearchSuggestBytes is where reading every page becomes
	// expensive enough that search/exec is the better recovery path.
	largeResultSearchSuggestBytes = 256 * 1024
)

// artifactSafePageBytes returns a read page that stays inline under readBudgetRunes.
func artifactSafePageBytes(readBudgetRunes int) int {
	return int(toolshared.ReadPageBytes(readBudgetRunes, toolshared.DefaultReadPageBytes))
}

// artifactPaging says how the model can page a spill artifact with the read
// tool the agent actually has. The guidance names only calls that tool accepts.
type artifactPaging uint8

const (
	// pagingBytes: read_file reads a byte range (offset/length): bytes and auto mode.
	pagingBytes artifactPaging = iota
	// pagingTool: read_file exists but pages by its own arguments (line mode
	// rejects offset/length), so the guidance cannot name byte ranges.
	pagingTool
	// pagingNone: no read_file is available; only search_files or exec reach the
	// artifact.
	pagingNone
)

// artifactReadInstructions builds the "HOW TO READ THE ARTIFACT" guidance. A
// non-zero headEnd means the caller knows the exact omitted range, so a
// byte-range read_file gets offsets instead of length-only advice; other read
// tools always get the offset-less form. capped says the stored copy itself was
// truncated.
func artifactReadInstructions(
	readBudgetRunes int,
	paging artifactPaging,
	capped bool,
	totalBytes, headEnd, tailStart int,
) string {
	var b strings.Builder
	b.WriteString("\n\nHOW TO READ THE ARTIFACT: ")
	if capped {
		b.WriteString("the stored copy is capped, so ")
	}
	b.WriteString("do not read it end-to-end. ")

	page := artifactSafePageBytes(readBudgetRunes)
	if headEnd > 0 && paging == pagingBytes {
		b.WriteString("Page it with read_file and a byte range on the artifact path listed below. ")
		fmt.Fprintf(&b, "Use length=%d or less. ", page)
		fmt.Fprintf(&b, "Next omitted bytes: read_file(offset=%d, length=%d). ", headEnd, page)
		if tailStart <= totalBytes && tailStart-headEnd > page {
			fmt.Fprintf(&b, "End of the omitted section: read_file(offset=%d, length=%d). ", tailStart-page, page)
		}
		if totalBytes > largeResultSearchSuggestBytes {
			b.WriteString(
				"This artifact is large: use search_files or exec (grep/sed) to find the needed section instead of reading every page. ",
			)
		}
		b.WriteString(
			"Use read_file with offset/length or search_files on the artifact instead of re-running the command. ",
		)
		b.WriteString(
			"Reading it end-to-end wastes context and can trigger the per-turn tool-output budget; the head/tail preview already in this result is inline.",
		)
		return b.String()
	}

	switch paging {
	case pagingTool:
		b.WriteString(
			"Page it with read_file on the artifact path listed below, using the paging arguments " +
				"of that tool (for example start_line and max_lines), and use search_files or exec " +
				"(grep/sed) for very large results. ",
		)
		b.WriteString(
			"Inspect it with read_file's paging arguments or search_files instead of re-running the command. ",
		)
	case pagingNone:
		b.WriteString(
			"read_file is not available: use search_files or exec (grep, sed -n, head -c, tail -c) " +
				"on the artifact path listed below. ",
		)
		b.WriteString(
			"Inspect it with search_files or exec on the artifact path instead of re-running the command. ",
		)
	default:
		fmt.Fprintf(&b,
			"Page it with read_file (offset/length) using length=%d or less, and use search_files "+
				"or exec (grep/sed) for very large results. ",
			page,
		)
		b.WriteString(
			"Use read_file with offset/length or search_files on the artifact instead of re-running the command. ",
		)
	}
	b.WriteString("The head/tail preview already in this result is inline.")
	return b.String()
}

// buildLargeResultPreview returns a head+tail preview of text, the number of
// runes omitted between the two fragments, and the head/tail sizes. The preview
// is bounded so inline context stays small while keeping the most useful parts:
// the head (which for read_file includes its native truncation/offset guidance)
// and the tail. The middle omission marker carries the real omitted count.
//
// Callers must only pass oversized text: total > maxRunes > 0. That guarantees
// headBudget+tailBudget <= maxRunes < total, so something is always omitted and
// both budgets are positive.
func buildLargeResultPreview(text string, total, maxRunes int) (preview string, omitted, headRunes, tailRunes int) {
	window := buildLargeResultPreviewWindow(text, total, maxRunes)
	return window.text, window.omitted, window.headRunes, window.tailRunes
}

type largeResultPreviewWindow struct {
	text      string
	omitted   int
	headRunes int
	tailRunes int
	// headEnd and tailStart are byte offsets into text. They are the exact
	// ranges the model can read next without seeing the preview twice.
	headEnd   int
	tailStart int
}

func buildLargeResultPreviewWindow(text string, total, maxRunes int) largeResultPreviewWindow {
	headBudget := largeResultPreviewHeadRunes
	tailBudget := largeResultPreviewTailRunes
	if headBudget+tailBudget > maxRunes {
		// Small caps (e.g. tests): scale the preview down so it fits.
		headBudget = maxRunes * 2 / 3
		tailBudget = maxRunes - headBudget
	}

	window := largeResultPreviewWindow{
		omitted:   total - headBudget - tailBudget,
		headRunes: headBudget,
		tailRunes: tailBudget,
	}

	// Walk only the head and tail windows instead of converting the whole text
	// to []rune: tool output can be tens of MB while the preview is ~3KB.
	window.headEnd, window.tailStart = textutil.HeadTailOffsets(text, headBudget, tailBudget)

	head, tail := text[:window.headEnd], text[window.tailStart:]
	window.text = fmt.Sprintf("%s\n\n[... %d characters truncated ...]\n\n%s", head, window.omitted, tail)
	return window
}

// pageableToolResultText rewrites a recognized MCP text payload —
// {"result": <text>, ...} with only known keys and a non-empty string "result"
// — into the pageable text it wraps. For non-MCP tools the content is returned
// unchanged: web_fetch now returns a plain-text header followed by the content,
// so no JSON unwrapping is needed there. See toolshared.PageableMCPServerText
// for MCP recognition rules.
func pageableToolResultText(content, toolName string) string {
	if !isMCPToolName(toolName) {
		return content
	}
	return toolshared.PageableMCPServerText(content)
}

// isMCPToolName reports whether toolName belongs to an MCP tool. MCPTool.Name
// always prefixes the sanitized server and tool names with "mcp_" (see
// pkg/tools/integration/mcp_tool.go), so the prefix is the stable discriminator
// between a server text payload and an arbitrary tool's JSON output.
func isMCPToolName(toolName string) bool {
	return strings.HasPrefix(toolName, "mcp_")
}

func extractInlineMediaRefs(
	text string,
	toolName string,
	store media.MediaStore,
	channel string,
	chatID string,
	seen map[string]struct{},
) (cleaned string, refs []string, notes []string) {
	cleaned = text

	for _, match := range toolshared.MarkdownDataURLs(cleaned) {
		ref, note := storeInlineDataURL(toolName, store, channel, chatID, match.URL, seen)
		if ref != "" {
			refs = append(refs, ref)
		}
		if note != "" {
			notes = append(notes, note)
		}
		cleaned = strings.ReplaceAll(cleaned, match.Full, "")
	}

	for _, match := range toolshared.RawBase64DataURLs(cleaned) {
		ref, note := storeInlineDataURL(toolName, store, channel, chatID, match.URL, seen)
		if ref != "" {
			refs = append(refs, ref)
		}
		if note != "" {
			notes = append(notes, note)
		}
		cleaned = strings.ReplaceAll(cleaned, match.Full, "")
	}

	return strings.TrimSpace(cleaned), refs, notes
}

func storeInlineDataURL(
	toolName string,
	store media.MediaStore,
	channel string,
	chatID string,
	dataURL string,
	seen map[string]struct{},
) (ref string, note string) {
	dataURL = strings.TrimSpace(dataURL)
	if _, ok := seen[dataURL]; ok {
		return "", ""
	}
	seen[dataURL] = struct{}{}

	if !strings.HasPrefix(strings.ToLower(dataURL), "data:") {
		return "", ""
	}

	comma := strings.IndexByte(dataURL, ',')
	if comma <= 5 {
		return "", "[Tool returned inline media content that could not be parsed.]"
	}

	metaPart := dataURL[:comma]
	payload := dataURL[comma+1:]
	if !strings.Contains(strings.ToLower(metaPart), ";base64") {
		return "", "[Tool returned inline media content that was not base64-encoded.]"
	}

	mimeType := strings.TrimSpace(strings.TrimPrefix(metaPart, "data:"))
	if semi := strings.IndexByte(mimeType, ';'); semi >= 0 {
		mimeType = mimeType[:semi]
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	payload = strings.NewReplacer("\n", "", "\r", "", "\t", "", " ", "").Replace(payload)
	decoded, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Sprintf("[Tool returned inline media content (%s) that could not be decoded.]", mimeType)
	}

	sanitizedTool := toolshared.SanitizeIdentifierComponent(toolName)
	ref, err = toolshared.StoreTempMedia(toolshared.StoreTempMediaInput{
		Store:      store,
		Data:       decoded,
		MIMEType:   mimeType,
		TempPrefix: "tool-inline-",
		Filename:   sanitizedTool + toolshared.ExtensionForMIMEType(mimeType),
		Source:     fmt.Sprintf("tool:inline:%s", sanitizedTool),
		Scope: fmt.Sprintf(
			"tool:inline:%s:%s:%s:%d",
			sanitizedTool,
			channel,
			chatID,
			time.Now().UnixNano(),
		),
	})
	if err != nil {
		if errors.Is(err, toolshared.ErrMediaStoreRegistration) {
			return "", fmt.Sprintf(
				"[Tool returned inline media content (%s) but it could not be registered.]",
				mimeType,
			)
		}
		return "", fmt.Sprintf("[Tool returned inline media content (%s) but it could not be stored.]", mimeType)
	}

	return ref, fmt.Sprintf(inlineMediaStoredMessage, mimeType)
}
