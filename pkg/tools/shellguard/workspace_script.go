package shellguard

import "strings"

// operandToolSpec describes where a text-processing command takes its
// program or pattern operand and which options consume a following value.
type operandToolSpec struct {
	// expressionFlags take the program/pattern as their value (for example
	// sed -e or grep --regexp). That value is not a path.
	expressionFlags map[string]bool
	// fileFlags take a script or pattern file as their value (for example
	// sed -f or grep --file). The value is a real path and is checked normally.
	fileFlags map[string]bool
	// valueFlags consume an unrelated option value while the positional
	// operand is located (for example grep -A 2).
	valueFlags map[string]bool
	// positionalProgram reports whether the first positional operand is the
	// program/pattern when no expression or file flag supplied one.
	positionalProgram bool
}

func flagSet(names ...string) map[string]bool {
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set
}

// scriptOperandTools are the text-processing commands whose program or pattern
// operand is not a file. sed and awk read the program from -e/--expression (or
// from the first operand) and the files to edit from the remaining operands.
// grep and ripgrep read the pattern from -e/--regexp (or the first operand);
// their pattern may contain a leading '/' and regex escapes such as '\|'.
var scriptOperandTools = map[string]operandToolSpec{
	"sed": {
		expressionFlags:   flagSet("-e", "--expression", "--source"),
		fileFlags:         flagSet("-f", "--file"),
		valueFlags:        flagSet("-l", "--line-length"),
		positionalProgram: true,
	},
	"awk":     awkOperandSpec(),
	"gawk":    awkOperandSpec(),
	"mawk":    awkOperandSpec(),
	"nawk":    awkOperandSpec(),
	"grep":    grepOperandSpec(),
	"egrep":   grepOperandSpec(),
	"fgrep":   grepOperandSpec(),
	"rg":      ripgrepOperandSpec(),
	"ripgrep": ripgrepOperandSpec(),
}

func awkOperandSpec() operandToolSpec {
	return operandToolSpec{
		expressionFlags: flagSet("-e", "--source"),
		fileFlags: flagSet(
			"-f", "--file", "-i", "--include", "-l", "--load", "-E", "--exec",
		),
		valueFlags:        flagSet("-F", "-v", "--field-separator", "--assign"),
		positionalProgram: true,
	}
}

func grepOperandSpec() operandToolSpec {
	return operandToolSpec{
		expressionFlags: flagSet("-e", "--regexp"),
		fileFlags:       flagSet("-f", "--file"),
		valueFlags: flagSet(
			"-A", "-B", "-C", "-m", "-d", "-D",
			"--after-context", "--before-context", "--context",
			"--max-count", "--directories", "--devices",
			"--include", "--exclude", "--exclude-dir", "--exclude-from",
			"--label",
		),
		positionalProgram: true,
	}
}

func ripgrepOperandSpec() operandToolSpec {
	return operandToolSpec{
		expressionFlags: flagSet("-e", "--regexp"),
		fileFlags:       flagSet("-f", "--file"),
		valueFlags: flagSet(
			"-A", "-B", "-C", "-m", "-M", "-j", "-g", "-t", "-T", "-r",
			"-E", "-d",
			"--after-context", "--before-context", "--context",
			"--max-count", "--max-columns", "--threads", "--glob",
			"--type", "--type-not", "--type-add", "--type-clear",
			"--replace", "--encoding", "--max-depth", "--max-filesize",
			"--ignore-file", "--path-separator", "--pre", "--pre-glob",
		),
		positionalProgram: true,
	}
}

// scriptOperand reports whether args[i] is a program/pattern operand rather
// than a path. A sed or awk program and a grep/ripgrep pattern may legitimately
// start with '/', as in `sed -i -e '/^\n*$/{$d;N;ba' -e '}' file`, so treating
// it as an absolute path rejects a valid command. The script or pattern file
// passed to -f/--file stays a path and is checked normally.
func scriptOperand(args []word, i int) bool {
	if i <= 0 || len(args) == 0 {
		return false
	}
	spec, ok := scriptOperandTools[baseCommand(args[0].text)]
	if !ok {
		return false
	}
	// A dynamic word before or at the queried index makes the operand
	// classification unreliable; leave it to the regular checks.
	for j := 1; j <= i && j < len(args); j++ {
		if args[j].dynamic {
			return false
		}
	}
	if i >= len(args) || args[i].dynamic {
		return false
	}

	expressionWords := make(map[int]bool)
	positionalIndex := -1
	supplied := false
	stopOptions := false

	for j := 1; j < len(args); j++ {
		if j > i && args[j].dynamic {
			break
		}
		text := args[j].text
		if !stopOptions && text == "--" {
			stopOptions = true
			continue
		}
		if stopOptions || text == "-" || !strings.HasPrefix(text, "-") {
			if positionalIndex < 0 {
				positionalIndex = j
			}
			continue
		}

		if strings.HasPrefix(text, "--") {
			name, _, hasValue := strings.Cut(text, "=")
			switch {
			case spec.expressionFlags[name]:
				supplied = true
				if hasValue {
					expressionWords[j] = true
				} else if j+1 < len(args) {
					expressionWords[j+1] = true
					j++
				}
			case spec.fileFlags[name]:
				supplied = true
				if !hasValue {
					j++
				}
			case spec.valueFlags[name]:
				if !hasValue {
					j++
				}
			}
			continue
		}

		// A single-dash option may be a cluster such as -rn or carry an
		// attached value such as -e'/foo' or -A3.
		for k := 1; k < len(text); k++ {
			name := "-" + text[k:k+1]
			switch {
			case spec.expressionFlags[name]:
				supplied = true
				rest := text[k+1:]
				if rest != "" {
					expressionWords[j] = true
				} else if j+1 < len(args) {
					expressionWords[j+1] = true
					j++
				}
				k = len(text)
			case spec.fileFlags[name]:
				supplied = true
				if k+1 >= len(text) && j+1 < len(args) {
					j++
				}
				k = len(text)
			case spec.valueFlags[name]:
				if k+1 >= len(text) && j+1 < len(args) {
					j++
				}
				k = len(text)
			}
		}
	}

	if expressionWords[i] {
		return true
	}
	return !supplied && spec.positionalProgram && positionalIndex == i
}
