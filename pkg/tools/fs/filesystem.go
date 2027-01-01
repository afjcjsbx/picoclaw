package fstools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/security"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
)

const (
	MaxReadFileSize = 64 * 1024 // 64KB limit to avoid context overflow

	// DefaultReadFileMaxLines caps how many lines one line-mode read returns
	// when the caller does not request a smaller batch.
	DefaultReadFileMaxLines = 2000
	// DefaultReadFileMaxLineLength caps how long a single line may be in the
	// line-numbered view before the remainder is replaced by a marker.
	DefaultReadFileMaxLineLength = 2000
	// lineTruncationMarker replaces the part of an oversized line that was cut.
	lineTruncationMarker = " ... [truncated]"
	// lineOutputPreallocLimit caps the output builder preallocation in line
	// mode. Pre-sizing from the file size would allocate the whole read budget
	// even when the caller asks for a handful of lines, so the hint is capped
	// at this many bytes.
	lineOutputPreallocLimit = 8 * 1024
	// lineContinuationPageSize is the raw byte page suggested when a line was
	// cut by max_line_length or the output budget. It stays below the default
	// per-result budget, so the follow-up read does not spill to an artifact
	// that would hide the middle of the line.
	lineContinuationPageSize = toolshared.DefaultReadPageBytes
)

// errBinaryReadFile is attached to the line-mode result when the file looks
// binary. Auto mode uses it to switch to raw bytes instead of making a second
// open/read pass just to classify the file.
var errBinaryReadFile = errors.New("file appears to be binary")

func ValidatePathWithAllowPaths(
	path, workspace string,
	restrict bool,
	patterns []*regexp.Regexp,
) (string, error) {
	return validatePathWithAllowPaths(path, workspace, restrict, patterns)
}

// ValidateReadablePathWithAllowPaths applies the filesystem tools' read policy
// after the usual workspace and symlink validation.
func ValidateReadablePathWithAllowPaths(
	path, workspace string,
	restrict bool,
	patterns []*regexp.Regexp,
) (string, error) {
	resolved, err := validatePathWithAllowPaths(path, workspace, restrict, patterns)
	if err != nil {
		return "", err
	}
	if err := checkSensitiveReadPath(resolved, "", false); err != nil {
		return "", err
	}
	return resolved, nil
}

func IsAllowedPath(path string, patterns []*regexp.Regexp) bool {
	return isAllowedPath(path, patterns)
}

func validatePathWithAllowPaths(
	path, workspace string,
	restrict bool,
	patterns []*regexp.Regexp,
) (string, error) {
	if err := checkNTNamespacePath(path); err != nil {
		return "", err
	}
	if workspace == "" {
		return path, fmt.Errorf("workspace is not defined")
	}

	absWorkspace, err := filepath.Abs(workspace)
	if err != nil {
		return "", fmt.Errorf("failed to resolve workspace path: %w", err)
	}

	var absPath string
	if filepath.IsAbs(path) {
		absPath = filepath.Clean(path)
	} else {
		absPath, err = filepath.Abs(filepath.Join(absWorkspace, path))
		if err != nil {
			return "", fmt.Errorf("failed to resolve file path: %w", err)
		}
	}

	if restrict {
		if isAllowedPath(absPath, patterns) {
			return absPath, nil
		}

		if !isWithinWorkspace(absPath, absWorkspace) {
			return "", fmt.Errorf("access denied: path is outside the workspace")
		}

		var resolved string
		workspaceReal := absWorkspace
		if resolved, err = filepath.EvalSymlinks(absWorkspace); err == nil {
			workspaceReal = resolved
		}

		if resolved, err = filepath.EvalSymlinks(absPath); err == nil {
			if !isWithinWorkspace(resolved, workspaceReal) {
				return "", fmt.Errorf("access denied: symlink resolves outside workspace")
			}
		} else if os.IsNotExist(err) {
			var parentResolved string
			if parentResolved, err = resolveExistingAncestor(filepath.Dir(absPath)); err == nil {
				if !isWithinWorkspace(parentResolved, workspaceReal) {
					return "", fmt.Errorf("access denied: symlink resolves outside workspace")
				}
			} else if !os.IsNotExist(err) {
				return "", fmt.Errorf("failed to resolve path: %w", err)
			}
		} else {
			return "", fmt.Errorf("failed to resolve path: %w", err)
		}
	}

	return absPath, nil
}

func isAllowedPath(path string, patterns []*regexp.Regexp) bool {
	if len(patterns) == 0 {
		return false
	}

	cleaned := filepath.Clean(path)
	if !filepath.IsAbs(cleaned) {
		return false
	}
	if !matchesAllowedPath(cleaned, patterns) {
		return false
	}

	resolved, err := resolvePathAgainstExistingAncestor(cleaned)
	if err != nil {
		return false
	}

	return matchesAllowedPath(resolved, patterns)
}

func matchesAllowedPath(path string, patterns []*regexp.Regexp) bool {
	cleaned := filepath.Clean(path)
	for _, pattern := range patterns {
		if pattern.MatchString(cleaned) {
			return true
		}
		if root, ok := extractAllowedPathRoot(pattern); ok && isWithinAllowedRoot(cleaned, root) {
			return true
		}
	}
	return false
}

func extractAllowedPathRoot(pattern *regexp.Regexp) (string, bool) {
	raw := pattern.String()
	if !strings.HasPrefix(raw, "^") {
		return "", false
	}

	literal := strings.TrimPrefix(raw, "^")

	// Recognize the common "directory prefix" form: ^<literal>(?:/|$)
	literal = strings.TrimSuffix(literal, "(?:/|$)")
	literal = strings.TrimSuffix(literal, `(?:\\|$)`)

	// Reject patterns that still contain regex operators after removing the
	// optional anchored-directory suffix. That keeps arbitrary regex behavior
	// unchanged and only enables normalized prefix matching for literal paths.
	if containsUnescapedRegexMeta(literal) {
		return "", false
	}

	unescaped, ok := unescapeRegexLiteral(literal)
	if !ok || unescaped == "" {
		return "", false
	}

	return filepath.Clean(unescaped), filepath.IsAbs(unescaped)
}

func appendUniquePath(paths []string, path string) []string {
	for _, existing := range paths {
		if existing == path {
			return paths
		}
	}
	return append(paths, path)
}

func containsUnescapedRegexMeta(s string) bool {
	escaped := false
	for _, r := range s {
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		switch r {
		case '.', '+', '*', '?', '(', ')', '[', ']', '{', '}', '|':
			return true
		}
	}
	return escaped
}

func unescapeRegexLiteral(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))

	escaped := false
	for _, r := range s {
		if escaped {
			b.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		b.WriteRune(r)
	}

	if escaped {
		return "", false
	}

	return b.String(), true
}

func isWithinAllowedRoot(path, root string) bool {
	candidate := filepath.Clean(path)
	allowedVariants := []string{filepath.Clean(root)}

	if resolvedRoot, err := resolvePathAgainstExistingAncestor(root); err == nil {
		allowedVariants = appendUniquePath(allowedVariants, filepath.Clean(resolvedRoot))
	}

	for _, allowedRoot := range allowedVariants {
		if isWithinWorkspace(candidate, allowedRoot) {
			return true
		}
	}

	return false
}

func resolveExistingAncestor(path string) (string, error) {
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		if filepath.Dir(current) == current {
			return "", os.ErrNotExist
		}
	}
}

// ResolvePathAgainstExistingAncestor resolves symlinks in path, falling back to
// the nearest existing ancestor when the final component does not exist. This
// keeps checks meaningful for paths that are about to be created, where a plain
// filepath.EvalSymlinks would fail and leave the lexical path unchecked.
func ResolvePathAgainstExistingAncestor(path string) (string, error) {
	return resolvePathAgainstExistingAncestor(path)
}

func resolvePathAgainstExistingAncestor(path string) (string, error) {
	cleaned := filepath.Clean(path)
	for current := cleaned; ; current = filepath.Dir(current) {
		resolved, err := filepath.EvalSymlinks(current)
		if err == nil {
			suffix, relErr := filepath.Rel(current, cleaned)
			if relErr != nil {
				return "", relErr
			}
			if suffix == "." {
				return filepath.Clean(resolved), nil
			}
			return filepath.Clean(filepath.Join(resolved, suffix)), nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		if filepath.Dir(current) == current {
			return "", os.ErrNotExist
		}
	}
}

// IsWithinWorkspace reports whether candidate is the workspace directory or a
// path inside it. It is the single containment rule shared by the filesystem
// and exec tools; unlike a ".." string prefix it accepts in-workspace names
// such as "..foo".
func IsWithinWorkspace(candidate, workspace string) bool {
	return isWithinWorkspace(candidate, workspace)
}

func isWithinWorkspace(candidate, workspace string) bool {
	rel, err := filepath.Rel(filepath.Clean(workspace), filepath.Clean(candidate))
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// ReadMode selects the read_file paging engine.
type ReadMode uint8

const (
	ReadModeAuto ReadMode = iota
	ReadModeLines
	ReadModeBytes
)

// ReadFileOptions configures the one read_file implementation. Mode defaults
// to auto, and zero limits fall back to the package defaults.
type ReadFileOptions struct {
	Mode          ReadMode
	MaxSize       int
	MaxLines      int
	MaxLineLength int
}

// readLimits is the state both paging engines share: one filesystem policy, one
// dedup map and one inline budget per tool.
type readLimits struct {
	fs        fileSystem
	workspace string
	maxSize   int64 // max_read_file_size: the hard bound, never lowered by the inline budget
	// inlineLimit is the static inline budget used when the call carries none;
	// the agent's per-turn budget (from ctx) replaces it, up or down.
	inlineLimit int
	dedup       *readDedup
}

type byteReadTool struct {
	*readLimits
}

type lineReadTool struct {
	*readLimits
	maxLines      int
	maxLineLength int
}

// ReadFileTool is the read_file implementation. Auto and lines modes return
// line-numbered output for text files; auto mode falls back to raw bytes for
// binary files. Bytes mode always returns raw output, and the caller can force
// byte mode in auto mode by passing offset or length.
type ReadFileTool struct {
	mode   ReadMode
	limits *readLimits
	bytes  *byteReadTool
	lines  *lineReadTool
}

func firstReadPatterns(allowPaths [][]*regexp.Regexp) []*regexp.Regexp {
	if len(allowPaths) == 0 {
		return nil
	}
	return allowPaths[0]
}

func normalizeReadFileMaxSize(maxReadFileSize int) int64 {
	if maxReadFileSize <= 0 {
		return MaxReadFileSize
	}
	return int64(maxReadFileSize)
}

func normalizeReadFileLineLimits(maxLines, maxLineLength int) (int, int) {
	if maxLines <= 0 {
		maxLines = DefaultReadFileMaxLines
	}
	if maxLineLength <= 0 {
		maxLineLength = DefaultReadFileMaxLineLength
	}
	return maxLines, maxLineLength
}

func newReadFileTool(
	mode ReadMode,
	limits *readLimits,
	maxLines int,
	maxLineLength int,
) *ReadFileTool {
	return &ReadFileTool{
		mode:   mode,
		limits: limits,
		bytes:  &byteReadTool{readLimits: limits},
		lines:  &lineReadTool{readLimits: limits, maxLines: maxLines, maxLineLength: maxLineLength},
	}
}

// NewReadFileToolWithOptions builds the single read_file tool. Both paging
// engines share one filesystem, dedup map and inline budget.
func NewReadFileToolWithOptions(
	workspace string,
	restrict bool,
	opts ReadFileOptions,
	allowPaths ...[]*regexp.Regexp,
) *ReadFileTool {
	maxLines, maxLineLength := normalizeReadFileLineLimits(opts.MaxLines, opts.MaxLineLength)
	limits := &readLimits{
		fs:        buildFs(workspace, restrict, firstReadPatterns(allowPaths)),
		workspace: workspace,
		maxSize:   normalizeReadFileMaxSize(opts.MaxSize),
		dedup:     newReadDedup(),
	}
	return newReadFileTool(opts.Mode, limits, maxLines, maxLineLength)
}

// NewReadFileTool keeps the byte-only constructor used by existing callers.
func NewReadFileTool(
	workspace string,
	restrict bool,
	maxReadFileSize int,
	allowPaths ...[]*regexp.Regexp,
) *ReadFileTool {
	return NewReadFileToolWithOptions(
		workspace,
		restrict,
		ReadFileOptions{Mode: ReadModeBytes, MaxSize: maxReadFileSize},
		allowPaths...,
	)
}

// NewReadFileLinesTool keeps the line-only constructor used by existing callers.
func NewReadFileLinesTool(
	workspace string,
	restrict bool,
	maxReadFileSize int,
	maxLines int,
	maxLineLength int,
	allowPaths ...[]*regexp.Regexp,
) *ReadFileTool {
	return NewReadFileToolWithOptions(
		workspace,
		restrict,
		ReadFileOptions{
			Mode:          ReadModeLines,
			MaxSize:       maxReadFileSize,
			MaxLines:      maxLines,
			MaxLineLength: maxLineLength,
		},
		allowPaths...,
	)
}

// NewReadFileAutoTool keeps the auto constructor used by existing callers.
func NewReadFileAutoTool(
	workspace string,
	restrict bool,
	maxReadFileSize int,
	maxLines int,
	maxLineLength int,
	allowPaths ...[]*regexp.Regexp,
) *ReadFileTool {
	return NewReadFileToolWithOptions(
		workspace,
		restrict,
		ReadFileOptions{
			Mode:          ReadModeAuto,
			MaxSize:       maxReadFileSize,
			MaxLines:      maxLines,
			MaxLineLength: maxLineLength,
		},
		allowPaths...,
	)
}

// SetMaxInlineResultChars sets the inline budget that caps one read page when
// the call carries no per-turn budget of its own. read_file is not spilled by
// the generic large-result layer: reading a spill artifact with read_file must
// never create another artifact. The tool's own max_read_file_size stays the
// hard upper bound and is never lowered, so a turn served by a larger model
// than the one the tool was built for gets larger pages again.
func (t *ReadFileTool) SetMaxInlineResultChars(limit int) {
	if t.limits != nil {
		t.limits.inlineLimit = limit
	}
}

// ReadsByteRange reports whether the tool can read a byte range (offset/length).
// The line-only mode rejects those arguments; bytes and auto modes accept them.
func (t *ReadFileTool) ReadsByteRange() bool {
	return t.mode != ReadModeLines
}

// ForgetReads drops the remembered reads of one session. The agent calls it
// when the session's context was compacted, evicted or cleared, because an
// earlier read result may no longer be visible to the model and a repeated read
// must then return the content again instead of an "unchanged" stub.
func (t *ReadFileTool) ForgetReads(sessionKey string) {
	if t.limits != nil {
		t.limits.dedup.forget(sessionKey)
	}
}

// readPageBudget is the page size for one call: the agent's per-turn inline
// budget when ctx carries one, else the static limit, within maxSize.
func readPageBudget(ctx context.Context, maxSize int64, staticLimit int) int64 {
	limit := staticLimit
	if fromCtx, ok := toolshared.ToolResultBudgetFromContext(ctx); ok {
		limit = fromCtx
	}
	return clampReadPageBudget(maxSize, limit)
}

func clampReadPageBudget(maxSize int64, inlineRunes int) int64 {
	return toolshared.ReadPageBytes(inlineRunes, maxSize)
}

func (t *ReadFileTool) Name() string {
	return "read_file"
}

func (t *ReadFileTool) Description() string {
	switch t.mode {
	case ReadModeLines:
		return "Read a UTF-8 text file from the filesystem. Output includes line numbers as `LINE_NUMBER|LINE_CONTENT` (1-indexed). Supports partial reads via `start_line` and `max_lines`."
	case ReadModeBytes:
		return "Read the contents of a file. Supports pagination via `offset` and `length`."
	default:
		return "Read a file. Text files return line-numbered output as `LINE_NUMBER|LINE_CONTENT` (1-indexed) and support `start_line`/`max_lines`. Binary files fall back to raw bytes: omit `offset` and `length` for the default byte range, or pass them to paginate. Passing either forces raw byte mode for text files too."
	}
}

func (t *ReadFileTool) Parameters() map[string]any {
	if t.limits == nil {
		return autoReadParameters(MaxReadFileSize, 0)
	}
	switch t.mode {
	case ReadModeLines:
		return lineReadParameters()
	case ReadModeBytes:
		return byteReadParameters(t.limits.maxSize, t.limits.inlineLimit)
	default:
		return autoReadParameters(t.limits.maxSize, t.limits.inlineLimit)
	}
}

func byteReadParameters(maxSize int64, inlineLimit int) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to read.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Byte offset to start reading from.",
				"default":     0,
			},
			"length": map[string]any{
				"type":        "integer",
				"description": "Maximum number of bytes to read.",
				"default":     clampReadPageBudget(maxSize, inlineLimit),
			},
		},
		"required": []string{"path"},
	}
}

func lineReadParameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to read.",
			},
			"start_line": map[string]any{
				"type":        "integer",
				"description": "Line number to start reading from (1-indexed, inclusive).",
				"default":     1,
			},
			"max_lines": map[string]any{
				"type":        "integer",
				"description": "Maximum number of lines to read.",
			},
		},
		"required": []string{"path"},
	}
}

func autoReadParameters(maxSize int64, inlineLimit int) map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to read.",
			},
			"start_line": map[string]any{
				"type":        "integer",
				"description": "Text files: first line to read (1-indexed, inclusive).",
				"default":     1,
			},
			"max_lines": map[string]any{
				"type":        "integer",
				"description": "Text files: maximum lines to read.",
			},
			"offset": map[string]any{
				"type":        "integer",
				"description": "Binary files or raw reads: byte offset. Providing offset or length forces byte mode; omit both to read the default byte range.",
				"default":     0,
			},
			"length": map[string]any{
				"type":        "integer",
				"description": "Binary files or raw reads: maximum bytes to read; omit to use the default read size.",
				"default":     clampReadPageBudget(maxSize, inlineLimit),
			},
		},
		"required": []string{"path"},
	}
}

func (t *byteReadTool) readPage(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		return ErrorResult("path is required")
	}

	// offset (optional, default 0)
	offset, err := toolshared.Int64Arg(args, "offset", 0)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if offset < 0 {
		return ErrorResult("offset must be >= 0")
	}

	// length (optional, capped at MaxReadFileSize)
	length, err := toolshared.Int64Arg(args, "length", t.maxSize)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if length <= 0 {
		return ErrorResult("length must be > 0")
	}
	maxSize := readPageBudget(ctx, t.maxSize, t.inlineLimit)
	if length > maxSize {
		length = maxSize
	}

	file, err := t.fs.Open(path)
	if err != nil {
		return ErrorResult(err.Error())
	}
	defer file.Close()

	// measure total size
	totalSize := int64(-1) // -1 means unknown
	var fileInfo fs.FileInfo
	if info, statErr := file.Stat(); statErr == nil {
		totalSize = info.Size()
		fileInfo = info
	}
	dedupKey := newReadDedupKey(ctx, "bytes", filepath.Clean(path), offset, length, maxSize, fileInfo)
	if status, hits := t.dedup.lookup(dedupKey); status != readDedupNone {
		return readDedupResult(status, hits, path)
	}

	markerLen := len(externalArtifactMarker)
	var reader io.Reader = file
	isProtectedArtifact := false
	if offset > 0 {
		// Pages that do not start at byte 0 need the file prefix to know
		// whether this is a protected artifact; a page at offset 0 can detect
		// the marker from its own probe bytes without another read.
		var head [len(security.ExternalArtifactMarker)]byte
		headN, headErr := io.ReadFull(file, head[:])
		if headErr != nil && headErr != io.EOF && !errors.Is(headErr, io.ErrUnexpectedEOF) {
			return ErrorResult(fmt.Sprintf("failed to read file: %v", headErr))
		}
		isProtectedArtifact = hasExternalArtifactMarker(head[:headN])
		if seeker, ok := file.(io.Seeker); ok {
			if _, err = seeker.Seek(offset, io.SeekStart); err != nil {
				return ErrorResult(fmt.Sprintf("failed to seek to offset %d: %v", offset, err))
			}
		} else {
			reader = io.MultiReader(bytes.NewReader(head[:headN]), file)
			if _, err = io.CopyN(io.Discard, reader, offset); err != nil {
				return ErrorResult(fmt.Sprintf("failed to advance to offset %d: %v", offset, err))
			}
		}
	}

	// read length+1 bytes to reliably detect whether more content exists
	// without relying on totalSize (which may be -1 for non-seekable streams).
	// This avoids the false-positive TRUNCATED message on the last page. At
	// offset 0 also read enough to see an artifact marker on tiny pages.
	probeLen := length + 1
	if offset == 0 && probeLen < int64(markerLen) {
		probeLen = int64(markerLen)
	}
	probe := make([]byte, probeLen)
	n, err := io.ReadFull(reader, probe)
	// FIX: io.ReadFull returns io.ErrUnexpectedEOF for partial reads (0 < n < len),
	// and io.EOF only when n == 0. Both are normal terminal conditions — only
	// other errors are genuine failures.
	if err != nil && err != io.EOF && !errors.Is(err, io.ErrUnexpectedEOF) {
		return ErrorResult(fmt.Sprintf("failed to read file content: %v", err))
	}
	if offset == 0 {
		isProtectedArtifact = hasExternalArtifactMarker(probe[:n])
	}

	// hasMore is true only when we actually got more than the requested bytes.
	hasMore := int64(n) > length
	data := probe[:min(int64(n), length)]

	if len(data) == 0 {
		t.dedup.record(dedupKey)
		if totalSize == 0 || (totalSize < 0 && offset == 0) {
			return NewToolResult("[file is empty (0 bytes); do not retry]")
		}
		return NewToolResult("[END OF FILE - no content at this offset]")
	}

	// Build metadata header.
	// use filepath.Base(path) instead of the raw path to avoid leaking
	// internal filesystem structure into the LLM context.
	readEnd := offset + int64(len(data))
	// use ASCII hyphen-minus instead of en-dash (U+2013) to keep the
	// header parseable by downstream tools and log processors.
	readRange := fmt.Sprintf("bytes %d-%d", offset, readEnd-1)

	displayPath := filepath.Base(path)
	var header string
	if totalSize >= 0 {
		header = fmt.Sprintf(
			"[file: %s | total: %d bytes | read: %s]",
			displayPath, totalSize, readRange,
		)
	} else {
		header = fmt.Sprintf(
			"[file: %s | read: %s | total size unknown]",
			displayPath, readRange,
		)
	}

	if hasMore {
		header += fmt.Sprintf(
			"\n[TRUNCATED - file has more content. Call read_file again with offset=%d to continue.]",
			readEnd,
		)
	} else {
		header += "\n[END OF FILE - no further content.]"
	}

	logger.DebugCF("tool", "ReadFileTool execution completed successfully",
		map[string]any{
			"path":       path,
			"bytes_read": len(data),
			"has_more":   hasMore,
		})

	// Scrub credential-looking values found in the file before the content
	// reaches the model. The header above is built from the raw byte counts,
	// so the reported range and the pagination offsets stay valid.
	t.dedup.record(dedupKey)
	result := newReadFileResult(header+"\n\n"+redactSecrets(string(data)), isProtectedArtifact)
	if toolshared.PortableProfileCaptureEnabled(ctx) && isBinaryReadFileData(data) {
		mediaType := http.DetectContentType(data)
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}
		result.PortableProfile = &toolshared.PortableProfile{
			FileRead: &toolshared.FileReadProfileResult{
				BinaryData: data,
				MediaType:  mediaType,
			},
		}
	}
	return result
}

func (t *lineReadTool) readPage(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		return ErrorResult("path is required")
	}

	startLine, err := toolshared.Int64Arg(args, "start_line", 1)
	if err != nil {
		return ErrorResult(err.Error())
	}
	if startLine < 1 {
		return ErrorResult("start_line must be >= 1")
	}
	if _, exists := args["offset"]; exists {
		return ErrorResult("offset is not supported in line mode; use start_line")
	}
	if _, exists := args["length"]; exists {
		return ErrorResult("length is not supported in line mode; use max_lines")
	}
	if _, exists := args["limit"]; exists {
		return ErrorResult("limit is not supported in line mode; use max_lines")
	}

	limit := int64(-1)
	if raw, exists := args["max_lines"]; exists && raw != nil {
		limit, err = toolshared.Int64Arg(args, "max_lines", -1)
		if err != nil {
			return ErrorResult(err.Error())
		}
		if limit <= 0 {
			return ErrorResult("max_lines, if provided, must be > 0")
		}
	}
	if limit > int64(t.maxLines) {
		limit = int64(t.maxLines)
	}
	maxSize := readPageBudget(ctx, t.maxSize, t.inlineLimit)

	file, err := t.fs.Open(path)
	if err != nil {
		return ErrorResult(err.Error())
	}
	defer file.Close()

	totalSize := int64(-1)
	var fileInfo fs.FileInfo
	if info, statErr := file.Stat(); statErr == nil {
		if info.IsDir() {
			return ErrorResult(fmt.Sprintf("failed to open file: path is a directory: %s", path))
		}
		totalSize = info.Size()
		fileInfo = info
	}
	dedupKey := newReadDedupKey(ctx, "lines", filepath.Clean(path), startLine, limit, maxSize, fileInfo)
	if status, hits := t.dedup.lookup(dedupKey); status != readDedupNone {
		return readDedupResult(status, hits, path)
	}

	sample := make([]byte, 512)
	sampleN, readErr := file.Read(sample)
	if readErr != nil && readErr != io.EOF {
		return ErrorResult(fmt.Sprintf("failed to read file: %v", readErr))
	}
	sample = sample[:sampleN]
	isProtectedArtifact := hasExternalArtifactMarker(sample)
	if isBinaryReadFileData(sample) {
		return ErrorResult(
			"file appears to be binary; switch read_file mode to 'bytes' for byte-based inspection",
		).WithError(errBinaryReadFile)
	}

	reader := bufio.NewReaderSize(io.MultiReader(bytes.NewReader(sample), file), 32*1024)

	var content strings.Builder
	if totalSize > 0 {
		content.Grow(int(min(totalSize, maxSize, int64(lineOutputPreallocLimit))))
	}
	lineIndex := int64(1)
	var linesRead int64
	var fileBytesRead int64
	var outputBytesRead int64
	var reachedEOF bool
	var firstLineByteOffset int64
	// budgetCutLine is set when the output budget cut a line mid-line. The
	// continuation offset points at the first raw byte that was not shown.
	var budgetCutLine int64
	var budgetCutOffset int64
	// truncatedLineNumber is the first line cut by max_line_length. The
	// continuation offset points at the first raw byte of that line that was
	// not shown, so the model can page the rest without re-reading the prefix.
	var truncatedLineNumber int64
	var truncatedLineOffset int64

	// Skip lines before startLine.
	for lineIndex < startLine {
		consumed, skipEOF, skipErr := consumeLine(reader)
		firstLineByteOffset += consumed
		lineIndex++
		if skipErr != nil {
			return ErrorResult(fmt.Sprintf("failed to read file content: %v", skipErr))
		}
		if skipEOF {
			reachedEOF = true
			break
		}
	}

	// Read at most enough bytes to apply maxLineLength without buffering a
	// whole oversized line, and never more than the output budget plus the
	// probe byte needed to detect that the line continues.
	readCap := maxSize + 1
	if lineCap := int64(t.maxLineLength)*int64(utf8.UTFMax) + 1; lineCap < readCap {
		readCap = lineCap
	}

	var prefixBuf [24]byte
	for !reachedEOF && (limit < 0 || linesRead < limit) {
		prefix := strconv.AppendInt(prefixBuf[:0], lineIndex, 10)
		prefix = append(prefix, '|')

		lineStartOffset := firstLineByteOffset + fileBytesRead
		remaining := maxSize - outputBytesRead - int64(len(prefix))
		if remaining <= 0 {
			// No room for even one content byte. Point raw byte mode at the
			// current line instead of emitting a bare line-number prefix.
			if linesRead == 0 {
				budgetCutLine = lineIndex
				budgetCutOffset = lineStartOffset
			}
			break
		}

		line, complete, isEOF, consumed, lineErr := readLinePrefix(reader, readCap)
		if lineErr != nil {
			return ErrorResult(fmt.Sprintf("failed to read file content: %v", lineErr))
		}
		if len(line) == 0 && consumed == 0 {
			reachedEOF = true
			break
		}
		fileBytesRead += consumed

		// Apply the per-line length cap. rawShown tracks how many raw line
		// bytes back the displayed prefix, so the continuation offset below
		// points at the first byte the model has not seen yet.
		displayLine := string(line)
		rawShown := len(line)
		lineCutByLimit := false
		if len(displayLine) > t.maxLineLength {
			if cut := textutil.RunePrefix(displayLine, t.maxLineLength); len(cut) < len(displayLine) {
				rawShown = len(cut)
				lineCutByLimit = true
				hasNewline := complete && len(line) > 0 && line[len(line)-1] == '\n'
				displayLine = cut + lineTruncationMarker
				if !complete || hasNewline {
					displayLine += "\n"
				}
			}
		}

		// Fit the display line inside the remaining byte budget. Cut on a rune
		// boundary so the model never receives invalid UTF-8.
		if int64(len(displayLine)) > remaining {
			displayLine = textutil.TruncateBytes(displayLine, int(remaining))
			if int64(rawShown) > remaining {
				rawShown = len(displayLine)
			}
			budgetCutLine = lineIndex
			budgetCutOffset = lineStartOffset + int64(rawShown)
		} else if lineCutByLimit && truncatedLineNumber == 0 {
			truncatedLineNumber = lineIndex
			truncatedLineOffset = lineStartOffset + int64(rawShown)
		}

		content.Write(prefix)
		content.WriteString(redactSecrets(displayLine))
		outputBytesRead += int64(len(prefix)) + int64(len(displayLine))
		linesRead++
		lineIndex++

		if isEOF {
			reachedEOF = true
		}
		if budgetCutLine > 0 || outputBytesRead >= maxSize {
			break
		}
	}

	// Detect EOF when the loop exited for a reason other than reading EOF.
	if !reachedEOF && budgetCutLine == 0 {
		_, peekErr := reader.Peek(1)
		if errors.Is(peekErr, io.EOF) {
			reachedEOF = true
		} else if peekErr != nil {
			return ErrorResult(fmt.Sprintf("failed to inspect remaining file content: %v", peekErr))
		}
	}

	if linesRead == 0 && content.Len() == 0 && budgetCutLine == 0 {
		t.dedup.record(dedupKey)
		if totalSize == 0 || (totalSize < 0 && startLine == 1) {
			return NewToolResult("[file is empty (0 bytes); do not retry]")
		}
		return NewToolResult(fmt.Sprintf("[END OF FILE - no content at or after start_line=%d]", startLine))
	}

	start := startLine
	endLine := startLine + linesRead - 1
	displayPath := filepath.Base(path)
	header := fmt.Sprintf(
		"[file: %s | read: lines %d-%d (1-indexed) | file_bytes: %d | output_bytes: %d | first_line_byte_offset: %d]",
		displayPath, start, endLine, fileBytesRead, outputBytesRead, firstLineByteOffset,
	)

	pageSize := int64(lineContinuationPageSize)
	if pageSize > maxSize {
		pageSize = maxSize
	}
	if pageSize < 1 {
		pageSize = 1
	}

	switch {
	case budgetCutLine > 0:
		// The last written line was cut mid-line, so start_line cannot make
		// progress. Point at the first raw byte that was not shown instead.
		header += fmt.Sprintf(
			"\n[... line %d was cut at the %d-byte budget; call read_file with offset=%d and length=%d to continue it.]",
			budgetCutLine,
			maxSize,
			budgetCutOffset,
			pageSize,
		)
	case truncatedLineNumber > 0:
		// A max_line_length cut always leaves a recoverable raw tail. Keep the
		// line-mode continuation for the following lines and point at the
		// first unseen byte of the truncated line.
		if reachedEOF {
			header += fmt.Sprintf(
				"\n[... line %d was cut at max_line_length; call read_file with offset=%d and length=%d to read the rest of it.]",
				truncatedLineNumber,
				truncatedLineOffset,
				pageSize,
			)
		} else {
			header += fmt.Sprintf(
				"\n[... continue with start_line=%d; line %d was cut at max_line_length, call read_file with offset=%d and length=%d to read the rest of it.]",
				startLine+linesRead,
				truncatedLineNumber,
				truncatedLineOffset,
				pageSize,
			)
		}
	case !reachedEOF:
		header += fmt.Sprintf("\n[... continue with start_line=%d]", startLine+linesRead)
	default:
		header += "\n[END OF FILE - no further content.]"
	}

	logger.DebugCF("tool", "ReadFileTool execution completed successfully",
		map[string]any{
			"path":                   path,
			"lines_read":             linesRead,
			"file_bytes_read":        fileBytesRead,
			"output_bytes_read":      outputBytesRead,
			"first_line_byte_offset": firstLineByteOffset,
			"tool":                   "read_file",
		})

	t.dedup.record(dedupKey)
	return newReadFileResult(header+"\n\n"+content.String(), isProtectedArtifact)
}

var externalArtifactMarker = []byte(security.ExternalArtifactMarker)

func hasExternalArtifactMarker(data []byte) bool {
	return bytes.HasPrefix(data, externalArtifactMarker)
}

func newReadFileResult(content string, isProtectedArtifact bool) *ToolResult {
	res := NewToolResult(content)
	if isProtectedArtifact {
		res.UntrustedSource = security.SourceExternal
	}
	return res
}

// Execute reads one page and marks it as self-paged: the page is bounded by the
// tool's own budget, so the generic large-result spill must not touch it.
func (t *ReadFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	if _, ok := args["path"].(string); !ok {
		return ErrorResult("path is required")
	}
	if t.limits == nil {
		return ErrorResult("read_file is not initialized")
	}
	var res *ToolResult
	switch t.mode {
	case ReadModeBytes:
		res = t.bytes.readPage(ctx, args)
	case ReadModeLines:
		res = t.lines.readPage(ctx, args)
	default:
		res = t.readAuto(ctx, args)
	}
	return markSelfPaged(res)
}

func (t *ReadFileTool) readAuto(ctx context.Context, args map[string]any) *ToolResult {
	if _, ok := args["path"].(string); !ok {
		return ErrorResult("path is required")
	}

	lineArgs := hasReadFileArg(args, "start_line", "max_lines")
	byteArgs := hasReadFileArg(args, "offset", "length")
	if lineArgs && byteArgs {
		return ErrorResult(
			"use either start_line/max_lines (text files) or offset/length (binary or raw reads), not both",
		)
	}

	// An explicit byte range keeps the pre-auto behavior and lets the model
	// page through text files that are better read raw (for example minified
	// files with very long lines).
	if byteArgs {
		return t.bytes.readPage(ctx, args)
	}

	// Run line mode first: it already sniffs the first bytes, so a text file
	// is opened once instead of once for classification and once to read.
	res := t.lines.readPage(ctx, args)
	if res == nil || !errors.Is(res.Err, errBinaryReadFile) {
		return res
	}
	if lineArgs {
		return ErrorResult("file appears to be binary; use offset/length to read raw bytes").
			WithError(errBinaryReadFile)
	}
	return t.bytes.readPage(ctx, args)
}

// markSelfPaged flags a successful read page as bounded by the tool itself.
func markSelfPaged(result *ToolResult) *ToolResult {
	if result == nil || result.IsError {
		return result
	}
	result.SelfPaged = true
	return result
}

func hasReadFileArg(args map[string]any, names ...string) bool {
	for _, name := range names {
		if value, ok := args[name]; ok && value != nil {
			return true
		}
	}
	return false
}

func isBinaryReadFileData(data []byte) bool {
	if len(data) == 0 {
		return false
	}

	sample := data
	if len(sample) > 512 {
		sample = sample[:512]
	}

	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}

	contentType := http.DetectContentType(sample)
	if strings.HasPrefix(contentType, "text/") {
		return false
	}
	if strings.HasSuffix(contentType, "/json") ||
		strings.HasSuffix(contentType, "+json") ||
		strings.HasSuffix(contentType, "/xml") ||
		strings.HasSuffix(contentType, "+xml") ||
		strings.Contains(contentType, "javascript") {
		return false
	}

	if !utf8.Valid(sample) {
		return true
	}

	controlChars := 0
	for _, b := range sample {
		if b < 0x20 && b != '\n' && b != '\r' && b != '\t' && b != '\f' && b != '\b' {
			controlChars++
		}
	}

	return float64(controlChars)/float64(len(sample)) > 0.1
}

// readLinePrefix reads at most maxBytes from the start of the next line and
// always consumes the rest of the line so the reader is positioned at the next
// line. complete reports whether the returned bytes cover the whole line;
// consumed is the total number of raw bytes read for the line, including the
// discarded tail. eof reports that the reader reached EOF while reading it.
func readLinePrefix(
	reader *bufio.Reader,
	maxBytes int64,
) (line []byte, complete, eof bool, consumed int64, err error) {
	if maxBytes < 1 {
		maxBytes = 1
	}

	for {
		fragment, readErr := reader.ReadSlice('\n')
		consumed += int64(len(fragment))
		if int64(len(line)) < maxBytes {
			take := len(fragment)
			if int64(take) > maxBytes-int64(len(line)) {
				take = int(maxBytes - int64(len(line)))
			}
			line = append(line, fragment[:take]...)
		}

		switch {
		case readErr == nil:
			return line, consumed == int64(len(line)), false, consumed, nil
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			return line, consumed == int64(len(line)), true, consumed, nil
		default:
			return nil, false, false, consumed, readErr
		}
	}
}

// consumeLine discards the rest of the current line (including its terminator)
// without buffering it, so callers can skip lines in bounded memory.
func consumeLine(reader *bufio.Reader) (consumed int64, eof bool, err error) {
	for {
		fragment, readErr := reader.ReadSlice('\n')
		consumed += int64(len(fragment))

		switch {
		case readErr == nil:
			return consumed, false, nil
		case errors.Is(readErr, bufio.ErrBufferFull):
			continue
		case errors.Is(readErr, io.EOF):
			return consumed, true, nil
		default:
			return consumed, false, readErr
		}
	}
}

type WriteFileTool struct {
	portableFileModify
	altTools []string
}

// maxWriteFileCompareBytes bounds how much write_file reads from an existing
// file to detect identical or append-shaped content. Bigger files fall back to
// the overwrite guard instead of paying an extra full read.
const maxWriteFileCompareBytes = 8 << 20

// writeVerifyChunkSize bounds the read-back buffer. The verification streams
// the file through this buffer instead of reading it into a second []byte, so
// a large write costs one fixed allocation rather than twice the content size.
const writeVerifyChunkSize = 32 * 1024

// writeAction is the action a successful write_file call performed.
type writeAction string

const (
	writeActionCreated     writeAction = "created"
	writeActionOverwritten writeAction = "overwritten"
	writeActionAppended    writeAction = "appended"
	writeActionUnchanged   writeAction = "unchanged"
)

// writeResultError is the machine-readable error code in a write_file result.
type writeResultError string

const (
	writeErrorFileExists       writeResultError = "file_exists"
	writeErrorReadBackFailed   writeResultError = "read_back_failed"
	writeErrorReadBackMismatch writeResultError = "read_back_mismatch"
)

// writeFileConflict is the machine-readable payload returned when write_file
// refuses to replace an existing file. The model can read path and
// recommended_action without parsing the prose error, so it does not have to
// probe the filesystem to pick its next call.
type writeFileConflict struct {
	Error             writeResultError `json:"error"`
	Path              string           `json:"path"`
	ResolvedPath      string           `json:"resolved_path"`
	RecommendedAction string           `json:"recommended_action"`
	AvailableActions  []string         `json:"available_actions"`
	ExistingBytes     int64            `json:"existing_bytes"`
	NewBytes          int              `json:"new_bytes"`
	OverwriteRequired bool             `json:"overwrite_required"`
}

// writeFileResult is the machine-readable success payload. It tells the model
// what actually happened (action), where the write landed (resolved_path), how
// many bytes reached the file (bytes_written), and whether a read-back matched
// (verified).
type writeFileResult struct {
	Success      bool        `json:"success"`
	Action       writeAction `json:"action"`
	ResolvedPath string      `json:"resolved_path"`
	BytesWritten int         `json:"bytes_written"`
	// Verified is true when the content was confirmed byte-for-byte: by a
	// read-back after a write, or by the equality comparison for an unchanged
	// no-op.
	Verified bool             `json:"verified"`
	Error    writeResultError `json:"error,omitempty"`
	Message  string           `json:"message,omitempty"`
	Detail   string           `json:"detail,omitempty"`
}

// pathResolver is implemented by filesystem backends that know where a tool
// path lands on the host. write_file uses it to report resolved_path without
// carrying a second copy of the backend's relative-path rules.
type pathResolver interface {
	ResolvePath(path string) string
}

// resolveToolPath asks the backend where path lands, falling back to the
// process working directory for custom backends and test doubles.
func resolveToolPath(sysFs fileSystem, path string) string {
	if resolver, ok := sysFs.(pathResolver); ok {
		return resolver.ResolvePath(path)
	}
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// writePolicyChecker exposes the write tool's policy checks without opening or
// modifying the target file.
type writePolicyChecker interface {
	checkWrite(path string) error
	checkRead(path string) error
}

func NewWriteFileTool(
	workspace string,
	restrict bool,
	allowPaths ...[]*regexp.Regexp,
) *WriteFileTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	// Default to both alternatives so standalone callers keep the full guidance;
	// the agent wiring narrows this to the tools actually registered.
	return &WriteFileTool{
		portableFileModify: portableFileModify{
			fs: &protectedWriteFs{
				fileSystem: buildBaseFs(workspace, restrict, patterns),
				workspace:  workspace,
				restrict:   restrict,
			},
			kind: "write",
		},
		altTools: []string{"append_file", "edit_file"},
	}
}

// SetAlternativeTools limits which alternatives the copy names, so it never
// directs the model to tools that are not available.
func (t *WriteFileTool) SetAlternativeTools(names []string) {
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	ordered := make([]string, 0, 2)
	for _, name := range []string{"append_file", "edit_file"} {
		if present[name] {
			ordered = append(ordered, name)
		}
	}
	t.altTools = ordered
}

func (t *WriteFileTool) altToolsPhrase() string {
	return strings.Join(t.altTools, " or ")
}

func (t *WriteFileTool) Name() string {
	return "write_file"
}

func (t *WriteFileTool) Description() string {
	desc := "Write content to a file, replacing any existing content (written byte-for-byte after argument decoding). " +
		"If the file exists, identical content is a no-op and content that only extends it is accepted; any other replacement requires overwrite=true, which replaces the ENTIRE file. " +
		"Returns JSON with resolved_path, bytes_written, and verified (a byte-for-byte read-back). " + jsonEscapingNote
	if phrase := t.altToolsPhrase(); phrase != "" {
		desc += fmt.Sprintf(
			" To add to or change part of an existing file without losing its current contents, use %s instead.",
			phrase,
		)
	}
	return desc
}

func (t *WriteFileTool) Parameters() map[string]any {
	overwriteDesc := "Set true to replace an existing file in full, discarding its contents. Omit for new files, unchanged content, or content that only extends the file."
	if phrase := t.altToolsPhrase(); phrase != "" {
		overwriteDesc = fmt.Sprintf(
			"Set true to replace an existing file in full, discarding its contents. Omit for new files, unchanged content, or content that only extends the file; to preserve existing content, use %s instead.",
			phrase,
		)
	}
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the file to write",
			},
			"content": map[string]any{
				"type":        "string",
				"description": "Content to write.",
			},
			"overwrite": map[string]any{
				"type":        "boolean",
				"description": overwriteDesc,
				"default":     false,
			},
		},
		"required": []string{"path", "content"},
	}
}

func (t *WriteFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		return ErrorResult("path is required")
	}

	content, ok := args["content"].(string)
	if !ok {
		return ErrorResult("content is required")
	}

	overwrite, _ := args["overwrite"].(bool)
	contentBytes := []byte(content)

	// Apply the write policy before stat/read so a refused path reports the
	// policy error instead of a misleading "file already exists" conflict.
	checker, hasPolicy := t.fs.(writePolicyChecker)
	if hasPolicy {
		if err := checker.checkWrite(path); err != nil {
			return ErrorResult(err.Error())
		}
	}

	info, statErr := t.fs.Stat(path)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return ErrorResult(fmt.Sprintf("failed to stat file: %v", statErr))
	}
	if exists && info.IsDir() {
		return ErrorResult(fmt.Sprintf("path is a directory, expected a file: %s", path))
	}
	regular := exists && info.Mode().IsRegular()

	// Only read when the existing file can possibly be identical to, or a
	// prefix of, the incoming content. A bigger file cannot be either, and the
	// cap keeps a large existing file from doubling the write's memory cost.
	// The read policy can forbid inspecting a path that the write policy allows
	// (for example .env.example), in which case the content is not compared.
	readAllowed := !hasPolicy || checker.checkRead(path) == nil
	var existing []byte
	canCompare := readAllowed && regular && info.Size() <= int64(len(contentBytes)) &&
		info.Size() <= maxWriteFileCompareBytes
	if canCompare {
		var readErr error
		existing, readErr = t.fs.ReadFile(path)
		if readErr != nil {
			return ErrorResult(readErr.Error())
		}
	}

	if exists && canCompare {
		if bytes.Equal(existing, contentBytes) {
			// Writing identical bytes would only churn the mtime and wake file
			// watchers, so treat it as a successful no-op. The comparison above
			// already proves the file matches, so no read-back is needed.
			return t.unchangedResult(path, contentBytes)
		}
		if bytes.HasPrefix(contentBytes, existing) {
			// The caller sent the old file plus a suffix: this is an append in
			// disguise, and applying only the suffix cannot lose existing data.
			appended := len(contentBytes) - len(existing)
			if err := appendFile(t.fs, path, contentBytes[len(existing):]); err != nil {
				return ErrorResult(err.Error())
			}
			// Verify only the appended suffix: seeking past the old end keeps
			// the read-back proportional to what this call actually wrote.
			return t.successResult(writeActionAppended, path, appended, contentBytes, len(existing))
		}
	}

	if exists && !overwrite {
		return t.conflictResult(path, info.Size(), len(contentBytes))
	}

	if err := t.fs.WriteFile(path, contentBytes); err != nil {
		return ErrorResult(err.Error())
	}

	action := writeActionCreated
	if exists {
		action = writeActionOverwritten
	}
	return t.successResult(action, path, len(contentBytes), contentBytes, 0)
}

// successResult verifies the write and returns the structured payload. content
// is the full post-write file; verifyFrom is the offset where this call started
// writing, so an append only re-reads its suffix.
func (t *WriteFileTool) successResult(
	action writeAction, path string,
	bytesWritten int,
	content []byte,
	verifyFrom int,
) *ToolResult {
	resolved := resolveToolPath(t.fs, path)
	verified, err := verifyWrittenFile(t.fs, path, content[verifyFrom:], int64(verifyFrom))
	if err != nil {
		return writeFileFailure(
			action,
			resolved,
			bytesWritten,
			writeErrorReadBackFailed,
			"the file was written but the read-back failed; inspect it before retrying",
			err.Error(),
		)
	}
	if !verified {
		return writeFileFailure(
			action,
			resolved,
			bytesWritten,
			writeErrorReadBackMismatch,
			"the file was written but the read-back did not match; inspect it before retrying",
			"",
		)
	}

	result := writeFileResult{
		Success:      true,
		Action:       action,
		ResolvedPath: resolved,
		BytesWritten: bytesWritten,
		Verified:     true,
	}
	return jsonToolResult(result, false)
}

// unchangedResult reports the no-op path. The byte comparison that detected it
// already proves the file matches, so no extra read-back is needed.
func (t *WriteFileTool) unchangedResult(path string, _ []byte) *ToolResult {
	result := writeFileResult{
		Success:      true,
		Action:       writeActionUnchanged,
		ResolvedPath: resolveToolPath(t.fs, path),
		BytesWritten: 0,
		Verified:     true,
	}
	return jsonToolResult(result, false)
}

func writeFileFailure(
	action writeAction,
	resolved string,
	bytesWritten int,
	code writeResultError,
	message, detail string,
) *ToolResult {
	result := writeFileResult{
		Success:      false,
		Action:       action,
		ResolvedPath: resolved,
		BytesWritten: bytesWritten,
		Verified:     false,
		Error:        code,
		Message:      message,
		Detail:       detail,
	}
	return jsonToolResult(result, true)
}

// jsonToolResult encodes a structured tool payload. The payload types contain
// only strings, bools, and ints, so encoding cannot fail today; the error path
// keeps the tool contract explicit if a future field changes that.
func jsonToolResult(payload any, isError bool) *ToolResult {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return ErrorResult(fmt.Sprintf("failed to encode tool result: %v", err))
	}
	if isError {
		return ErrorResult(string(encoded))
	}
	return SilentResult(string(encoded))
}

// verifyWrittenFile streams the file back from offset and compares it with
// expected. The fixed buffer keeps the check's memory flat regardless of file
// size. Appends need a seekable file; every production backend opens a regular
// file through *os.File, so a non-seeker is a backend contract violation.
func verifyWrittenFile(sysFs fileSystem, path string, expected []byte, offset int64) (bool, error) {
	f, err := sysFs.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()

	if offset > 0 {
		seeker, ok := f.(io.Seeker)
		if !ok {
			return false, fmt.Errorf("read-back of appended content requires a seekable file")
		}
		if _, err := seeker.Seek(offset, io.SeekStart); err != nil {
			return false, err
		}
	}

	bufSize := len(expected)
	if bufSize == 0 {
		bufSize = 1 // one spare byte detects content past an empty expected value
	}
	if bufSize > writeVerifyChunkSize {
		bufSize = writeVerifyChunkSize
	}
	buf := make([]byte, bufSize)
	matched := 0
	for {
		n, readErr := f.Read(buf)
		if n > 0 {
			if matched+n > len(expected) || !bytes.Equal(buf[:n], expected[matched:matched+n]) {
				return false, nil
			}
			matched += n
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return false, readErr
		}
	}
	return matched == len(expected), nil
}

// conflictResult builds the "file already exists" error. The first line stays
// human-readable and backward compatible; the second is a structured payload
// that names the path and the safest next action.
func (t *WriteFileTool) conflictResult(path string, existingBytes int64, newBytes int) *ToolResult {
	available := make([]string, 0, len(t.altTools)+1)
	recommended := "overwrite"
	if len(t.altTools) > 0 {
		recommended = t.altTools[0]
		for _, name := range t.altTools {
			if name == "edit_file" {
				recommended = name
				break
			}
		}
		available = append(available, t.altTools...)
	}
	available = append(available, "overwrite")

	message := fmt.Sprintf(
		"file: %s already exists. Set overwrite=true only if you intend to replace the entire file, which discards its current contents.",
		path,
	)
	if phrase := t.altToolsPhrase(); phrase != "" {
		message = fmt.Sprintf(
			"file: %s already exists. To add to it or change part of it without losing the current contents, use %s. Only set overwrite=true if you intend to replace the entire file.",
			path,
			phrase,
		)
	}

	payload, err := json.Marshal(writeFileConflict{
		Error:             writeErrorFileExists,
		Path:              path,
		ResolvedPath:      resolveToolPath(t.fs, path),
		RecommendedAction: recommended,
		AvailableActions:  available,
		ExistingBytes:     existingBytes,
		NewBytes:          newBytes,
		OverwriteRequired: true,
	})
	if err != nil {
		return ErrorResult(message)
	}
	return ErrorResult(fmt.Sprintf("%s\nstructured: %s", message, payload))
}

type ListDirTool struct {
	fs        fileSystem
	workspace string
}

func NewListDirTool(workspace string, restrict bool, allowPaths ...[]*regexp.Regexp) *ListDirTool {
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &ListDirTool{fs: buildFs(workspace, restrict, patterns), workspace: workspace}
}

func (t *ListDirTool) Name() string {
	return "list_dir"
}

func (t *ListDirTool) Description() string {
	return "List files and directories in a path"
}

func (t *ListDirTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to list",
			},
		},
		"required": []string{"path"},
	}
}

func (t *ListDirTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	path, ok := args["path"].(string)
	if !ok {
		path = "."
	}

	entries, err := t.fs.ReadDir(path)
	if err != nil {
		return ErrorResult(fmt.Sprintf("failed to read directory: %v", err))
	}
	return formatDirEntries(entries)
}

func formatDirEntries(entries []os.DirEntry) *ToolResult {
	var result strings.Builder
	for _, entry := range entries {
		if entry.IsDir() {
			result.WriteString("DIR:  " + entry.Name() + "\n")
		} else {
			result.WriteString("FILE: " + entry.Name() + "\n")
		}
	}
	return NewToolResult(result.String())
}

// fileSystem abstracts reading, writing, and listing files, allowing both
// unrestricted (host filesystem) and sandbox (os.Root) implementations to share the same polymorphic interface.
type fileSystem interface {
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	ReadDir(path string) ([]os.DirEntry, error)
	Stat(path string) (fs.FileInfo, error)
	Open(path string) (fs.File, error)
}

// hostFs is an unrestricted fileReadWriter that operates directly on the host filesystem.
type hostFs struct {
	workspace string
}

func (h *hostFs) ReadFile(path string) ([]byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to read file: file not found: %w", err)
		}
		if os.IsPermission(err) {
			return nil, fmt.Errorf("failed to read file: access denied: %w", err)
		}
		return nil, fmt.Errorf("failed to read file: %w", err)
	}
	return content, nil
}

func (h *hostFs) ReadDir(path string) ([]os.DirEntry, error) {
	return os.ReadDir(path)
}

func (h *hostFs) Stat(path string) (fs.FileInfo, error) {
	return os.Stat(path)
}

func (h *hostFs) MoveRegularFileToTrash(path, originalPath string) error {
	if h.workspace == "" {
		return fmt.Errorf("workspace is not defined")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return classifyTrashError(err, "stat file")
	}
	if err := checkTrashableRegularFile(info); err != nil {
		return classifyTrashError(err, "trash file")
	}
	trashDir := trashDirPath(h.workspace)
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		return fmt.Errorf("failed to create trash directory: %w", err)
	}
	dest := filepath.Join(trashDir, newTrashEntryID())
	meta := trashMetadataPath(dest)
	if err := os.WriteFile(meta, []byte(originalPath+"\n"), 0o600); err != nil {
		return fmt.Errorf("failed to write trash metadata: %w", err)
	}
	if err := os.Rename(path, dest); err != nil {
		_ = os.Remove(meta)
		return classifyTrashError(err, "trash file")
	}
	syncDirectory(filepath.Dir(path))
	syncDirectory(trashDir)
	return nil
}

func (h *hostFs) WriteFile(path string, data []byte) error {
	// Use unified atomic write utility with explicit sync for flash storage reliability.
	// Using 0o600 (owner read/write only) for secure default permissions.
	return fileutil.WriteFileAtomic(path, data, 0o600)
}

// ResolvePath reports the absolute path hostFs targets.
func (h *hostFs) ResolvePath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// fileAppender is implemented by filesystems that can append without reading
// and rewriting the whole file. Callers fall back to ReadFile+WriteFile when a
// filesystem does not implement it.
type fileAppender interface {
	AppendFile(path string, data []byte) error
}

func (h *hostFs) AppendFile(path string, data []byte) error {
	// Match WriteFile: a new nested path gets its parent directories created.
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("failed to create directory: %w", err)
	}
	// A file created here only survives a power loss once its directory entry
	// is synced, exactly like the rename in WriteFileAtomic.
	_, statErr := os.Stat(path)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("failed to stat file: %w", statErr)
	}
	created := errors.Is(statErr, fs.ErrNotExist)

	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("failed to open file for append: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to append to file: %w", err)
	}
	// Explicit sync keeps the flash-storage durability guarantee of WriteFile.
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to sync file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to close file: %w", err)
	}
	if created {
		if dirFile, err := os.Open(dir); err == nil {
			_ = dirFile.Sync()
			_ = dirFile.Close()
		}
	}
	return nil
}

func (h *hostFs) Open(path string) (fs.File, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to open file: file not found: %w", err)
		}
		if os.IsPermission(err) {
			return nil, fmt.Errorf("failed to open file: access denied: %w", err)
		}
		return nil, fmt.Errorf("failed to open file: %w", err)
	}
	return f, nil
}

// sandboxTempSeq distinguishes temporary files created by concurrent writers
// in this process; O_EXCL handles collisions across processes or stale files.
var sandboxTempSeq atomic.Uint64

// createTempInRoot creates a uniquely named temporary file in dir under root.
func createTempInRoot(root *os.Root, dir string) (string, *os.File, error) {
	for attempt := 0; attempt < 100; attempt++ {
		name := fmt.Sprintf(".tmp-%d-%d", os.Getpid(), sandboxTempSeq.Add(1))
		relPath := name
		if dir != "." && dir != "/" && dir != "" {
			relPath = filepath.Join(dir, name)
		}
		f, err := root.OpenFile(relPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return relPath, f, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, err
		}
	}
	return "", nil, fmt.Errorf("could not allocate unique temporary file in %s", dir)
}

// sandboxFs is a sandboxed fileSystem that operates within a strictly defined workspace using os.Root.
type sandboxFs struct {
	workspace string
}

func (r *sandboxFs) execute(path string, fn func(root *os.Root, relPath string) error) error {
	if r.workspace == "" {
		return fmt.Errorf("workspace is not defined")
	}

	root, err := os.OpenRoot(r.workspace)
	if err != nil {
		return fmt.Errorf("failed to open workspace: %w", err)
	}
	defer root.Close()

	relPath, err := getSafeRelPath(r.workspace, path)
	if err != nil {
		return err
	}

	// os.Root API on Windows only accepts forward slashes (/).
	relPath = normalizeRootRelPath(relPath)

	return fn(root, relPath)
}

func (r *sandboxFs) ReadFile(path string) ([]byte, error) {
	var content []byte
	err := r.execute(path, func(root *os.Root, relPath string) error {
		fileContent, err := root.ReadFile(relPath)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("failed to read file: file not found: %w", err)
			}
			// os.Root returns "escapes from parent" for paths outside the root
			if os.IsPermission(err) || strings.Contains(err.Error(), "escapes from parent") ||
				strings.Contains(err.Error(), "permission denied") {
				return fmt.Errorf("failed to read file: access denied: %w", err)
			}
			return fmt.Errorf("failed to read file: %w", err)
		}
		content = fileContent
		return nil
	})
	return content, err
}

func (r *sandboxFs) WriteFile(path string, data []byte) error {
	return r.execute(path, func(root *os.Root, relPath string) error {
		dir := filepath.Dir(relPath)
		if dir != "." && dir != "/" {
			if err := root.MkdirAll(dir, 0o755); err != nil {
				return fmt.Errorf("failed to create parent directories: %w", err)
			}
		}

		// Use atomic write pattern with explicit sync for flash storage reliability.
		// Using 0o600 (owner read/write only) for secure default permissions.
		tmpRelPath, tmpFile, err := createTempInRoot(root, dir)
		if err != nil {
			return fmt.Errorf("failed to open temp file: %w", err)
		}

		if _, err := tmpFile.Write(data); err != nil {
			_ = tmpFile.Close()
			root.Remove(tmpRelPath)
			return fmt.Errorf("failed to write temp file: %w", err)
		}

		// CRITICAL: Force sync to storage medium before rename.
		// This ensures data is physically written to disk, not just cached.
		if err := tmpFile.Sync(); err != nil {
			_ = tmpFile.Close()
			root.Remove(tmpRelPath)
			return fmt.Errorf("failed to sync temp file: %w", err)
		}

		if err := tmpFile.Close(); err != nil {
			root.Remove(tmpRelPath)
			return fmt.Errorf("failed to close temp file: %w", err)
		}

		if err := root.Rename(tmpRelPath, relPath); err != nil {
			root.Remove(tmpRelPath)
			return fmt.Errorf("failed to rename temp file over target: %w", err)
		}

		// Sync directory to ensure rename is durable
		openDir := dir
		if openDir == "." || openDir == "/" || openDir == "" {
			openDir = "."
		}
		if dirFile, err := root.Open(openDir); err == nil {
			_ = dirFile.Sync()
			_ = dirFile.Close()
		}

		return nil
	})
}

func (r *sandboxFs) AppendFile(path string, data []byte) error {
	return r.execute(path, func(root *os.Root, relPath string) error {
		dir := filepath.Dir(relPath)
		openDir := dir
		if openDir == "." || openDir == "/" || openDir == "" {
			openDir = "."
		} else if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("failed to create parent directories: %w", err)
		}

		// A file created here only survives a power loss once its directory
		// entry is synced, exactly like the rename in WriteFile.
		_, statErr := root.Stat(relPath)
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return fmt.Errorf("failed to stat file: %w", statErr)
		}
		created := errors.Is(statErr, fs.ErrNotExist)

		f, err := root.OpenFile(relPath, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			return fmt.Errorf("failed to open file for append: %w", err)
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return fmt.Errorf("failed to append to file: %w", err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return fmt.Errorf("failed to sync file: %w", err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("failed to close file: %w", err)
		}
		if created {
			if dirFile, err := root.Open(openDir); err == nil {
				_ = dirFile.Sync()
				_ = dirFile.Close()
			}
		}
		return nil
	})
}

func (r *sandboxFs) ReadDir(path string) ([]os.DirEntry, error) {
	var entries []os.DirEntry
	err := r.execute(path, func(root *os.Root, relPath string) error {
		dirEntries, err := fs.ReadDir(root.FS(), relPath)
		if err != nil {
			return err
		}
		entries = dirEntries
		return nil
	})
	return entries, err
}

func (r *sandboxFs) Stat(path string) (fs.FileInfo, error) {
	var info fs.FileInfo
	err := r.execute(path, func(root *os.Root, relPath string) error {
		var statErr error
		info, statErr = root.Stat(relPath)
		return statErr
	})
	return info, err
}

func (r *sandboxFs) MoveRegularFileToTrash(path, originalPath string) error {
	return r.execute(path, func(root *os.Root, relPath string) error {
		info, err := root.Lstat(relPath)
		if err != nil {
			return classifyTrashError(err, "stat file")
		}
		if err := checkTrashableRegularFile(info); err != nil {
			return classifyTrashError(err, "trash file")
		}
		if err := root.MkdirAll(trashDirName, 0o700); err != nil {
			return fmt.Errorf("failed to create trash directory: %w", err)
		}
		destRel := trashDirName + "/" + newTrashEntryID()
		metaRel := destRel + ".path"
		if err := root.WriteFile(metaRel, []byte(originalPath+"\n"), 0o600); err != nil {
			return fmt.Errorf("failed to write trash metadata: %w", err)
		}
		if err := root.Rename(relPath, destRel); err != nil {
			_ = root.Remove(metaRel)
			return classifyTrashError(err, "trash file")
		}
		syncRootDirectory(root, filepath.Dir(relPath))
		syncRootDirectory(root, trashDirName)
		return nil
	})
}

func (r *sandboxFs) Open(path string) (fs.File, error) {
	var f fs.File
	err := r.execute(path, func(root *os.Root, relPath string) error {
		file, err := root.Open(relPath)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("failed to open file: file not found: %w", err)
			}
			if os.IsPermission(err) || strings.Contains(err.Error(), "escapes from parent") ||
				strings.Contains(err.Error(), "permission denied") {
				return fmt.Errorf("failed to open file: access denied: %w", err)
			}
			return fmt.Errorf("failed to open file: %w", err)
		}
		f = file
		return nil
	})
	return f, err
}

// ResolvePath reports the workspace path sandboxFs targets.
func (r *sandboxFs) ResolvePath(path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if r.workspace == "" {
		return path
	}
	abs, err := filepath.Abs(r.workspace)
	if err != nil {
		return path
	}
	return filepath.Join(abs, path)
}

// whitelistFs wraps a sandboxFs and allows access to specific paths outside
// the workspace when they match any of the provided patterns.
type whitelistFs struct {
	sandbox  *sandboxFs
	host     hostFs
	patterns []*regexp.Regexp
}

func (w *whitelistFs) matches(path string) bool {
	return isAllowedPath(path, w.patterns)
}

func (w *whitelistFs) ReadFile(path string) ([]byte, error) {
	if w.matches(path) {
		return w.host.ReadFile(path)
	}
	return w.sandbox.ReadFile(path)
}

func (w *whitelistFs) WriteFile(path string, data []byte) error {
	if w.matches(path) {
		return w.host.WriteFile(path, data)
	}
	return w.sandbox.WriteFile(path, data)
}

func (w *whitelistFs) AppendFile(path string, data []byte) error {
	if w.matches(path) {
		return w.host.AppendFile(path, data)
	}
	return w.sandbox.AppendFile(path, data)
}

func (w *whitelistFs) ReadDir(path string) ([]os.DirEntry, error) {
	if w.matches(path) {
		return w.host.ReadDir(path)
	}
	return w.sandbox.ReadDir(path)
}

func (w *whitelistFs) Stat(path string) (fs.FileInfo, error) {
	if w.matches(path) {
		return w.host.Stat(path)
	}
	return w.sandbox.Stat(path)
}

func (w *whitelistFs) Open(path string) (fs.File, error) {
	if w.matches(path) {
		return w.host.Open(path)
	}
	return w.sandbox.Open(path)
}

func (w *whitelistFs) MoveRegularFileToTrash(path, originalPath string) error {
	if w.matches(path) {
		return w.host.MoveRegularFileToTrash(path, originalPath)
	}
	return w.sandbox.MoveRegularFileToTrash(path, originalPath)
}

// ResolvePath delegates to the backend that serves the path.
func (w *whitelistFs) ResolvePath(path string) string {
	if w.matches(path) {
		return w.host.ResolvePath(path)
	}
	return w.sandbox.ResolvePath(path)
}

// buildFs applies the read policy to every filesystem tool that can inspect files.
func buildFs(workspace string, restrict bool, patterns []*regexp.Regexp) fileSystem {
	return &protectedReadFs{
		fileSystem: buildBaseFs(workspace, restrict, patterns),
		workspace:  workspace,
		restrict:   restrict,
	}
}

// buildBaseFs enforces the workspace sandbox; read and write policies wrap it
// at the individual tool boundaries.
func buildBaseFs(workspace string, restrict bool, patterns []*regexp.Regexp) fileSystem {
	if !restrict {
		return &hostFs{workspace: workspace}
	}
	sandbox := &sandboxFs{workspace: workspace}
	if len(patterns) > 0 {
		return &whitelistFs{sandbox: sandbox, host: hostFs{workspace: workspace}, patterns: patterns}
	}
	return sandbox
}

func normalizeRootRelPath(relPath string) string {
	return normalizeRootRelPathForSeparator(relPath, os.PathSeparator)
}

func normalizeRootRelPathForSeparator(relPath string, sep rune) string {
	if sep == '\\' {
		return strings.ReplaceAll(relPath, `\`, `/`)
	}
	return relPath
}

// Helper to get a safe relative path for os.Root usage
func getSafeRelPath(workspace, path string) (string, error) {
	if workspace == "" {
		return "", fmt.Errorf("workspace is not defined")
	}

	rel := filepath.Clean(path)
	if filepath.IsAbs(rel) {
		var err error
		rel, err = filepath.Rel(workspace, rel)
		if err != nil {
			return "", fmt.Errorf("failed to calculate relative path: %w", err)
		}
	}

	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("path escapes workspace: %s", path)
	}

	return rel, nil
}
