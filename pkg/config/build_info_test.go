package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setTestBuildInfo(t *testing.T, version, commit, buildTime, goVersion string) {
	t.Helper()
	oldVersion, oldCommit, oldBuildTime, oldGoVersion := Version, GitCommit, BuildTime, GoVersion
	t.Cleanup(func() {
		Version, GitCommit, BuildTime, GoVersion = oldVersion, oldCommit, oldBuildTime, oldGoVersion
	})
	Version, GitCommit, BuildTime, GoVersion = version, commit, buildTime, goVersion
}

func TestLoadConfig_RefreshesStaleBuildInfo(t *testing.T) {
	setTestBuildInfo(t, "v1.2.3", "abc12345", "2026-12-21T10:00:00Z", "go1.27.4")

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultConfig()
	cfg.BuildInfo = BuildInfo{}
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentBuildInfo(), loaded.BuildInfo)
	assert.Equal(t, "v1.2.3", loaded.BuildInfo.Version)
	assert.Equal(t, "abc12345", loaded.BuildInfo.GitCommit)
	assert.Equal(t, "2026-12-21T10:00:00Z", loaded.BuildInfo.BuildTime)
	assert.Equal(t, "go1.27.4", loaded.BuildInfo.GoVersion)
}

func TestSaveConfig_WritesCurrentBuildInfo(t *testing.T) {
	setTestBuildInfo(t, "v2.0.0", "deadbeef", "2026-12-21T11:00:00Z", "go1.27.4")

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := DefaultConfig()
	cfg.BuildInfo = BuildInfo{
		Version:   "stale",
		GitCommit: "stale",
		BuildTime: "stale",
		GoVersion: "stale",
	}
	require.NoError(t, SaveConfig(path, cfg))
	assert.Equal(t, CurrentBuildInfo(), cfg.BuildInfo)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var persisted struct {
		BuildInfo BuildInfo `json:"build_info"`
	}
	require.NoError(t, json.Unmarshal(data, &persisted))
	assert.Equal(t, BuildInfo{
		Version:   "v2.0.0",
		GitCommit: "deadbeef",
		BuildTime: "2026-12-21T11:00:00Z",
		GoVersion: "go1.27.4",
	}, persisted.BuildInfo)
}

func TestSyncBuildInfo_RefreshesStaleBuildInfoInFile(t *testing.T) {
	setTestBuildInfo(t, "v4.0.0", "1234abcd", "2026-12-21T13:00:00Z", "go1.27.4")

	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{
  "version": 3,
  "gateway": {
    "host": "localhost",
    "port": 18790
  },
  "build_info": {
    "version": "stale",
    "git_commit": "stale",
    "build_time": "stale",
    "go_version": "stale"
  }
}
`
	require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentBuildInfo(), loaded.BuildInfo)
	require.NoError(t, SyncBuildInfo(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var persisted struct {
		Gateway struct {
			Host string `json:"host"`
			Port int    `json:"port"`
		} `json:"gateway"`
		BuildInfo BuildInfo `json:"build_info"`
	}
	require.NoError(t, json.Unmarshal(data, &persisted))
	assert.Equal(t, 18790, persisted.Gateway.Port)
	assert.Equal(t, "localhost", persisted.Gateway.Host)
	assert.Equal(t, CurrentBuildInfo(), persisted.BuildInfo)
}

func TestSyncBuildInfo_AddsMissingBuildInfoToFile(t *testing.T) {
	setTestBuildInfo(t, "v5.0.0", "feedface", "2026-12-21T14:00:00Z", "go1.27.4")

	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"version":3,"gateway":{"host":"localhost","port":18790}}`
	require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))

	require.NoError(t, SyncBuildInfo(path))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var persisted struct {
		Gateway   map[string]any `json:"gateway"`
		BuildInfo BuildInfo      `json:"build_info"`
	}
	require.NoError(t, json.Unmarshal(data, &persisted))
	assert.Equal(t, "localhost", persisted.Gateway["host"])
	assert.Equal(t, CurrentBuildInfo(), persisted.BuildInfo)
}

func TestSyncBuildInfo_IsNoopWhenAlreadyCurrent(t *testing.T) {
	setTestBuildInfo(t, "v6.0.0", "abcdef12", "2026-12-21T15:00:00Z", "go1.27.4")

	path := filepath.Join(t.TempDir(), "config.json")
	raw := "{\n  \"version\": 3,\n  \"build_info\": {\n    \"version\": \"v6.0.0\",\n" +
		"    \"git_commit\": \"abcdef12\",\n    \"build_time\": \"2026-12-21T15:00:00Z\",\n" +
		"    \"go_version\": \"go1.27.4\"\n  }\n}\n"
	require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))
	before, err := os.Stat(path)
	require.NoError(t, err)

	require.NoError(t, SyncBuildInfo(path))

	after, err := os.Stat(path)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, raw, string(data))
	assert.Equal(t, before.ModTime(), after.ModTime())
}

func TestLoadConfig_MigratesV2WithBuildInfo(t *testing.T) {
	setTestBuildInfo(t, "v3.0.0", "cafebabe", "2026-12-21T12:00:00Z", "go1.27.4")

	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	raw := `{
		"version": 2,
		"session": {"dm_scope": "per-channel"},
		"build_info": {
			"version": "old",
			"git_commit": "old",
			"build_time": "old",
			"go_version": "old"
		},
		"agents": {"defaults": {"workspace": "~/.picoclaw/workspace"}},
		"model_list": []
	}`
	require.NoError(t, os.WriteFile(path, []byte(raw), 0o600))

	loaded, err := LoadConfig(path)
	require.NoError(t, err)
	assert.Equal(t, CurrentVersion, loaded.Version)
	assert.Equal(t, CurrentBuildInfo(), loaded.BuildInfo)
}
