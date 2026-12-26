package tools

import (
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/tools/shellguard"
)

const fileInspectionWarningText = "\n\n[PICOCLAW: file inspection via exec (grep/cat/head/tail/sed/find) detected. " +
	"Use read_file, search_files, edit_file or write_file instead of shell file commands.]"

const fileInspectionBlockText = "Command blocked by file inspection policy: use read_file, search_files, edit_file or write_file " +
	"instead of shell file-inspection commands (grep, cat, head, tail, sed, find). " +
	"Set tools.exec.file_inspection_policy to \"warn\" or \"allow\" to change this policy."

// isPureFileInspection reports whether every simple command in the parsed
// command is a read-only text/file inspection utility and the command does not
// write a file via redirection. Pipelines such as `go test ./... | tail -20`
// are not pure file inspection because their non-inspection stage stays allowed.
func isPureFileInspection(analysis shellguard.Analysis) bool {
	if analysis.File == nil || len(analysis.OpaqueConstructs) > 0 {
		return false
	}
	sawCall := false
	pure := true
	syntax.Walk(analysis.File, func(node syntax.Node) bool {
		if !pure {
			return false
		}
		switch n := node.(type) {
		case *syntax.Stmt:
			for _, redir := range n.Redirs {
				if redirectWritesFile(redir) {
					pure = false
					return false
				}
			}
		case *syntax.CallExpr:
			sawCall = true
			if !isFileInspectionCall(n) {
				pure = false
				return false
			}
		}
		return true
	})
	return sawCall && pure
}

func literalWordValue(w *syntax.Word) (string, bool) {
	if w == nil || len(w.Parts) == 0 {
		return "", false
	}
	if len(w.Parts) == 1 {
		switch p := w.Parts[0].(type) {
		case *syntax.Lit:
			return p.Value, true
		case *syntax.SglQuoted:
			if !p.Dollar {
				return p.Value, true
			}
		}
	}
	if lit := w.Lit(); lit != "" {
		return lit, true
	}
	return "", false
}

func literalCallArgs(args []*syntax.Word) ([]string, bool) {
	out := make([]string, 0, len(args))
	for _, arg := range args {
		value, ok := literalWordValue(arg)
		if !ok {
			return nil, false
		}
		out = append(out, value)
	}
	return out, true
}

func isFileInspectionCall(call *syntax.CallExpr) bool {
	if call == nil || len(call.Args) == 0 {
		return false
	}
	name, ok := literalWordValue(call.Args[0])
	if !ok || name == "" {
		return false
	}
	base := strings.ToLower(filepath.Base(name))
	switch base {
	case "cat", "head", "tail", "grep", "egrep", "fgrep", "rg":
		return true
	case "sed":
		args, ok := literalCallArgs(call.Args[1:])
		if !ok {
			return false
		}
		return !sedEditsInPlace(args)
	case "find":
		args, ok := literalCallArgs(call.Args[1:])
		if !ok {
			return false
		}
		return !findMutates(args)
	default:
		return false
	}
}

func sedEditsInPlace(args []string) bool {
	for _, arg := range args {
		if arg == "--in-place" || strings.HasPrefix(arg, "--in-place=") {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "i") {
			return true
		}
	}
	return false
}

func findMutates(args []string) bool {
	for _, arg := range args {
		for _, flag := range []string{
			"-delete", "-exec", "-execdir", "-ok", "-okdir",
			"-fprint", "-fprint0", "-fprintf", "-fls",
		} {
			if arg == flag || strings.HasPrefix(arg, flag) {
				return true
			}
		}
	}
	return false
}

func redirectWritesFile(redir *syntax.Redirect) bool {
	if redir == nil {
		return false
	}
	switch redir.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrInOut,
		syntax.RdrAll, syntax.RdrAllClob, syntax.AppAll, syntax.AppAllClob:
		if redir.Op == syntax.RdrOut {
			if target, ok := literalWordValue(redir.Word); ok && target == "/dev/null" {
				return false
			}
		}
		return true
	case syntax.DplOut:
		// 2>&1 and >&- duplicate/close an fd; writing to a filename is a write.
		if target, ok := literalWordValue(redir.Word); ok {
			if target == "-" || strings.Trim(target, "0123456789") == "" {
				return false
			}
		}
		return true
	}
	return false
}

func appendFileInspectionWarning(result *toolshared.ToolResult) {
	if result == nil {
		return
	}
	if strings.Contains(result.ForLLM, "file inspection via exec") {
		return
	}
	result.ForLLM += fileInspectionWarningText
}

func (t *ExecTool) fileInspectionPolicy() string {
	if t == nil || strings.TrimSpace(t.fileInspectionPolicyName) == "" {
		return config.ExecFileInspectionWarn
	}
	return t.fileInspectionPolicyName
}
