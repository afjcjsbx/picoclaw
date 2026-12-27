package agent

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewAgentCommand(t *testing.T) {
	cmd := NewAgentCommand()

	require.NotNil(t, cmd)

	assert.Equal(t, "agent", cmd.Use)
	assert.Equal(t, "Interact with the agent directly", cmd.Short)

	assert.Len(t, cmd.Aliases, 0)
	assert.False(t, cmd.HasSubCommands())

	assert.Nil(t, cmd.Run)
	assert.NotNil(t, cmd.RunE)

	assert.Nil(t, cmd.PersistentPreRun)
	assert.Nil(t, cmd.PersistentPostRun)

	assert.True(t, cmd.HasFlags())

	assert.NotNil(t, cmd.Flags().Lookup("debug"))
	assert.NotNil(t, cmd.Flags().Lookup("message"))
	assert.NotNil(t, cmd.Flags().Lookup("input"))
	assert.NotNil(t, cmd.Flags().Lookup("session"))
	assert.NotNil(t, cmd.Flags().Lookup("model"))
	assert.NotNil(t, cmd.Flags().Lookup("output-format"))
	assert.NotNil(t, cmd.Flags().Lookup("max-turns"))
	assert.NotNil(t, cmd.Flags().Lookup("no-session"))
}

func TestNewAgentCommandValidatesHeadlessFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "message and input", args: []string{"-m", "hi", "-i", "file"}},
		{name: "machine output without input", args: []string{"--output-format", "json"}},
		{name: "stream output without input", args: []string{"--output-format", "stream-json"}},
		{name: "invalid format", args: []string{"-m", "hi", "--output-format", "yaml"}},
		{name: "zero max turns", args: []string{"-m", "hi", "--max-turns", "0"}},
		{name: "negative max turns", args: []string{"-m", "hi", "--max-turns", "-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := NewAgentCommand()
			cmd.SetArgs(tt.args)
			cmd.SetOut(&strings.Builder{})
			cmd.SetErr(&strings.Builder{})
			require.Error(t, cmd.Execute())
		})
	}
}
