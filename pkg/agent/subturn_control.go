package agent

import (
	"errors"
	"fmt"
	"strings"

	"github.com/afjcjsbx/picoclaw/pkg/providers"
	"github.com/afjcjsbx/picoclaw/pkg/tools"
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
	// The caller already receives "Stopped subagent ..."; a later canceled
	// follow-up would be a duplicate. Mark the child before HardAbort so the
	// asynchronous delivery path drops its result. The recent roster still
	// records the canceled outcome.
	var child *turnState
	if value, ok := c.al.activeTurnStates.Load(childID); ok {
		child, _ = value.(*turnState)
	}
	if child != nil {
		child.suppressResultDelivery.Store(true)
	}
	if err := c.al.HardAbort(childID); err != nil {
		if child != nil {
			child.suppressResultDelivery.Store(false)
		}
		return err
	}
	return nil
}

func suppressSubTurnDelivery(ts *turnState) bool {
	return ts != nil && ts.suppressResultDelivery.Load()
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
