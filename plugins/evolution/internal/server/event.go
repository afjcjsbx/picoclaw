package server

import runtimeevents "github.com/sipeed/picoclaw/pkg/events"

// runtimeEvent mirrors the subset of pkg/events.Event that the evolution
// plugin needs. The payload is the shared TurnEndPayload contract, so host and
// plugin cannot drift on field names.
type runtimeEvent struct {
	Kind  string `json:"kind"`
	Scope struct {
		AgentID    string `json:"agent_id"`
		SessionKey string `json:"session_key"`
		TurnID     string `json:"turn_id"`
	} `json:"scope"`
	Payload runtimeevents.TurnEndPayload `json:"payload"`
}
