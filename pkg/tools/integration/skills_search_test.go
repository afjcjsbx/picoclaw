package integrationtools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/afjcjsbx/picoclaw/pkg/skills"
)

func TestFindSkillsToolName(t *testing.T) {
	tool := NewFindSkillsTool(skills.NewRegistryManager())
	assert.Equal(t, "find_skills", tool.Name())
}

func TestFindSkillsToolMissingQuery(t *testing.T) {
	tool := NewFindSkillsTool(skills.NewRegistryManager())
	result := tool.Execute(context.Background(), map[string]any{})
	assert.True(t, result.IsError)
	assert.Contains(t, result.ForLLM, "query is required")
}

func TestFindSkillsToolEmptyQuery(t *testing.T) {
	tool := NewFindSkillsTool(skills.NewRegistryManager())
	result := tool.Execute(context.Background(), map[string]any{
		"query": "   ",
	})
	assert.True(t, result.IsError)
}

func TestFindSkillsToolParameters(t *testing.T) {
	tool := NewFindSkillsTool(skills.NewRegistryManager())
	params := tool.Parameters()

	props, ok := params["properties"].(map[string]any)
	assert.True(t, ok)
	assert.Contains(t, props, "query")
	assert.Contains(t, props, "limit")

	required, ok := params["required"].([]string)
	assert.True(t, ok)
	assert.Contains(t, required, "query")
}

func TestFindSkillsToolDescription(t *testing.T) {
	tool := NewFindSkillsTool(skills.NewRegistryManager())
	assert.NotEmpty(t, tool.Description())
	assert.Contains(t, tool.Description(), "skill")
}

func TestFormatSearchResultsEmpty(t *testing.T) {
	result := formatSearchResults("test query", nil)
	assert.Contains(t, result, "No skills found")
}

func TestFormatSearchResultsWithData(t *testing.T) {
	results := []skills.SearchResult{
		{
			Slug:         "github",
			Score:        0.95,
			DisplayName:  "GitHub",
			Summary:      "GitHub API integration",
			Version:      "1.0.0",
			RegistryName: "clawhub",
		},
	}
	output := formatSearchResults("github", results)
	assert.Contains(t, output, "github")
	assert.Contains(t, output, "v1.0.0")
	assert.Contains(t, output, "0.950")
	assert.Contains(t, output, "clawhub")
	assert.Contains(t, output, "install_skill")
}
