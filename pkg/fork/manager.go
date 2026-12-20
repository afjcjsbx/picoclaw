package fork

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/afjcjsbx/picoclaw/pkg/a2a"
	"github.com/afjcjsbx/picoclaw/pkg/config"
)

const (
	defaultReadyTimeout = 20 * time.Second
	defaultKillGrace    = 5 * time.Second
	readyPollInterval   = 100 * time.Millisecond
	maxLogTailBytes     = 4 << 10
)

var (
	// ErrChildNotFound is returned when a child id is not owned by this manager.
	ErrChildNotFound = errors.New("fork child not found")
	// ErrChildExited is returned by Kill when the child process had already
	// exited; the entry is still cleaned up.
	ErrChildExited = errors.New("fork child already exited")
)

var childNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// Child describes a running forked PicoClaw gateway process.
type Child struct {
	ID          string
	Name        string
	Token       string
	URL         string
	PID         int
	A2APort     int
	GatewayPort int
	RuntimeDir  string
	StartedAt   time.Time
}

// Config configures a Manager. Zero values resolve to the current process
// environment and PicoClaw defaults.
type Config struct {
	HomePath   string
	ConfigPath string
	Binary     string
	// ExtraEnv is appended to the child environment (used by tests).
	ExtraEnv []string
	// ReadyTimeout bounds how long Spawn waits for the child's A2A endpoint.
	ReadyTimeout time.Duration
	// KillGrace is how long Kill waits after SIGTERM before forcing the exit.
	KillGrace time.Duration
	// Command overrides how the child command is built (used by tests). The
	// manager still supplies environment, stdio and process-group handling.
	Command func(opts ChildOptions) (*exec.Cmd, error)
}

type proc struct {
	child      Child
	cmd        *exec.Cmd
	done       chan struct{}
	waitErr    error
	killing    bool
	runtimeDir string
}

// Manager owns the forked child processes spawned by one agent runtime.
type Manager struct {
	cfg     Config
	baseEnv []string

	mu       sync.Mutex
	children map[string]*proc
	names    map[string]string
}

// NewManager creates a Manager.
func NewManager(cfg Config) *Manager {
	return &Manager{
		cfg:      cfg,
		baseEnv:  os.Environ(),
		children: map[string]*proc{},
		names:    map[string]string{},
	}
}

func (m *Manager) homePath() string {
	if strings.TrimSpace(m.cfg.HomePath) != "" {
		return m.cfg.HomePath
	}
	return config.GetHome()
}

func (m *Manager) configPath() string {
	if strings.TrimSpace(m.cfg.ConfigPath) != "" {
		return m.cfg.ConfigPath
	}
	if p := os.Getenv(config.EnvConfig); p != "" {
		return p
	}
	return filepath.Join(m.homePath(), "config.json")
}

func (m *Manager) readyTimeout() time.Duration {
	if m.cfg.ReadyTimeout > 0 {
		return m.cfg.ReadyTimeout
	}
	return defaultReadyTimeout
}

func (m *Manager) killGrace() time.Duration {
	if m.cfg.KillGrace > 0 {
		return m.cfg.KillGrace
	}
	return defaultKillGrace
}

// Spawn starts a new PicoClaw gateway child using the current configuration.
// An empty name generates a unique "fork-<id>" peer name.
func (m *Manager) Spawn(ctx context.Context, name string) (*Child, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)

	m.mu.Lock()
	id := m.newIDLocked()
	if name == "" {
		name = "fork-" + id
	}
	if !childNamePattern.MatchString(name) {
		m.mu.Unlock()
		return nil, fmt.Errorf(
			"invalid fork name %q: use 1-64 chars of letters, digits, '.', '_' or '-'", name)
	}
	if existing, exists := m.names[name]; exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("fork name %q is already used by child %s", name, existing)
	}
	m.names[name] = id
	m.mu.Unlock()

	cleanupReservation := func() {
		m.mu.Lock()
		if m.names[name] == id {
			delete(m.names, name)
		}
		m.mu.Unlock()
	}

	home := m.homePath()
	cfgPath := m.configPath()
	runtimeDir := RuntimeDir(home, id)
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		cleanupReservation()
		return nil, fmt.Errorf("create fork runtime dir: %w", err)
	}

	a2aPort, err := freePort()
	if err != nil {
		cleanupReservation()
		_ = os.RemoveAll(runtimeDir)
		return nil, fmt.Errorf("allocate A2A port: %w", err)
	}
	gatewayPort, err := freePort()
	for err == nil && gatewayPort == a2aPort {
		gatewayPort, err = freePort()
	}
	if err != nil {
		cleanupReservation()
		_ = os.RemoveAll(runtimeDir)
		return nil, fmt.Errorf("allocate gateway port: %w", err)
	}

	opts := ChildOptions{
		ID:          id,
		Name:        name,
		Description: "Forked PicoClaw child process " + name,
		Token:       newToken(),
		A2APort:     a2aPort,
		GatewayPort: gatewayPort,
		ParentPID:   os.Getpid(),
	}

	cmd, err := m.buildCommand(opts)
	if err != nil {
		cleanupReservation()
		_ = os.RemoveAll(runtimeDir)
		return nil, err
	}
	cmd.Env = m.childEnv(opts, home, cfgPath)
	prepareCommand(cmd)

	stdoutPath := filepath.Join(runtimeDir, "stdout.log")
	stdoutFile, err := os.OpenFile(stdoutPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		cleanupReservation()
		_ = os.RemoveAll(runtimeDir)
		return nil, fmt.Errorf("open fork child log: %w", err)
	}
	cmd.Stdout = stdoutFile
	cmd.Stderr = stdoutFile

	if err := cmd.Start(); err != nil {
		_ = stdoutFile.Close()
		cleanupReservation()
		_ = os.RemoveAll(runtimeDir)
		return nil, fmt.Errorf("start fork child: %w", err)
	}
	_ = stdoutFile.Close()

	child := Child{
		ID:          id,
		Name:        name,
		Token:       opts.Token,
		URL:         fmt.Sprintf("http://127.0.0.1:%d", a2aPort),
		PID:         cmd.Process.Pid,
		A2APort:     a2aPort,
		GatewayPort: gatewayPort,
		RuntimeDir:  runtimeDir,
		StartedAt:   time.Now(),
	}
	p := &proc{
		child:      child,
		cmd:        cmd,
		done:       make(chan struct{}),
		runtimeDir: runtimeDir,
	}

	m.mu.Lock()
	m.children[id] = p
	m.mu.Unlock()

	go func() {
		err := cmd.Wait()
		m.mu.Lock()
		p.waitErr = err
		m.mu.Unlock()
		close(p.done)
	}()

	if err := m.waitReady(ctx, p); err != nil {
		_ = m.terminateProc(context.Background(), p)
		m.mu.Lock()
		delete(m.children, id)
		delete(m.names, name)
		m.mu.Unlock()
		_ = os.RemoveAll(runtimeDir)
		return nil, err
	}

	out := child
	return &out, nil
}

func (m *Manager) newIDLocked() string {
	for {
		var b [4]byte
		_, _ = rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		if _, exists := m.children[id]; !exists {
			return id
		}
	}
}

func (m *Manager) buildCommand(opts ChildOptions) (*exec.Cmd, error) {
	if m.cfg.Command != nil {
		cmd, err := m.cfg.Command(opts)
		if err != nil {
			return nil, fmt.Errorf("build fork child command: %w", err)
		}
		if cmd == nil {
			return nil, errors.New("build fork child command: nil command")
		}
		return cmd, nil
	}
	binary := m.cfg.Binary
	if strings.TrimSpace(binary) == "" {
		binary = findPicoclawBinary()
	}
	// --allow-empty keeps the child bootable even when the parent was started
	// with --allow-empty and no default model is configured.
	return exec.Command(binary, "gateway", "--allow-empty"), nil
}

func (m *Manager) childEnv(opts ChildOptions, home, cfgPath string) []string {
	out := make([]string, 0, len(m.baseEnv)+len(opts.Env())+8)
	for _, entry := range m.baseEnv {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PICOCLAW_FORK_") ||
			strings.EqualFold(name, config.EnvHome) ||
			strings.EqualFold(name, config.EnvConfig) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out,
		config.EnvHome+"="+home,
		config.EnvConfig+"="+cfgPath,
	)
	out = append(out, opts.Env()...)
	out = append(out, m.cfg.ExtraEnv...)
	return out
}

func (m *Manager) waitReady(ctx context.Context, p *proc) error {
	client := &a2a.Client{
		HTTP:    &http.Client{Timeout: 2 * time.Second},
		BaseURL: p.child.URL,
		Token:   p.child.Token,
	}
	waitCtx, cancel := context.WithTimeout(ctx, m.readyTimeout())
	defer cancel()

	var lastErr error
	for {
		select {
		case <-p.done:
			return m.exitedBeforeReadyError(p)
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			msg := fmt.Sprintf("fork child %s did not become ready within %s",
				p.child.ID, m.readyTimeout())
			if lastErr != nil {
				msg += ": " + lastErr.Error()
			}
			if tail := readLogTail(p.runtimeDir); tail != "" {
				msg += "\nlogs:\n" + tail
			}
			return errors.New(msg)
		default:
		}

		attemptCtx, attemptCancel := context.WithTimeout(waitCtx, 2*time.Second)
		_, err := client.Card(attemptCtx)
		if err == nil {
			err = client.Call(attemptCtx, "ListTasks", map[string]any{}, nil)
		}
		attemptCancel()
		if err == nil {
			return nil
		}
		lastErr = err

		timer := time.NewTimer(readyPollInterval)
		select {
		case <-p.done:
			timer.Stop()
			return m.exitedBeforeReadyError(p)
		case <-waitCtx.Done():
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (m *Manager) exitedBeforeReadyError(p *proc) error {
	m.mu.Lock()
	waitErr := p.waitErr
	m.mu.Unlock()
	msg := fmt.Sprintf("fork child %s exited before its A2A endpoint was ready", p.child.ID)
	if waitErr != nil {
		msg += ": " + waitErr.Error()
	}
	if tail := readLogTail(p.runtimeDir); tail != "" {
		msg += "\nlogs:\n" + tail
	}
	return errors.New(msg)
}

// Get returns a snapshot of one child.
func (m *Manager) Get(id string) (*Child, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.children[id]
	if !ok {
		return nil, false
	}
	out := p.child
	return &out, true
}

// List returns all tracked children sorted by start time.
func (m *Manager) List() []Child {
	m.mu.Lock()
	out := make([]Child, 0, len(m.children))
	for _, p := range m.children {
		out = append(out, p.child)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].StartedAt.Before(out[j].StartedAt) })
	return out
}

// Kill stops the child process (gracefully first, then forcibly) and removes
// its runtime directory. If the process already exited, it returns the child
// together with ErrChildExited after cleaning up.
func (m *Manager) Kill(ctx context.Context, id string) (*Child, error) {
	m.mu.Lock()
	p, ok := m.children[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrChildNotFound, id)
	}
	if p.killing {
		m.mu.Unlock()
		return nil, fmt.Errorf("fork child %s is already being stopped", id)
	}
	p.killing = true
	select {
	case <-p.done:
		m.mu.Unlock()
		m.forget(id, p.child.Name)
		_ = os.RemoveAll(p.runtimeDir)
		out := p.child
		return &out, ErrChildExited
	default:
	}
	m.mu.Unlock()

	terminateErr := m.terminateProc(ctx, p)
	if terminateErr != nil {
		m.mu.Lock()
		p.killing = false
		m.mu.Unlock()
		out := p.child
		return &out, terminateErr
	}
	m.forget(id, p.child.Name)
	_ = os.RemoveAll(p.runtimeDir)
	out := p.child
	return &out, nil
}

func (m *Manager) forget(id, name string) {
	m.mu.Lock()
	delete(m.children, id)
	if m.names[name] == id {
		delete(m.names, name)
	}
	m.mu.Unlock()
}

func (m *Manager) terminateProc(ctx context.Context, p *proc) error {
	grace := m.killGrace()
	// Kill must still clean up if the caller's ctx is already canceled.
	_ = ctx
	return terminateProcess(p.cmd, p.done, grace)
}

// Close stops every tracked child. It is safe to call multiple times.
func (m *Manager) Close(ctx context.Context) error {
	children := m.List()
	var errs []error
	for _, child := range children {
		if _, err := m.Kill(ctx, child.ID); err != nil && !errors.Is(err, ErrChildExited) &&
			!errors.Is(err, ErrChildNotFound) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

func newToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func readLogTail(dir string) string {
	var parts []string
	for _, name := range []string{"stdout.log", "gateway.log"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil || len(data) == 0 {
			continue
		}
		if len(data) > maxLogTailBytes {
			data = data[len(data)-maxLogTailBytes:]
		}
		text := strings.TrimSpace(string(data))
		if text != "" {
			parts = append(parts, name+":\n"+text)
		}
	}
	return strings.Join(parts, "\n")
}

// findPicoclawBinary locates the executable used to launch a child gateway.
func findPicoclawBinary() string {
	binaryName := "picoclaw"
	if runtime.GOOS == "windows" {
		binaryName = "picoclaw.exe"
	}
	if p := strings.TrimSpace(os.Getenv(config.EnvBinary)); p != "" {
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		base := strings.ToLower(filepath.Base(exe))
		if strings.Contains(base, "picoclaw") && !strings.HasSuffix(base, ".test") {
			return exe
		}
		candidate := filepath.Join(filepath.Dir(exe), binaryName)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return binaryName
}

// ProcessAlive reports whether pid refers to a live process.
func ProcessAlive(pid int) bool {
	return processAlive(pid)
}
