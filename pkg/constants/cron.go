package constants

// CronSilentMarker is the sentinel an agent turn or command job returns to
// suppress delivery of a cron run that has nothing to report. It is shared by
// the cron tool (which recognizes it) and the prompt builder (which injects
// the rule into scheduled turns).
const CronSilentMarker = "[SILENT]"
