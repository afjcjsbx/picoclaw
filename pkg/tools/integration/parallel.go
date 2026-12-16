package integrationtools

import toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"

// Network-only tools: stateless per call and with no filesystem footprint, so
// they can run concurrently with any other safe call.

func (t *WebSearchTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *WebFetchTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *FindSkillsTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *ImageGenerateTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

// A2A tools make remote network calls with no local side-effects; they can run
// concurrently with other parallel-safe calls. a2a_call sends a task (remote
// side-effect) but is still safe to run in parallel with other calls.
func (t *a2aDiscoverTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *a2aCallTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *a2aPollTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}

func (t *a2aCancelTool) ParallelSafety(map[string]any) toolshared.ParallelSafety {
	return toolshared.ParallelSafety{Safe: true}
}
