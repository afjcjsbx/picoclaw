package fork

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestChildOptionsEnvRoundTrip(t *testing.T) {
	opts := ChildOptions{
		ID:          "abc123",
		Name:        "worker",
		Description: "desc",
		Token:       "tok",
		A2APort:     12345,
		GatewayPort: 12346,
		ParentPID:   4242,
	}
	for _, entry := range opts.Env() {
		name, value, _ := cutEnv(entry)
		t.Setenv(name, value)
	}

	got, ok, err := ChildOptionsFromEnv()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, opts, *got)
}

func TestChildOptionsFromEnvNormalStart(t *testing.T) {
	t.Setenv(EnvChild, "")
	got, ok, err := ChildOptionsFromEnv()
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Nil(t, got)
}

func TestChildOptionsFromEnvValidation(t *testing.T) {
	t.Setenv(EnvChild, "1")
	t.Setenv(EnvChildID, "abc")
	t.Setenv(EnvA2APort, "0")
	t.Setenv(EnvGatewayPort, "1234")
	_, ok, err := ChildOptionsFromEnv()
	assert.True(t, ok)
	assert.Error(t, err)

	t.Setenv(EnvChildID, "../escape")
	t.Setenv(EnvA2APort, "1234")
	_, _, err = ChildOptionsFromEnv()
	assert.Error(t, err)
}

func TestRuntimeDir(t *testing.T) {
	assert.Equal(t, filepath.Join("/home", "forks", "id1"), RuntimeDir("/home", "id1"))
}

func cutEnv(entry string) (string, string, bool) {
	for i := 0; i < len(entry); i++ {
		if entry[i] == '=' {
			return entry[:i], entry[i+1:], true
		}
	}
	return entry, "", false
}
