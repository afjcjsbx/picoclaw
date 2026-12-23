package isolation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/afjcjsbx/picoclaw/pkg/config"
)

func TestResolvedBackend(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.IsolationConfig
		want string
	}{
		{name: "empty defaults to auto", cfg: config.IsolationConfig{}, want: nativeBackendForTest()},
		{name: "explicit docker", cfg: config.IsolationConfig{Backend: "docker"}, want: config.IsolationBackendDocker},
		{
			name: "docker case and spaces",
			cfg:  config.IsolationConfig{Backend: " Docker "},
			want: config.IsolationBackendDocker,
		},
		{name: "bwrap alias", cfg: config.IsolationConfig{Backend: "bwrap"}, want: config.IsolationBackendBubblewrap},
		{
			name: "sandbox-exec alias",
			cfg:  config.IsolationConfig{Backend: "sandbox-exec"},
			want: config.IsolationBackendSeatbelt,
		},
		{name: "unknown is preserved", cfg: config.IsolationConfig{Backend: "Podman"}, want: "podman"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolvedBackend(tt.cfg); got != tt.want {
				t.Fatalf("resolvedBackend() = %q, want %q", got, tt.want)
			}
		})
	}
}

func nativeBackendForTest() string {
	switch runtime.GOOS {
	case "linux":
		return config.IsolationBackendBubblewrap
	case "darwin":
		return config.IsolationBackendSeatbelt
	case "windows":
		return config.IsolationBackendWindows
	default:
		return ""
	}
}

func TestValidateBackend(t *testing.T) {
	docker := config.IsolationConfig{Enabled: true, Backend: config.IsolationBackendDocker}
	if err := validateBackend(docker); (err != nil) != (runtime.GOOS == "windows") {
		t.Fatalf("validateBackend(docker) on %s = %v", runtime.GOOS, err)
	}
	if err := validateBackend(config.IsolationConfig{Enabled: true, Backend: "podman"}); err == nil {
		t.Fatal("validateBackend(podman) = nil, want unsupported backend error")
	}
}

func TestIsBackendSupportedOn(t *testing.T) {
	tests := []struct {
		goos    string
		backend string
		want    bool
	}{
		{goos: "linux", backend: config.IsolationBackendBubblewrap, want: true},
		{goos: "darwin", backend: config.IsolationBackendBubblewrap, want: false},
		{goos: "darwin", backend: config.IsolationBackendSeatbelt, want: true},
		{goos: "windows", backend: config.IsolationBackendWindows, want: true},
		{goos: "freebsd", backend: config.IsolationBackendDocker, want: true},
		{goos: "linux", backend: config.IsolationBackendDocker, want: true},
		{goos: "darwin", backend: config.IsolationBackendDocker, want: true},
		{goos: "windows", backend: config.IsolationBackendDocker, want: false},
		{goos: "freebsd", backend: config.IsolationBackendBubblewrap, want: false},
		{goos: "linux", backend: "podman", want: false},
	}
	for _, tt := range tests {
		if got := isBackendSupportedOn(tt.goos, tt.backend); got != tt.want {
			t.Fatalf("isBackendSupportedOn(%q, %q) = %v, want %v", tt.goos, tt.backend, got, tt.want)
		}
	}
}

func TestBuildDockerMountPlan(t *testing.T) {
	root := t.TempDir()
	if err := PrepareInstanceRoot(root); err != nil {
		t.Fatal(err)
	}
	shared := filepath.Join(t.TempDir(), "shared")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := BuildDockerMountPlan(root, []config.ExposePath{{Source: shared, Target: shared, Mode: "ro"}})
	want := map[string]string{
		filepath.Join(root, "workspace"):        "rw",
		filepath.Join(root, "runtime-user-env"): "rw",
		filepath.Join(root, "skills"):           "ro",
		shared:                                  "ro",
	}
	if len(plan) != len(want) {
		t.Fatalf("BuildDockerMountPlan() = %+v, want %d rules", plan, len(want))
	}
	for _, rule := range plan {
		if rule.Source != rule.Target || rule.Mode != want[rule.Target] {
			t.Fatalf("unexpected rule %+v, want modes %v", rule, want)
		}
	}
}

// The instance root holds config.json and .security.yml; like the Linux
// backend, Docker must not mount it unless an expose_paths rule asks for it.
func TestBuildDockerMountPlanDoesNotExposeInstanceRoot(t *testing.T) {
	root := t.TempDir()
	if err := PrepareInstanceRoot(root); err != nil {
		t.Fatal(err)
	}
	for _, rule := range BuildDockerMountPlan(root, nil) {
		if rule.Target == root {
			t.Fatalf("default plan mounts the instance root: %+v", rule)
		}
	}
	plan := BuildDockerMountPlan(root, []config.ExposePath{{Source: root, Target: root, Mode: "ro"}})
	if !slices.ContainsFunc(plan, func(r MountRule) bool { return r.Target == root && r.Mode == "ro" }) {
		t.Fatalf("explicit expose_paths root rule missing from plan: %+v", plan)
	}
}

func TestBuildDockerRunArgs(t *testing.T) {
	// The host's own connection setting reaches the child only through
	// inheritance and must stay out of the container.
	t.Setenv("DOCKER_HOST", "unix:///tmp/docker.sock")
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	plan := []MountRule{
		{Source: root, Target: root, Mode: "rw"},
		{Source: workspace, Target: workspace, Mode: "ro"},
	}
	cfg := config.DockerIsolationConfig{
		Image:   "alpine:3.20",
		Network: "none",
		User:    "1234:5678",
		Pull:    "never",
	}
	args := buildDockerRunArgs(
		"/bin/sh",
		[]string{"sh", "-c", "echo hello"},
		[]string{
			"HOME=/instance/home",
			"PATH=/usr/bin",
			"EMPTY=",
			"DOCKER_HOST=unix:///tmp/docker.sock",
			"DOCKER_CONFIG=/instance/docker-config",
			"SSH_AUTH_SOCK=/tmp/agent.sock",
		},
		cfg,
		"picoclaw-test",
		workspace,
		plan,
		false,
	)
	joined := strings.Join(args, "\x00")
	for _, want := range []string{
		"run", "--rm", "--init", "--interactive", "--name\x00picoclaw-test",
		"--user\x001234:5678", "--network\x00none", "--pull\x00never",
		"-e\x00HOME=/instance/home", "-e\x00EMPTY",
		// Configured for the child (differs from the host): forwarded verbatim.
		"-e\x00DOCKER_CONFIG=/instance/docker-config",
		"--mount\x00type=bind,source=" + root + ",target=" + root,
		"--mount\x00type=bind,source=" + workspace + ",target=" + workspace + ",readonly",
		"--workdir\x00" + workspace,
		"--entrypoint\x00/bin/sh", "alpine:3.20", "-c\x00echo hello",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("docker args missing %q:\n%v", want, args)
		}
	}
	for _, banned := range []string{
		"-e\x00DOCKER_HOST", "-e\x00PATH", "-e\x00SSH_AUTH_SOCK", "--privileged",
	} {
		if strings.Contains(joined, banned) {
			t.Fatalf("docker args unexpectedly contain %q: %v", banned, args)
		}
	}
}

func TestBuildDockerRunArgsDefaults(t *testing.T) {
	cfg := config.DockerIsolationConfig{Image: "alpine:3.20"}
	args := buildDockerRunArgs("/bin/sh", []string{"sh", "-c", "true"}, nil, cfg, "name", "", nil, false)
	if slices.Contains(args, "--network") {
		t.Fatalf("docker args should omit --network so Docker's default applies: %v", args)
	}
	if !(config.IsolationConfig{Docker: cfg}).DockerNetworkEnabled() {
		t.Fatal("default Docker network should be enabled")
	}
	if got := cfg.EffectivePull(); got != "missing" {
		t.Fatalf("EffectivePull() = %q, want missing", got)
	}
}

func TestDockerCLIEnvPreservesRemoteSettings(t *testing.T) {
	t.Setenv("HOME", "/host/home")
	t.Setenv("DOCKER_HOST", "tcp://default:2376")
	t.Setenv("DOCKER_CONTEXT", "remote")
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_CONFIG", "/host/docker-config")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/ssh-agent.sock")

	env := dockerCLIEnv([]string{
		"HOME=/instance/home",
		"DOCKER_CONFIG=/instance/docker-config",
	}, "ssh://pi@buildbox")
	joined := strings.Join(env, "\x00")
	for _, want := range []string{
		"HOME=/host/home",
		"DOCKER_HOST=ssh://pi@buildbox",
		"DOCKER_TLS_VERIFY=1",
		"DOCKER_CONFIG=/host/docker-config",
		"SSH_AUTH_SOCK=/tmp/ssh-agent.sock",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("dockerCLIEnv() missing %q: %v", want, env)
		}
	}
	if strings.Contains(joined, "DOCKER_CONTEXT=remote") {
		t.Fatalf("explicit host override must clear DOCKER_CONTEXT: %v", env)
	}
}

func TestApplyDockerIsolationRewritesCommand(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	fakeDocker := filepath.Join(binDir, "docker")
	if err := os.WriteFile(fakeDocker, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", "/host/home")
	t.Setenv("DOCKER_HOST", "tcp://daemon:2375")
	t.Setenv("DOCKER_CONTEXT", "local")

	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "echo hello")
	cmd.Dir = workspace
	cmd.Env = []string{"HOME=" + filepath.Join(root, "home")}
	isolationCfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker: config.DockerIsolationConfig{
			Image:   "alpine:3.20",
			Host:    "ssh://builder",
			Network: "none",
		},
	}
	if err := applyDockerIsolation(cmd, isolationCfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	if cmd.Path != fakeDocker {
		t.Fatalf("cmd.Path = %q, want %q", cmd.Path, fakeDocker)
	}
	if cmd.Dir != "" {
		t.Fatalf("cmd.Dir = %q, want empty after docker rewrite", cmd.Dir)
	}
	joinedArgs := strings.Join(cmd.Args, "\x00")
	for _, want := range []string{
		"run", "--name\x00picoclaw-", "--network\x00none",
		"--workdir\x00" + workspace,
		"--entrypoint\x00/bin/sh", "alpine:3.20", "-c\x00echo hello",
		"type=bind,source=" + workspace + ",target=" + workspace,
		"-e\x00HOME=" + filepath.Join(root, "home"),
	} {
		if !strings.Contains(joinedArgs, want) {
			t.Fatalf("docker args missing %q: %v", want, cmd.Args)
		}
	}
	joinedEnv := strings.Join(cmd.Env, "\x00")
	if !strings.Contains(joinedEnv, "DOCKER_HOST=ssh://builder") {
		t.Fatalf("docker CLI env missing host override: %v", cmd.Env)
	}
	if strings.Contains(joinedEnv, "DOCKER_CONTEXT=") || !strings.Contains(joinedEnv, "HOME=/host/home") {
		t.Fatalf("docker CLI env did not restore host context/HOME: %v", cmd.Env)
	}
}

func TestApplyDockerIsolationBlockNetwork(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", "true")
	cmd.Env = []string{"HOME=" + filepath.Join(root, "home")}
	isolationCfg := config.IsolationConfig{
		Enabled:      true,
		Backend:      config.IsolationBackendDocker,
		BlockNetwork: true,
		Docker:       config.DockerIsolationConfig{Image: "alpine:3.20"},
	}
	if err := applyDockerIsolation(cmd, isolationCfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	if !strings.Contains(strings.Join(cmd.Args, "\x00"), "--network\x00none") {
		t.Fatalf("block_network=true must pass --network none: %v", cmd.Args)
	}
}

func TestMapDockerHostPlan(t *testing.T) {
	root := filepath.Join(t.TempDir(), "instance")
	workspace := filepath.Join(root, "workspace")
	shared := filepath.Join(t.TempDir(), "shared")
	plan := []MountRule{
		{Source: root, Target: root, Mode: "rw"},
		{Source: workspace, Target: workspace, Mode: "ro"},
		{Source: shared, Target: "/assets", Mode: "ro"},
	}
	mapped, err := mapDockerHostPlan(plan, root, "/srv/picoclaw/instance")
	if err != nil {
		t.Fatalf("mapDockerHostPlan() error = %v", err)
	}
	if mapped[0].Source != "/srv/picoclaw/instance" || mapped[0].Target != root {
		t.Fatalf("mapped root = %+v", mapped[0])
	}
	if mapped[1].Source != "/srv/picoclaw/instance/workspace" || mapped[1].Target != workspace {
		t.Fatalf("mapped workspace = %+v", mapped[1])
	}
	if mapped[2].Source != shared || mapped[2].Target != "/assets" {
		t.Fatalf("mapped expose path = %+v", mapped[2])
	}
	if plan[0].Source != root {
		t.Fatal("mapDockerHostPlan mutated the input plan")
	}
	if _, mapErr := mapDockerHostPlan(plan, root, "relative/path"); mapErr == nil {
		t.Fatal("relative remote_root must be rejected")
	}
	noRemote, err := mapDockerHostPlan(plan, root, "")
	if err != nil || &noRemote[0] != &plan[0] {
		t.Fatal("empty remote_root should return the original plan unchanged")
	}
}

func TestValidateDockerConfig(t *testing.T) {
	if err := validateDockerConfigFor(config.DockerIsolationConfig{Image: "alpine:3.20"}, false); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := validateDockerConfigFor(config.DockerIsolationConfig{
		Image:      "alpine:3.20",
		Host:       "ssh://pi@remote",
		RemoteRoot: "/srv/picoclaw",
	}, false); err != nil {
		t.Fatalf("remote config rejected: %v", err)
	}
	if err := validateDockerConfigFor(config.DockerIsolationConfig{
		Image:   "alpine:3.20",
		Network: "bridge",
	}, true); err == nil {
		t.Fatal("block_network with an explicit non-none network must fail")
	}
	if err := validateDockerConfigFor(config.DockerIsolationConfig{
		Image: "alpine:3.20",
	}, true); err != nil {
		t.Fatalf("block_network with default network rejected: %v", err)
	}

	tests := []struct {
		name string
		cfg  config.DockerIsolationConfig
	}{
		{name: "missing image", cfg: config.DockerIsolationConfig{}},
		{name: "image starts with dash", cfg: config.DockerIsolationConfig{Image: "-alpine"}},
		{name: "image with space", cfg: config.DockerIsolationConfig{Image: "alpine 3.20"}},
		{name: "mcp image with space", cfg: config.DockerIsolationConfig{Image: "alpine", MCPImage: "mcp image"}},
		{name: "host with space", cfg: config.DockerIsolationConfig{Image: "alpine", Host: "ssh://a b"}},
		{name: "relative remote root", cfg: config.DockerIsolationConfig{Image: "alpine", RemoteRoot: "srv/picoclaw"}},
		{name: "remote root comma", cfg: config.DockerIsolationConfig{Image: "alpine", RemoteRoot: "/srv/a,b"}},
		{name: "bad pull", cfg: config.DockerIsolationConfig{Image: "alpine", Pull: "sometimes"}},
		{name: "network starts with dash", cfg: config.DockerIsolationConfig{Image: "alpine", Network: "-host"}},
		{name: "user with space", cfg: config.DockerIsolationConfig{Image: "alpine", User: "1 2"}},
		{name: "empty extra arg", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{""}}},
		{name: "detach", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--detach"}}},
		{
			name: "name override",
			cfg:  config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--name=other"}},
		},
		{
			name: "entrypoint override",
			cfg:  config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--entrypoint", "/bin/bash"}},
		},
		{name: "cidfile", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--cidfile=/tmp/x"}}},
		{name: "rm override", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--rm=false"}}},
		{name: "end of options", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--"}}},
		{name: "combined detach", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"-dt"}}},
		{name: "tty", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--tty"}}},
		{name: "short tty", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"-t"}}},
		{name: "attach", cfg: config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--attach=stdout"}}},
		{
			name: "sig-proxy off",
			cfg:  config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"--sig-proxy=false"}},
		},
		{
			name: "combined tty and interactive",
			cfg:  config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{"-ti"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateDockerConfigFor(tt.cfg, false); err == nil {
				t.Fatal("validateDockerConfig() = nil, want error")
			}
		})
	}
}

// Short flags that take a value consume the rest of the token, so a 'd' inside
// the value is not the detach flag.
func TestValidateDockerConfigAcceptsValueFlags(t *testing.T) {
	valid := []string{"-edebug=1", "-e=debug", "-ldomain=x", "-v/data:/data", "--cap-drop=ALL", "-p8080:80"}
	for _, arg := range valid {
		cfg := config.DockerIsolationConfig{Image: "alpine", ExtraArgs: []string{arg}}
		if err := validateDockerConfigFor(cfg, false); err != nil {
			t.Fatalf("extra_args %q rejected: %v", arg, err)
		}
	}
}

func TestAppendDockerArgumentMounts(t *testing.T) {
	root := t.TempDir()
	input := filepath.Join(root, "input.txt")
	if err := os.WriteFile(input, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(root, "out", "result.txt")
	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		t.Fatal(err)
	}
	plan := appendDockerArgumentMounts(nil, []string{
		input,
		"--output=" + output,
		"/etc/hosts",
		"/tmp/does-not-exist; rm -rf /",
		string(filepath.Separator),
	})
	foundInput, foundOutput := false, false
	for _, rule := range plan {
		if rule.Source == input && rule.Mode == "ro" {
			foundInput = true
		}
		if rule.Source == filepath.Dir(output) && rule.Mode == "rw" {
			foundOutput = true
		}
		if dockerSystemPath(rule.Source) || isBroadMount(rule.Source) {
			t.Fatalf("plan unexpectedly exposes broad or system path: %+v", rule)
		}
	}
	if !foundInput || !foundOutput {
		t.Fatalf("appendDockerArgumentMounts() = %+v, want input and output parent", plan)
	}
	for _, rule := range plan {
		if rule.Source == "/etc/hosts" || rule.Source == string(filepath.Separator) ||
			strings.Contains(rule.Source, "does-not-exist") {
			t.Fatalf("appendDockerArgumentMounts() added unsafe rule: %+v", rule)
		}
	}
}

func TestValidateDockerMountPlan(t *testing.T) {
	root := t.TempDir()
	if err := validateDockerMountPlan([]MountRule{{Source: root, Target: root, Mode: "rw"}}); err != nil {
		t.Fatalf("validateDockerMountPlan(valid) = %v", err)
	}
	if err := validateDockerMountPlan([]MountRule{{Source: "/does/not/exist", Target: "/x", Mode: "rw"}}); err == nil {
		t.Fatal("validateDockerMountPlan() should reject a missing source")
	}
	if err := validateDockerMountPlan([]MountRule{{Source: "/tmp/a,b", Target: "/x", Mode: "rw"}}); err == nil {
		t.Fatal("validateDockerMountPlan() should reject a comma in a mount path")
	}
	if err := validateDockerMountPlan([]MountRule{{Source: root, Target: root, Mode: "bad"}}); err == nil {
		t.Fatal("validateDockerMountPlan() should reject an invalid mode")
	}
	if err := validateDockerMountPlan(
		[]MountRule{{Source: root, Target: string(filepath.Separator), Mode: "rw"}},
	); err == nil {
		t.Fatal("validateDockerMountPlan() should reject the filesystem root as a target")
	}
}

func TestDescribeBoundaryDocker(t *testing.T) {
	home := t.TempDir()
	t.Setenv(config.EnvHome, home)
	workspace := filepath.Join(home, "workspace")
	shared := filepath.Join(t.TempDir(), "shared")

	boundary, ok := DescribeBoundary(workspace, config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		ExposePaths: []config.ExposePath{
			{Source: shared, Target: shared, Mode: "ro"},
		},
		Docker: config.DockerIsolationConfig{Network: "none"},
	})
	if !ok {
		t.Fatal("DescribeBoundary() = false, want true")
	}
	if boundary.Backend != "Docker" {
		t.Fatalf("Backend = %q, want Docker", boundary.Backend)
	}
	if !boundary.PathBoundary || boundary.RootVisible || boundary.RootWritable || !boundary.ScratchWritable {
		t.Fatalf("unexpected boundary flags: %+v", boundary)
	}
	if boundary.Network {
		t.Fatal("Network = true, want false for network=none")
	}
	if !slices.Contains(boundary.ReadOnly, shared) {
		t.Fatalf("ReadOnly = %v, want %q", boundary.ReadOnly, shared)
	}

	blocked, ok := DescribeBoundary(workspace, config.IsolationConfig{
		Enabled:      true,
		Backend:      config.IsolationBackendDocker,
		BlockNetwork: true,
	})
	if !ok || blocked.Network {
		t.Fatalf("block_network=true boundary = %+v, ok=%v; want Network=false", blocked, ok)
	}
}

func TestDockerEntrypoint(t *testing.T) {
	tests := map[string]string{
		"/bin/sh":              "/bin/sh",
		"/usr/bin/bash":        "/bin/bash",
		"/workspace/run.sh":    "/workspace/run.sh",
		"./sh":                 "./sh",
		"/usr/local/bin/mycmd": "/usr/local/bin/mycmd",
	}
	for input, want := range tests {
		if got := dockerEntrypoint(input); got != want {
			t.Errorf("dockerEntrypoint(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestEnsureDockerCLIEnvKeepsContainerHome(t *testing.T) {
	t.Setenv("DOCKER_HOST", "unix:///tmp/docker.sock")
	t.Setenv("DOCKER_CONFIG", "/tmp/docker-config")
	env := ensureDockerCLIEnv([]string{"HOME=/instance/home"})
	joined := strings.Join(env, "\x00")
	for _, want := range []string{
		"HOME=/instance/home",
		"DOCKER_HOST=unix:///tmp/docker.sock",
		"DOCKER_CONFIG=/tmp/docker-config",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ensureDockerCLIEnv() = %v, want %q", env, want)
		}
	}
}

func TestApplyDockerIsolationMapsRemoteRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "touch out.txt")
	cmd.Dir = workspace
	cmd.Env = []string{"HOME=" + filepath.Join(root, "home")}
	isolationCfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker: config.DockerIsolationConfig{
			Image:      "alpine:3.20",
			Host:       "ssh://builder",
			RemoteRoot: "/srv/picoclaw",
		},
	}
	if err := applyDockerIsolation(cmd, isolationCfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	joined := strings.Join(cmd.Args, "\x00")
	for _, want := range []string{
		"type=bind,source=/srv/picoclaw/workspace,target=" + workspace,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("docker args missing %q: %v", want, cmd.Args)
		}
	}
	if strings.Contains(joined, "source="+root+",") {
		t.Fatalf("local root path leaked into remote mount source: %v", cmd.Args)
	}
}

func TestDockerCommandEntrypointUsesImagePathForBareCommands(t *testing.T) {
	if got := dockerCommandEntrypoint("python3", "/opt/homebrew/bin/python3", ""); got != "python3" {
		t.Fatalf("bare command entrypoint = %q, want python3", got)
	}
	if got := dockerCommandEntrypoint("sh", "/bin/sh", ""); got != "sh" {
		t.Fatalf("bare shell entrypoint = %q, want sh", got)
	}
	if got := dockerCommandEntrypoint("/bin/sh", "/bin/sh", ""); got != "/bin/sh" {
		t.Fatalf("absolute shell entrypoint = %q, want /bin/sh", got)
	}
	if got := dockerCommandEntrypoint("./run.sh", "./run.sh", "/workspace"); got != "/workspace/run.sh" {
		t.Fatalf("relative script entrypoint = %q, want /workspace/run.sh", got)
	}
}

func TestApplyDockerIsolationBareCommandDoesNotMountHostBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	cmd := exec.Command("/opt/host/bin/python3", "--version")
	cmd.Path = "/opt/host/bin/python3"
	cmd.Args = []string{"python3", "--version"}
	cmd.Env = []string{"HOME=" + filepath.Join(root, "home")}
	isolationCfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker:  config.DockerIsolationConfig{Image: "alpine:3.20"},
	}
	if err := applyDockerIsolation(cmd, isolationCfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	joined := strings.Join(cmd.Args, "\x00")
	if !strings.Contains(joined, "--entrypoint\x00python3\x00") {
		t.Fatalf("docker args missing image-PATH entrypoint: %v", cmd.Args)
	}
	if strings.Contains(joined, "/opt/host/bin/python3") {
		t.Fatalf("host command path leaked into docker args: %v", cmd.Args)
	}
}

func TestDockerCLIEnvIgnoresChildConnectionVars(t *testing.T) {
	t.Setenv("HOME", "/host/home")
	t.Setenv("PATH", "/host/bin")
	t.Setenv("SSH_AUTH_SOCK", "/host/ssh.sock")
	t.Setenv("DOCKER_HOST", "tcp://host-daemon:2376")
	t.Setenv("DOCKER_CONTEXT", "host-context")
	t.Setenv("DOCKER_TLS_VERIFY", "1")
	t.Setenv("DOCKER_CERT_PATH", "/host/certs")
	t.Setenv("DOCKER_CONFIG", "/host/docker-config")

	env := dockerCLIEnv([]string{
		"HOME=/instance/home",
		"PATH=/instance/bin",
		"SSH_AUTH_SOCK=/instance/ssh.sock",
		"DOCKER_HOST=tcp://child-daemon:2376",
		"DOCKER_CONTEXT=child-context",
		"DOCKER_TLS_VERIFY=0",
		"DOCKER_CERT_PATH=/instance/certs",
		"DOCKER_CONFIG=/instance/docker-config",
	}, "")
	joined := strings.Join(env, "\x00")
	for _, want := range []string{
		"HOME=/host/home",
		"PATH=/host/bin",
		"SSH_AUTH_SOCK=/host/ssh.sock",
		"DOCKER_HOST=tcp://host-daemon:2376",
		"DOCKER_CONTEXT=host-context",
		"DOCKER_TLS_VERIFY=1",
		"DOCKER_CERT_PATH=/host/certs",
		"DOCKER_CONFIG=/host/docker-config",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("dockerCLIEnv() missing host value %q: %v", want, env)
		}
	}
	for _, unwanted := range []string{"instance", "child-daemon", "child-context"} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("dockerCLIEnv() leaked child value %q: %v", unwanted, env)
		}
	}
}

func TestApplyDockerIsolationImageOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", "true")
	cmd.Env = []string{"HOME=" + filepath.Join(root, "home")}
	isolationCfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker:  config.DockerIsolationConfig{Image: "base:latest"},
	}
	if err := applyDockerIsolation(cmd, isolationCfg, root, "python-mcp:3.13"); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	joined := strings.Join(cmd.Args, "\x00")
	if !strings.Contains(joined, "\x00python-mcp:3.13\x00") {
		t.Fatalf("override image missing from docker args: %v", cmd.Args)
	}
	if strings.Contains(joined, "base:latest") {
		t.Fatalf("base image unexpectedly used: %v", cmd.Args)
	}

	invalid := exec.Command("/bin/sh", "-c", "true")
	invalid.Env = cmd.Env
	if err := applyDockerIsolation(invalid, isolationCfg, root, "bad image"); err == nil {
		t.Fatal("applyDockerIsolation() accepted an invalid override")
	}
}

// fakeDockerOnPath puts a no-op docker CLI first on PATH so the apply step can
// be exercised without a daemon.
func fakeDockerOnPath(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// dockerMountSpecs returns the --mount values of a docker run argument list.
func dockerMountSpecs(args []string) []string {
	var specs []string
	for i, arg := range args {
		if arg == "--mount" && i+1 < len(args) {
			specs = append(specs, args[i+1])
		}
	}
	return specs
}

func TestApplyDockerIsolationWorkingDirMount(t *testing.T) {
	fakeDockerOnPath(t)
	root := t.TempDir()
	if err := PrepareInstanceRoot(root); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace")
	outside := t.TempDir()
	shared := t.TempDir()
	sharedWS := filepath.Join(shared, "ws")
	nested := filepath.Join(sharedWS, "sub")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		dir    string
		expose []config.ExposePath
		want   []string // mounts that must be present
		deny   string   // target that must not be mounted (empty: skip)
	}{
		{
			name: "uncovered cwd is read-only",
			dir:  outside,
			want: []string{"type=bind,source=" + outside + ",target=" + outside + ",readonly"},
		},
		{
			name: "cwd in workspace adds no mount",
			dir:  workspace,
			want: []string{"type=bind,source=" + workspace + ",target=" + workspace},
		},
		{
			name: "cwd under a deeper read-only rule keeps it",
			dir:  nested,
			expose: []config.ExposePath{
				{Source: sharedWS, Target: sharedWS, Mode: "ro"},
				{Source: shared, Target: shared, Mode: "rw"},
			},
			want: []string{"type=bind,source=" + sharedWS + ",target=" + sharedWS + ",readonly"},
			deny: nested,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command("/bin/sh", "-c", "true")
			cmd.Dir = tc.dir
			cfg := config.IsolationConfig{
				Enabled:     true,
				Backend:     config.IsolationBackendDocker,
				ExposePaths: tc.expose,
				Docker:      config.DockerIsolationConfig{Image: "alpine:3.20"},
			}
			if err := applyDockerIsolation(cmd, cfg, root, ""); err != nil {
				t.Fatalf("applyDockerIsolation() error = %v", err)
			}
			defer Release(cmd)
			specs := dockerMountSpecs(cmd.Args)
			for _, want := range tc.want {
				if !slices.Contains(specs, want) {
					t.Fatalf("mounts = %v, missing %q", specs, want)
				}
			}
			if tc.deny != "" {
				for _, spec := range specs {
					if strings.Contains(spec, "target="+tc.deny) {
						t.Fatalf("redundant mount for covered cwd %s: %v", tc.deny, specs)
					}
				}
			}
		})
	}
}

func TestApplyDockerIsolationClearsHostLookupError(t *testing.T) {
	fakeDockerOnPath(t)
	root := t.TempDir()
	if err := PrepareInstanceRoot(root); err != nil {
		t.Fatal(err)
	}
	// Only the image provides this command, so the host PATH lookup fails.
	cmd := exec.Command("picoclaw-image-only-tool", "--version")
	if cmd.Err == nil {
		t.Skip("command unexpectedly exists on the host PATH")
	}
	cfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker:  config.DockerIsolationConfig{Image: "alpine:3.20"},
	}
	if err := applyDockerIsolation(cmd, cfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	defer Release(cmd)
	if cmd.Err != nil {
		t.Fatalf("cmd.Err = %v, want nil after the docker rewrite", cmd.Err)
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run() error = %v, want the docker CLI to start", err)
	}
}

func TestOrphanContainerIDs(t *testing.T) {
	alive := func(pid int) bool { return pid == 100 }
	out := strings.Join([]string{
		"dead1 box:7",        // owner gone: reap
		"live1 box:100",      // owner alive: keep
		"other1 elsewhere:7", // another host: keep
		"legacy1 ",           // no owner label (older version): keep
		"bad1 box:abc",       // malformed owner: keep
		"nohost1 :7",         // unknown hostname: keep
		"",
		"dead2 box:8",
	}, "\n")
	got := orphanContainerIDs(out, "box", alive)
	if want := []string{"dead1", "dead2"}; !slices.Equal(got, want) {
		t.Fatalf("orphanContainerIDs() = %v, want %v", got, want)
	}
}

func TestReapOrphanDockerContainers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	host, _ := os.Hostname()
	binDir := t.TempDir()
	log := filepath.Join(binDir, "rm.log")
	script := fmt.Sprintf(`#!/bin/sh
case "$1" in
ps) printf 'dead1 %[1]s:2147483646\nlive1 %[1]s:%[2]d\nother1 elsewhere:2147483646\n' ;;
rm) echo "$@" > %[3]s ;;
esac
`, host, os.Getpid(), log)
	if err := os.WriteFile(filepath.Join(binDir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	reapOrphanDockerContainers(filepath.Join(binDir, "docker"), "")
	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatalf("docker rm was not called: %v", err)
	}
	if strings.TrimSpace(string(got)) != "rm -f dead1" {
		t.Fatalf("docker rm args = %q, want only the dead owner's container", got)
	}
}

func TestBuildDockerRunArgsLabelsOwner(t *testing.T) {
	args := buildDockerRunArgs("/bin/sh", []string{"sh"}, nil,
		config.DockerIsolationConfig{Image: "alpine:3.20"}, "picoclaw-x", "", nil, false)
	want := dockerOwnerLabel + "=" + dockerOwner()
	if !slices.Contains(args, want) {
		t.Fatalf("docker args missing owner label %q: %v", want, args)
	}
}

func TestEnsureDockerImagePullsMissingImageOnce(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	dir := t.TempDir()
	pulls := filepath.Join(dir, "pulls.log")
	present := filepath.Join(dir, "present")
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
"image inspect") [ -f %[1]s ] ;;
"pull --quiet") echo "$@" >> %[2]s; touch %[1]s ;;
esac
`, present, pulls)
	dockerPath := filepath.Join(dir, "docker")
	if err := os.WriteFile(dockerPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.DockerIsolationConfig{Image: "picoclaw-test/" + t.Name() + ":1"}
	for range 2 {
		if err := ensureDockerImage(dockerPath, cfg); err != nil {
			t.Fatalf("ensureDockerImage() error = %v", err)
		}
	}
	got, err := os.ReadFile(pulls)
	if err != nil {
		t.Fatalf("docker pull was not called: %v", err)
	}
	if want := "pull --quiet " + cfg.Image + "\n"; string(got) != want {
		t.Fatalf("pull log = %q, want exactly one pull %q", got, want)
	}
}

func TestEnsureDockerImagePolicies(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls.log")
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %[1]s
case "$1" in
image) exit 1 ;;
pull) echo "denied: requested access to the resource is denied" >&2; exit 1 ;;
esac
`, calls)
	dockerPath := filepath.Join(dir, "docker")
	if err := os.WriteFile(dockerPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	for _, policy := range []string{"always", "never"} {
		cfg := config.DockerIsolationConfig{Image: "picoclaw-test/" + t.Name() + ":" + policy, Pull: policy}
		if err := ensureDockerImage(dockerPath, cfg); err != nil {
			t.Fatalf("pull=%s: ensureDockerImage() error = %v, want docker run to decide", policy, err)
		}
	}
	if _, err := os.Stat(calls); err == nil {
		t.Fatal("pull=always/never must not touch the docker CLI before docker run")
	}

	cfg := config.DockerIsolationConfig{Image: "picoclaw-test/" + t.Name() + ":missing"}
	err := ensureDockerImage(dockerPath, cfg)
	if err == nil || !strings.Contains(err.Error(), "denied: requested access") ||
		!strings.Contains(err.Error(), cfg.Image) {
		t.Fatalf("ensureDockerImage() error = %v, want the pull failure naming the image", err)
	}
	if err := ensureDockerImage(dockerPath, cfg); err == nil {
		t.Fatal("a failed pull must not be remembered as ready")
	}
}

// startFakeDockerRun applies Docker isolation to a command and starts it
// against a fake docker CLI. The CLI logs `rm` calls to the returned file;
// `run` exits immediately, or hangs until killed when hang is true.
func startFakeDockerRun(t *testing.T, hang bool) (*exec.Cmd, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX shell script as a fake docker CLI")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "rm.log")
	run := "exit 0"
	if hang {
		run = "exec sleep 30"
	}
	script := fmt.Sprintf("#!/bin/sh\ncase \"$1\" in\nrm) echo \"$@\" >> %s ;;\nrun) %s ;;\nesac\n", log, run)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := t.TempDir()
	if err := PrepareInstanceRoot(root); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", "true")
	cfg := config.IsolationConfig{
		Enabled: true,
		Backend: config.IsolationBackendDocker,
		Docker:  config.DockerIsolationConfig{Image: "alpine:3.20"},
	}
	if err := applyDockerIsolation(cmd, cfg, root, ""); err != nil {
		t.Fatalf("applyDockerIsolation() error = %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if err := postStartDockerIsolation(cmd, cfg, root); err != nil {
		t.Fatal(err)
	}
	return cmd, log
}

func readRemoveLog(t *testing.T, log string) string {
	t.Helper()
	got, err := os.ReadFile(log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(got)
}

func TestReleaseRemovesContainerOfKilledCLI(t *testing.T) {
	cmd, log := startFakeDockerRun(t, true)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	Release(cmd)
	if got := readRemoveLog(t, log); !strings.HasPrefix(got, "rm -f picoclaw-") {
		t.Fatalf("docker rm log = %q, want the killed CLI's container removed", got)
	}
}

func TestReleaseKeepsCleanExitAlone(t *testing.T) {
	cmd, log := startFakeDockerRun(t, false)
	_ = cmd.Wait()
	Release(cmd)
	if got := readRemoveLog(t, log); got != "" {
		t.Fatalf("docker rm log = %q, want no cleanup: --rm already removed the container", got)
	}
}

func TestCleanupRemovesContainerOnceBeforeWait(t *testing.T) {
	cmd, log := startFakeDockerRun(t, true)
	_ = cmd.Process.Kill()
	Cleanup(cmd)
	_ = cmd.Wait()
	Release(cmd)
	got := readRemoveLog(t, log)
	if !strings.HasPrefix(got, "rm -f picoclaw-") || strings.Count(got, "rm -f") != 1 {
		t.Fatalf("docker rm log = %q, want exactly one removal", got)
	}
}
