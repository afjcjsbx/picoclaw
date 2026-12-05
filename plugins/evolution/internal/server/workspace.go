package server

import "sort"

func (s *Server) rememberWorkspace(workspace string) {
	s.workspacesMu.Lock()
	defer s.workspacesMu.Unlock()
	s.workspaces[workspace] = struct{}{}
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
