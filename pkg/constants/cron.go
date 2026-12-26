package constants

// CronSilentMarker is the sentinel an agent turn or command job returns to
// suppress delivery of a cron run that has nothing to report. It is shared by
// the cron tool (which recognizes it) and the prompt builder (which injects
// the rule into scheduled turns).
const CronSilentMarker = "[SILENT]"

// CronWakeSender is the system-message sender used when a wake_session cron
// job resumes an existing conversation. It differs from "cron" so the wake
// turn keeps its tools and is not treated as a fresh cron session.
const CronWakeSender = "cron-wake"
