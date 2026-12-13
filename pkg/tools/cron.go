package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sipeed/picoclaw/pkg/bus"
	"github.com/sipeed/picoclaw/pkg/config"
	"github.com/sipeed/picoclaw/pkg/constants"
	"github.com/sipeed/picoclaw/pkg/cron"
	toolshared "github.com/sipeed/picoclaw/pkg/tools/shared"
	"github.com/sipeed/picoclaw/pkg/utils"
)

// JobExecutor is the interface for executing cron jobs through the agent
type JobExecutor interface {
	ProcessDirectWithChannel(ctx context.Context, content, sessionKey, channel, chatID string) (string, error)
	// ProcessScheduledWithChannel runs a scheduled turn in an existing
	// conversation without persisting the cron prompt there.
	ProcessScheduledWithChannel(ctx context.Context, content, sessionKey, channel, chatID string) (string, error)
	// DeliverResponse sends response to the outbound bus only when the agent
	// did not already deliver content through the message tool in this round.
	// It reports the channel delivery error when the reply could not be sent.
	DeliverResponse(ctx context.Context, channel, chatID, sessionKey, response string) error
	// DeliverScheduledResponse sends a scheduled reply and records it in the
	// target conversation, while using producerKey for the producer's own
	// session bookkeeping.
	DeliverScheduledResponse(
		ctx context.Context,
		channel, chatID, targetSessionKey, producerKey, response string,
	) error
	// DeliverMessage sends a command job's output to the job's channel and
	// reports the channel delivery error when it could not be sent.
	DeliverMessage(ctx context.Context, channel, chatID, content string) error
}

// CronTool provides scheduling capabilities for the agent
type CronTool struct {
	cronService           *cron.CronService
	executor              JobExecutor
	msgBus                *bus.MessageBus
	execTool              *ExecTool
	allowCommand          bool
	execEnabled           bool
	commandAllowedRemotes []string
}

// NewCronTool creates a new CronTool
// execTimeout: 0 means no timeout, >0 sets the timeout duration
func NewCronTool(
	cronService *cron.CronService, executor JobExecutor, msgBus *bus.MessageBus, workspace string, restrict bool,
	execTimeout time.Duration, config *config.Config,
) (*CronTool, error) {
	allowCommand := true
	execEnabled := true
	var commandAllowedRemotes []string
	if config != nil {
		allowCommand = config.Tools.Cron.AllowCommand
		execEnabled = config.Tools.Exec.Enabled
		commandAllowedRemotes = config.Tools.Cron.CommandAllowedRemotes
	}

	var execTool *ExecTool
	if execEnabled {
		var err error
		execTool, err = NewExecToolWithConfig(workspace, restrict, config)
		if err != nil {
			return nil, fmt.Errorf("unable to configure exec tool: %w", err)
		}
	}

	if execTool != nil {
		execTool.SetTimeout(execTimeout)
		// Cron command jobs run synchronously and consume the output in the
		// same call, so they keep their configured timeout instead of being
		// promoted to a tracked background session at the exec foreground cap.
		execTool.DisableBackgroundPromotion()
	}
	return &CronTool{
		cronService:           cronService,
		executor:              executor,
		msgBus:                msgBus,
		execTool:              execTool,
		allowCommand:          allowCommand,
		execEnabled:           execEnabled,
		commandAllowedRemotes: commandAllowedRemotes,
	}, nil
}

// Name returns the tool name
func (t *CronTool) Name() string {
	return "cron"
}

// Description returns the tool description
func (t *CronTool) Description() string {
	return `Schedule, inspect, and update reminders, tasks, or system commands. 
IMPORTANT: When user asks to be reminded or scheduled, you MUST call this tool. 
Use 'at_seconds' for one-time reminders (e.g., 'remind me in 10 minutes' → at_seconds=600). 
Use 'every_seconds' ONLY for recurring tasks (e.g., 'every 2 hours' → every_seconds=7200). 
Use 'cron_expr' for complex recurring schedules. 
Use 'timezone' with 'cron_expr' to evaluate it in a specific IANA zone (e.g., 'Europe/Rome'); omit it to use the process time zone. 
Use 'in_current_conversation' when the user wants the scheduled messages to appear in this conversation (e.g., 'in questa conversazione', 'in this chat', 'here'); on the Pico WebUI it defaults to true.
Use 'command' to execute shell commands directly.`
}

// Parameters returns the tool parameters schema
func (t *CronTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"add", "list", "get", "update", "remove", "enable", "disable", "run"},
				"description": "Action to perform. Use 'get' before editing and 'update' to change existing jobs without losing their payload. Use 'run' to execute an existing job right now, on demand, without changing its schedule. Remote channels can only list/get/update/run jobs for the current channel/chat_id; on single-owner channels such as the Pico WebUI, jobs are scoped to the whole channel.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Optional job display name for update or add.",
			},
			"message": map[string]any{
				"type":        "string",
				"description": "The reminder/task message to display when triggered. If 'command' is used, this describes what the command does.",
			},
			"command": map[string]any{
				"type":        "string",
				"description": "Optional: Shell command to execute directly (e.g., 'df -h'). If set, the agent will run this command and report output instead of just showing the message. For update, omit to preserve the command or pass an empty string to clear it.",
			},
			"command_confirm": map[string]any{
				"type":        "boolean",
				"description": "Optional explicit confirmation flag for scheduling a shell command. Command execution must also be enabled via tools.cron.allow_command.",
			},
			"at_seconds": map[string]any{
				"type":        "integer",
				"description": "One-time reminder: seconds from now when to trigger (e.g., 600 for 10 minutes later). Use this for one-time reminders like 'remind me in 10 minutes'.",
			},
			"every_seconds": map[string]any{
				"type":        "integer",
				"description": "Recurring interval in seconds (e.g., 3600 for every hour). Use this ONLY for recurring tasks like 'every 2 hours' or 'daily reminder'.",
			},
			"cron_expr": map[string]any{
				"type":        "string",
				"description": "Cron expression for complex recurring schedules (e.g., '0 9 * * *' for daily at 9am). Use this for complex recurring schedules.",
			},
			"timezone": map[string]any{
				"type":        "string",
				"description": "Optional IANA time zone for cron_expr (e.g., 'Europe/Rome', 'America/New_York'). The expression is evaluated in this zone; omit it to use the process time zone. For update, pass an empty string to clear a previously set zone.",
			},
			"in_current_conversation": map[string]any{
				"type": "boolean",
				"description": "Keep the scheduled messages in the conversation where the job is created instead of a separate [cron] conversation. " +
					"Use when the user asks for recurring messages in the current chat (e.g. 'in questa conversazione', 'in this chat', 'here'). " +
					"On the Pico WebUI this defaults to true when omitted. For update, omit to keep the current setting, pass true to bind the job to this conversation, or false to move it back to a separate [cron] conversation.",
			},
			"job_id": map[string]any{
				"type":        "string",
				"description": "Job ID (for get/update/remove/enable/disable/run)",
			},
		},
		"required": []string{"action"},
	}
}

// Execute runs the tool with the given arguments
func (t *CronTool) Execute(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	action, ok := args["action"].(string)
	if !ok {
		return toolshared.ErrorResult("action is required")
	}

	switch action {
	case "add":
		return t.addJob(ctx, args)
	case "list":
		return t.listJobs(ctx)
	case "get":
		return t.getJob(ctx, args)
	case "update":
		return t.updateJob(ctx, args)
	case "remove":
		return t.removeJob(ctx, args)
	case "enable":
		return t.enableJob(ctx, args, true)
	case "disable":
		return t.enableJob(ctx, args, false)
	case "run":
		return t.runJob(ctx, args)
	default:
		return toolshared.ErrorResult(fmt.Sprintf("unknown action: %s", action))
	}
}

func (t *CronTool) addJob(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	channel := toolshared.ToolChannel(ctx)
	chatID := toolshared.ToolChatID(ctx)

	if channel == "" || chatID == "" {
		return toolshared.ErrorResult(
			"no session context (channel/chat_id not set). Use this tool in an active conversation.",
		)
	}

	message, ok := args["message"].(string)
	if !ok || message == "" {
		return toolshared.ErrorResult("message is required for add")
	}

	var schedule cron.CronSchedule

	// Check for at_seconds (one-time), every_seconds (recurring), or cron_expr
	atSeconds, hasAt := args["at_seconds"].(float64)
	everySeconds, hasEvery := args["every_seconds"].(float64)
	cronExpr, hasCron := args["cron_expr"].(string)

	// Fix: type assertions return true for zero values, need additional validity checks
	// This prevents LLMs that fill unused optional parameters with defaults (0) from triggering wrong type
	hasAt = hasAt && atSeconds > 0
	hasEvery = hasEvery && everySeconds > 0
	hasCron = hasCron && cronExpr != ""

	// Priority: at_seconds > every_seconds > cron_expr
	if hasAt {
		atMS := time.Now().UnixMilli() + int64(atSeconds)*1000
		schedule = cron.CronSchedule{
			Kind: "at",
			AtMS: &atMS,
		}
	} else if hasEvery {
		everyMS := int64(everySeconds) * 1000
		schedule = cron.CronSchedule{
			Kind:    "every",
			EveryMS: &everyMS,
		}
	} else if hasCron {
		schedule = cron.CronSchedule{
			Kind: "cron",
			Expr: cronExpr,
		}
	} else {
		return toolshared.ErrorResult("one of at_seconds, every_seconds, or cron_expr is required")
	}

	timezone, _, timezoneErr := parseCronTimezone(args)
	if timezoneErr != nil {
		return timezoneErr
	}
	if timezone != "" {
		if schedule.Kind != "cron" {
			return toolshared.ErrorResult("timezone is only supported with cron_expr")
		}
		schedule.TZ = timezone
	}

	// GHSA-pv8c-p6jf-3fpp: command scheduling requires internal channel. When
	// allow_command is disabled, explicit confirmation is required as an override.
	// Non-command reminders remain open to all channels.
	command, _ := args["command"].(string)
	commandConfirm, _ := args["command_confirm"].(bool)
	if command != "" {
		if !t.execEnabled {
			return toolshared.ErrorResult("command execution is disabled")
		}
		if !constants.IsInternalChannel(channel) && !isCommandAllowedRemote(channel, chatID, t.commandAllowedRemotes) {
			return toolshared.ErrorResult(
				"scheduling command execution is restricted to internal channels or configured remote channels",
			)
		}
		if !t.allowCommand && !commandConfirm {
			return toolshared.ErrorResult("command_confirm=true is required when allow_command is disabled")
		}
	}

	// Truncate message for job name (max 30 chars)
	messagePreview := utils.Truncate(message, 30)

	targetSessionKey := ""
	if command == "" {
		var targetErr *toolshared.ToolResult
		targetSessionKey, targetErr = cronAddTargetSessionKey(ctx, args, channel)
		if targetErr != nil {
			return targetErr
		}
	}

	job, err := t.cronService.AddJobWithOptions(
		messagePreview,
		schedule,
		message,
		channel,
		chatID,
		cron.AddJobOptions{TargetSessionKey: targetSessionKey},
	)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Error adding job: %v", err))
	}

	// Apply optional payload fields and persist in a single UpdateJob call
	needsUpdate := false
	if command != "" {
		job.Payload.Command = command
		needsUpdate = true
	}
	if needsUpdate {
		if err := t.cronService.UpdateJob(job); err != nil {
			return toolshared.ErrorResult(
				fmt.Sprintf("Cron job %s was created but saving its payload failed: %v", job.ID, err),
			)
		}
	}

	location := ""
	if targetSessionKey != "" {
		location = ", in this conversation"
	}
	return toolshared.SilentResult(fmt.Sprintf("Cron job added: %s (id: %s%s)", job.Name, job.ID, location))
}

// cronAddTargetSessionKey resolves which existing conversation, if any, a new
// job should run in. The Pico WebUI defaults to the current conversation: a
// WebUI user asking for a recurring message expects it in the chat they used,
// not in a new [cron] conversation for every run.
func cronAddTargetSessionKey(
	ctx context.Context,
	args map[string]any,
	channel string,
) (string, *toolshared.ToolResult) {
	target := strings.TrimSpace(toolshared.ToolSessionKey(ctx))
	bound, present := args["in_current_conversation"].(bool)
	if !present {
		// The WebUI default only applies when the tool actually has a
		// conversation to bind; a context without one keeps the isolated path.
		bound = channel == config.ChannelPico && target != ""
	}
	if !bound {
		return "", nil
	}
	if target == "" {
		return "", toolshared.ErrorResult(
			"in_current_conversation requires an active conversation session",
		)
	}
	return target, nil
}

func (t *CronTool) listJobs(ctx context.Context) *toolshared.ToolResult {
	jobs := t.cronService.ListJobs(false)

	var accessibleJobs []cron.CronJob
	for _, job := range jobs {
		if t.canAccessJob(ctx, &job) {
			accessibleJobs = append(accessibleJobs, job)
		}
	}
	jobs = accessibleJobs

	if len(jobs) == 0 {
		return toolshared.SilentResult("No scheduled jobs")
	}

	var result strings.Builder
	result.WriteString("Scheduled jobs:\n")
	for _, j := range jobs {
		var scheduleInfo string
		if j.Schedule.Kind == "every" && j.Schedule.EveryMS != nil {
			scheduleInfo = fmt.Sprintf("every %ds", *j.Schedule.EveryMS/1000)
		} else if j.Schedule.Kind == "cron" {
			scheduleInfo = j.Schedule.Expr
			if j.Schedule.TZ != "" {
				scheduleInfo += " (" + j.Schedule.TZ + ")"
			}
		} else if j.Schedule.Kind == "at" {
			scheduleInfo = "one-time"
			if at := formatLocalTimeMS(j.Schedule.AtMS); at != "" {
				scheduleInfo += " at " + at
			}
		} else {
			scheduleInfo = "unknown"
		}
		line := fmt.Sprintf("- %s (id: %s, %s", j.Name, j.ID, scheduleInfo)
		if timing := jobTimingSummary(&j); timing != "" {
			line += ", " + timing
		}
		if j.Payload.TargetSessionKey != "" {
			line += ", in current conversation"
		}
		result.WriteString(line + ")\n")
	}

	return toolshared.SilentResult(result.String())
}

// accessibleJob loads jobID and verifies that the caller's channel may access
// it. A non-nil *toolshared.ToolResult is the ready-to-return error result.
func (t *CronTool) accessibleJob(ctx context.Context, jobID string) (*cron.CronJob, *toolshared.ToolResult) {
	job, ok := t.cronService.GetJob(jobID)
	if !ok {
		return nil, toolshared.ErrorResult(fmt.Sprintf("Job %s not found", jobID))
	}
	if !t.canAccessJob(ctx, job) {
		return nil, toolshared.ErrorResult(fmt.Sprintf("Job %s is not accessible from this channel", jobID))
	}
	return job, nil
}

func (t *CronTool) getJob(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	jobID, errResult := requiredCronJobID(args, "get")
	if errResult != nil {
		return errResult
	}

	job, errResult := t.accessibleJob(ctx, jobID)
	if errResult != nil {
		return errResult
	}

	return toolshared.SilentResult(formatCronJobJSON(job))
}

func (t *CronTool) updateJob(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	jobID, errResult := requiredCronJobID(args, "update")
	if errResult != nil {
		return errResult
	}

	job, errResult := t.accessibleJob(ctx, jobID)
	if errResult != nil {
		return errResult
	}

	patches := 0

	name, namePresent, nameErr := optionalNonEmptyString(args, "name")
	if nameErr != nil {
		return nameErr
	}
	if namePresent {
		job.Name = name
		patches++
	}

	message, messagePresent, messageErr := optionalNonEmptyString(args, "message")
	if messageErr != nil {
		return messageErr
	}
	if messagePresent {
		job.Payload.Message = message
		patches++
	}

	timezone, timezonePresent, timezoneErr := parseCronTimezone(args)
	if timezoneErr != nil {
		return timezoneErr
	}

	schedule, hasSchedule, errResult := schedulePatch(args)
	if errResult != nil {
		return errResult
	}
	if hasSchedule {
		if timezone != "" && schedule.Kind != "cron" {
			return toolshared.ErrorResult("timezone is only supported with cron_expr")
		}
		switch {
		case schedule.Kind != "cron":
			// A time zone is meaningless for an interval or one-time schedule.
		case timezone != "":
			schedule.TZ = timezone
		case !timezonePresent:
			// Preserve the zone of an existing cron job when only its
			// expression changes; rescheduling to another kind clears it.
			schedule.TZ = job.Schedule.TZ
		}
		job.Schedule = schedule
		job.DeleteAfterRun = schedule.Kind == "at"
		patches++
	} else if timezonePresent {
		// A time zone is meaningful only for cron expressions. Clearing it with
		// an empty string is allowed; rescheduling to a non-cron kind while
		// passing a zone is rejected above.
		if job.Schedule.Kind != "cron" {
			return toolshared.ErrorResult("timezone is only supported with cron_expr")
		}
		job.Schedule.TZ = timezone
		patches++
	}

	command, commandPresent, errResult := optionalString(args, "command")
	if errResult != nil {
		return errResult
	}
	if commandPresent {
		if command != "" {
			if errResult := t.validateCommandMutation(ctx, args); errResult != nil {
				return errResult
			}
		}
		job.Payload.Command = command
		patches++
	}

	if bound, present := args["in_current_conversation"].(bool); present {
		if job.Payload.Command != "" {
			return toolshared.ErrorResult(
				"in_current_conversation is only available for agent jobs",
			)
		}
		if bound {
			target := strings.TrimSpace(toolshared.ToolSessionKey(ctx))
			if target == "" {
				return toolshared.ErrorResult(
					"in_current_conversation requires an active conversation session",
				)
			}
			job.Payload.TargetSessionKey = target
		} else {
			job.Payload.TargetSessionKey = ""
		}
		patches++
	}

	if patches == 0 {
		return toolshared.ErrorResult("at least one update field is required")
	}

	if err := t.cronService.UpdateJob(job); err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Error updating job: %v", err))
	}

	updated, ok := t.cronService.GetJob(jobID)
	if !ok {
		return toolshared.ErrorResult(fmt.Sprintf("Job %s not found after update", jobID))
	}
	return toolshared.SilentResult(fmt.Sprintf("Cron job updated:\n%s", formatCronJobJSON(updated)))
}

func (t *CronTool) removeJob(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	jobID, ok := args["job_id"].(string)
	if !ok || jobID == "" {
		return toolshared.ErrorResult("job_id is required for remove")
	}

	if _, errResult := t.accessibleJob(ctx, jobID); errResult != nil {
		return errResult
	}

	if t.cronService.RemoveJob(jobID) {
		return toolshared.SilentResult(fmt.Sprintf("Cron job removed: %s", jobID))
	}
	return toolshared.ErrorResult(fmt.Sprintf("Job %s not found", jobID))
}

func requiredCronJobID(args map[string]any, action string) (string, *toolshared.ToolResult) {
	jobID, ok := args["job_id"].(string)
	if !ok || jobID == "" {
		return "", toolshared.ErrorResult(fmt.Sprintf("job_id is required for %s", action))
	}
	return jobID, nil
}

func optionalNonEmptyString(args map[string]any, key string) (string, bool, *toolshared.ToolResult) {
	_, present := args[key]
	if !present {
		return "", false, nil
	}
	text, _, errResult := optionalString(args, key)
	if errResult != nil {
		return "", false, errResult
	}
	if strings.TrimSpace(text) == "" {
		return "", false, toolshared.ErrorResult(fmt.Sprintf("%s cannot be empty", key))
	}
	return text, true, nil
}

func optionalString(args map[string]any, key string) (string, bool, *toolshared.ToolResult) {
	value, present := args[key]
	if !present {
		return "", false, nil
	}
	text, ok := value.(string)
	if !ok {
		return "", false, toolshared.ErrorResult(fmt.Sprintf("%s must be a string", key))
	}
	return text, true, nil
}

// parseCronTimezone reads and validates the optional IANA time zone argument.
// An absent or blank value yields "" (the process time zone); present reports
// whether the caller supplied the argument at all, so update can distinguish
// "preserve" from an explicit clear.
func parseCronTimezone(args map[string]any) (timezone string, present bool, errResult *toolshared.ToolResult) {
	value, present, errResult := optionalString(args, "timezone")
	if errResult != nil {
		return "", false, errResult
	}
	timezone = strings.TrimSpace(value)
	if timezone == "" {
		return "", present, nil
	}
	if _, err := time.LoadLocation(timezone); err != nil {
		return "", false, toolshared.ErrorResult(
			fmt.Sprintf("timezone %q is not a valid IANA location (for example 'Europe/Rome'): %v", timezone, err),
		)
	}
	return timezone, true, nil
}

func schedulePatch(args map[string]any) (cron.CronSchedule, bool, *toolshared.ToolResult) {
	var schedule cron.CronSchedule
	patches := 0

	if _, present := args["at_seconds"]; present {
		seconds, errResult := positiveSeconds(args, "at_seconds")
		if errResult != nil {
			return cron.CronSchedule{}, false, errResult
		}
		atMS := time.Now().UnixMilli() + seconds*1000
		schedule = cron.CronSchedule{Kind: "at", AtMS: &atMS}
		patches++
	}

	if _, present := args["every_seconds"]; present {
		seconds, errResult := positiveSeconds(args, "every_seconds")
		if errResult != nil {
			return cron.CronSchedule{}, false, errResult
		}
		everyMS := seconds * 1000
		schedule = cron.CronSchedule{Kind: "every", EveryMS: &everyMS}
		patches++
	}

	if _, present := args["cron_expr"]; present {
		cronExpr, ok := args["cron_expr"].(string)
		if !ok {
			return cron.CronSchedule{}, false, toolshared.ErrorResult("cron_expr must be a string")
		}
		if strings.TrimSpace(cronExpr) == "" {
			return cron.CronSchedule{}, false, toolshared.ErrorResult("cron_expr cannot be empty")
		}
		schedule = cron.CronSchedule{Kind: "cron", Expr: cronExpr}
		patches++
	}

	if patches > 1 {
		return cron.CronSchedule{}, false, toolshared.ErrorResult(
			"only one of at_seconds, every_seconds, or cron_expr can be set",
		)
	}
	return schedule, patches == 1, nil
}

func positiveSeconds(args map[string]any, key string) (int64, *toolshared.ToolResult) {
	value := args[key]
	var seconds int64
	switch v := value.(type) {
	case float64:
		if v != float64(int64(v)) {
			return 0, toolshared.ErrorResult(fmt.Sprintf("%s must be a positive integer", key))
		}
		seconds = int64(v)
	case int:
		seconds = int64(v)
	case int64:
		seconds = v
	default:
		return 0, toolshared.ErrorResult(fmt.Sprintf("%s must be a positive integer", key))
	}
	if seconds <= 0 {
		return 0, toolshared.ErrorResult(fmt.Sprintf("%s must be a positive integer", key))
	}
	return seconds, nil
}

func (t *CronTool) validateCommandMutation(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	channel := toolshared.ToolChannel(ctx)
	chatID := toolshared.ToolChatID(ctx)
	if !t.execEnabled {
		return toolshared.ErrorResult("command execution is disabled")
	}
	if !constants.IsInternalChannel(channel) && !isCommandAllowedRemote(channel, chatID, t.commandAllowedRemotes) {
		return toolshared.ErrorResult(
			"updating command execution is restricted to internal channels or configured remote channels",
		)
	}
	commandConfirm, _ := args["command_confirm"].(bool)
	if !t.allowCommand && !commandConfirm {
		return toolshared.ErrorResult("command_confirm=true is required when allow_command is disabled")
	}
	return nil
}

func isCommandAllowedRemote(channel, chatID string, allowed []string) bool {
	if channel == "" {
		return false
	}

	target := channel
	if chatID != "" {
		target = channel + ":" + chatID
	}

	for _, entry := range allowed {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if entry == "*" || entry == channel || entry == target {
			return true
		}
	}

	return false
}

// singleOwnerChannels are remote channels where every chat belongs to the same
// owner: the channel is protected by one shared auth token and always sends as
// a fixed sender identity. Job access on these channels is scoped to the whole
// channel instead of a single chat, so a job created in one chat stays visible
// from the owner's other chats (for example a new Pico WebUI conversation).
var singleOwnerChannels = map[string]struct{}{
	config.ChannelPico: {},
}

func isSingleOwnerChannel(channel string) bool {
	_, ok := singleOwnerChannels[channel]
	return ok
}

func (t *CronTool) canAccessJob(ctx context.Context, job *cron.CronJob) bool {
	channel := toolshared.ToolChannel(ctx)
	if constants.IsInternalChannel(channel) {
		return true
	}

	chatID := toolshared.ToolChatID(ctx)
	if channel == "" || chatID == "" {
		return false
	}
	if job.Payload.Channel != channel {
		return false
	}
	if !isSingleOwnerChannel(channel) && job.Payload.To != chatID {
		return false
	}
	if job.Payload.Command != "" {
		return isCommandAllowedRemote(channel, chatID, t.commandAllowedRemotes)
	}
	return true
}

// cronLocalTimeLayout is the timestamp format used for rendered run times. It
// is ISO 8601 (RFC 3339) in the process time zone, so every value carries a
// numeric UTC offset and stays unambiguous and machine-parseable. The zone is
// the same one used to evaluate cron expressions, so agents do not need to
// shell out to `date` to interpret epoch milliseconds.
const cronLocalTimeLayout = time.RFC3339

// formatLocalTimeMS renders an epoch-millisecond timestamp as local time.
// Nil or non-positive values have no meaningful time and render as "".
func formatLocalTimeMS(ms *int64) string {
	return formatTimeMSInLocation(ms, time.Local)
}

// formatTimeMSInLocation renders an epoch-millisecond timestamp in loc as
// RFC 3339. Nil or non-positive values have no meaningful time and render as "".
func formatTimeMSInLocation(ms *int64, loc *time.Location) string {
	if ms == nil || *ms <= 0 {
		return ""
	}
	return time.UnixMilli(*ms).In(loc).Format(cronLocalTimeLayout)
}

// localTimesForJob renders the last and next run of a job in the time zone
// used to evaluate its schedule: the job's own IANA zone for cron expressions,
// otherwise the process zone. Missing or non-positive timestamps render as
// empty strings.
func localTimesForJob(job *cron.CronJob) cronJobLocalTimes {
	loc := job.Schedule.Location()
	return cronJobLocalTimes{
		LastRun: formatTimeMSInLocation(job.State.LastRunAtMS, loc),
		NextRun: formatTimeMSInLocation(job.State.NextRunAtMS, loc),
	}
}

// jobTimingSummary renders the last and next run of a job as local times for
// the human-readable list output. The next run is skipped for one-time jobs
// when it duplicates the scheduled time shown with the schedule.
func jobTimingSummary(job *cron.CronJob) string {
	times := localTimesForJob(job)

	parts := make([]string, 0, 2)
	if times.LastRun != "" {
		entry := "last run: " + times.LastRun
		if job.State.LastStatus != "" {
			entry += " (" + job.State.LastStatus + ")"
		}
		parts = append(parts, entry)
	}

	if job.Schedule.Kind == "at" && job.State.NextRunAtMS != nil && job.Schedule.AtMS != nil &&
		*job.State.NextRunAtMS == *job.Schedule.AtMS {
		times.NextRun = ""
	}
	if times.NextRun != "" {
		parts = append(parts, "next run: "+times.NextRun)
	}

	return strings.Join(parts, ", ")
}

// cronJobLocalTimes holds the derived, human-readable local times for a job.
// Missing timestamps are omitted from the JSON payload.
type cronJobLocalTimes struct {
	LastRun string `json:"lastRun,omitempty"`
	NextRun string `json:"nextRun,omitempty"`
}

// cronJobLocalView decorates a CronJob with derived, human-readable local
// times. The original epoch-millisecond fields stay in the payload.
type cronJobLocalView struct {
	*cron.CronJob
	LocalTimes *cronJobLocalTimes `json:"localTimes,omitempty"`
}

func formatCronJobJSON(job *cron.CronJob) string {
	if job == nil {
		return ""
	}

	view := cronJobLocalView{CronJob: job}
	times := localTimesForJob(job)
	if times.LastRun != "" || times.NextRun != "" {
		view.LocalTimes = &times
	}

	data, err := json.Marshal(view)
	if err != nil {
		return fmt.Sprintf("%+v", *job)
	}
	return string(data)
}

func (t *CronTool) enableJob(ctx context.Context, args map[string]any, enable bool) *toolshared.ToolResult {
	jobID, ok := args["job_id"].(string)
	if !ok || jobID == "" {
		return toolshared.ErrorResult("job_id is required for enable/disable")
	}

	if _, errResult := t.accessibleJob(ctx, jobID); errResult != nil {
		return errResult
	}

	updatedJob, err := t.cronService.EnableJob(jobID, enable)
	if err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Error updating job %s: %v", jobID, err))
	}

	status := "enabled"
	if !enable {
		status = "disabled"
	}
	return toolshared.SilentResult(fmt.Sprintf("Cron job '%s' %s", updatedJob.Name, status))
}

// runJob triggers a job on demand. Execution is asynchronous (same path as the
// scheduler, detached from the tool call context) and its output goes to the
// job's own channel. The service guarantees it cannot overlap a scheduled run.
func (t *CronTool) runJob(ctx context.Context, args map[string]any) *toolshared.ToolResult {
	jobID, errResult := requiredCronJobID(args, "run")
	if errResult != nil {
		return errResult
	}

	job, errResult := t.accessibleJob(ctx, jobID)
	if errResult != nil {
		return errResult
	}

	if err := t.cronService.RunJob(jobID); err != nil {
		return toolshared.ErrorResult(fmt.Sprintf("Error running job %s: %v", jobID, err))
	}
	return toolshared.SilentResult(
		fmt.Sprintf("Cron job '%s' triggered; its output will be delivered to the job's channel", job.Name),
	)
}

// isSilentCronResponse reports whether a cron result is a silence marker: an
// empty/whitespace-only response, constants.CronSilentMarker alone, or the
// marker as its own first or last line (so a short note around it still stays
// quiet). The check is case-insensitive; a marker buried in a sentence is real
// content and is delivered.
func isSilentCronResponse(response string) bool {
	trimmed := strings.TrimSpace(response)
	if trimmed == "" {
		return true
	}
	marker := constants.CronSilentMarker
	if len(trimmed) >= len(marker) &&
		strings.EqualFold(trimmed[:len(marker)], marker) {
		return true
	}

	firstLine, lastLine := "", ""
	for _, line := range strings.Split(trimmed, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if firstLine == "" {
			firstLine = line
		}
		lastLine = line
	}
	return strings.EqualFold(firstLine, marker) ||
		strings.EqualFold(lastLine, marker)
}

// ExecuteJob runs a cron job through the agent (or through the exec tool for
// command jobs) and reports its outcome. A non-nil error means the job did not
// do its work; the cron service stores it in the job state, so a failed run no
// longer looks like a successful one.
func (t *CronTool) ExecuteJob(ctx context.Context, job *cron.CronJob) (string, error) {
	// Get channel/chatID from job payload
	channel := job.Payload.Channel
	chatID := job.Payload.To

	// Default values if not set
	if channel == "" {
		channel = "cli"
	}
	if chatID == "" {
		chatID = "direct"
	}

	// Execute command if present
	if job.Payload.Command != "" {
		if !t.execEnabled || t.execTool == nil {
			output := "Error executing scheduled command: command execution is disabled"
			return output, errors.Join(
				fmt.Errorf("scheduled command not executed: command execution is disabled"),
				t.publishJobOutput(channel, chatID, output),
			)
		}

		// Re-check the cron channel gate at execution time. Scheduling checked it
		// when the job was created, but the allowlist may have changed since then;
		// a revoked channel must not keep running already-scheduled commands.
		if !constants.IsInternalChannel(channel) &&
			!isCommandAllowedRemote(channel, chatID, t.commandAllowedRemotes) {
			detail := fmt.Sprintf("channel %q is not allowed to run scheduled commands", channel)
			output := "Error executing scheduled command: " + detail
			return output, errors.Join(
				fmt.Errorf("scheduled command blocked: %s", detail),
				t.publishJobOutput(channel, chatID, output),
			)
		}

		args := map[string]any{
			"action":  "run",
			"command": job.Payload.Command,
		}

		// The exec tool trusts the channel from ctx, not from tool arguments.
		// Scheduled jobs were authorized by command_allowed_remotes above, so
		// they use the internal scheduled path instead of the interactive
		// remote-channel gate.
		ctx = toolshared.WithToolContext(ctx, channel, chatID)
		result := t.execTool.executeScheduled(ctx, args)
		// ForUser is the human-readable view; ForLLM now starts with the
		// structured [exec] header and must not be published to the chat.
		if result.IsError {
			// ErrorResult sets ForLLM but leaves ForUser empty. Fall back so a
			// blocked command reports why it failed instead of an empty detail.
			detail := result.ForUser
			if detail == "" {
				detail = result.ForLLM
			}
			output := fmt.Sprintf("Error executing scheduled command: %s", detail)
			return output, errors.Join(
				fmt.Errorf("scheduled command failed: %s", detail),
				t.publishJobOutput(channel, chatID, output),
			)
		}

		// A monitor command can print the silence marker, or nothing at all, to
		// acknowledge a run that found nothing worth reporting.
		if isSilentCronResponse(result.ForUser) || strings.TrimSpace(result.ForUser) == execNoOutputText {
			return "ok", nil
		}

		output := fmt.Sprintf("Scheduled command '%s' executed:\n%s", job.Payload.Command, result.ForUser)
		if err := t.publishJobOutput(channel, chatID, output); err != nil {
			return "", fmt.Errorf("cron job %s: %w", job.ID, err)
		}
		return "ok", nil
	}

	// A job bound to an existing conversation runs there without persisting the
	// cron prompt, then records only its reply in that conversation. Jobs
	// without a target keep the historical isolated per-run [cron] session.
	targetSessionKey := strings.TrimSpace(job.Payload.TargetSessionKey)
	producerKey := fmt.Sprintf("agent:cron-%s-%s", job.ID, uuid.New().String())
	runSessionKey := producerKey
	if targetSessionKey != "" {
		runSessionKey = targetSessionKey
	}

	var response string
	var err error
	if targetSessionKey != "" {
		response, err = t.executor.ProcessScheduledWithChannel(
			ctx,
			job.Payload.Message,
			targetSessionKey,
			channel,
			chatID,
		)
	} else {
		response, err = t.executor.ProcessDirectWithChannel(
			ctx,
			job.Payload.Message,
			runSessionKey,
			channel,
			chatID,
		)
	}
	if err != nil {
		return "", fmt.Errorf("cron job %s: %w", job.ID, err)
	}

	// A monitor turn that found nothing to report returns the silence marker
	// (or an empty reply); skip the channel send entirely.
	if isSilentCronResponse(response) {
		return "ok", nil
	}

	deliverCtx, deliverCancel := context.WithTimeout(ctx, cronDeliveryTimeout)
	defer deliverCancel()
	if targetSessionKey != "" {
		if err := t.executor.DeliverScheduledResponse(
			deliverCtx, channel, chatID, targetSessionKey, producerKey, response,
		); err != nil {
			return "", fmt.Errorf("cron job %s: deliver response to %s:%s: %w", job.ID, channel, chatID, err)
		}
	} else {
		if err := t.executor.DeliverResponse(deliverCtx, channel, chatID, runSessionKey, response); err != nil {
			return "", fmt.Errorf("cron job %s: deliver response to %s:%s: %w", job.ID, channel, chatID, err)
		}
	}
	return "ok", nil
}

const (
	// cronOutputPublishTimeout bounds the fallback bus hand-off for a command
	// job result when no executor is available for a synchronous send.
	cronOutputPublishTimeout = 5 * time.Second
	// cronDeliveryTimeout bounds a synchronous channel send, including rate
	// limiting and retries. It is not a retry budget: the channel manager owns
	// its own bounded retry policy.
	cronDeliveryTimeout = 2 * time.Minute
)

// publishJobOutput reports a command job result to the job's channel and
// returns the delivery error, so a result nobody received is not recorded as
// "ok".
//
// The publish deliberately does not inherit the run's context: a job that
// failed or was canceled still has to report its outcome, so it gets its own
// budget instead of a context that may already be done.
func (t *CronTool) publishJobOutput(channel, chatID, content string) error {
	if t.executor != nil {
		deliverCtx, deliverCancel := context.WithTimeout(context.Background(), cronDeliveryTimeout)
		defer deliverCancel()
		if err := t.executor.DeliverMessage(deliverCtx, channel, chatID, content); err != nil {
			return fmt.Errorf("deliver job output to %s:%s: %w", channel, chatID, err)
		}
		return nil
	}

	pubCtx, pubCancel := context.WithTimeout(context.Background(), cronOutputPublishTimeout)
	defer pubCancel()
	if err := t.msgBus.PublishOutbound(pubCtx, bus.OutboundMessage{
		Context: bus.NewOutboundContext(channel, chatID, ""),
		Content: content,
	}); err != nil {
		return fmt.Errorf("deliver job output to %s:%s: %w", channel, chatID, err)
	}
	return nil
}
