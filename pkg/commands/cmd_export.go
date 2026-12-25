package commands

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const exportUsage = "/export [markdown|json] [--no-tools]"

type exportRequest struct {
	format       ExportFormat
	includeTools bool
}

func exportCommand() Definition {
	return Definition{
		Name:        "export",
		Description: "Export the current conversation as Markdown or JSON",
		Usage:       exportUsage,
		ReadOnly:    true,
		Handler: func(ctx context.Context, req Request, rt *Runtime) error {
			parsed, err := parseExportArgs(req.Text)
			if err != nil {
				return req.Reply(err.Error() + ". Usage: " + exportUsage)
			}
			if rt == nil || rt.GetHistory == nil {
				return req.Reply(unavailableMsg)
			}

			history, err := rt.GetHistory(ctx)
			if err != nil {
				return req.Reply("Failed to read conversation history: " + err.Error())
			}
			if len(history) == 0 {
				return req.Reply("No conversation history to export.")
			}

			result, err := BuildExport(history, ExportOptions{
				Format:       parsed.format,
				IncludeTools: parsed.includeTools,
				SessionKey:   rt.SessionKey,
				ExportedAt:   time.Now().UTC(),
			})
			if err != nil {
				return req.Reply("Failed to export conversation: " + err.Error())
			}

			if rt.SendFile != nil {
				caption := exportCaption(parsed.format, parsed.includeTools)
				if err := rt.SendFile(ctx, result.Filename, result.ContentType, result.Content, caption); err != nil {
					return req.Reply("Failed to send export file: " + err.Error())
				}
				return nil
			}
			return req.Reply(string(result.Content))
		},
	}
}

func parseExportArgs(text string) (exportRequest, error) {
	parsed := exportRequest{
		format:       ExportFormatMarkdown,
		includeTools: true,
	}
	seenFormat := false
	for _, arg := range SplitCommandArguments(CommandArguments(text)) {
		switch strings.ToLower(strings.TrimSpace(arg)) {
		case "md", "markdown":
			if seenFormat {
				return parsed, fmt.Errorf("only one export format can be specified")
			}
			parsed.format = ExportFormatMarkdown
			seenFormat = true
		case "json":
			if seenFormat {
				return parsed, fmt.Errorf("only one export format can be specified")
			}
			parsed.format = ExportFormatJSON
			seenFormat = true
		case "--no-tools", "--without-tools", "--no-tool-usage":
			parsed.includeTools = false
		default:
			if strings.HasPrefix(arg, "-") {
				return parsed, fmt.Errorf("unknown option %q", arg)
			}
			return parsed, fmt.Errorf("unknown export format %q", arg)
		}
	}
	return parsed, nil
}

func exportCaption(format ExportFormat, includeTools bool) string {
	label := "Markdown"
	if format == ExportFormatJSON {
		label = "JSON"
	}
	if includeTools {
		return "Conversation export (" + label + ", including tool usage)"
	}
	return "Conversation export (" + label + ", tool usage excluded)"
}
