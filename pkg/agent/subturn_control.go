package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/sipeed/picoclaw/pkg/providers"
	"github.com/sipeed/picoclaw/pkg/tools"
)

var errSubagentNotFound = errors.New("running subagent not found")

// subagentController adapts the live turn registry to the spawn_status control
// actions. Every lookup walks the caller's own turn tree, so a child from
// another conversation cannot be stopped or steered.
type subagentController struct {
	al *AgentLoop
}

func newSubagentController(al *AgentLoop) tools.SubagentController {
	return &subagentController{al: al}
}

func (c *subagentController) StopSubagent(sessionKey, childID string) error {
	if _, err := c.findSubagent(sessionKey, childID); err != nil {
		return err
	}
	return c.al.HardAbort(childID)
}

func (c *subagentController) SteerSubagent(sessionKey, childID, message string) error {
	info, err := c.findSubagent(sessionKey, childID)
	if err != nil {
		return err
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return errors.New("steering message is empty")
	}
	return c.al.enqueueSteeringMessage(
		childID,
		info.AgentID,
		providers.Message{Role: "user", Content: message},
	)
}

func (c *subagentController) findSubagent(sessionKey, childID string) (ActiveTurnInfo, error) {
	if c == nil || c.al == nil {
		return ActiveTurnInfo{}, errors.New("agent runtime unavailable")
	}
	if strings.TrimSpace(sessionKey) == "" {
		return ActiveTurnInfo{}, errors.New("session context is required")
	}
	if strings.TrimSpace(childID) == "" {
		return ActiveTurnInfo{}, errors.New("child_id is required")
	}
	for _, info := range c.al.GetActiveTurnTree(sessionKey) {
		if info.ChildID == childID && info.Depth > 0 {
			return info, nil
		}
	}
	return ActiveTurnInfo{}, fmt.Errorf("%w: %s", errSubagentNotFound, childID)
}

var _ tools.SubagentController = (*subagentController)(nil)
