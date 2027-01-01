package toolshared

// Portable tool profile names defined by Agent Plugins 1.1.0 §7.3.6.
const (
	ProfileMCP        = "mcp"
	ProfileShell      = "shell"
	ProfileFileRead   = "file.read"
	ProfileFileModify = "file.modify"
	ProfileWebFetch   = "web.fetch"
	ProfileWebSearch  = "web.search"
)

// ToolProfile is the portable PreToolUse view of a pending tool call.
type ToolProfile struct {
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// ToolProfileResult is the portable PostToolUse view of a completed call.
type ToolProfileResult struct {
	Name   string         `json:"name"`
	Input  map[string]any `json:"input"`
	Result map[string]any `json:"result"`
}

// ShellProfileResult carries the structured shell result used by the portable
// PostToolUse shell profile instead of re-parsing the rendered output.
type ShellProfileResult struct {
	Output   string
	ExitCode int
}

// WebSearchProfileItem is one source entry returned by a web search tool.
type WebSearchProfileItem struct {
	URL     string
	Title   string
	Snippet string
}

// WebSearchProfileResult carries the structured web.search result used by the
// portable PostToolUse web.search profile.
type WebSearchProfileResult struct {
	Items []WebSearchProfileItem
}

// FileReadProfileResult carries binary read bytes for the portable file.read
// profile. Nil for text reads and failures.
type FileReadProfileResult struct {
	BinaryData []byte
	MediaType  string
}

// WebFetchProfileResult carries the structured web.fetch result used by the
// portable PostToolUse web.fetch profile.
type WebFetchProfileResult struct {
	StatusCode int
	Content    string
}

// PortableProfiler is implemented by tools whose defined operation maps to an
// Agent Plugins portable tool profile. Implementations classify calls from the
// tool's own defined operation and pending input, never from tool name guessing.
type PortableProfiler interface {
	PortableToolProfile(args map[string]any) (ToolProfile, bool)
	PortableToolProfileResult(args map[string]any, result *ToolResult) (ToolProfileResult, bool)
}

// ToolProfileInput returns the portable profile for a pending call, if the
// tool implements a matching profile.
func ToolProfileInput(tool any, args map[string]any) (ToolProfile, bool) {
	profiler, ok := tool.(PortableProfiler)
	if !ok {
		return ToolProfile{}, false
	}
	return profiler.PortableToolProfile(args)
}

// ToolProfileForResult returns the portable profile for a completed call, if
// the tool implements a matching profile.
func ToolProfileForResult(tool any, args map[string]any, result *ToolResult) (ToolProfileResult, bool) {
	profiler, ok := tool.(PortableProfiler)
	if !ok {
		return ToolProfileResult{}, false
	}
	return profiler.PortableToolProfileResult(args, result)
}
