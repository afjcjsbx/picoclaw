package isolation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"
	"golang.org/x/term"

	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

const (
	dockerContainerLabel = "picoclaw.isolation"
	// dockerOwnerLabel records "<hostname>:<pid>" of the PicoClaw process that
	// started a container, so a later run can reap containers whose owner died.
	dockerOwnerLabel     = "picoclaw.isolation.owner"
	dockerCleanupTimeout = 5 * time.Second
	dockerInfoTimeout    = 15 * time.Second
	dockerPullTimeout    = 10 * time.Minute
)

// dockerContainerRef identifies a container for cleanup. host is the explicit
// docker daemon endpoint used to start it, so cleanup reaches the same daemon
// when the daemon is remote.
type dockerContainerRef struct {
	name string
	host string
}

var (
	dockerContainersByCmd sync.Map // *exec.Cmd -> dockerContainerRef
	dockerContainersByPID sync.Map // int -> dockerContainerRef
	dockerReapedHosts     sync.Map // daemon endpoint -> struct{}: orphans already reaped

	dockerImageMu     sync.Mutex // serializes pulls so concurrent spawns share one
	dockerImagesReady sync.Map   // daemon endpoint + image -> struct{}: image is present
)

// applyDockerIsolation rewrites the command so it runs inside a Docker
// container. The image provides the command and its runtime userland; the
// instance root, working directory and explicitly exposed paths are bind
// mounted at the same absolute paths so relative and absolute arguments keep
// their meaning. For a remote daemon, docker.remote_root maps the local
// instance-root path to the path shared with the daemon host.
func applyDockerIsolation(cmd *exec.Cmd, isolation config.IsolationConfig, root string) error {
	return applyDockerIsolationWithImage(cmd, isolation, root, "")
}

// applyDockerIsolationWithImage is applyDockerIsolation with an optional
// per-command image override (used by MCP stdio servers).
func applyDockerIsolationWithImage(
	cmd *exec.Cmd,
	isolation config.IsolationConfig,
	root string,
	imageOverride string,
) error {
	if !isolation.Enabled || cmd == nil || cmd.Path == "" || len(cmd.Args) == 0 {
		return nil
	}
	if err := validateDockerConfigFor(isolation.Docker, isolation.BlockNetwork); err != nil {
		return err
	}
	dockerCfg := isolation.Docker
	if override := strings.TrimSpace(imageOverride); override != "" {
		if err := validateDockerToken("isolation_image", override); err != nil {
			return err
		}
		dockerCfg.Image = override
	}
	dockerCfg.Network = isolation.EffectiveDockerNetwork()
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		return fmt.Errorf(
			"docker isolation requires the docker CLI on PATH: %w; install Docker or choose another isolation.backend",
			err,
		)
	}

	originalPath := cmd.Path
	originalArgs := append([]string(nil), cmd.Args...)
	execDir, err := resolveDockerWorkingDir(cmd.Dir, originalPath)
	if err != nil {
		return err
	}

	plan := BuildDockerMountPlan(root, isolation.ExposePaths)
	if execDir != "" && !dockerPlanCoversPath(plan, execDir) {
		// Like the Linux backend, an uncovered working directory is mounted
		// read-only so a remembered cwd such as $HOME cannot become a writable
		// hole. A covered one keeps the mode of the rule that covers it.
		plan = ensureDockerMountRule(plan, execDir, execDir, "ro")
	}
	bareCommand := isBareDockerCommandName(originalArgs[0])
	if !bareCommand {
		plan = appendDockerCommandMountRules(plan, originalPath, execDir, root)
	}
	plan = appendDockerArgumentMounts(plan, originalArgs[1:])
	if mountErr := validateDockerMountPlan(plan); mountErr != nil {
		return mountErr
	}
	hostPlan, err := mapDockerHostPlan(plan, root, dockerCfg.EffectiveRemoteRoot())
	if err != nil {
		return err
	}

	// Last, so a request that fails validation never triggers a pull.
	if err = ensureDockerImage(dockerPath, dockerCfg); err != nil {
		return err
	}

	name := "picoclaw-" + uuid.NewString()
	dockerArgs := buildDockerRunArgs(
		dockerCommandEntrypoint(originalArgs[0], originalPath, execDir),
		originalArgs,
		cmd.Env,
		dockerCfg,
		name,
		execDir,
		hostPlan,
		dockerIsTerminal(cmd.Stdin),
	)
	if logger.IsDebugEnabled() {
		logger.DebugCF("isolation", "docker isolation container plan", map[string]any{
			"root":        root,
			"image":       dockerCfg.Image,
			"container":   name,
			"host":        dockerCfg.EffectiveHost(),
			"remote_root": dockerCfg.EffectiveRemoteRoot(),
			"command":     originalPath,
			"working_dir": execDir,
			"network":     dockerCfg.EffectiveNetwork(),
			"pull":        dockerCfg.EffectivePull(),
			"mounts":      formatDockerMountPlan(hostPlan),
			"env_forward": len(cmd.Env),
			"extra_args":  len(dockerCfg.ExtraArgs),
		})
	}

	ref := dockerContainerRef{name: name, host: dockerCfg.EffectiveHost()}
	dockerContainersByCmd.Store(cmd, ref)
	cmd.Env = dockerCLIEnv(cmd.Env, ref.host)
	cmd.Path = dockerPath
	cmd.Args = dockerArgs
	cmd.Dir = ""
	// A bare command that is missing from the host PATH leaves
	// exec.ErrNotFound in cmd.Err, which Start would return even though the
	// image resolves the command and the host runs only the docker CLI.
	cmd.Err = nil
	return nil
}

func postStartDockerIsolation(cmd *exec.Cmd, isolation config.IsolationConfig, root string) error {
	if !isolation.Enabled || cmd == nil || cmd.Process == nil {
		return nil
	}
	refAny, ok := dockerContainersByCmd.Load(cmd)
	if !ok {
		return nil
	}
	ref, _ := refAny.(dockerContainerRef)
	if ref.name == "" {
		return nil
	}
	dockerContainersByPID.Store(cmd.Process.Pid, ref)
	if logger.IsDebugEnabled() {
		logger.DebugCF("isolation", "docker isolation container started", map[string]any{
			"container": ref.name,
			"pid":       cmd.Process.Pid,
			"root":      root,
		})
	}
	return nil
}

func cleanupPendingDockerResources(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	refAny, ok := dockerContainersByCmd.LoadAndDelete(cmd)
	if !ok {
		return
	}
	ref, _ := refAny.(dockerContainerRef)
	if cmd.Process == nil {
		// Start failed before a container could be created.
		return
	}
	dockerContainersByPID.Delete(cmd.Process.Pid)
	cleanupDockerContainer(ref)
}

// CleanupPID removes the Docker container associated with a child process.
// Killing the docker CLI does not stop the container it started. Normal
// callers let Release clean up after Wait sees a killed CLI; CleanupPID is for
// forced shutdown paths that cannot wait.
func CleanupPID(pid int) {
	if pid <= 0 {
		return
	}
	refAny, ok := dockerContainersByPID.LoadAndDelete(pid)
	if !ok {
		return
	}
	ref, _ := refAny.(dockerContainerRef)
	cleanupDockerContainer(ref)
}

// Release drops the bookkeeping associated with a command after Wait and
// cleans up a container left behind when the docker CLI was killed (normal
// exits are removed by docker run --rm). Cleanup runs after the CLI exits so
// an immediate kill cannot race a container that the daemon is still creating.
// A killed CLI is detected by its negative exit code, which only signals
// produce; that is why the backend is limited to POSIX hosts.
func Release(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	refAny, ok := dockerContainersByCmd.LoadAndDelete(cmd)
	if !ok || cmd.Process == nil {
		return
	}
	ref, _ := refAny.(dockerContainerRef)
	needsCleanup := false
	if current, ok := dockerContainersByPID.LoadAndDelete(cmd.Process.Pid); ok {
		currentRef, _ := current.(dockerContainerRef)
		needsCleanup = currentRef == ref
	}
	if needsCleanup && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() < 0 {
		cleanupDockerContainer(ref)
	}
}

// ensureDockerImage pulls a missing image once, before the first command that
// needs it. Left to `docker run --pull missing`, the pull progress would land in
// that command's stderr and the pull time would count against its timeout (an
// exec timeout, an MCP initialize timeout). Other pull policies are left to
// docker run: "always" is an explicit request to pull every time, and "never"
// fails with docker's own message.
func ensureDockerImage(dockerPath string, cfg config.DockerIsolationConfig) error {
	if cfg.EffectivePull() != "missing" {
		return nil
	}
	key := cfg.EffectiveHost() + "\x00" + cfg.Image
	if _, ready := dockerImagesReady.Load(key); ready {
		return nil
	}
	dockerImageMu.Lock()
	defer dockerImageMu.Unlock()
	if _, ready := dockerImagesReady.Load(key); ready {
		return nil
	}
	env := dockerCLIEnv(os.Environ(), cfg.EffectiveHost())

	inspectCtx, cancelInspect := context.WithTimeout(context.Background(), dockerInfoTimeout)
	defer cancelInspect()
	inspect := exec.CommandContext(inspectCtx, dockerPath, "image", "inspect", "--format", "{{.Id}}", cfg.Image)
	inspect.Env = env
	if inspect.Run() == nil {
		dockerImagesReady.Store(key, struct{}{})
		return nil
	}

	logger.InfoCF("isolation", "pulling docker isolation image",
		map[string]any{"image": cfg.Image, "host": cfg.EffectiveHost()})
	pullCtx, cancelPull := context.WithTimeout(context.Background(), dockerPullTimeout)
	defer cancelPull()
	pull := exec.CommandContext(pullCtx, dockerPath, "pull", "--quiet", cfg.Image)
	pull.Env = env
	if output, err := pull.CombinedOutput(); err != nil {
		return fmt.Errorf(
			"docker isolation could not pull image %s: %w: %s",
			cfg.Image,
			err,
			strings.TrimSpace(string(output)),
		)
	}
	dockerImagesReady.Store(key, struct{}{})
	return nil
}

// dockerOwner identifies this PicoClaw process in the owner label. An unknown
// hostname yields a value reapOrphanDockerContainers ignores.
func dockerOwner() string {
	host, _ := os.Hostname()
	return host + ":" + strconv.Itoa(os.Getpid())
}

// reapOrphanDockerContainers removes containers that a PicoClaw process on this
// host started and then died without cleaning up (SIGKILL, OOM, crash): the
// docker CLI is orphaned but its container, and any rw bind mounts, keep
// running. Containers of live processes, of other hosts and of older versions
// without an owner label are left alone.
func reapOrphanDockerContainers(dockerPath, host string) {
	ctx, cancel := context.WithTimeout(context.Background(), dockerInfoTimeout)
	defer cancel()
	env := dockerCLIEnv(os.Environ(), host)
	list := exec.CommandContext(ctx, dockerPath, "ps", "--all",
		"--filter", "label="+dockerContainerLabel+"=true",
		"--format", `{{.ID}} {{.Label "`+dockerOwnerLabel+`"}}`)
	list.Env = env
	out, err := list.Output()
	if err != nil {
		return
	}
	local, _ := os.Hostname()
	ids := orphanContainerIDs(string(out), local, dockerProcessAlive)
	if len(ids) == 0 {
		return
	}
	logger.WarnCF("isolation", "removing orphaned docker isolation containers",
		map[string]any{"count": len(ids), "host": host})
	rm := exec.CommandContext(ctx, dockerPath, append([]string{"rm", "-f"}, ids...)...)
	rm.Env = env
	_ = rm.Run()
}

// orphanContainerIDs picks the container IDs from `docker ps` output lines
// ("<id> <owner label>") whose owner is a dead process on localHost.
func orphanContainerIDs(psOutput, localHost string, alive func(pid int) bool) []string {
	var ids []string
	for _, line := range strings.Split(psOutput, "\n") {
		id, owner, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok || id == "" {
			continue
		}
		sep := strings.LastIndexByte(owner, ':')
		if sep <= 0 || owner[:sep] != localHost {
			continue
		}
		pid, err := strconv.Atoi(owner[sep+1:])
		if err != nil || pid <= 0 || alive(pid) {
			continue
		}
		ids = append(ids, id)
	}
	return ids
}

// dockerProcessAlive reports whether pid exists. A reused PID only keeps an
// orphan around, it never removes a live owner's container.
func dockerProcessAlive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func cleanupDockerContainer(ref dockerContainerRef) {
	if ref.name == "" {
		return
	}
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerCleanupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, dockerPath, "rm", "-f", ref.name)
	cmd.Env = dockerCLIEnv(os.Environ(), ref.host)
	_ = cmd.Run()
}

func resolveDockerWorkingDir(dir, commandPath string) (string, error) {
	if strings.TrimSpace(dir) != "" {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return "", fmt.Errorf("resolve docker working dir %s: %w", dir, err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return "", fmt.Errorf("docker working dir %s: %w", abs, err)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("docker working dir is not a directory: %s", abs)
		}
		return filepath.Clean(abs), nil
	}
	if !isRelativeDockerCommandPath(commandPath) {
		return "", nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve current working dir for docker: %w", err)
	}
	return filepath.Clean(wd), nil
}

func isRelativeDockerCommandPath(path string) bool {
	return !filepath.IsAbs(path) && strings.ContainsRune(path, filepath.Separator)
}

func buildDockerRunArgs(
	entrypoint string,
	originalArgs []string,
	containerEnv []string,
	docker config.DockerIsolationConfig,
	name string,
	execDir string,
	plan []MountRule,
	tty bool,
) []string {
	args := []string{
		"docker",
		"run",
		"--rm",
		"--init",
		"--interactive",
		"--name", name,
		"--label", dockerContainerLabel + "=true",
		"--label", dockerOwnerLabel + "=" + dockerOwner(),
	}
	if tty {
		args = append(args, "--tty")
	}
	if user := dockerUserSpec(docker.User); user != "" {
		args = append(args, "--user", user)
	}
	if network := docker.EffectiveNetwork(); network != "" {
		args = append(args, "--network", network)
	}
	args = append(args, "--pull", docker.EffectivePull())
	args = appendDockerEnvArgs(args, containerEnv)
	for _, rule := range plan {
		args = append(args, "--mount", dockerMountSpec(rule))
	}
	if execDir != "" {
		args = append(args, "--workdir", execDir)
	}
	args = append(args, docker.ExtraArgs...)
	args = append(args, "--entrypoint", entrypoint, docker.Image)
	if len(originalArgs) > 1 {
		args = append(args, originalArgs[1:]...)
	}
	return args
}

// appendDockerEnvArgs forwards selected container environment variables. The
// docker CLI copies NAME values from its own environment; variables whose
// container value differs from the CLI environment are passed explicitly:
// HOME/USERPROFILE (restored to the host values for Docker CLI SSH/config
// resolution) and DOCKER_* the child was deliberately given (the CLI
// environment holds the host daemon's connection settings, so `-e NAME` would
// pass those instead). A DOCKER_* value equal to the host's is an inherited
// connection setting and stays out of the container, as do PATH and
// SSH_AUTH_SOCK.
func appendDockerEnvArgs(args, env []string) []string {
	for _, item := range env {
		idx := strings.IndexByte(item, '=')
		if idx <= 0 {
			continue
		}
		name := item[:idx]
		if name == "PATH" || name == "SSH_AUTH_SOCK" {
			continue
		}
		if strings.HasPrefix(name, "DOCKER_") {
			if host, ok := os.LookupEnv(name); ok && host == item[idx+1:] {
				continue
			}
			args = append(args, "-e", item)
			continue
		}
		if name == "HOME" || name == "USERPROFILE" {
			args = append(args, "-e", item)
			continue
		}
		args = append(args, "-e", name)
	}
	return args
}

// dockerCLIEnv builds the docker CLI environment from base. It preserves the
// host HOME/USERPROFILE and connection settings (DOCKER_HOST, contexts, TLS
// certificates, Docker config and SSH agent) even though PicoClaw redirects
// the child environment into the instance root. Connection settings come from
// the PicoClaw process, not from the child environment, so a child cannot
// redirect the host CLI away from the daemon validated at preflight or paired
// with cleanup. host overrides DOCKER_HOST and clears DOCKER_CONTEXT so an
// explicit remote endpoint wins.
func dockerCLIEnv(base []string, host string) []string {
	env := append([]string(nil), base...)
	for _, key := range []string{"HOME", "USERPROFILE"} {
		if value, ok := os.LookupEnv(key); ok && value != "" {
			env = dockerEnvSet(env, key, value)
		}
	}
	for _, key := range []string{
		"PATH", "SSH_AUTH_SOCK",
		"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_CONFIG",
	} {
		env = dockerEnvRemove(env, key)
	}
	for _, key := range []string{"PATH", "SSH_AUTH_SOCK"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	env = ensureDockerCLIEnv(env)
	if host != "" {
		env = dockerEnvRemove(env, "DOCKER_CONTEXT")
		env = dockerEnvSet(env, "DOCKER_HOST", host)
	}
	return env
}

// ensureDockerCLIEnv supplies the Docker connection settings that the Docker
// CLI needs after ApplyUserEnv redirects HOME. Container forwarding filters
// DOCKER_* names separately.
func ensureDockerCLIEnv(env []string) []string {
	present := make(map[string]bool, len(env))
	for _, item := range env {
		if idx := strings.IndexByte(item, '='); idx > 0 {
			present[item[:idx]] = true
		}
	}
	out := append([]string(nil), env...)
	for _, name := range []string{
		"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH",
	} {
		if present[name] {
			continue
		}
		if value, ok := os.LookupEnv(name); ok {
			out = append(out, name+"="+value)
			present[name] = true
		}
	}
	if present["DOCKER_CONFIG"] {
		return out
	}
	if value, ok := os.LookupEnv("DOCKER_CONFIG"); ok {
		return append(out, "DOCKER_CONFIG="+value)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return out
	}
	candidate := filepath.Join(home, ".docker")
	if info, err := os.Stat(candidate); err == nil && info.IsDir() {
		out = append(out, "DOCKER_CONFIG="+candidate)
	}
	return out
}

func dockerEnvSet(env []string, key, value string) []string {
	prefix := key + "="
	for i, item := range env {
		if strings.HasPrefix(item, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func dockerEnvRemove(env []string, key string) []string {
	prefix := key + "="
	out := env[:0]
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return out
}

func dockerCommandEntrypoint(commandName, originalPath, execDir string) string {
	if isRelativeDockerCommandPath(originalPath) && execDir != "" {
		return filepath.Join(execDir, originalPath)
	}
	// A command requested by bare name was resolved through the host PATH.
	// Keep the name so Docker resolves the image binary with the image PATH;
	// forwarding the host path would try to execute a host binary inside the
	// container (for example a Mach-O python3 in a Linux image).
	if isBareDockerCommandName(commandName) {
		return commandName
	}
	return dockerEntrypoint(originalPath)
}

func isBareDockerCommandName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// dockerEntrypoint maps host shell paths such as /usr/bin/sh to the shell name
// so the image resolves its own /bin/sh. Other commands keep their path because
// they may live inside a mounted workspace.
func dockerEntrypoint(originalPath string) string {
	if !filepath.IsAbs(originalPath) || !dockerSystemPath(originalPath) {
		return originalPath
	}
	switch base := filepath.Base(originalPath); base {
	case "sh", "bash", "dash", "zsh", "ksh":
		return "/bin/" + base
	case "fish":
		return "/usr/bin/fish"
	default:
		return originalPath
	}
}

func dockerIsTerminal(stdin io.Reader) bool {
	file, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(file.Fd()))
}

func dockerMountSpec(rule MountRule) string {
	spec := fmt.Sprintf("type=bind,source=%s,target=%s", rule.Source, rule.Target)
	if rule.Mode != "rw" {
		spec += ",readonly"
	}
	return spec
}

// BuildDockerMountPlan converts the merged expose-path configuration into the
// bind mounts used by the Docker backend. Like the Linux backend it mounts only
// the narrow instance-root subdirectories (workspace, runtime-user-env, skills),
// so config.json and .security.yml stay out of the container; system paths come
// from the image, not the host.
func BuildDockerMountPlan(root string, overrides []config.ExposePath) []MountRule {
	merged := MergeExposePaths(existingExposePaths(defaultInstanceExposePaths(root)), overrides)
	plan := make([]MountRule, 0, len(merged))
	for _, item := range merged {
		plan = append(plan, MountRule{Source: item.Source, Target: item.Target, Mode: item.Mode})
	}
	return plan
}

func ensureDockerMountRule(plan []MountRule, source, target, mode string) []MountRule {
	cleanSource := filepath.Clean(source)
	cleanTarget := filepath.Clean(target)
	for _, rule := range plan {
		if filepath.Clean(rule.Target) == cleanTarget {
			return plan
		}
	}
	return append(plan, MountRule{Source: cleanSource, Target: cleanTarget, Mode: mode})
}

// dockerPlanCoversPath reports whether a rule's target is path or one of its
// ancestors, i.e. whether path is already visible in the container.
func dockerPlanCoversPath(plan []MountRule, path string) bool {
	clean := filepath.Clean(path)
	for _, rule := range plan {
		if boundaryPathWithin(filepath.Clean(rule.Target), clean) {
			return true
		}
	}
	return false
}

// appendDockerCommandMountRules exposes a command that lives outside the
// instance root, the working directory and any existing mount. System paths
// are skipped so the image's own binaries are not shadowed by host files.
func appendDockerCommandMountRules(plan []MountRule, commandPath, execDir, root string) []MountRule {
	if commandPath == "" || dockerSystemPath(commandPath) {
		return plan
	}
	path := commandPath
	if !filepath.IsAbs(path) {
		if execDir == "" {
			return plan
		}
		path = filepath.Join(execDir, path)
	}
	path = filepath.Clean(path)
	if dockerPlanCoversPath(plan, path) {
		return plan
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return plan
	}
	plan = ensureDockerMountRule(plan, path, path, "ro")
	if resolved, err := filepath.EvalSymlinks(path); err == nil && resolved != path {
		resolved = filepath.Clean(resolved)
		if !dockerSystemPath(resolved) && !dockerBroadMount(resolved) &&
			!dockerPlanCoversPath(plan, resolved) {
			plan = ensureDockerMountRule(plan, resolved, resolved, "ro")
		}
	}
	if parent := filepath.Dir(path); parent != path &&
		!dockerBroadMount(parent) && !dockerSystemPath(parent) &&
		!dockerPlanCoversPath(plan, parent) {
		plan = ensureDockerMountRule(plan, parent, parent, "ro")
	}
	return plan
}

func appendDockerArgumentMounts(plan []MountRule, args []string) []MountRule {
	for _, arg := range args {
		path, ok := dockerArgumentPath(arg)
		if !ok {
			continue
		}
		clean := filepath.Clean(path)
		if dockerBroadMount(clean) || dockerSystemPath(clean) {
			continue
		}
		if dockerPlanCoversPath(plan, clean) {
			continue
		}
		if _, err := os.Stat(clean); err == nil {
			plan = ensureDockerMountRule(plan, clean, clean, "ro")
			if resolved, resolveErr := filepath.EvalSymlinks(clean); resolveErr == nil && resolved != clean {
				resolved = filepath.Clean(resolved)
				if !dockerBroadMount(resolved) && !dockerSystemPath(resolved) &&
					!dockerPlanCoversPath(plan, resolved) {
					plan = ensureDockerMountRule(plan, resolved, resolved, "ro")
				}
			}
			continue
		} else if !os.IsNotExist(err) {
			continue
		}
		parent := filepath.Dir(clean)
		if parent == clean || dockerBroadMount(parent) || dockerSystemPath(parent) {
			continue
		}
		if _, err := os.Stat(parent); err != nil {
			continue
		}
		if !dockerPlanCoversPath(plan, parent) {
			plan = ensureDockerMountRule(plan, parent, parent, "rw")
		}
	}
	return plan
}

// dockerArgumentPath returns a safe absolute path token from a command-line
// argument. Shell strings with metacharacters are never treated as paths.
func dockerArgumentPath(arg string) (string, bool) {
	if filepath.IsAbs(arg) && dockerSafeArgumentPath(arg) {
		return arg, true
	}
	idx := strings.IndexByte(arg, '=')
	if idx <= 0 || idx == len(arg)-1 {
		return "", false
	}
	value := arg[idx+1:]
	if !filepath.IsAbs(value) || !dockerSafeArgumentPath(value) {
		return "", false
	}
	return value, true
}

func dockerSafeArgumentPath(value string) bool {
	for _, r := range value {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case ';', '&', '|', '<', '>', '(', ')', '$', '`', '\'', '"', '\\',
			'*', '?', '[', ']', '{', '}':
			return false
		}
	}
	return true
}

// dockerBroadMount reports whether path is too broad to auto-mount from a
// command-line argument: /, any direct child of /, or the user's home and its
// ancestors. Use isolation.expose_paths to grant those paths explicitly.
func dockerBroadMount(path string) bool {
	clean := filepath.Clean(path)
	if clean == string(filepath.Separator) || dockerFilesystemRoot(clean) {
		return true
	}
	parent := filepath.Dir(clean)
	if parent == filepath.Clean(string(filepath.Separator)) || dockerFilesystemRoot(parent) {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		home = filepath.Clean(home)
		if clean == home || boundaryPathWithin(clean, home) {
			return true
		}
	}
	return false
}

func dockerFilesystemRoot(path string) bool {
	clean := filepath.Clean(path)
	if clean == string(filepath.Separator) {
		return true
	}
	volume := filepath.VolumeName(clean)
	return volume != "" && clean == volume+string(filepath.Separator)
}

func dockerSystemPath(path string) bool {
	clean := filepath.ToSlash(filepath.Clean(path))
	for _, prefix := range []string{
		"/bin", "/sbin", "/usr", "/lib", "/lib32", "/lib64", "/etc",
		"/proc", "/sys", "/dev", "/run", "/System", "/Library/Apple",
	} {
		if clean == prefix || strings.HasPrefix(clean, prefix+"/") {
			return true
		}
	}
	return strings.HasPrefix(strings.ToLower(clean), "c:/windows")
}

// mapDockerHostPlan rewrites mount sources under the local instance root to
// remoteRoot when the Docker daemon runs on another host with a shared
// filesystem at a different path. Container targets stay unchanged.
func mapDockerHostPlan(plan []MountRule, root, remoteRoot string) ([]MountRule, error) {
	if remoteRoot == "" {
		return plan, nil
	}
	if err := validateDockerRemoteRoot(remoteRoot); err != nil {
		return nil, err
	}
	cleanRemote := path.Clean(remoteRoot)
	cleanRoot := filepath.Clean(root)
	mapped := append([]MountRule(nil), plan...)
	for i := range mapped {
		source := filepath.Clean(mapped[i].Source)
		if !boundaryPathWithin(cleanRoot, source) {
			continue
		}
		rel, err := filepath.Rel(cleanRoot, source)
		if err != nil {
			return nil, fmt.Errorf("map docker mount source %s: %w", source, err)
		}
		if rel == "." {
			mapped[i].Source = cleanRemote
		} else {
			mapped[i].Source = path.Join(cleanRemote, filepath.ToSlash(rel))
		}
		if err := validateDockerRemotePath(mapped[i].Source); err != nil {
			return nil, err
		}
	}
	return mapped, nil
}

func validateDockerRemoteRoot(value string) error {
	if value == "" {
		return nil
	}
	if !strings.HasPrefix(value, "/") {
		return fmt.Errorf("isolation.docker.remote_root must be an absolute POSIX path: %q", value)
	}
	if path.Clean(value) == "/" {
		return fmt.Errorf("isolation.docker.remote_root must not be the filesystem root")
	}
	if strings.ContainsAny(value, ",\x00\r\n") {
		return fmt.Errorf(
			"isolation.docker.remote_root must not contain ',', NUL or newline characters: %q",
			value,
		)
	}
	return nil
}

func validateDockerRemotePath(value string) error {
	if !strings.HasPrefix(value, "/") {
		return fmt.Errorf("docker remote mount source must be an absolute POSIX path: %q", value)
	}
	if strings.ContainsAny(value, ",\x00\r\n") {
		return fmt.Errorf(
			"docker remote mount source must not contain ',', NUL or newline characters: %q",
			value,
		)
	}
	return nil
}

func validateDockerConfig(cfg config.DockerIsolationConfig) error {
	if strings.TrimSpace(cfg.Image) == "" {
		return fmt.Errorf(
			"isolation.docker.image is required when isolation.backend is %q",
			config.IsolationBackendDocker,
		)
	}
	if err := validateDockerToken("image", cfg.Image); err != nil {
		return err
	}
	if mcpImage := strings.TrimSpace(cfg.MCPImage); mcpImage != "" {
		if err := validateDockerToken("mcp_image", mcpImage); err != nil {
			return err
		}
	}
	if host := cfg.EffectiveHost(); host != "" {
		if err := validateDockerToken("host", host); err != nil {
			return err
		}
	}
	if err := validateDockerRemoteRoot(cfg.EffectiveRemoteRoot()); err != nil {
		return err
	}
	if network := cfg.EffectiveNetwork(); network != "" {
		if err := validateDockerToken("network", network); err != nil {
			return err
		}
	}
	if user := strings.TrimSpace(cfg.User); user != "" {
		if err := validateDockerToken("user", user); err != nil {
			return err
		}
	}
	switch cfg.EffectivePull() {
	case "always", "missing", "never":
	default:
		return fmt.Errorf(
			"isolation.docker.pull must be always, missing or never, got %q",
			cfg.Pull,
		)
	}
	for i, arg := range cfg.ExtraArgs {
		if strings.TrimSpace(arg) == "" {
			return fmt.Errorf("isolation.docker.extra_args[%d] must not be empty", i)
		}
		if strings.ContainsRune(arg, 0) {
			return fmt.Errorf("isolation.docker.extra_args[%d] contains a NUL byte", i)
		}
		if dockerLifecycleFlag(arg) {
			return fmt.Errorf(
				"isolation.docker.extra_args[%d] must not override container lifecycle: %q",
				i,
				arg,
			)
		}
	}
	return nil
}

func validateDockerConfigFor(cfg config.DockerIsolationConfig, blockNetwork bool) error {
	if err := validateDockerConfig(cfg); err != nil {
		return err
	}
	if blockNetwork {
		if explicit := strings.TrimSpace(cfg.Network); explicit != "" &&
			!strings.EqualFold(explicit, "none") {
			return fmt.Errorf(
				"isolation.block_network=true conflicts with isolation.docker.network=%q; "+
					"leave docker.network empty or set it to \"none\"",
				cfg.Network,
			)
		}
	}
	return nil
}

// dockerLifecycleFlag rejects extra arguments that would break the exec-style
// lifecycle or the bookkeeping used to remove a container when a command is
// killed: detaching, attaching or allocating a tty (PicoClaw sets the tty from
// its own stdin), disabling signal forwarding (a killed docker CLI would then
// leave the command running), and naming, entrypoint or cidfile overrides.
func dockerLifecycleFlag(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	switch name {
	case "-d", "--detach", "--name", "--cidfile", "--entrypoint",
		"--rm", "--interactive", "-i", "--tty", "-t", "--attach", "-a",
		"--sig-proxy", "--":
		return true
	}
	if !strings.HasPrefix(name, "-") || strings.HasPrefix(name, "--") {
		return false
	}
	// A cluster of short flags such as -dt. The first flag that takes a value
	// swallows the rest of the token (-edebug=1 is -e "debug=1", not -d).
	for _, flag := range name[1:] {
		switch flag {
		case 'd', 'i', 't', 'a':
			return true
		case 'c', 'e', 'h', 'l', 'm', 'p', 'u', 'v', 'w':
			return false
		}
	}
	return false
}

func validateDockerToken(field, value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("isolation.docker.%s must not start with '-': %q", field, value)
	}
	if strings.ContainsAny(value, " \t\r\n\x00") {
		return fmt.Errorf(
			"isolation.docker.%s must not contain whitespace or NUL bytes: %q",
			field,
			value,
		)
	}
	return nil
}

func validateDockerMountPlan(plan []MountRule) error {
	for _, rule := range plan {
		if rule.Mode != "ro" && rule.Mode != "rw" {
			return fmt.Errorf("invalid docker mount mode for %s: %s", rule.Target, rule.Mode)
		}
		if !filepath.IsAbs(rule.Source) || !filepath.IsAbs(rule.Target) {
			return fmt.Errorf(
				"docker mount source and target must be absolute: %s -> %s",
				rule.Source,
				rule.Target,
			)
		}
		if strings.ContainsAny(rule.Source, ",\x00\r\n") ||
			strings.ContainsAny(rule.Target, ",\x00\r\n") {
			return fmt.Errorf(
				"docker bind mount paths must not contain ',', NUL or newline characters: %s -> %s",
				rule.Source,
				rule.Target,
			)
		}
		if dockerFilesystemRoot(rule.Target) {
			return fmt.Errorf(
				"docker mount target must not be the filesystem root: %s",
				rule.Target,
			)
		}
		if _, err := os.Stat(rule.Source); err != nil {
			return fmt.Errorf("docker mount source %s: %w", rule.Source, err)
		}
	}
	return nil
}

func preflightDocker(isolation config.IsolationConfig, root string) error {
	cfg := isolation.Docker
	if err := validateDockerConfigFor(cfg, isolation.BlockNetwork); err != nil {
		return err
	}
	dockerPath, err := exec.LookPath("docker")
	if err != nil {
		return fmt.Errorf("docker isolation requires the docker CLI on PATH: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerInfoTimeout)
	defer cancel()
	probe := exec.CommandContext(ctx, dockerPath, "info", "--format", "{{.ServerVersion}}")
	probe.Env = dockerCLIEnv(os.Environ(), cfg.EffectiveHost())
	output, err := probe.CombinedOutput()
	if err != nil {
		daemon := "Docker daemon"
		if host := cfg.EffectiveHost(); host != "" {
			daemon = "Docker daemon at " + host
		}
		return fmt.Errorf(
			"docker isolation requires a reachable %s: %w: %s",
			daemon,
			err,
			strings.TrimSpace(string(output)),
		)
	}
	// Once per daemon endpoint, in the background: a reap must not delay the
	// first command.
	if _, reaped := dockerReapedHosts.LoadOrStore(cfg.EffectiveHost(), struct{}{}); !reaped {
		go reapOrphanDockerContainers(dockerPath, cfg.EffectiveHost())
	}
	plan := BuildDockerMountPlan(root, isolation.ExposePaths)
	if planErr := validateDockerMountPlan(plan); planErr != nil {
		return planErr
	}
	_, err = mapDockerHostPlan(plan, root, cfg.EffectiveRemoteRoot())
	return err
}

func formatDockerMountPlan(plan []MountRule) []map[string]string {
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
