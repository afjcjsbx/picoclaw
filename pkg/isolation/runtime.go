package isolation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"

	"github.com/afjcjsbx/picoclaw/pkg"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// MountRule describes a source-to-target mount exposed inside the Linux
// isolation view.
type MountRule struct {
	Source string
	Target string
	Mode   string
}

// AccessRule describes the effective Windows-side access rule for a host path.
type AccessRule struct {
	Path string
	Mode string
}

// UserEnv contains the redirected per-instance user directories injected into
// isolated child processes.
type UserEnv struct {
	Home         string
	Tmp          string
	Config       string
	Cache        string
	State        string
	AppData      string
	LocalAppData string
}

var (
	isolationMu      sync.RWMutex
	currentIsolation = config.DefaultConfig().Isolation
	isolationGen     uint64

	// isolationFallbackActive is set when isolation setup failed and child
	// processes must run without isolation instead of failing their spawn.
	// Configure resets it so a new configuration can try isolation again.
	isolationFallbackActive bool

	// preflightCache memoizes the expensive Preflight work (instance dir
	// creation and expose-path validation) so it is not repeated for every
	// child process. It is invalidated whenever Configure changes the config.
	preflightMu    sync.Mutex
	preflightCache preflightResult
)

type preflightResult struct {
	done bool
	gen  uint64
	err  error
}

// Configure updates the process-wide isolation state used by subsequent child
// process launches.
func Configure(cfg *config.Config) {
	isolationMu.Lock()
	defer isolationMu.Unlock()
	if cfg == nil {
		defaults := config.DefaultConfig()
		currentIsolation = defaults.Isolation
	} else {
		currentIsolation = cfg.Isolation
	}
	isolationFallbackActive = false
	isolationGen++
}

func configuredIsolation() config.IsolationConfig {
	isolationMu.RLock()
	defer isolationMu.RUnlock()
	return currentIsolation
}

func fallbackActive() bool {
	isolationMu.RLock()
	defer isolationMu.RUnlock()
	return isolationFallbackActive
}

// CurrentConfig returns the currently active isolation settings. When
// isolation fell back to unisolated execution after an error, Enabled is false
// so call sites that inspect the config (environment filtering, probes, prompt
// boundaries) stay consistent with what child processes actually get.
func CurrentConfig() config.IsolationConfig {
	isolationMu.RLock()
	defer isolationMu.RUnlock()
	cfg := currentIsolation
	if isolationFallbackActive {
		cfg.Enabled = false
	}
	return cfg
}

// triggerIsolationFallback disables isolation for the rest of the current
// configuration generation and logs the error once. Child processes then run
// without isolation rather than failing to start.
func triggerIsolationFallback(stage string, err error) {
	if err == nil {
		return
	}
	isolationMu.Lock()
	if isolationFallbackActive {
		isolationMu.Unlock()
		return
	}
	isolationFallbackActive = true
	isolationMu.Unlock()

	logger.WarnCF("isolation", "subprocess isolation failed; falling back to running child processes without isolation",
		map[string]any{
			"stage":    stage,
			"error":    err.Error(),
			"fallback": "isolation disabled for this process until the configuration is reloaded",
			"risk":     "child processes run without subprocess isolation and may access or modify more host files",
		})
}

// commandState captures the fields that isolation setup may mutate so a failed
// setup can restore the command and launch it unisolated.
type commandState struct {
	path        string
	args        []string
	env         []string
	dir         string
	sysProcAttr *syscall.SysProcAttr
}

func snapshotCommand(cmd *exec.Cmd) commandState {
	if cmd == nil {
		return commandState{}
	}
	state := commandState{
		path: cmd.Path,
		args: append([]string(nil), cmd.Args...),
		env:  cmd.Env,
		dir:  cmd.Dir,
	}
	if cmd.SysProcAttr != nil {
		attrCopy := *cmd.SysProcAttr
		state.sysProcAttr = &attrCopy
	}
	return state
}

func restoreCommand(cmd *exec.Cmd, state commandState) {
	if cmd == nil {
		return
	}
	cmd.Path = state.path
	cmd.Args = state.args
	cmd.Env = state.env
	cmd.Dir = state.dir
	cmd.SysProcAttr = state.sysProcAttr
}

// ResolveInstanceRoot resolves the instance root used to build the isolated
// filesystem and redirected user environment.
func ResolveInstanceRoot() (string, error) {
	root := filepath.Clean(config.GetHome())
	if root == "." {
		return "", fmt.Errorf("instance root resolved to current directory")
	}
	return root, nil
}

// PrepareInstanceRoot creates the directories required by the isolation runtime.
func PrepareInstanceRoot(root string) error {
	for _, dir := range InstanceDirs(root) {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("prepare instance dir %s: %w", dir, err)
		}
	}
	return nil
}

// InstanceDirs returns the directories that must exist under the instance root
// for isolation-aware child processes.
func InstanceDirs(root string) []string {
	dirs := []string{
		root,
		filepath.Join(root, "skills"),
		filepath.Join(root, "logs"),
		filepath.Join(root, "cache"),
		filepath.Join(root, "state"),
		filepath.Join(root, "runtime-user-env"),
		filepath.Join(root, "runtime-user-env", "home"),
		filepath.Join(root, "runtime-user-env", "tmp"),
		filepath.Join(root, "runtime-user-env", "config"),
		filepath.Join(root, "runtime-user-env", "cache"),
		filepath.Join(root, "runtime-user-env", "state"),
	}
	dirs = append(dirs, filepath.Join(root, pkg.WorkspaceName))
	if runtime.GOOS == "windows" {
		dirs = append(dirs,
			filepath.Join(root, "runtime-user-env", "AppData", "Roaming"),
			filepath.Join(root, "runtime-user-env", "AppData", "Local"),
		)
	}
	return dirs
}

// ResolveUserEnv derives the redirected user directories rooted under the
// instance runtime area.
func ResolveUserEnv(root string) UserEnv {
	base := filepath.Join(root, "runtime-user-env")
	return UserEnv{
		Home:         filepath.Join(base, "home"),
		Tmp:          filepath.Join(base, "tmp"),
		Config:       filepath.Join(base, "config"),
		Cache:        filepath.Join(base, "cache"),
		State:        filepath.Join(base, "state"),
		AppData:      filepath.Join(base, "AppData", "Roaming"),
		LocalAppData: filepath.Join(base, "AppData", "Local"),
	}
}

// ApplyUserEnv rewrites the child process environment so home, temp, and
// platform-specific user-data directories point into the instance root.
func ApplyUserEnv(cmd *exec.Cmd, root string) {
	userEnv := ResolveUserEnv(root)
	envMap := make(map[string]string)
	for _, item := range cmd.Environ() {
		if idx := strings.IndexRune(item, '='); idx > 0 {
			envMap[item[:idx]] = item[idx+1:]
		}
	}

	if runtime.GOOS == "windows" {
		envMap["USERPROFILE"] = userEnv.Home
		envMap["HOME"] = userEnv.Home
		envMap["TEMP"] = userEnv.Tmp
		envMap["TMP"] = userEnv.Tmp
		envMap["APPDATA"] = userEnv.AppData
		envMap["LOCALAPPDATA"] = userEnv.LocalAppData
	} else {
		envMap["HOME"] = userEnv.Home
		envMap["TMPDIR"] = userEnv.Tmp
		envMap["XDG_CONFIG_HOME"] = userEnv.Config
		envMap["XDG_CACHE_HOME"] = userEnv.Cache
		envMap["XDG_STATE_HOME"] = userEnv.State
	}

	env := make([]string, 0, len(envMap))
	for k, v := range envMap {
		env = append(env, fmt.Sprintf("%s=%s", k, v))
	}
	cmd.Env = env
}

// ValidateExposePaths verifies the user-supplied path exposure rules before a
// child process is started.
func ValidateExposePaths(items []config.ExposePath) error {
	seen := map[string]struct{}{}
	for _, item := range items {
		if item.Source == "" {
			return fmt.Errorf("source is required")
		}
		if item.Mode != "ro" && item.Mode != "rw" {
			return fmt.Errorf("invalid expose_paths mode: %s", item.Mode)
		}

		source := filepath.Clean(item.Source)
		target := item.Target
		if target == "" {
			target = source
		}
		target = filepath.Clean(target)

		if !filepath.IsAbs(source) || !filepath.IsAbs(target) {
			return fmt.Errorf("source and target must be absolute paths")
		}
		if _, ok := seen[target]; ok {
			return fmt.Errorf("duplicate expose_path target: %s", target)
		}
		seen[target] = struct{}{}
	}
	return nil
}

// NormalizeExposePath fills implicit defaults and cleans path values so merge
// and validation logic can work with canonical paths.
func NormalizeExposePath(item config.ExposePath) config.ExposePath {
	source := filepath.Clean(item.Source)
	target := item.Target
	if target == "" {
		target = source
	}
	return config.ExposePath{
		Source: source,
		Target: filepath.Clean(target),
		Mode:   item.Mode,
	}
}

// DefaultExposePaths returns the minimum built-in host paths required for the
// current platform to run isolated child processes.
//
// On Linux, only narrow instance-root subdirectories are mounted by default
// (workspace rw, runtime-user-env rw, skills ro) so config.json and other
// internal files are not reachable from the sandbox. An operator can still
// re-expose the full instance root by adding an expose_paths rule whose target
// equals the root path; that rule is merged in by MergeExposePaths and
// overrides the default narrow view.
func DefaultExposePaths(root string) []config.ExposePath {
	if runtime.GOOS == "linux" {
		items := defaultLinuxInstanceExposePaths(root)
		return append(items, defaultLinuxSystemExposePaths()...)
	}
	return []config.ExposePath{{
		Source: root,
		Target: root,
		Mode:   "rw",
	}}
}

func defaultLinuxSystemExposePaths() []config.ExposePath {
	return existingExposePaths([]config.ExposePath{
		{Source: "/usr", Target: "/usr", Mode: "ro"},
		{Source: "/bin", Target: "/bin", Mode: "ro"},
		{Source: "/lib", Target: "/lib", Mode: "ro"},
		{Source: "/lib64", Target: "/lib64", Mode: "ro"},
		{Source: "/etc/resolv.conf", Target: "/etc/resolv.conf", Mode: "ro"},
		{Source: "/etc/hosts", Target: "/etc/hosts", Mode: "ro"},
		{Source: "/etc/nsswitch.conf", Target: "/etc/nsswitch.conf", Mode: "ro"},
		{Source: "/etc/passwd", Target: "/etc/passwd", Mode: "ro"},
		{Source: "/etc/group", Target: "/etc/group", Mode: "ro"},
		{Source: "/etc/ssl", Target: "/etc/ssl", Mode: "ro"},
		{Source: "/etc/pki", Target: "/etc/pki", Mode: "ro"},
		{Source: "/etc/ca-certificates", Target: "/etc/ca-certificates", Mode: "ro"},
		{Source: "/usr/share/ca-certificates", Target: "/usr/share/ca-certificates", Mode: "ro"},
		{Source: "/usr/local/share/ca-certificates", Target: "/usr/local/share/ca-certificates", Mode: "ro"},
		{Source: "/etc/alternatives", Target: "/etc/alternatives", Mode: "ro"},
		{Source: "/usr/share/zoneinfo", Target: "/usr/share/zoneinfo", Mode: "ro"},
		{Source: "/etc/localtime", Target: "/etc/localtime", Mode: "ro"},
	})
}

// existingExposePaths keeps only the builtin host paths that exist on the
// current machine so Linux isolation does not fail on distro-specific paths.
func existingExposePaths(items []config.ExposePath) []config.ExposePath {
	filtered := make([]config.ExposePath, 0, len(items))
	for _, item := range items {
		if _, err := os.Stat(item.Source); err == nil {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// MergeExposePaths merges built-in rules with user overrides. Rules are keyed
// by target path so later entries replace earlier ones for the same target.
func MergeExposePaths(defaults []config.ExposePath, overrides []config.ExposePath) []config.ExposePath {
	merged := make([]config.ExposePath, 0, len(defaults)+len(overrides))
	indexByTarget := make(map[string]int, len(defaults)+len(overrides))
	appendOrReplace := func(item config.ExposePath) {
		normalized := NormalizeExposePath(item)
		if idx, ok := indexByTarget[normalized.Target]; ok {
			merged[idx] = normalized
			return
		}
		indexByTarget[normalized.Target] = len(merged)
		merged = append(merged, normalized)
	}
	for _, item := range defaults {
		appendOrReplace(item)
	}
	for _, item := range overrides {
		appendOrReplace(item)
	}
	return merged
}

// BuildLinuxMountPlan converts the merged expose-path configuration into the
// mount rules consumed by the Linux bubblewrap backend.
//
// The default Linux instance-root paths (workspace, runtime-user-env, skills)
// are filtered to only those that exist on disk: PrepareInstanceRoot creates
// them during Preflight, so they will be present by the time a child is
// launched. User-supplied overrides are passed through unchanged; bwrap will
// surface a stat error for any override whose source does not exist.
func BuildLinuxMountPlan(root string, overrides []config.ExposePath) []MountRule {
	defaults := existingExposePaths(DefaultExposePaths(root))
	merged := MergeExposePaths(defaults, overrides)
	plan := make([]MountRule, 0, len(merged))
	for _, item := range merged {
		plan = append(plan, MountRule{Source: item.Source, Target: item.Target, Mode: item.Mode})
	}
	return plan
}

// appendLinuxCommandMountRules exposes an executable to the bubblewrap sandbox.
// It always mounts the parent directory so the command path exists in the new
// root. A symlink path itself is not mounted: bubblewrap 0.10 refuses to bind
// over a symlink destination ("Can't mount on symlink destination"), so the
// link is made visible through its parent and the resolved target is mounted
// instead when it lives outside that parent.
func appendLinuxCommandMountRules(plan []MountRule, resolvedPath string) []MountRule {
	if !isSymlinkPath(resolvedPath) {
		plan = ensureLinuxMountRule(plan, resolvedPath, resolvedPath, "ro")
	}
	plan = ensureLinuxMountRule(plan, filepath.Dir(resolvedPath), filepath.Dir(resolvedPath), "ro")

	resolved, err := filepath.EvalSymlinks(resolvedPath)
	if err != nil || resolved == resolvedPath {
		return plan
	}
	if !isSymlinkPath(resolved) {
		plan = ensureLinuxMountRule(plan, resolved, resolved, "ro")
	}
	return ensureLinuxMountRule(plan, filepath.Dir(resolved), filepath.Dir(resolved), "ro")
}

func isSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// ensureLinuxMountRule appends a mount rule unless another rule already owns
// the same target path.
func ensureLinuxMountRule(plan []MountRule, source, target, mode string) []MountRule {
	cleanSource := filepath.Clean(source)
	cleanTarget := filepath.Clean(target)
	for _, rule := range plan {
		if filepath.Clean(rule.Target) == cleanTarget {
			return plan
		}
	}
	return append(plan, MountRule{Source: cleanSource, Target: cleanTarget, Mode: mode})
}

// BuildWindowsAccessRules derives the host-path access policy used by the
// Windows restricted-token backend.
func BuildWindowsAccessRules(root string, overrides []config.ExposePath) []AccessRule {
	merged := MergeExposePaths(nil, overrides)
	rules := make([]AccessRule, 0, len(merged)+1)
	rules = append(rules, AccessRule{Path: root, Mode: "rw"})
	for _, item := range merged {
		rules = append(rules, AccessRule{Path: item.Source, Mode: item.Mode})
	}
	return rules
}

func validateWindowsExposePaths(items []config.ExposePath) error {
	if len(items) == 0 {
		return nil
	}
	return fmt.Errorf("windows isolation does not yet support expose_paths filesystem rules")
}

func validateDarwinExposePaths(items []config.ExposePath, root string) error {
	for _, item := range items {
		path := NormalizeExposePath(item)
		if path.Source != path.Target {
			return fmt.Errorf(
				"macOS Seatbelt does not support expose_paths remapping: %s -> %s",
				path.Source,
				path.Target,
			)
		}
		if path.Mode == "ro" && boundaryPathWithin(root, path.Target) {
			return fmt.Errorf(
				"macOS Seatbelt cannot enforce read-only expose_paths under the instance root %s: %s; "+
					"the instance root is always writable",
				root,
				path.Target,
			)
		}
	}
	return nil
}

// IsSupported reports whether the current platform has an implemented isolation
// backend.
func IsSupported() bool {
	return isSupportedOn(runtime.GOOS)
}

func isSupportedOn(goos string) bool {
	switch goos {
	case "linux", "windows", "darwin":
		return true
	default:
		return false
	}
}

// preflightCached runs preflight at most once per configuration generation.
// Failures are cached too: if isolation cannot be prepared, it will not become
// possible later in the same process without a Configure call.
func preflightCached() error {
	isolationMu.RLock()
	gen := isolationGen
	isolation := currentIsolation
	isolationMu.RUnlock()

	preflightMu.Lock()
	defer preflightMu.Unlock()
	if preflightCache.done && preflightCache.gen == gen {
		return preflightCache.err
	}
	err := preflight(isolation)
	preflightCache = preflightResult{done: true, gen: gen, err: err}
	return err
}

func preflight(isolation config.IsolationConfig) error {
	if !isolation.Enabled {
		return nil
	}
	if !IsSupported() {
		return fmt.Errorf("subprocess isolation is not supported on %s", runtime.GOOS)
	}
	root, err := ResolveInstanceRoot()
	if err != nil {
		return err
	}
	if err := PrepareInstanceRoot(root); err != nil {
		return err
	}
	if err := ValidateExposePaths(isolation.ExposePaths); err != nil {
		return err
	}
	if runtime.GOOS == "linux" {
		for _, rule := range BuildLinuxMountPlan(root, isolation.ExposePaths) {
			if rule.Source == "" || rule.Target == "" {
				return fmt.Errorf("invalid linux mount rule")
			}
		}
	}
	if runtime.GOOS == "windows" {
		if isolation.BlockNetwork {
			return fmt.Errorf("isolation.block_network is not supported on windows: " +
				"the Windows backend does not implement network namespace isolation")
		}
		if err := validateWindowsExposePaths(isolation.ExposePaths); err != nil {
			return err
		}
		for _, rule := range BuildWindowsAccessRules(root, isolation.ExposePaths) {
			if rule.Path == "" {
				return fmt.Errorf("invalid windows access rule")
			}
		}
	}
	if runtime.GOOS == "darwin" {
		if isolation.BlockNetwork {
			return fmt.Errorf("isolation.block_network is not supported on darwin: " +
				"macOS Seatbelt does not implement network namespace isolation")
		}
		if err := validateDarwinExposePaths(isolation.ExposePaths, root); err != nil {
			return err
		}
	}
	return nil
}

// Start prepares isolation for the command, starts it, and applies any
// post-start platform hooks required by the active backend. If isolation setup
// fails, the command is started without isolation and a warning is logged.
func Start(cmd *exec.Cmd) error {
	state := snapshotCommand(cmd)
	applied := prepareCommand(cmd)
	if err := cmd.Start(); err != nil {
		cleanupPendingPlatformResources(cmd)
		if !applied {
			return err
		}
		triggerIsolationFallback("start", err)
		restoreCommand(cmd, state)
		if retryErr := cmd.Start(); retryErr != nil {
			return retryErr
		}
		return nil
	}
	if !applied {
		return nil
	}
	isolation := configuredIsolation()
	root, err := ResolveInstanceRoot()
	if err != nil {
		return retryUnisolatedAfterPostStart(cmd, state, err)
	}
	if err := postStartPlatformIsolation(cmd, isolation, root); err != nil {
		return retryUnisolatedAfterPostStart(cmd, state, err)
	}
	return nil
}

// retryUnisolatedAfterPostStart kills a started isolated child when the
// post-start hook fails and restarts the original command without isolation.
func retryUnisolatedAfterPostStart(cmd *exec.Cmd, state commandState, cause error) error {
	terminateStartedCommand(cmd)
	triggerIsolationFallback("post-start", cause)
	restoreCommand(cmd, state)
	// Reset process state so the same exec.Cmd can be started again after the
	// aborted isolated attempt.
	cmd.Process = nil
	cmd.ProcessState = nil
	if err := cmd.Start(); err != nil {
		return err
	}
	return nil
}

// Run is the Start-and-Wait helper that keeps the same isolation behavior as
// Start while returning the command's final exit status.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	return cmd.Wait()
}

func terminateStartedCommand(cmd *exec.Cmd) {
	cleanupPendingPlatformResources(cmd)
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// prepareCommand mutates the command in-place so it inherits the configured
// isolated environment. It reports whether isolation was applied. On any
// isolation setup error it restores the command, switches the process to the
// unisolated fallback, and returns false.
func prepareCommand(cmd *exec.Cmd) bool {
	if cmd == nil {
		return false
	}
	isolation := configuredIsolation()
	if !isolation.Enabled || fallbackActive() {
		return false
	}
	state := snapshotCommand(cmd)
	if err := preflightCached(); err != nil {
		triggerIsolationFallback("preflight", err)
		restoreCommand(cmd, state)
		return false
	}
	root, err := ResolveInstanceRoot()
	if err != nil {
		triggerIsolationFallback("preflight", err)
		restoreCommand(cmd, state)
		return false
	}
	ApplyUserEnv(cmd, root)
	if err := applyPlatformIsolation(cmd, isolation, root); err != nil {
		cleanupPendingPlatformResources(cmd)
		triggerIsolationFallback("apply", err)
		restoreCommand(cmd, state)
		return false
	}
	return true
}

// PrepareCommand mutates the command in-place so it inherits the configured
// isolated environment before being started by the caller. Isolation setup
// errors trigger the unisolated fallback and are logged instead of returned.
func PrepareCommand(cmd *exec.Cmd) error {
	prepareCommand(cmd)
	return nil
}
