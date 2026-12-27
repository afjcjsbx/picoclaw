package toolshared

type ExecResponse struct {
	SessionID string `json:"sessionId,omitempty"`
	Status    string `json:"status,omitempty"`

	// Reason carries a stable machine-readable code for non-success states,
	// such as "session_lost" when the session is no longer tracked.
	Reason string `json:"reason,omitempty"`

	// ExitCode is nil until the session has finished. A finished session
	// includes 0 so callers can distinguish a successful exit from no exit.
	ExitCode *int `json:"exitCode,omitempty"`

	Output         string        `json:"output,omitempty"`
	Error          string        `json:"error,omitempty"`
	Note           string        `json:"note,omitempty"`
	TotalBytes     int64         `json:"totalBytes,omitempty"`
	Offset         int64         `json:"offset,omitempty"`
	NextOffset     int64         `json:"nextOffset,omitempty"`
	HasMore        bool          `json:"hasMore,omitempty"`
	DroppedBytes   int64         `json:"droppedBytes,omitempty"`
	SkippedBytes   int64         `json:"skippedBytes,omitempty"`
	ArtifactPath   string        `json:"artifactPath,omitempty"`
	ArtifactCapped bool          `json:"artifactCapped,omitempty"`
	Sessions       []SessionInfo `json:"sessions,omitempty"`
}

type SessionInfo struct {
	ID           string `json:"id"`
	Command      string `json:"command"`
	Status       string `json:"status"`
	PID          int    `json:"pid"`
	StartedAt    int64  `json:"startedAt"`
	ExitCode     int    `json:"exitCode"`
	ExitedAt     int64  `json:"exitedAt,omitempty"`
	ArtifactPath string `json:"artifactPath,omitempty"`
}
