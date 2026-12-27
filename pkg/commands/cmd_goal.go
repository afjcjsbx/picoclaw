package commands

import "context"

func goalCommand() Definition {
	return Definition{
		Name:        "goal",
		Description: "Set a standing goal PicoClaw works on across turns until achieved",
		Usage:       "/goal [text | -- <text> | status | pause | resume [N] | continue [N] | clear]",
		Handler: func(ctx context.Context, req Request, rt *Runtime) error {
			if rt == nil || rt.GoalCommand == nil {
				return req.Reply(unavailableMsg)
			}
			reply, err := rt.GoalCommand(ctx, CommandArguments(req.Text))
			if err != nil {
				return err
			}
			if reply == "" {
				return nil
			}
			return req.Reply(reply)
		},
	}
}
