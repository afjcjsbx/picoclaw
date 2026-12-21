package commands

import (
	"context"
	"strings"
)

func learnCommand() Definition {
	return Definition{
		Name:        "learn",
		Description: "Run an explicit evolution review, optionally focused on a task or correction",
		Usage:       "/learn [focus]",
		Handler: func(_ context.Context, req Request, rt *Runtime) error {
			if rt == nil || rt.TriggerEvolution == nil {
				return req.Reply(unavailableMsg)
			}
			args := strings.Fields(req.Text)
			focus := ""
			if len(args) > 1 {
				focus = strings.TrimSpace(strings.Join(args[1:], " "))
			}
			if err := rt.TriggerEvolution(focus); err != nil {
				return req.Reply("Failed to start evolution review: " + err.Error())
			}
			if focus == "" {
				return req.Reply("Evolution review requested.")
			}
			return req.Reply("Evolution review requested with focus: " + focus)
		},
	}
}
