package isolation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg"
	"github.com/afjcjsbx/picoclaw/pkg/config"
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
	at   time.Time
}

// preflightRetryAfter bounds how long a failed preflight is reused. Config
// errors recur until Configure changes them, but a Docker daemon that is not
// up yet (gateway started at login, daemon restarting) must be probed again
// instead of poisoning every later spawn.
const preflightRetryAfter = 5 * time.Second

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
	isolationGen++
}

// CurrentConfig returns the currently active isolation settings.
func CurrentConfig() config.IsolationConfig {
	isolationMu.RLock()
	defer isolationMu.RUnlock()
	return currentIsolation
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
		items := defaultInstanceExposePaths(root)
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
		plan = ensureMountRule(plan, resolvedPath, resolvedPath, "ro")
	}
	plan = ensureMountRule(plan, filepath.Dir(resolvedPath), filepath.Dir(resolvedPath), "ro")

	resolved, err := filepath.EvalSymlinks(resolvedPath)
	if err != nil || resolved == resolvedPath {
		return plan
	}
	if !isSymlinkPath(resolved) {
		plan = ensureMountRule(plan, resolved, resolved, "ro")
	}
	return ensureMountRule(plan, filepath.Dir(resolved), filepath.Dir(resolved), "ro")
}

func isSymlinkPath(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// ensureMountRule appends a mount rule unless another rule already owns
// the same target path.
func ensureMountRule(plan []MountRule, source, target, mode string) []MountRule {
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

func isSupportedOn(goos string) bool {
	switch goos {
	case "linux", "windows", "darwin":
		return true
	default:
		return false
	}
}

// preflightCached runs preflight at most once per configuration generation.
// Failures are cached only for preflightRetryAfter so spawns do not each pay
// for a failing probe, yet a recovered environment is picked up without a
// Configure call.
func preflightCached() error {
	isolationMu.RLock()
	gen := isolationGen
	isolation := currentIsolation
	isolationMu.RUnlock()

	preflightMu.Lock()
	defer preflightMu.Unlock()
	if preflightCache.done && preflightCache.gen == gen &&
		(preflightCache.err == nil || time.Since(preflightCache.at) < preflightRetryAfter) {
		return preflightCache.err
	}
	err := preflight(isolation)
	preflightCache = preflightResult{done: true, gen: gen, err: err, at: time.Now()}
	return err
}

// Preflight validates the configured isolation state and prepares the instance
// runtime directories before any child process is launched.
func Preflight() error {
	return preflight(CurrentConfig())
}

func preflight(isolation config.IsolationConfig) error {
	if !isolation.Enabled {
		return nil
	}
	backend := resolvedBackend(isolation)
	if err := validateBackend(isolation); err != nil {
		return err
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
	switch backend {
	case config.IsolationBackendDocker:
		return preflightDocker(isolation, root)
	case config.IsolationBackendBubblewrap:
		for _, rule := range BuildLinuxMountPlan(root, isolation.ExposePaths) {
			if rule.Source == "" || rule.Target == "" {
				return fmt.Errorf("invalid linux mount rule")
			}
		}
	case config.IsolationBackendWindows:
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
	case config.IsolationBackendSeatbelt:
		if isolation.BlockNetwork {
			return fmt.Errorf("isolation.block_network is not supported on darwin: " +
				"macOS Seatbelt does not implement network namespace isolation")
		}
		if err := validateDarwinExposePaths(isolation.ExposePaths, root); err != nil {
			return err
		}
	default:
		return fmt.Errorf("subprocess isolation backend %q is not supported on %s", backend, runtime.GOOS)
	}
	return nil
}

// Start prepares isolation for the command, starts it, and applies any
// post-start platform hooks required by the active backend. Callers must call
// Release(cmd) after the process exits to discard per-command bookkeeping.
func Start(cmd *exec.Cmd) error {
	return StartWithDockerImage(cmd, "")
}

// StartWithDockerImage is Start with an optional Docker image override for
// this command. An empty image uses isolation.docker.image; non-Docker
// backends ignore the override.
func StartWithDockerImage(cmd *exec.Cmd, dockerImage string) error {
	if err := prepareCommand(cmd, dockerImage); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		cleanupPendingPlatformResources(cmd)
		return err
	}
	isolation := CurrentConfig()
	root := ""
	if isolation.Enabled {
		var err error
		root, err = ResolveInstanceRoot()
		if err != nil {
			terminateStartedCommand(cmd)
			return err
		}
	}
	if err := postStartPlatformIsolation(cmd, isolation, root); err != nil {
		terminateStartedCommand(cmd)
		return err
	}
	return nil
}

// Run is the Start-and-Wait helper that keeps the same isolation behavior as
// Start while returning the command's final exit status. It releases the
// per-command bookkeeping automatically.
func Run(cmd *exec.Cmd) error {
	if err := StartWithDockerImage(cmd, ""); err != nil {
		return err
	}
	defer Release(cmd)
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

// PrepareCommand mutates the command in-place so it inherits the configured
// isolated environment before being started by the caller.
func PrepareCommand(cmd *exec.Cmd) error {
	return prepareCommand(cmd, "")
}

func prepareCommand(cmd *exec.Cmd, dockerImage string) error {
	isolation := CurrentConfig()
	if err := preflightCached(); err != nil {
		return err
	}
	if isolation.Enabled {
		root, err := ResolveInstanceRoot()
		if err != nil {
			return err
		}
		ApplyUserEnv(cmd, root)
		if dockerImage == "" {
			if err := applyPlatformIsolation(cmd, isolation, root); err != nil {
				return err
			}
		} else if err := applyPlatformIsolationWithImage(cmd, isolation, root, dockerImage); err != nil {
			return err
		}
	}
	return nil
}

// formatMountPlan reshapes the internal plan for structured logging.
func formatMountPlan(plan []MountRule) []map[string]string {
	formatted := make([]map[string]string, 0, len(plan))
	for _, rule := range plan {
		formatted = append(formatted, map[string]string{
			"source": rule.Source,
			"target": rule.Target,
			"mode":   rule.Mode,
		})
	}
	return formatted
}
