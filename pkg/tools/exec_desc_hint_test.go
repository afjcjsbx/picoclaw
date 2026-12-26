package tools

import (
	"strings"
	"testing"
)

func execDescriptionFromDefs(t *testing.T, r *ToolRegistry) string {
	t.Helper()
	for _, def := range r.ToProviderDefs() {
		if def.Function.Name == "exec" {
			return def.Function.Description
		}
	}
	t.Fatal("exec tool not found in provider definitions")
	return ""
}

func TestExecDescriptionIncludesFileToolsHintWhenAllFileToolsRegistered(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("exec", "base exec description"))
	for _, name := range []string{"read_file", "search_files", "edit_file", "write_file"} {
		r.Register(newMockTool(name, "file tool"))
	}

	got := execDescriptionFromDefs(t, r)
	if !strings.HasSuffix(got, execFileToolsHint) {
		t.Fatalf("exec description missing file-tools hint:\n%s", got)
	}
}

func TestExecDescriptionOmitsFileToolsHintWhenAFileToolIsMissing(t *testing.T) {
	r := NewToolRegistry()
	r.Register(newMockTool("exec", "base exec description"))
	for _, name := range []string{"read_file", "search_files", "edit_file"} {
		r.Register(newMockTool(name, "file tool"))
	}

	got := execDescriptionFromDefs(t, r)
	if strings.Contains(got, execFileToolsHint) {
		t.Fatalf("exec description should omit hint when write_file is missing:\n%s", got)
	}
	if got != "base exec description" {
		t.Fatalf("exec description changed unexpectedly: %q", got)
	}
}

func TestExecDescriptionOmitsFileToolsHintWhenFileToolIsDisallowed(t *testing.T) {
	r := NewToolRegistry()
	r.SetAllowlist([]string{"exec", "read_file", "search_files", "edit_file"})
	r.Register(newMockTool("exec", "base exec description"))
	for _, name := range []string{"read_file", "search_files", "edit_file", "write_file"} {
		r.Register(newMockTool(name, "file tool"))
	}

	got := execDescriptionFromDefs(t, r)
	if strings.Contains(got, execFileToolsHint) {
		t.Fatalf("exec description should omit hint when write_file is filtered out:\n%s", got)
	}
}
