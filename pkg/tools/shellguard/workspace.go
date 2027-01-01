package shellguard

import (
	"errors"
	"path/filepath"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// protectedPathReason is the only workspace-policy error protected-only mode
// is allowed to surface: the path is a protected trash location, which stays
// forbidden even when workspace containment is disabled.
const protectedPathReason = "path targets protected workspace trash"

// WorkspacePolicy describes the static context used to decide whether a
// command can reach outside the workspace.
type WorkspacePolicy struct {
	// Cwd is the absolute, symlink-resolved directory the command starts in.
	Cwd string
	// Home is the absolute home directory used for ~ and $HOME expansion.
	// An empty value makes those expansions unresolvable and therefore
	// blocked.
	Home string
	// CDPath reports that the child shell inherits a non-empty CDPATH, so a
	// relative cd target may resolve outside the current directory.
	CDPath bool
	// CwdChanged reports that the shell has already changed directory before
	// the script is inspected, so bare relative operands can be symlinks under
	// a directory other than Cwd.
	CwdChanged bool
	// AllowPath reports whether an absolute path is inside the workspace or
	// covered by an operator allowlist. It is responsible for resolving
	// symlinks; the workspace check only joins and cleans paths.
	AllowPath func(string) bool
	// ProtectedPath reports whether an absolute path is denied even when it is
	// inside the workspace or covered by AllowPath. It is checked before
	// AllowPath and is enforced regardless of workspace restriction.
	ProtectedPath func(string) bool
	// ProtectedOnly disables workspace containment checks and only enforces
	// ProtectedPath. It is used when workspace restriction is off.
	ProtectedOnly bool
}

// WorkspaceError reports a command that cannot be proven to stay inside
// the workspace. It is deliberately separate from BlockedError: workspace
// restriction is an operator policy, not a risk threshold.
type WorkspaceError struct {
	Reason string
}

func (v *WorkspaceError) Error() string { return v.Reason }

func newWorkspaceError(reason string) *WorkspaceError {
	return &WorkspaceError{Reason: reason}
}

// normalizeWorkspace applies only the fixed rewrites a shell performs before
// parsing: backslash-newline continuations and ANSI-C quoting. It deliberately
// leaves $IFS alone, because replacing it inside a longer variable name such as
// $IFSPATH would corrupt the word and could hide a real path.
func normalizeWorkspace(command string) string {
	command = stripShellLineContinuations(command)
	return decodeANSICQuotes(command)
}

// CheckWorkspaceFile validates an already parsed command. The exec guard uses
// it to share one parse with the risk classifier. Commands that contain fixed
// shell rewrites are re-parsed after normalizeWorkspace, because those rewrites
// can change word boundaries and the shared file reflects the written form.
//
// It rejects constructs that the byte-level absolute-path check cannot see:
// tilde and $HOME expansion in path position, parent-directory traversal,
// dynamic redirection targets, and directory changes through cd, pushd, popd
// and env -C. It is a static, best-effort guard, not an OS sandbox. Commands
// whose paths cannot be resolved statically are rejected only in path
// position; arbitrary child processes and file contents are outside its reach.
// OS-level isolation remains the only hard boundary.
func CheckWorkspaceFile(command string, file *syntax.File, policy WorkspacePolicy) error {
	if file == nil {
		return newWorkspaceError("command could not be parsed for workspace validation")
	}
	if normalized := normalizeWorkspace(command); normalized != command {
		return checkWorkspaceText(normalized, policy, 0)
	}
	return checkWorkspaceFile(file, policy, 0)
}

// CheckProtectedPathsFile validates only ProtectedPath denials without
// enforcing workspace containment. Commands that cannot be parsed are allowed:
// the text-level hardline guard still covers literal references.
func CheckProtectedPathsFile(command string, file *syntax.File, policy WorkspacePolicy) error {
	if file == nil {
		return nil
	}
	policy.ProtectedOnly = true
	var err error
	if normalized := normalizeWorkspace(command); normalized != command {
		normalizedFile, parseErr := Parse(normalized)
		if parseErr != nil {
			return protectedOnlyError(parseErr)
		}
		err = checkWorkspaceFile(normalizedFile, policy, 0)
	} else {
		err = checkWorkspaceFile(file, policy, 0)
	}
	return protectedOnlyError(err)
}

// protectedOnlyError filters checkWorkspaceFile errors down to protected-path
// denials. Other workspace errors (for example a punctuation-only token that
// trims to an empty path) belong to workspace containment and must never turn
// into false positives when workspace restriction is disabled.
func protectedOnlyError(err error) error {
	if err == nil {
		return nil
	}
	var wsErr *WorkspaceError
	if errors.As(err, &wsErr) && wsErr.Reason == protectedPathReason {
		return err
	}
	return nil
}

// checkWorkspaceScript parses command and applies the workspace policy. The
// fixed shell rewrites run before parsing, including for scripts reached
// through sh -c, eval and heredocs.
func checkWorkspaceScript(command string, policy WorkspacePolicy, depth int) error {
	return checkWorkspaceText(normalizeWorkspace(command), policy, depth)
}

func checkWorkspaceText(command string, policy WorkspacePolicy, depth int) error {
	if depth > maxShellNesting {
		return newWorkspaceError("shell nesting limit exceeded")
	}

	file, err := Parse(command)
	if err != nil {
		if policy.ProtectedOnly {
			return nil
		}
		// Block scripts this parser cannot inspect rather than leaving a
		// parser-differential gap. The exec shell does not run syntax it
		// rejects either, so legitimate commands are unaffected.
		return newWorkspaceError("command could not be parsed for workspace validation")
	}
	return checkWorkspaceFile(file, policy, depth)
}

func checkWorkspaceFile(file *syntax.File, policy WorkspacePolicy, depth int) error {
	state := workspaceState{
		policy:     policy,
		cwdChanged: policy.CwdChanged,
	}
	if policy.Cwd != "" {
		state.cwds = []string{policy.Cwd}
	}
	var violation error
	syntax.Walk(file, func(node syntax.Node) bool {
		if violation != nil {
			return false
		}
		stmt, ok := node.(*syntax.Stmt)
		if !ok {
			return true
		}
		violation = state.checkStmt(stmt, depth)
		return violation == nil
	})
	return violation
}

type workspaceState struct {
	policy WorkspacePolicy
	// cwds lists every working directory the command may have entered, in
	// source order. Every cd/pushd target is validated before it is added, so
	// the list only contains directories inside the workspace boundary.
	// Relative path operands are checked against all of them: the shell's
	// effective cwd is one of these, and a path that escapes from any of them
	// cannot be trusted.
	cwds []string
	// cwdChanged is set when the shell has changed directory, including a
	// change carried in from an enclosing script.
	cwdChanged bool
}

// nestedPolicy carries the effective working directory into scripts that run
// in the same environment (sh -c, heredocs and wrapper commands). Path
// environment assignments are rejected, so HOME and CDPATH stay at the values
// the policy was built with.
func (s *workspaceState) nestedPolicy() WorkspacePolicy {
	policy := s.policy
	policy.Cwd = s.currentCwd()
	policy.CwdChanged = s.hasCwdCandidates()
	return policy
}

func (s *workspaceState) hasCwdCandidates() bool {
	return s.cwdChanged || len(s.cwds) > 1
}

func (s *workspaceState) currentCwd() string {
	if len(s.cwds) == 0 {
		return s.policy.Cwd
	}
	return s.cwds[len(s.cwds)-1]
}

// addCwd records a directory the shell may have changed into. Deduplication
// keeps the candidate list small for commands that cd into the same place
// repeatedly.
func (s *workspaceState) addCwd(cwd string) {
	if cwd == "" {
		return
	}
	s.cwdChanged = true
	for _, existing := range s.cwds {
		if existing == cwd {
			return
		}
	}
	s.cwds = append(s.cwds, cwd)
}

// resolveCwd applies a validated, literal directory target to the current
// effective cwd. Symlinks are not resolved here: the target already passed the
// AllowPath check, and keeping the lexical path preserves relative access
// through a workspace-internal symlink.
func (s *workspaceState) resolveCwd(target string) string {
	if filepath.IsAbs(target) {
		return filepath.Clean(target)
	}
	base := s.currentCwd()
	if base == "" {
		return filepath.Clean(target)
	}
	return filepath.Clean(filepath.Join(base, target))
}

// expander resolves ~, $HOME and $PWD to the values the command would see.
func (s *workspaceState) expander() *wordExpander {
	return &wordExpander{home: s.policy.Home, cwd: s.currentCwd()}
}

func (s *workspaceState) expandWord(w *syntax.Word, assignment bool) word {
	return buildWord(w, s.expander(), assignment)
}

func (s *workspaceState) checkStmt(stmt *syntax.Stmt, depth int) error {
	if err := s.checkRedirects(stmt.Redirs); err != nil {
		return err
	}

	switch cmd := stmt.Cmd.(type) {
	case *syntax.CallExpr:
		return s.checkCall(cmd, stmt.Redirs, depth)
	case *syntax.DeclClause:
		for _, assign := range cmd.Args {
			if err := s.checkAssignment(assign); err != nil {
				return err
			}
		}
	case *syntax.TestClause:
		return s.checkTestExpr(cmd.X)
	case *syntax.ForClause:
		switch loop := cmd.Loop.(type) {
		case *syntax.WordIter:
			for _, item := range loop.Items {
				if err := s.checkWord(s.expandWord(item, false), false); err != nil {
					return err
				}
			}
		case *syntax.CStyleLoop:
			for _, expr := range []syntax.ArithmExpr{loop.Init, loop.Cond, loop.Post} {
				if err := s.checkArithmExpr(expr); err != nil {
					return err
				}
			}
		}
	case *syntax.ArithmCmd:
		if err := s.checkArithmExpr(cmd.X); err != nil {
			return err
		}
	}
	return nil
}

// checkArithmExpr applies the workspace word checks to the words of an
// arithmetic expression. It does not recurse into command substitutions:
// their Stmt nodes are visited by the main syntax.Walk.
func (s *workspaceState) checkArithmExpr(expr syntax.ArithmExpr) error {
	if expr == nil {
		return nil
	}
	var violation error
	syntax.Walk(expr, func(node syntax.Node) bool {
		if violation != nil {
			return false
		}
		switch n := node.(type) {
		case *syntax.Stmt:
			return false
		case *syntax.Word:
			violation = s.checkWord(s.expandWord(n, false), false)
			return violation == nil
		case *syntax.BinaryArithm:
			if isArithAssignOperator(n.Op) && !s.policy.ProtectedOnly && isPathEnvTarget(n.X) {
				violation = newWorkspaceError(
					"path environment override cannot be validated under workspace restriction",
				)
				return false
			}
		}
		return true
	})
	return violation
}

func isArithAssignOperator(op syntax.BinAritOperator) bool {
	switch op {
	case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn,
		syntax.QuoAssgn, syntax.RemAssgn, syntax.PowAssgn,
		syntax.AndAssgn, syntax.OrAssgn, syntax.XorAssgn,
		syntax.ShlAssgn, syntax.ShrAssgn,
		syntax.AndBoolAssgn, syntax.OrBoolAssgn, syntax.XorBoolAssgn:
		return true
	}
	return false
}

func isPathEnvTarget(expr syntax.ArithmExpr) bool {
	target, ok := expr.(*syntax.Word)
	if !ok || len(target.Parts) != 1 {
		return false
	}
	lit, ok := target.Parts[0].(*syntax.Lit)
	return ok && isPathEnvName(lit.Value)
}

func (s *workspaceState) checkTestExpr(expr syntax.TestExpr) error {
	switch x := expr.(type) {
	case *syntax.Word:
		return s.checkWord(s.expandWord(x, false), false)
	case *syntax.BinaryTest:
		if err := s.checkTestExpr(x.X); err != nil {
			return err
		}
		return s.checkTestExpr(x.Y)
	case *syntax.UnaryTest:
		return s.checkTestExpr(x.X)
	case *syntax.ParenTest:
		return s.checkTestExpr(x.X)
	}
	return nil
}

func (s *workspaceState) checkCall(
	call *syntax.CallExpr,
	redirs []*syntax.Redirect,
	depth int,
) error {
	for _, assign := range call.Assigns {
		if err := s.checkAssignment(assign); err != nil {
			return err
		}
	}

	args := make([]word, len(call.Args))
	for i, arg := range call.Args {
		args[i] = s.expandWord(arg, false)
	}

	skipOperand := scriptOperands(args)
	for i, arg := range args {
		// A sed/awk program or grep/ripgrep pattern is not a path, even when
		// it starts with '/'.
		if i < len(skipOperand) && skipOperand[i] {
			continue
		}
		if err := s.checkWord(arg, false); err != nil {
			return err
		}
	}
	return s.checkSimple(args, redirs, depth, true)
}

// checkSimple validates the surface of one simple command exactly once and then
// inspects the scripts or commands it launches. Keeping the surface checks here
// avoids running them twice when checkNested recurses through wrappers.
func (s *workspaceState) checkSimple(
	args []word,
	redirs []*syntax.Redirect,
	depth int,
	track bool,
) error {
	if depth > maxShellNesting {
		return newWorkspaceError("shell nesting limit exceeded")
	}
	if len(args) == 0 {
		return nil
	}
	if err := s.checkUnset(args); err != nil {
		return err
	}
	// Surface flags are checked even when the command name is dynamic: a
	// command such as `$CMD -C ..` must still not point outside the workspace.
	if err := s.checkPathFlags(args); err != nil {
		return err
	}
	if err := s.checkSymlinkSource(args); err != nil {
		return err
	}
	if err := s.checkDirChange(args, track); err != nil {
		return err
	}
	return s.checkNested(args, redirs, depth)
}

// checkUnset rejects unsetting the variables the path guard relies on. The
// shell would otherwise be free to change the value without this pass seeing
// it, and the child environment is shared with nested scripts.
func (s *workspaceState) checkUnset(args []word) error {
	if len(args) == 0 || baseCommand(args[0].text) != "unset" || s.policy.ProtectedOnly {
		return nil
	}
	for _, arg := range args[1:] {
		if arg.dynamic || isPathEnvName(arg.text) {
			return newWorkspaceError("path environment override cannot be validated under workspace restriction")
		}
	}
	return nil
}

func (s *workspaceState) checkAssignment(assign *syntax.Assign) error {
	if assign == nil {
		return nil
	}
	if assign.Name != nil && isPathEnvName(assign.Name.Value) && !s.policy.ProtectedOnly {
		return newWorkspaceError("path environment override cannot be validated under workspace restriction")
	}
	if assign.Array != nil {
		for _, elem := range assign.Array.Elems {
			if elem == nil || elem.Value == nil {
				continue
			}
			if err := s.checkWord(s.expandWord(elem.Value, true), false); err != nil {
				return err
			}
		}
	}
	if assign.Value == nil {
		return nil
	}
	value := s.expandWord(assign.Value, true)
	if value.homePath {
		return s.checkWord(value, false)
	}
	return nil
}

func isPathEnvName(name string) bool {
	switch name {
	case "HOME", "PWD", "OLDPWD", "CDPATH":
		return true
	}
	return false
}

func (s *workspaceState) checkRedirects(redirs []*syntax.Redirect) error {
	for _, redir := range redirs {
		if redir == nil || redir.Word == nil {
			continue
		}
		switch redir.Op {
		case syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc, syntax.DplIn, syntax.DplOut:
			continue
		}
		// Process substitution is a command, not a path; the inner command is
		// visited by syntax.Walk.
		if len(redir.Word.Parts) == 1 {
			if _, ok := redir.Word.Parts[0].(*syntax.ProcSubst); ok {
				continue
			}
		}
		if err := s.checkWord(s.expandWord(redir.Word, false), true); err != nil {
			return err
		}
	}
	return nil
}

func (s *workspaceState) checkWord(w word, pathPosition bool) error {
	if w.homePath {
		if w.dynamic || w.text == "" {
			if s.policy.ProtectedOnly {
				return nil
			}
			return newWorkspaceError("path outside working dir")
		}
		return s.checkPath(w.text)
	}
	if w.dynamic {
		if pathPosition && !s.policy.ProtectedOnly {
			return newWorkspaceError("dynamic path cannot be validated under workspace restriction")
		}
		return nil
	}
	if w.text == "" {
		return nil
	}
	if pathPosition {
		if !s.policy.ProtectedOnly && !isWorkspaceURL(w.text) && hasParentComponent(w.text) {
			return newWorkspaceError("path traversal detected")
		}
		return s.checkPath(w.text)
	}
	if filepath.IsAbs(w.text) {
		return s.checkPath(w.text)
	}
	// Relative operands are only visible to the byte-level guard when they
	// contain a slash. After a cd they must also be resolved against the new
	// directory, not only against the workspace root.
	if value, ok := relativePathCandidate(w.text); ok {
		return s.checkPath(value)
	}
	// A bare operand can still be a symlink under the new directory, for
	// example `cd sub; cat secret` with sub/secret pointing outside. Once the
	// shell has changed directory, treat plain non-flag operands as candidate
	// paths. Nonexistent names resolve to their existing inside ancestor and
	// remain harmless.
	if s.hasCwdCandidates() && plainPathOperand(w.text) {
		return s.checkPath(w.text)
	}
	if s.policy.ProtectedPath != nil && !strings.HasPrefix(w.text, "-") && !isAssignment(w.text) {
		cwds := s.cwds
		if len(cwds) == 0 && s.policy.Cwd != "" {
			cwds = []string{s.policy.Cwd}
		}
		for _, cwd := range cwds {
			if cwd == "" {
				continue
			}
			if abs, err := filepath.Abs(filepath.Join(cwd, w.text)); err == nil &&
				s.policy.ProtectedPath(abs) {
				return newWorkspaceError("path targets protected workspace trash")
			}
		}
	}
	return nil
}

func plainPathOperand(text string) bool {
	if text == "" || strings.HasPrefix(text, "-") || isAssignment(text) {
		return false
	}
	return !strings.ContainsAny(text, "*?[")
}

// relativePathCandidate extracts the path-shaped value of an operand. It
// ignores bare words, flags and assignments, which keeps grep patterns and
// option values from being treated as filesystem paths.
func relativePathCandidate(text string) (string, bool) {
	if text == "" || isWorkspaceURL(text) {
		return "", false
	}
	value := text
	if strings.HasPrefix(value, "-") {
		eq := strings.IndexByte(value, '=')
		if eq < 0 {
			// A single-dash option can carry an attached path, as in
			// cc -I/etc or echo -isystem/usr/include.
			slash := strings.IndexAny(value, `/\`)
			if slash <= 0 {
				return "", false
			}
			value = value[slash:]
		} else {
			value = value[eq+1:]
			if value == "" || isWorkspaceURL(value) {
				return "", false
			}
		}
	}
	if strings.ContainsAny(value, `/\`) {
		return value, true
	}
	return "", false
}

// checkPath validates a path against every directory the command may have
// changed into. A path that escapes from any candidate cwd is rejected.
func (s *workspaceState) checkPath(path string) error {
	if isFileURL(path) {
		if s.policy.ProtectedOnly {
			return nil
		}
		return newWorkspaceError("file URL cannot be validated under workspace restriction")
	}
	if isWorkspaceURL(path) {
		return nil
	}
	// Shell syntax such as `2>/dev/null;` or `>/dev/null]` can leave trailing
	// punctuation attached to the path token. The byte-level guard already
	// trims it; keep the same behavior here so harmless pseudo-devices stay
	// usable.
	path = strings.TrimRight(path, ",)]}:")
	if path == "" {
		if s.policy.ProtectedOnly {
			return nil
		}
		return newWorkspaceError("path outside working dir")
	}
	if filepath.IsAbs(path) {
		return s.checkPathFrom(path, "")
	}
	if len(s.cwds) == 0 {
		return s.checkPathFrom(path, s.policy.Cwd)
	}
	for _, cwd := range s.cwds {
		if err := s.checkPathFrom(path, cwd); err != nil {
			return err
		}
	}
	return nil
}

// checkPathFrom resolves an already cleaned, non-empty path against cwd.
func (s *workspaceState) checkPathFrom(path, cwd string) error {
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		if s.policy.ProtectedOnly {
			return nil
		}
		return newWorkspaceError("path outside working dir")
	}
	if s.policy.ProtectedPath != nil && s.policy.ProtectedPath(absolute) {
		return newWorkspaceError(protectedPathReason)
	}
	if s.policy.ProtectedOnly {
		return nil
	}
	if s.policy.AllowPath == nil || !s.policy.AllowPath(absolute) {
		return newWorkspaceError("path outside working dir")
	}
	return nil
}

func hasParentComponent(path string) bool {
	for _, component := range strings.FieldsFunc(path, func(r rune) bool {
		return r == '/' || r == '\\'
	}) {
		if component == ".." {
			return true
		}
	}
	return false
}

func isWorkspaceURL(text string) bool {
	lower := strings.ToLower(text)
	for _, scheme := range []string{
		"http://", "https://", "ftp://", "ftps://", "sftp://", "ssh://", "git://",
	} {
		if strings.HasPrefix(lower, scheme) {
			return true
		}
	}
	return false
}

// isFileURL marks file: URIs as unresolvable. They point at the local
// filesystem, so exempting them like web URLs would let curl read outside the
// workspace; rejecting them keeps the static guard fail-closed.
func isFileURL(text string) bool {
	return strings.HasPrefix(strings.ToLower(text), "file:")
}
