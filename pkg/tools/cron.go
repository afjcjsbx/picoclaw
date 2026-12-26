package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/afjcjsbx/picoclaw/pkg/bus"
	"github.com/afjcjsbx/picoclaw/pkg/config"
	"github.com/afjcjsbx/picoclaw/pkg/constants"
	"github.com/afjcjsbx/picoclaw/pkg/cron"
	"github.com/afjcjsbx/picoclaw/pkg/session"
	toolshared "github.com/afjcjsbx/picoclaw/pkg/tools/shared"
	"github.com/afjcjsbx/picoclaw/pkg/utils"
)

// JobExecutor is the interface for executing cron jobs through the agent
type JobExecutor interface {
	ProcessDirectWithChannel(ctx context.Context, content, sessionKey, channel, chatID string) (string, error)
	// DeliverResponse sends response to the outbound bus only when the agent
	// did not already deliver content through the message tool in this round.
	// It reports the channel delivery error when the reply could not be sent.
	DeliverResponse(ctx context.Context, channel, chatID, sessionKey, response string) error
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
	return "Schedule, inspect, and update reminders, tasks, or shell commands. " +
		"IMPORTANT: when the user asks to be reminded or scheduled, you MUST call this tool. " +
		"Use 'at_seconds' for one-time reminders (e.g., 'remind me in 10 minutes' → 600). " +
		"Use 'every_seconds' ONLY for recurring tasks (e.g., 'every 2 hours' → 7200). " +
		"Use 'cron_expr' for complex recurring schedules, with optional 'timezone' IANA zone (e.g., 'Europe/Rome'; omit for process zone). " +
		"Use 'wake_session' with 'at_seconds' for a non-blocking wait in this session instead of `exec sleep`. " +
		"'command' runs a shell command directly."
}

// Parameters returns the tool parameters schema
func (t *CronTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"enum":        []string{"add", "list", "get", "update", "remove", "enable", "disable", "run"},
				"description": "Action. Use 'get' before 'update' to preserve payload. 'run' runs now without rescheduling. Remote channels scope to current channel/chat_id; single-owner channels (e.g., Pico WebUI) to the whole channel.",
			},
			"name": map[string]any{
				"type":        "string",
				"description": "Optional display name (add/update).",
			},
			"message": map[string]any{
				"type":        "string",
				"description": "Message shown when triggered; describes 'command' if set.",
			},
			"command": map[string]any{
				"type":        "string",
				"description": "Shell command to run and report instead of 'message' (e.g., 'df -h'). Update: omit preserves, '' clears.",
			},
			"command_confirm": map[string]any{
				"type":        "boolean",
				"description": "Deprecated compatibility field; cannot override tools.cron.allow_command.",
			},
			"at_seconds": map[string]any{
				"type":        "integer",
				"description": "One-time reminder: seconds from now (e.g., 600 for 'remind me in 10 minutes').",
			},
			"every_seconds": map[string]any{
				"type":        "integer",
				"description": "Recurring interval seconds (e.g. 3600 = hourly). Use ONLY for recurring tasks like 'every 2 hours' (7200) or 'daily reminder'.",
			},
			"cron_expr": map[string]any{
				"type":        "string",
				"description": "Cron expression for complex recurring schedules (e.g., '0 9 * * *' = daily at 9am).",
			},
			"timezone": map[string]any{
				"type":        "string",
				"description": "IANA zone for cron_expr (e.g., 'Europe/Rome'); default process zone. Update '' clears it.",
			},
			"wake_session": map[string]any{
				"type":        "boolean",
				"default":     false,
				"description": "Default false. at_seconds only: wait in this session instead of blocking with exec sleep. Not with command.",
			},
			"job_id": map[string]any{
				"type":        "string",
				"description": "Job ID (get/update/remove/enable/disable/run)",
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

	// GHSA-pv8c-p6jf-3fpp: command scheduling is controlled by the config and
	// cannot be enabled by a model-provided confirmation flag. Non-command
	// reminders remain open to all channels.
	command, _ := args["command"].(string)
	if command != "" {
		if !t.execEnabled {
			return toolshared.ErrorResult("command execution is disabled")
		}
		if !t.allowCommand {
			return toolshared.ErrorResult("command execution is disabled by tools.cron.allow_command")
		}
		if !constants.IsInternalChannel(channel) && !isCommandAllowedRemote(channel, chatID, t.commandAllowedRemotes) {
			return toolshared.ErrorResult(
				"scheduling command execution is restricted to internal channels or configured remote channels",
			)
		}
	}

	wakeSession, _, wakeErr := optionalBool(args, "wake_session")
	if wakeErr != nil {
		return wakeErr
	}
	if wakeSession {
		if errResult := validateWakeSession(schedule, command, toolshared.ToolSessionKey(ctx)); errResult != nil {
			return errResult
		}
	}

	// Truncate message for job name (max 30 chars)
	messagePreview := utils.Truncate(message, 30)

	job, err := t.cronService.AddJob(
		messagePreview,
		schedule,
		message,
		channel,
		chatID,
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
	if wakeSession {
		job.Payload.WakeSession = true
		job.Payload.SessionKey = strings.TrimSpace(toolshared.ToolSessionKey(ctx))
		job.Payload.AgentID = strings.TrimSpace(toolshared.ToolAgentID(ctx))
		needsUpdate = true
	}
	if needsUpdate {
		if err := t.cronService.UpdateJob(job); err != nil {
			return toolshared.ErrorResult(
				fmt.Sprintf("Cron job %s was created but saving its payload failed: %v", job.ID, err),
			)
		}
	}

	return toolshared.SilentResult(fmt.Sprintf("Cron job added: %s (id: %s)", job.Name, job.ID))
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

	wakeSession, wakePresent, wakeErr := optionalBool(args, "wake_session")
	if wakeErr != nil {
		return wakeErr
	}
	if wakePresent {
		if wakeSession {
			channel := toolshared.ToolChannel(ctx)
			chatID := toolshared.ToolChatID(ctx)
			if channel == "" || chatID == "" {
				return toolshared.ErrorResult("wake_session requires an active conversation session")
			}
			job.Payload.WakeSession = true
			job.Payload.SessionKey = strings.TrimSpace(toolshared.ToolSessionKey(ctx))
			job.Payload.AgentID = strings.TrimSpace(toolshared.ToolAgentID(ctx))
			job.Payload.Channel = channel
			job.Payload.To = chatID
		} else {
			job.Payload.WakeSession = false
			job.Payload.SessionKey = ""
			job.Payload.AgentID = ""
		}
		patches++
	}

	if patches == 0 {
		return toolshared.ErrorResult("at least one update field is required")
	}
	if job.Payload.WakeSession {
		if errResult := validateWakeSession(
			job.Schedule,
			job.Payload.Command,
			job.Payload.SessionKey,
		); errResult != nil {
			return errResult
		}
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

func optionalBool(args map[string]any, key string) (bool, bool, *toolshared.ToolResult) {
	value, present := args[key]
	if !present {
		return false, false, nil
	}
	flag, ok := value.(bool)
	if !ok {
		return false, false, toolshared.ErrorResult(fmt.Sprintf("%s must be a boolean", key))
	}
	return flag, true, nil
}

func validateWakeSession(schedule cron.CronSchedule, command, sessionKey string) *toolshared.ToolResult {
	if schedule.Kind != "at" {
		return toolshared.ErrorResult("wake_session is only supported with at_seconds")
	}
	if command != "" {
		return toolshared.ErrorResult("wake_session cannot be combined with command")
	}
	if !session.IsExplicitSessionKey(strings.TrimSpace(sessionKey)) {
		return toolshared.ErrorResult("wake_session requires an active conversation session")
	}
	return nil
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
	if !t.allowCommand {
		return toolshared.ErrorResult("command execution is disabled by tools.cron.allow_command")
	}
	return nil
}

func isCommandAllowedRemote(channel, chatID string, allowed []string) bool {
	return constants.SessionListed(channel, chatID, allowed)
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

	if job.Payload.WakeSession {
		if job.Payload.Command != "" {
			return "", fmt.Errorf("cron job %s: wake_session cannot be combined with command", job.ID)
		}
		if err := t.wakeSession(ctx, job, channel, chatID); err != nil {
			return "", fmt.Errorf("cron job %s: %w", job.ID, err)
		}
		return "ok", nil
	}

	// Execute command if present
	if job.Payload.Command != "" {
		if !t.allowCommand {
			output := "Error executing scheduled command: command execution is disabled by tools.cron.allow_command"
			return output, errors.Join(
				fmt.Errorf("scheduled command not executed: command execution is disabled by tools.cron.allow_command"),
				t.publishJobOutput(channel, chatID, output),
			)
		}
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

	sessionKey := fmt.Sprintf("agent:cron-%s-%s", job.ID, uuid.New().String())

	// Call agent with the job message
	response, err := t.executor.ProcessDirectWithChannel(
		ctx,
		job.Payload.Message,
		sessionKey,
		channel,
		chatID,
	)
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
	if err := t.executor.DeliverResponse(deliverCtx, channel, chatID, sessionKey, response); err != nil {
		return "", fmt.Errorf("cron job %s: deliver response to %s:%s: %w", job.ID, channel, chatID, err)
	}
	return "ok", nil
}

const (
	// cronWakePublishTimeout bounds handing a wake_session system message to
	// the inbound bus.
	cronWakePublishTimeout = 5 * time.Second
	// cronOutputPublishTimeout bounds the fallback bus hand-off for a command
	// job result when no executor is available for a synchronous send.
	cronOutputPublishTimeout = 5 * time.Second
	// cronDeliveryTimeout bounds a synchronous channel send, including rate
	// limiting and retries. It is not a retry budget: the channel manager owns
	// its own bounded retry policy.
	cronDeliveryTimeout = 2 * time.Minute
)

// wakeSession resumes the job's originating conversation with a system
// message. The agent loop owns session serialization and response delivery,
// so the job only hands the message to the bus and returns immediately.
func (t *CronTool) wakeSession(ctx context.Context, job *cron.CronJob, channel, chatID string) error {
	sessionKey := strings.TrimSpace(job.Payload.SessionKey)
	if !session.IsExplicitSessionKey(sessionKey) {
		return errors.New("wake_session requires a saved session key")
	}
	if channel == "" || chatID == "" {
		return errors.New("wake_session requires a delivery channel and chat id")
	}
	if t.msgBus == nil {
		return errors.New("message bus is unavailable")
	}
	pubCtx, cancel := context.WithTimeout(ctx, cronWakePublishTimeout)
	defer cancel()
	if err := t.msgBus.PublishInbound(pubCtx, bus.InboundMessage{
		Context: bus.InboundContext{
			Channel:  "system",
			ChatID:   channel + ":" + chatID,
			ChatType: "direct",
			SenderID: constants.CronWakeSender,
		},
		SessionKey: sessionKey,
		AgentID:    strings.TrimSpace(job.Payload.AgentID),
		Content:    job.Payload.Message,
	}); err != nil {
		return fmt.Errorf("wake session: %w", err)
	}
	return nil
}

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
