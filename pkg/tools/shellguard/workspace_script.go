package shellguard

import (
	"slices"
	"strings"
)

// operandToolSpec lists, per text-processing tool, which options consume a
// program/pattern value (not a path), a script/pattern file (checked as a
// path), or an unrelated value that must be skipped to find the positional
// operand.
type operandToolSpec struct {
	expr  []string
	file  []string
	value []string
}

type operandFlag uint8

const (
	operandNone operandFlag = iota
	operandExpr
	operandFile
	operandValue
)

var sedOperandSpec = operandToolSpec{
	expr:  []string{"-e", "--expression", "--source"},
	file:  []string{"-f", "--file"},
	value: []string{"-l", "--line-length"},
}

var awkOperandSpec = operandToolSpec{
	expr:  []string{"-e", "--source"},
	file:  []string{"-f", "--file", "-i", "--include", "-l", "--load", "-E", "--exec"},
	value: []string{"-F", "-v", "--field-separator", "--assign"},
}

var grepOperandSpec = operandToolSpec{
	expr: []string{"-e", "--regexp"},
	file: []string{"-f", "--file"},
	value: []string{
		"-A", "-B", "-C", "-m", "-d", "-D",
		"--after-context", "--before-context", "--context",
		"--max-count", "--directories", "--devices",
		"--include", "--exclude", "--exclude-dir", "--exclude-from",
		"--label",
	},
}

var ripgrepOperandSpec = operandToolSpec{
	expr: []string{"-e", "--regexp"},
	file: []string{"-f", "--file"},
	value: []string{
		"-A", "-B", "-C", "-m", "-M", "-j", "-g", "-t", "-T", "-r", "-E", "-d",
		"--after-context", "--before-context", "--context",
		"--max-count", "--max-columns", "--threads", "--glob",
		"--type", "--type-not", "--type-add", "--type-clear",
		"--replace", "--encoding", "--max-depth", "--max-filesize",
		"--ignore-file", "--path-separator", "--pre", "--pre-glob",
	},
}

// scriptOperandTools maps the commands whose program/pattern operand may start
// with '/' (as in `sed -e '/^\n*$/{$d;N;ba' file`) and therefore must not be
// treated as an absolute path. Their -f/--file operands stay checked normally.
var scriptOperandTools = map[string]operandToolSpec{
	"sed":     sedOperandSpec,
	"awk":     awkOperandSpec,
	"gawk":    awkOperandSpec,
	"mawk":    awkOperandSpec,
	"nawk":    awkOperandSpec,
	"grep":    grepOperandSpec,
	"egrep":   grepOperandSpec,
	"fgrep":   grepOperandSpec,
	"rg":      ripgrepOperandSpec,
	"ripgrep": ripgrepOperandSpec,
}

func (s operandToolSpec) flagKind(flag string) operandFlag {
	switch {
	case slices.Contains(s.expr, flag):
		return operandExpr
	case slices.Contains(s.file, flag):
		return operandFile
	case slices.Contains(s.value, flag):
		return operandValue
	default:
		return operandNone
	}
}

// operandOption reports whether text is an option that consumes a value, how
// that value is classified, and whether it is attached to the same token (as
// in --regexp=PATTERN or -ePATTERN).
func operandOption(text string, spec operandToolSpec) (operandFlag, bool, bool) {
	if strings.HasPrefix(text, "--") {
		name, _, attached := strings.Cut(text, "=")
		kind := spec.flagKind(name)
		return kind, attached, kind != operandNone
	}
	for k := 1; k < len(text); k++ {
		if kind := spec.flagKind("-" + text[k:k+1]); kind != operandNone {
			return kind, k+1 < len(text), true
		}
	}
	return operandNone, false, false
}

// scriptOperands marks program/pattern operands in args. The mask is computed
// once per command; from the first dynamic word onward the operand position is
// unreliable, so the regular path checks apply.
func scriptOperands(args []word) []bool {
	if len(args) == 0 {
		return nil
	}
	spec, ok := scriptOperandTools[baseCommand(args[0].text)]
	if !ok {
		return nil
	}
	limit := len(args)
	for i := 1; i < len(args); i++ {
		if args[i].dynamic {
			limit = i
			break
		}
	}
	if limit <= 1 {
		return nil
	}

	skip := make([]bool, limit)
	positional := -1
	supplied := false
	stopOptions := false
	for i := 1; i < len(args); i++ {
		if args[i].dynamic {
			break
		}
		text := args[i].text
		if !stopOptions && text == "--" {
			stopOptions = true
			continue
		}
		if stopOptions || text == "-" || !strings.HasPrefix(text, "-") {
			if positional < 0 {
				positional = i
			}
			continue
		}
		kind, attached, ok := operandOption(text, spec)
		if !ok {
			continue
		}
		if kind != operandValue {
			supplied = true
		}
		if kind == operandExpr {
			switch {
			case attached && i < limit:
				skip[i] = true
			case !attached && i+1 < limit:
				skip[i+1] = true
			}
		}
		if !attached && i+1 < len(args) {
			i++
		}
	}
	if !supplied && positional > 0 && positional < limit {
		skip[positional] = true
	}
	return skip
}
