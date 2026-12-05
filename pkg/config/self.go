package config

// SelfToolConfig controls the self tool. Write enables set_model and
// reset_model; leave it false for configuration inspection only.
type SelfToolConfig struct {
	Enabled bool `json:"enabled" yaml:"-" env:"PICOCLAW_TOOLS_SELF_ENABLED"`
	Write   bool `json:"write"   yaml:"-" env:"PICOCLAW_TOOLS_SELF_WRITE"`
}
