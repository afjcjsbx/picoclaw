// Package fork manages PicoClaw child gateway processes spawned by the fork
// tool and exposes the environment contract shared by the parent process and
// the child runtime.
package fork

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// EnvChild marks a gateway process started as a forked child.
	EnvChild = "PICOCLAW_FORK_CHILD"
	// EnvChildID is the unique child identifier chosen by the parent.
	EnvChildID = "PICOCLAW_FORK_CHILD_ID"
	// EnvA2APort is the loopback port the child's A2A channel listens on.
	EnvA2APort = "PICOCLAW_FORK_A2A_PORT"
	// EnvA2AToken is the bearer token for the child's A2A channel.
	EnvA2AToken = "PICOCLAW_FORK_A2A_TOKEN"
	// EnvGatewayPort is the loopback port for the child's gateway health server.
	EnvGatewayPort = "PICOCLAW_FORK_GATEWAY_PORT"
	// EnvName is the A2A peer name (and Agent Card name) of the child.
	EnvName = "PICOCLAW_FORK_NAME"
	// EnvDescription is the Agent Card description of the child.
	EnvDescription = "PICOCLAW_FORK_DESCRIPTION"
	// EnvParentPID is the PID of the parent process; the child exits when it
	// disappears so forked processes do not outlive their parent.
	EnvParentPID = "PICOCLAW_FORK_PARENT_PID"
)

// ChildOptions is the runtime configuration passed from the parent to a
// forked gateway child through the environment.
type ChildOptions struct {
	ID          string
	Name        string
	Description string
	Token       string
	A2APort     int
	GatewayPort int
	ParentPID   int
}

// Env renders the options as KEY=VALUE entries for exec.Cmd.Env.
func (o ChildOptions) Env() []string {
	env := []string{
		EnvChild + "=1",
		EnvChildID + "=" + o.ID,
		EnvA2APort + "=" + strconv.Itoa(o.A2APort),
		EnvA2AToken + "=" + o.Token,
		EnvGatewayPort + "=" + strconv.Itoa(o.GatewayPort),
		EnvName + "=" + o.Name,
		EnvDescription + "=" + o.Description,
	}
	if o.ParentPID > 0 {
		env = append(env, EnvParentPID+"="+strconv.Itoa(o.ParentPID))
	}
	return env
}

// ChildOptionsFromEnv parses the fork child contract from the current process
// environment. It returns ok=false for a normal (non-child) gateway start.
func ChildOptionsFromEnv() (*ChildOptions, bool, error) {
	if strings.TrimSpace(os.Getenv(EnvChild)) == "" {
		return nil, false, nil
	}
	opts := &ChildOptions{
		ID:          strings.TrimSpace(os.Getenv(EnvChildID)),
		Name:        strings.TrimSpace(os.Getenv(EnvName)),
		Description: os.Getenv(EnvDescription),
		Token:       os.Getenv(EnvA2AToken),
	}
	if opts.ID == "" {
		return nil, true, fmt.Errorf("fork child: %s is required", EnvChildID)
	}
	if !validID(opts.ID) {
		return nil, true, fmt.Errorf("fork child: invalid %s %q", EnvChildID, opts.ID)
	}
	var err error
	if opts.A2APort, err = positiveEnvInt(EnvA2APort); err != nil {
		return nil, true, err
	}
	if opts.GatewayPort, err = positiveEnvInt(EnvGatewayPort); err != nil {
		return nil, true, err
	}
	if raw := strings.TrimSpace(os.Getenv(EnvParentPID)); raw != "" {
		opts.ParentPID, err = strconv.Atoi(raw)
		if err != nil || opts.ParentPID <= 0 {
			return nil, true, fmt.Errorf("fork child: invalid %s %q", EnvParentPID, raw)
		}
	}
	if opts.Name == "" {
		opts.Name = "fork-" + opts.ID
	}
	return opts, true, nil
}

func positiveEnvInt(key string) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 || v > 65535 {
		return 0, fmt.Errorf("fork child: invalid %s %q", key, raw)
	}
	return v, nil
}

// RuntimeDir is the per-child runtime directory under a PicoClaw home. It
// holds child logs and isolated runtime state (exec session journal, etc.).
func RuntimeDir(home, childID string) string {
	return filepath.Join(home, "forks", childID)
}

func validID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return id != "." && id != ".."
}
