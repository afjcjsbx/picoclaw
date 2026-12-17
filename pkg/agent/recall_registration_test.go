package agent

import "testing"

func hasRecallTools(t *testing.T, al *AgentLoop) (search, history bool) {
	t.Helper()
	agent := al.registry.GetDefaultAgent()
	if agent == nil {
		t.Fatal("expected default agent")
	}
	_, search = agent.Tools.Get("session_search")
	_, history = agent.Tools.Get("session_history")
	return search, history
}

func TestRecallToolsRegisteredWithLegacyContextManager(t *testing.T) {
	cfg := testConfig(t)
	cfg.Tools.SessionSearch.Enabled = true
	al := newCMTestAgentLoop(cfg)

	if _, ok := al.contextManager.(*legacyContextManager); !ok {
		t.Fatalf("context manager = %T, want *legacyContextManager", al.contextManager)
	}
	if search, history := hasRecallTools(t, al); !search || !history {
		t.Fatalf("session_search=%v session_history=%v, want both registered", search, history)
	}
}

func TestRecallToolsFollowTheSwitch(t *testing.T) {
	cfg := testConfig(t)
	cfg.Tools.SessionSearch.Enabled = false
	al := newCMTestAgentLoop(cfg)

	if search, history := hasRecallTools(t, al); search || history {
		t.Fatalf("session_search=%v session_history=%v, want neither when disabled", search, history)
	}
}

// Seahorse has short_grep for the same purpose. The gate is the runtime type,
// so a seahorse that cannot start (no_seahorse build, bad database) falls back
// to legacy and gets the tools.
func TestRecallToolsFollowTheRuntimeContextManager(t *testing.T) {
	cfg := testConfig(t)
	cfg.Tools.SessionSearch.Enabled = true
	cfg.Agents.Defaults.ContextManager = "seahorse"
	al := newCMTestAgentLoop(cfg)

	_, legacy := al.contextManager.(*legacyContextManager)
	search, history := hasRecallTools(t, al)
	if search != legacy || history != legacy {
		t.Fatalf("legacy=%v session_search=%v session_history=%v, want the tools exactly when legacy",
			legacy, search, history)
	}
}

// Recalled transcripts are private chat text: evicting them must not leave a
// second copy under .artifacts, since the session files already hold the source.
func TestRecallToolOutputIsNotArchivedOnEviction(t *testing.T) {
	for _, name := range []string{"session_search", "session_history"} {
		if !sourceBackedTool(name) {
			t.Fatalf("%s results must be source-backed so eviction does not archive them", name)
		}
	}
}
