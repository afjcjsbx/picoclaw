package cron

import (
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cronpkg "github.com/afjcjsbx/picoclaw/pkg/cron"
)

func TestNewAddSubcommand(t *testing.T) {
	fn := func() string { return "" }
	cmd := newAddCommand(fn)

	require.NotNil(t, cmd)

	assert.Equal(t, "add", cmd.Use)
	assert.Equal(t, "Add a new scheduled job", cmd.Short)

	assert.True(t, cmd.HasFlags())

	assert.NotNil(t, cmd.Flags().Lookup("every"))
	assert.NotNil(t, cmd.Flags().Lookup("cron"))
	assert.NotNil(t, cmd.Flags().Lookup("tz"))
	assert.NotNil(t, cmd.Flags().Lookup("to"))
	assert.NotNil(t, cmd.Flags().Lookup("channel"))

	nameFlag := cmd.Flags().Lookup("name")
	require.NotNil(t, nameFlag)

	messageFlag := cmd.Flags().Lookup("message")
	require.NotNil(t, messageFlag)

	val, found := nameFlag.Annotations[cobra.BashCompOneRequiredFlag]
	require.True(t, found)
	require.NotEmpty(t, val)
	assert.Equal(t, "true", val[0])

	val, found = messageFlag.Annotations[cobra.BashCompOneRequiredFlag]
	require.True(t, found)
	require.NotEmpty(t, val)
	assert.Equal(t, "true", val[0])
}

func TestNewAddCommandEveryAndCronMutuallyExclusive(t *testing.T) {
	cmd := newAddCommand(func() string { return "testing" })

	cmd.SetArgs([]string{
		"--name", "job",
		"--message", "hello",
		"--every", "10",
		"--cron", "0 9 * * *",
	})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestNewAddCommandStoresTimezone(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cmd := newAddCommand(func() string { return storePath })

	cmd.SetArgs([]string{
		"--name", "ny open",
		"--message", "market opens",
		"--cron", "0 9 * * *",
		"--tz", "America/New_York",
	})
	require.NoError(t, cmd.Execute())

	cs := cronpkg.NewCronService(storePath, nil)
	jobs := cs.ListJobs(true)
	require.Len(t, jobs, 1)
	assert.Equal(t, "cron", jobs[0].Schedule.Kind)
	assert.Equal(t, "0 9 * * *", jobs[0].Schedule.Expr)
	assert.Equal(t, "America/New_York", jobs[0].Schedule.TZ)
	assert.NotNil(t, jobs[0].State.NextRunAtMS)
}

func TestNewAddCommandTimezoneWithEveryIsRejected(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cmd := newAddCommand(func() string { return storePath })

	cmd.SetArgs([]string{
		"--name", "interval",
		"--message", "hello",
		"--every", "60",
		"--tz", "Europe/Rome",
	})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--tz can only be used with --cron")
}

func TestNewAddCommandRejectsInvalidTimezone(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cmd := newAddCommand(func() string { return storePath })

	cmd.SetArgs([]string{
		"--name", "daily",
		"--message", "hello",
		"--cron", "0 9 * * *",
		"--tz", "Mars/Olympus",
	})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid timezone")
	assert.Empty(t, cronpkg.NewCronService(storePath, nil).ListJobs(true))
}
