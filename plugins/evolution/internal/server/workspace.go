package server

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	logger "github.com/afjcjsbx/picoclaw/plugins/evolution/internal/plog"
)

const workspaceMarkerName = "workspace.txt"

func (s *Server) addWorkspace(workspace string) bool {
	workspace = strings.TrimSpace(workspace)
	if workspace == "" {
		return false
	}
	s.workspacesMu.Lock()
	defer s.workspacesMu.Unlock()
	_, exists := s.workspaces[workspace]
	s.workspaces[workspace] = struct{}{}
	return !exists
}

func (s *Server) rememberWorkspace(workspace string) {
	if s.addWorkspace(workspace) {
		s.writeWorkspaceMarker(strings.TrimSpace(workspace))
	}
}

// writeWorkspaceMarker persists enough information for the scheduled cold path
// to find a workspace after a gateway restart, before the first new turn.
func (s *Server) writeWorkspaceMarker(workspace string) {
	if s.opts.DataDir == "" || workspace == "" {
		return
	}
	stateDir := s.stateDirForWorkspace(workspace)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		logger.WarnCF("evolution", "Failed to create workspace state directory", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
		return
	}
	if err := os.WriteFile(filepath.Join(stateDir, workspaceMarkerName), []byte(workspace+"\n"), 0o600); err != nil {
		logger.WarnCF("evolution", "Failed to write workspace marker", map[string]any{
			"workspace": workspace,
			"error":     err.Error(),
		})
	}
}

func (s *Server) loadKnownWorkspaces() {
	if s.opts.DataDir == "" {
		return
	}
	stateRoot := filepath.Join(s.opts.DataDir, "state")
	entries, err := os.ReadDir(stateRoot)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(stateRoot, entry.Name(), workspaceMarkerName))
		if err != nil {
			continue
		}
		s.addWorkspace(strings.TrimSpace(string(data)))
	}
}

func (s *Server) snapshotWorkspaces() []string {
	s.workspacesMu.Lock()
	defer s.workspacesMu.Unlock()
	out := make([]string, 0, len(s.workspaces))
	for workspace := range s.workspaces {
		out = append(out, workspace)
	}
	sort.Strings(out)
	return out
}
