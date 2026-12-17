package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

func TestSkillsInfoValidate(t *testing.T) {
	testcases := []struct {
		name        string
		skillName   string
		description string
		wantErr     bool
		errContains []string
	}{
		{
			name:        "valid-skill",
			skillName:   "valid-skill",
			description: "a valid skill description",
			wantErr:     false,
		},
		{
			name:        "empty-name",
			skillName:   "",
			description: "description without name",
			wantErr:     true,
			errContains: []string{"name is required"},
		},
		{
			name:        "empty-description",
			skillName:   "skill-without-description",
			description: "",
			wantErr:     true,
			errContains: []string{"description is required"},
		},
		{
			name:        "empty-both",
			skillName:   "",
			description: "",
			wantErr:     true,
			errContains: []string{"name is required", "description is required"},
		},
		{
			name:        "name-with-spaces",
			skillName:   "skill with spaces",
			description: "invalid name with spaces",
			wantErr:     true,
			errContains: []string{"name must be alphanumeric with hyphens"},
		},
		{
			name:        "name-with-underscore",
			skillName:   "skill_underscore",
			description: "invalid name with underscore",
			wantErr:     true,
			errContains: []string{"name must be alphanumeric with hyphens"},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			info := SkillInfo{
				Name:        tc.skillName,
				Description: tc.description,
			}
			err := info.validate()
			if tc.wantErr {
				assert.Error(t, err)
				for _, msg := range tc.errContains {
					assert.ErrorContains(t, err, msg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestExtractFrontmatter(t *testing.T) {
	testcases := []struct {
		name           string
		content        string
		expectedName   string
		expectedDesc   string
		lineEndingType string
	}{
		{
			name:           "unix-line-endings",
			lineEndingType: "Unix (\\n)",
			content:        "---\nname: test-skill\ndescription: A test skill\n---\n\n# Skill Content",
			expectedName:   "test-skill",
			expectedDesc:   "A test skill",
		},
		{
			name:           "windows-line-endings",
			lineEndingType: "Windows (\\r\\n)",
			content:        "---\r\nname: test-skill\r\ndescription: A test skill\r\n---\r\n\r\n# Skill Content",
			expectedName:   "test-skill",
			expectedDesc:   "A test skill",
		},
		{
			name:           "classic-mac-line-endings",
			lineEndingType: "Classic Mac (\\r)",
			content:        "---\rname: test-skill\rdescription: A test skill\r---\r\r# Skill Content",
			expectedName:   "test-skill",
			expectedDesc:   "A test skill",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			// Extract frontmatter
			frontmatter, _, _ := textutil.SplitFrontmatter(tc.content)
			assert.NotEmpty(t, frontmatter, "Frontmatter should be extracted for %s line endings", tc.lineEndingType)

			name, description := parseSkillFrontmatter(frontmatter)
			assert.Equal(
				t,
				tc.expectedName,
				name,
				"Name should be correctly parsed from frontmatter with %s line endings",
				tc.lineEndingType,
			)
			assert.Equal(
				t,
				tc.expectedDesc,
				description,
				"Description should be correctly parsed from frontmatter with %s line endings",
				tc.lineEndingType,
			)
		})
	}
}

// createSkillDir creates a skill directory with a SKILL.md file containing the given frontmatter.
func createSkillDir(t *testing.T, base, dirName, name, description string) {
	t.Helper()
	dir := filepath.Join(base, dirName)
	require.NoError(t, os.MkdirAll(dir, 0o755))
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n\n# " + name
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644))
}

func TestListSkillsWorkspaceOverridesGlobal(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")

	createSkillDir(t, filepath.Join(ws, "skills"), "my-skill", "my-skill", "workspace version")
	createSkillDir(t, global, "my-skill", "my-skill", "global version")

	sl := NewSkillsLoader(ws, global, "")
	skills := sl.ListSkills()

	assert.Len(t, skills, 1)
	assert.Equal(t, "workspace", skills[0].Source)
	assert.Equal(t, "workspace version", skills[0].Description)
}

func TestListSkillsGlobalOverridesBuiltin(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")
	builtin := filepath.Join(tmp, "builtin")

	createSkillDir(t, global, "my-skill", "my-skill", "global version")
	createSkillDir(t, builtin, "my-skill", "my-skill", "builtin version")

	sl := NewSkillsLoader(ws, global, builtin)
	skills := sl.ListSkills()

	assert.Len(t, skills, 1)
	assert.Equal(t, "global", skills[0].Source)
	assert.Equal(t, "global version", skills[0].Description)
}

func TestListSkillsMetadataNameDedup(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")

	// Different directory names but same metadata name
	createSkillDir(t, filepath.Join(ws, "skills"), "dir-a", "shared-name", "workspace version")
	createSkillDir(t, global, "dir-b", "shared-name", "global version")

	sl := NewSkillsLoader(ws, global, "")
	skills := sl.ListSkills()

	assert.Len(t, skills, 1)
	assert.Equal(t, "shared-name", skills[0].Name)
	assert.Equal(t, "workspace", skills[0].Source)
}

func TestListSkillsMultipleDistinctSkills(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")
	builtin := filepath.Join(tmp, "builtin")

	createSkillDir(t, filepath.Join(ws, "skills"), "skill-a", "skill-a", "desc a")
	createSkillDir(t, global, "skill-b", "skill-b", "desc b")
	createSkillDir(t, builtin, "skill-c", "skill-c", "desc c")

	sl := NewSkillsLoader(ws, global, builtin)
	skills := sl.ListSkills()

	assert.Len(t, skills, 3)
	names := map[string]string{}
	for _, s := range skills {
		names[s.Name] = s.Source
	}
	assert.Equal(t, "workspace", names["skill-a"])
	assert.Equal(t, "global", names["skill-b"])
	assert.Equal(t, "builtin", names["skill-c"])
}

func TestListSkillsInvalidSkillSkipped(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")

	// Invalid name (underscore)
	createSkillDir(t, filepath.Join(ws, "skills"), "bad_skill", "bad_skill", "desc")
	// Valid skill
	createSkillDir(t, global, "good-skill", "good-skill", "desc")

	sl := NewSkillsLoader(ws, global, "")
	skills := sl.ListSkills()

	assert.Len(t, skills, 1)
	assert.Equal(t, "good-skill", skills[0].Name)
}

func TestListSkillsEmptyAndNonexistentDirs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	emptyDir := filepath.Join(tmp, "empty")
	require.NoError(t, os.MkdirAll(emptyDir, 0o755))

	sl := NewSkillsLoader(ws, emptyDir, filepath.Join(tmp, "nonexistent"))
	skills := sl.ListSkills()

	assert.Empty(t, skills)
}

func TestListSkillsFollowsSymlinkedSkillDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	external := filepath.Join(tmp, "external")
	createSkillDir(t, external, "linked-skill", "linked-skill", "via symlink")

	wsSkills := filepath.Join(ws, "skills")
	require.NoError(t, os.MkdirAll(wsSkills, 0o755))
	if err := os.Symlink(filepath.Join(external, "linked-skill"), filepath.Join(wsSkills, "linked-skill")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	// A plain file and a dangling link must stay ignored.
	require.NoError(t, os.WriteFile(filepath.Join(wsSkills, "stray-file"), []byte("x"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(tmp, "missing"), filepath.Join(wsSkills, "dangling")))

	skills := NewSkillsLoader(ws, "", "").ListSkills()

	require.Len(t, skills, 1)
	assert.Equal(t, "linked-skill", skills[0].Name)
	assert.Equal(t, "via symlink", skills[0].Description)

	body, ok := NewSkillsLoader(ws, "", "").LoadSkill("linked-skill")
	assert.True(t, ok)
	assert.NotEmpty(t, body)
}

func TestListSkillsDirWithoutSkillMD(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")

	// Directory exists but has no SKILL.md
	require.NoError(t, os.MkdirAll(filepath.Join(global, "no-skillmd"), 0o755))
	// Valid skill alongside
	createSkillDir(t, global, "real-skill", "real-skill", "desc")

	sl := NewSkillsLoader(ws, global, "")
	skills := sl.ListSkills()

	assert.Len(t, skills, 1)
	assert.Equal(t, "real-skill", skills[0].Name)
}

func TestStripFrontmatter(t *testing.T) {
	testcases := []struct {
		name            string
		content         string
		expectedContent string
		lineEndingType  string
	}{
		{
			name:            "unix-line-endings",
			lineEndingType:  "Unix (\\n)",
			content:         "---\nname: test-skill\ndescription: A test skill\n---\n\n# Skill Content",
			expectedContent: "# Skill Content",
		},
		{
			name:            "windows-line-endings",
			lineEndingType:  "Windows (\\r\\n)",
			content:         "---\r\nname: test-skill\r\ndescription: A test skill\r\n---\r\n\r\n# Skill Content",
			expectedContent: "# Skill Content",
		},
		{
			name:            "classic-mac-line-endings",
			lineEndingType:  "Classic Mac (\\r)",
			content:         "---\rname: test-skill\rdescription: A test skill\r---\r\r# Skill Content",
			expectedContent: "# Skill Content",
		},
		{
			name:            "unix-line-endings-without-trailing-newline",
			lineEndingType:  "Unix (\\n) without trailing newline",
			content:         "---\nname: test-skill\ndescription: A test skill\n---\n# Skill Content",
			expectedContent: "# Skill Content",
		},
		{
			name:            "windows-line-endings-without-trailing-newline",
			lineEndingType:  "Windows (\\r\\n) without trailing newline",
			content:         "---\r\nname: test-skill\r\ndescription: A test skill\r\n---\r\n# Skill Content",
			expectedContent: "# Skill Content",
		},
		{
			name:            "no-frontmatter",
			lineEndingType:  "No frontmatter",
			content:         "# Skill Content\n\nSome content here.",
			expectedContent: "# Skill Content\n\nSome content here.",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			result := stripFrontmatter(tc.content)
			assert.Equal(
				t,
				tc.expectedContent,
				result,
				"Frontmatter should be stripped correctly for %s",
				tc.lineEndingType,
			)
		})
	}
}

func TestSkillRootsTrimsWhitespaceAndDedups(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tmp := t.TempDir()
	workspace := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "global")
	builtin := filepath.Join(tmp, "builtin")

	sl := NewSkillsLoader(workspace, "  "+global+"  ", "\t"+builtin+"\n")
	roots := sl.SkillRoots()

	assert.Equal(t, []string{
		filepath.Join(workspace, "skills"),
		filepath.Join(workspace, ".agents", "skills"),
		filepath.Join(workspace, ".claude", "skills"),
		global,
		filepath.Join(os.Getenv("HOME"), ".agents", "skills"),
		filepath.Join(os.Getenv("HOME"), ".claude", "skills"),
		builtin,
	}, roots)
}

func TestGetSkillMetadata_UsesMarkdownParagraphWhenNoFrontmatter(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "workspace", "skills", "plain-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))

	content := "# Plain Skill\n\nThis is parsed from markdown paragraph.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644))

	sl := &SkillsLoader{}
	meta := sl.getSkillMetadata(filepath.Join(skillDir, "SKILL.md"))
	require.NotNil(t, meta)
	assert.Equal(t, "plain-skill", meta.Name)
	assert.Equal(t, "This is parsed from markdown paragraph.", meta.Description)
}

func TestGetSkillMetadata_FrontmatterOverridesMarkdown(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "workspace", "skills", "plain-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))

	content := "---\nname: frontmatter-skill\ndescription: frontmatter description\n---\n\n# Plain Skill\n\nBody description.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644))

	sl := &SkillsLoader{}
	meta := sl.getSkillMetadata(filepath.Join(skillDir, "SKILL.md"))
	require.NotNil(t, meta)
	assert.Equal(t, "frontmatter-skill", meta.Name)
	assert.Equal(t, "frontmatter description", meta.Description)
}

func TestGetSkillMetadata_YAMLMultilineDescription(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "workspace", "skills", "plain-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))

	content := "---\nname: frontmatter-skill\ndescription: |\n  line 1: with colon\n  line 2\n---\n\n# Plain Skill\n\nBody description.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644))

	sl := &SkillsLoader{}
	meta := sl.getSkillMetadata(filepath.Join(skillDir, "SKILL.md"))
	require.NotNil(t, meta)
	assert.Equal(t, "frontmatter-skill", meta.Name)
	assert.Equal(t, "line 1: with colon\nline 2", meta.Description)
}

func TestGetSkillMetadata_InvalidHeadingNameFallsBackToDirName(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "workspace", "skills", "valid-name")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))

	content := "# Invalid Heading Name\n\nBody description.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644))

	sl := &SkillsLoader{}
	meta := sl.getSkillMetadata(filepath.Join(skillDir, "SKILL.md"))
	require.NotNil(t, meta)
	assert.Equal(t, "valid-name", meta.Name)
	assert.Equal(t, "Body description.", meta.Description)
}

func TestGetSkillMetadata_IgnoresHTMLCommentBlocks(t *testing.T) {
	tmp := t.TempDir()
	skillDir := filepath.Join(tmp, "workspace", "skills", "biomed-skill")
	require.NoError(t, os.MkdirAll(skillDir, 0o755))

	content := "<!--\n# COPYRIGHT NOTICE\n# This file is part of the \"Universal Biomedical Skills\" project.\n# Copyright (c) 2026 MD BABU MIA, PhD <md.babu.mia@mssm.edu>\n# All Rights Reserved.\n#\n# This code is proprietary and confidential.\n# Unauthorized copying of this file, via any medium is strictly prohibited.\n#\n# Provenance: Authenticated by MD BABU MIA\n\n-->\n\n# Biomed Skill\n\nSummarize biomedical papers.\n"
	require.NoError(t, os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(content), 0o644))

	sl := &SkillsLoader{}
	meta := sl.getSkillMetadata(filepath.Join(skillDir, "SKILL.md"))
	require.NotNil(t, meta)
	assert.Equal(t, "biomed-skill", meta.Name)
	assert.Equal(t, "Summarize biomedical papers.", meta.Description)
}

func TestTruncateRunes(t *testing.T) {
	long := strings.Repeat("è", 61) // multi-byte: byte slicing would split a rune
	if got := textutil.TruncateRunesTotal(long, 60); got != strings.Repeat("è", 57)+"..." {
		t.Fatalf("long: got %q", got)
	}
	exact := strings.Repeat("a", 60)
	if got := textutil.TruncateRunesTotal(exact, 60); got != exact {
		t.Fatalf("exact: got %q", got)
	}
}

func TestBuildCatalogCapsSkills(t *testing.T) {
	infos := make([]SkillInfo, MaxCatalogSkills+5)
	for i := range infos {
		infos[i] = SkillInfo{Name: fmt.Sprintf("s%d", i), Path: "/p", Source: "workspace"}
	}
	if got := strings.Count(BuildCatalog(infos), "<skill>"); got != MaxCatalogSkills {
		t.Fatalf("listed %d skills, want %d", got, MaxCatalogSkills)
	}
	if BuildCatalog(nil) != "" {
		t.Fatal("empty catalog must be empty string")
	}
}

func TestExtractMarkdownMetadata(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		title       string
		description string
	}{
		{"h1 then paragraph", "# Title\n\nBody text.\n", "Title", "Body text."},
		{"paragraph before h1", "Intro.\n\n# Title\n", "Title", "Intro."},
		{"multiline paragraph joined", "# T\n\nline one\nline   two\n", "T", "line one line two"},
		{"crlf and cr", "# T\r\n\r\nfirst\rsecond\r\n", "T", "first second"},
		{"first h1 wins", "# One\n\n# Two\n\ntext\n", "One", "text"},
		{"other heading levels skipped", "## Sub\n\ntext\n", "", "text"},
		{"hash without space is text", "#tag line\n", "", "#tag line"},
		{"code fence skipped", "# T\n\n```\n# not a title\ncode\n```\n\nreal\n", "T", "real"},
		{"tilde fence skipped", "~~~\ncode\n~~~\nreal\n", "", "real"},
		{"multiline html comment skipped", "<!--\n# hidden\n\nhidden text\n-->\n\n# T\n\nreal\n", "T", "real"},
		{"single line html comment skipped", "<!-- note -->\n# T\n\nreal\n", "T", "real"},
		{
			"inline markup stripped",
			"# `my-skill`\n\nUse **bold** and [a link](http://x) here.\n",
			"my-skill",
			"Use bold and a link here.",
		},
		{"heading ends paragraph", "text\n## Next\nmore\n", "", "text"},
		{"empty", "", "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			title, description := extractMarkdownMetadata(tc.content)
			assert.Equal(t, tc.title, title)
			assert.Equal(t, tc.description, description)
		})
	}
}

func TestListSkillsStandardDiscoveryRoots(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "picoclaw", "skills")
	builtin := filepath.Join(tmp, "builtin")

	createSkillDir(t, filepath.Join(ws, ".agents", "skills"), "agent-skill", "agent-skill", "from .agents")
	createSkillDir(t, filepath.Join(ws, ".claude", "skills"), "claude-skill", "claude-skill", "from .claude")
	createSkillDir(
		t,
		filepath.Join(tmp, "home", ".agents", "skills"),
		"home-agent-skill",
		"home-agent-skill",
		"from home .agents",
	)
	createSkillDir(
		t,
		filepath.Join(tmp, "home", ".claude", "skills"),
		"home-claude-skill",
		"home-claude-skill",
		"from home .claude",
	)

	sl := NewSkillsLoader(ws, global, builtin)
	skills := sl.ListSkills()

	got := map[string]string{}
	for _, skill := range skills {
		got[skill.Name] = skill.Description
	}
	assert.Equal(t, "from .agents", got["agent-skill"])
	assert.Equal(t, "from .claude", got["claude-skill"])
	assert.Equal(t, "from home .agents", got["home-agent-skill"])
	assert.Equal(t, "from home .claude", got["home-claude-skill"])

	body, ok := sl.LoadSkill("home-claude-skill")
	require.True(t, ok)
	assert.Contains(t, body, "home-claude-skill")
}

func TestListSkillsProjectStandardRootsOverrideHomeAndNative(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	ws := filepath.Join(tmp, "workspace")
	global := filepath.Join(tmp, "picoclaw", "skills")

	createSkillDir(t, filepath.Join(ws, "skills"), "my-skill", "my-skill", "native workspace")
	createSkillDir(t, filepath.Join(ws, ".agents", "skills"), "my-skill", "my-skill", "project .agents")
	createSkillDir(t, filepath.Join(tmp, "home", ".agents", "skills"), "my-skill", "my-skill", "home .agents")

	sl := NewSkillsLoader(ws, global, "")
	skills := sl.ListSkills()
	require.Len(t, skills, 1)
	assert.Equal(t, "native workspace", skills[0].Description)
	assert.Equal(t, "workspace", skills[0].Source)

	// Without the native workspace copy, the project .agents root wins over
	// the home .agents root.
	require.NoError(t, os.RemoveAll(filepath.Join(ws, "skills", "my-skill")))
	skills = sl.ListSkills()
	require.Len(t, skills, 1)
	assert.Equal(t, "project .agents", skills[0].Description)
}
