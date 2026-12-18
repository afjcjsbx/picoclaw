package shellguard

import "strings"

// scriptOperandTools are the text-processing commands whose program operand is
// not a file. sed and awk read the program from -e/--expression (or from the
// first operand) and the files to edit from the remaining operands.
var scriptOperandTools = map[string]bool{
	"sed":  true,
	"awk":  true,
	"gawk": true,
	"mawk": true,
	"nawk": true,
}

// scriptOperand reports whether args[i] is a program operand rather than a
// path. A sed or awk program may legitimately start with '/', as in
// `sed -i -e '/^\n*$/{$d;N;ba' file`, so treating it as an absolute path
// rejects a valid command. The script file passed to -f/--file stays a path and
// is checked normally.
func scriptOperand(args []word, i int) bool {
	if i <= 0 || len(args) == 0 || !scriptOperandTools[baseCommand(args[0].text)] {
		return false
	}

	seenOperand := false
	for j := 1; j < len(args); j++ {
		if args[j].dynamic {
			// A dynamic option or operand cannot be classified, so leave it to
			// the regular checks.
			return false
		}
		text := args[j].text
		switch {
		case text == "-e", text == "--expression", text == "--source":
			if j+1 == i {
				return true
			}
			// The program came from the flag, so there is no positional
			// program operand.
			seenOperand = true
			// Skip the program operand.
			j++
		case strings.HasPrefix(text, "--expression="), strings.HasPrefix(text, "--source="):
			if j == i {
				return true
			}
		case text == "-f", text == "--file":
			// The script file is a real path; skip it here so the regular
			// checks still see it.
			j++
		case strings.HasPrefix(text, "-") && text != "-":
			// Any other option.
		default:
			if !seenOperand {
				seenOperand = true
				if j == i {
					return true
				}
			}
		}
	}
	return false
}
