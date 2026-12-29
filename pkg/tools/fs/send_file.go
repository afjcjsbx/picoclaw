package fstools

import (
	"context"
	"fmt"
	"mime"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/h2non/filetype"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/media"
)

// SendFileTool allows the LLM to send local files (images, documents, etc.)
// to the user on the current chat channel via the MediaStore pipeline.
type SendFileTool struct {
	workspace   string
	restrict    bool
	maxFileSize int
	mediaStore  media.MediaStore
	allowPaths  []*regexp.Regexp

	defaultChannel string
	defaultChatID  string
}

func NewSendFileTool(
	workspace string,
	restrict bool,
	maxFileSize int,
	store media.MediaStore,
	allowPaths ...[]*regexp.Regexp,
) *SendFileTool {
	if maxFileSize <= 0 {
		maxFileSize = config.DefaultMaxMediaSize
	}
	var patterns []*regexp.Regexp
	if len(allowPaths) > 0 {
		patterns = allowPaths[0]
	}
	return &SendFileTool{
		workspace:   workspace,
		restrict:    restrict,
		maxFileSize: maxFileSize,
		mediaStore:  store,
		allowPaths:  patterns,
	}
}

func (t *SendFileTool) Name() string { return "send_file" }
func (t *SendFileTool) Description() string {
	return "Send one or more local files (images, documents, etc.) to the user on the current chat channel. Use paths to send multiple files in one call."
}

func (t *SendFileTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to a single local file. Relative paths are resolved from workspace. For multiple files use paths.",
			},
			"paths": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "Paths to local files to send together in one call. Relative paths are resolved from workspace.",
			},
			"filename": map[string]any{
				"type":        "string",
				"description": "Optional display filename for a single-file call. Defaults to the basename of path.",
			},
		},
		"anyOf": []map[string]any{
			{"required": []string{"path"}},
			{"required": []string{"paths"}},
		},
	}
}

func (t *SendFileTool) SetContext(channel, chatID string) {
	t.defaultChannel = channel
	t.defaultChatID = chatID
}

func (t *SendFileTool) SetMediaStore(store media.MediaStore) {
	t.mediaStore = store
}

type outboundFile struct {
	resolved  string
	filename  string
	mediaType string
}

// sendFilePaths collects the path and paths arguments into one ordered list.
func sendFilePaths(args map[string]any) ([]string, *ToolResult) {
	var paths []string

	if raw, ok := args["path"]; ok && raw != nil {
		path, ok := raw.(string)
		if !ok {
			return nil, ErrorResult("path must be a string")
		}
		if strings.TrimSpace(path) != "" {
			paths = append(paths, path)
		}
	}

	if raw, ok := args["paths"]; ok && raw != nil {
		switch values := raw.(type) {
		case []string:
			for i, path := range values {
				if strings.TrimSpace(path) == "" {
					return nil, ErrorResult(fmt.Sprintf("paths[%d] must be a non-empty string", i))
				}
				paths = append(paths, path)
			}
		case []any:
			for i, value := range values {
				path, ok := value.(string)
				if !ok || strings.TrimSpace(path) == "" {
					return nil, ErrorResult(fmt.Sprintf("paths[%d] must be a non-empty string", i))
				}
				paths = append(paths, path)
			}
		default:
			return nil, ErrorResult("paths must be an array of strings")
		}
	}

	if len(paths) == 0 {
		return nil, ErrorResult("path or paths is required")
	}
	return paths, nil
}

func (t *SendFileTool) Execute(ctx context.Context, args map[string]any) *ToolResult {
	paths, errResult := sendFilePaths(args)
	if errResult != nil {
		return errResult
	}

	filenameArg, _ := args["filename"].(string)
	if filenameArg != "" && len(paths) > 1 {
		return ErrorResult("filename is only supported when sending a single file; multiple files use their basenames")
	}

	channel, chatID, errResult := mediaTarget(ctx, t.defaultChannel, t.defaultChatID)
	if errResult != nil {
		return errResult
	}

	if t.mediaStore == nil {
		return ErrorResult("media store not configured")
	}

	files := make([]outboundFile, 0, len(paths))
	for _, path := range paths {
		resolved, errResult := resolveMediaFile(path, t.workspace, t.restrict, t.allowPaths, t.maxFileSize, "a file")
		if errResult != nil {
			if len(paths) > 1 {
				return ErrorResult(fmt.Sprintf("path %q: %s", path, errResult.ForLLM))
			}
			return errResult
		}

		filename := filenameArg
		if filename == "" {
			filename = filepath.Base(resolved)
		}
		files = append(files, outboundFile{
			resolved:  resolved,
			filename:  filename,
			mediaType: detectMediaType(resolved),
		})
	}

	scope := fmt.Sprintf("tool:send_file:%s:%s", channel, chatID)
	refs := make([]string, 0, len(files))
	names := make([]string, 0, len(files))
	for _, file := range files {
		ref, err := storeMediaRef(t.mediaStore, file.resolved, file.filename, file.mediaType, "tool:send_file", scope)
		if err != nil {
			return ErrorResult(fmt.Sprintf("failed to register media %q: %v", file.filename, err))
		}
		refs = append(refs, ref)
		names = append(names, fmt.Sprintf("%q", file.filename))
	}

	if len(files) == 1 {
		return MediaResult(fmt.Sprintf("File %q sent to user", files[0].filename), refs).WithResponseHandled()
	}
	return MediaResult(
		fmt.Sprintf("%d files sent to user: %s", len(files), strings.Join(names, ", ")),
		refs,
	).WithResponseHandled()
}

// detectMediaType determines the MIME type of a file.
// Uses magic-bytes detection (h2non/filetype) first, then falls back to
// extension-based lookup via mime.TypeByExtension.
func detectMediaType(path string) string {
	kind, err := filetype.MatchFile(path)
	if err == nil && kind != filetype.Unknown {
		return kind.MIME.Value
	}

	if ext := filepath.Ext(path); ext != "" {
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
	}

	return "application/octet-stream"
}
