package skills

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/sipeed/picoclaw/pkg/logger"
	"github.com/sipeed/picoclaw/pkg/textutil"
)

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9]+(-[a-zA-Z0-9]+)*$`)

const (
	MaxNameLength = 64

	// MaxCatalogDescription is the max characters of a skill description in the prompt catalog.
	MaxCatalogDescription = 60
	// MaxCatalogSkills is the max number of skills listed in the prompt catalog.
	MaxCatalogSkills = 100
)

type SkillMetadata struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type SkillInfo struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Source      string `json:"source"`
	Description string `json:"description"`
	// PluginID is set only for skills published by an agent plugin. Its presence
	// marks the skill as plugin-backed; the catalog never exposes a host path.
	PluginID string `json:"plugin_id,omitempty"`
	// ResourceTool is the plugin resource tool that reads bundled plugin files.
	// It is set only for skills published by an agent plugin.
	ResourceTool string `json:"resource_tool,omitempty"`
}

// IsPluginSkill reports whether the skill was published by an agent plugin. Its
// files live outside the workspace and must be read through the plugin resource
// tool, so the catalog never exposes a host filesystem location for it.
func (s SkillInfo) IsPluginSkill() bool {
	return s.PluginID != ""
}

// PluginSkillUsage is the catalog hint shown for a plugin skill. It names the
// bundled resource tool and a plugin-relative path instead of a host path the
// agent would be denied from reading. It is only emitted when ResourceTool is
// set, so callers must guarantee a non-empty tool name.
func (s SkillInfo) PluginSkillUsage() string {
	location := s.pluginLocation()
	if location == "" {
		location = "skills/<name>/SKILL.md"
	}
	return fmt.Sprintf(
		"Read this skill and its bundled references with `%s` using a path relative to the plugin root (for example `%s`). Do not use filesystem tools on plugin files; they live outside the workspace.",
		s.ResourceTool,
		location,
	)
}

// pluginLocation returns the plugin-relative skill path, or "" when the path is
// empty or an absolute host path that must never be shown to the agent.
func (s SkillInfo) pluginLocation() string {
	if s.Path == "" || filepath.IsAbs(s.Path) {
		return ""
	}
	return s.Path
}

// CatalogLines renders the indented XML lines for this skill's catalog entry
// (without any surrounding wrapper). The workspace loader summary and the agent
// skill catalog both use it so the two renderings can never diverge.
func (s SkillInfo) CatalogLines() []string {
	lines := []string{
		"  <skill>",
		fmt.Sprintf("    <name>%s</name>", escapeXML(s.Name)),
		fmt.Sprintf(
			"    <description>%s</description>",
			escapeXML(textutil.TruncateRunesTotal(s.Description, MaxCatalogDescription)),
		),
	}
	if s.IsPluginSkill() {
		if location := s.pluginLocation(); location != "" {
			lines = append(lines, fmt.Sprintf("    <location>%s</location>", escapeXML(location)))
		}
		lines = append(lines, fmt.Sprintf("    <source>%s</source>", escapeXML(s.Source)))
		if s.ResourceTool != "" {
			lines = append(
				lines,
				fmt.Sprintf("    <resource-tool>%s</resource-tool>", escapeXML(s.ResourceTool)),
			)
			lines = append(lines, fmt.Sprintf("    <usage>%s</usage>", escapeXML(s.PluginSkillUsage())))
		}
	} else {
		lines = append(lines, fmt.Sprintf("    <location>%s</location>", escapeXML(s.Path)))
		lines = append(lines, fmt.Sprintf("    <source>%s</source>", escapeXML(s.Source)))
	}
	return append(lines, "  </skill>")
}

func (info SkillInfo) validate() error {
	var errs error
	if info.Name == "" {
		errs = errors.Join(errs, errors.New("name is required"))
	} else {
		if err := ValidateSkillName(info.Name); err != nil {
			errs = errors.Join(errs, err)
		}
	}

	if info.Description == "" {
		errs = errors.Join(errs, errors.New("description is required"))
	}
	return errs
}

type SkillsLoader struct {
	pluginMu        sync.RWMutex
	pluginSkills    map[string][]PluginSkill
	workspace       string
	workspaceSkills string // workspace skills (project-level)
	globalSkills    string // global skills (~/.picoclaw/skills)
	builtinSkills   string // builtin skills
}

// SkillRoots returns all unique skill root directories used by this loader.
// The order follows resolution priority: workspace > global > builtin.
func (sl *SkillsLoader) SkillRoots() []string {
	roots := []string{sl.workspaceSkills, sl.globalSkills, sl.builtinSkills}
	seen := make(map[string]struct{}, len(roots))
	out := make([]string, 0, len(roots))

	for _, root := range roots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" {
			continue
		}
		clean := filepath.Clean(trimmed)
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}

	return out
}

func NewSkillsLoader(workspace string, globalSkills string, builtinSkills string) *SkillsLoader {
	return &SkillsLoader{
		workspace:       workspace,
		workspaceSkills: filepath.Join(workspace, "skills"),
		globalSkills:    globalSkills, // ~/.picoclaw/skills
		builtinSkills:   builtinSkills,
	}
}

func (sl *SkillsLoader) ListSkills() []SkillInfo {
	skills := make([]SkillInfo, 0)
	seen := make(map[string]bool)

	addSkills := func(dir, source string) {
		if dir == "" {
			return
		}
		dirs, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, d := range dirs {
			// No d.IsDir() check: it is false for symlinked skill dirs. Stat follows
			// symlinks and already fails (ENOTDIR) for non-directories.
			skillFile := filepath.Join(dir, d.Name(), "SKILL.md")
			if _, err := os.Stat(skillFile); err != nil {
				continue
			}
			info := SkillInfo{
				Name:   d.Name(),
				Path:   skillFile,
				Source: source,
			}
			metadata := sl.getSkillMetadata(skillFile)
			if metadata != nil {
				info.Description = metadata.Description
				info.Name = metadata.Name
			}
			if err := info.validate(); err != nil {
				slog.Warn("invalid skill from "+source, "name", info.Name, "error", err)
				continue
			}
			if seen[info.Name] {
				continue
			}
			seen[info.Name] = true
			skills = append(skills, info)
		}
	}

	// Priority: workspace > global > builtin
	addSkills(sl.workspaceSkills, "workspace")
	addSkills(sl.globalSkills, "global")
	addSkills(sl.builtinSkills, "builtin")
	for _, entry := range sl.listPluginSkills() {
		skills = append(skills, entry.Info)
	}

	return skills
}

func (sl *SkillsLoader) LoadSkill(name string) (string, bool) {
	for _, entry := range sl.listPluginSkills() {
		if entry.Info.Name == name {
			return entry.Body, true
		}
	}
	if err := ValidateSkillName(name); err != nil {
		return "", false
	}

	// 1. load from workspace skills first (project-level)
	if sl.workspaceSkills != "" {
		skillFile := filepath.Join(sl.workspaceSkills, name, "SKILL.md")
		if content, err := os.ReadFile(skillFile); err == nil {
			return sl.stripFrontmatter(string(content)), true
		}
	}

	// 2. then load from global skills (~/.picoclaw/skills)
	if sl.globalSkills != "" {
		skillFile := filepath.Join(sl.globalSkills, name, "SKILL.md")
		if content, err := os.ReadFile(skillFile); err == nil {
			return sl.stripFrontmatter(string(content)), true
		}
	}

	// 3. finally load from builtin skills
	if sl.builtinSkills != "" {
		skillFile := filepath.Join(sl.builtinSkills, name, "SKILL.md")
		if content, err := os.ReadFile(skillFile); err == nil {
			return sl.stripFrontmatter(string(content)), true
		}
	}

	return "", false
}

func (sl *SkillsLoader) LoadSkillsForContext(skillNames []string) string {
	if len(skillNames) == 0 {
		return ""
	}

	var parts []string
	for _, name := range skillNames {
		content, ok := sl.LoadSkill(name)
		if ok {
			parts = append(parts, fmt.Sprintf("### Skill: %s\n\n%s", name, content))
		}
	}

	return strings.Join(parts, "\n\n---\n\n")
}

func (sl *SkillsLoader) BuildSkillsSummary() string {
	return BuildCatalog(sl.ListSkills())
}

// BuildCatalog renders skills as the <skills> prompt block. Only the first
// MaxCatalogSkills (priority order: workspace > global > builtin > plugin) are
// listed; the rest are dropped with a warning.
func BuildCatalog(skills []SkillInfo) string {
	if len(skills) == 0 {
		return ""
	}
	if len(skills) > MaxCatalogSkills {
		logger.WarnCF("skills", "Too many skills, extra skills are not listed in the prompt",
			map[string]any{"total": len(skills), "limit": MaxCatalogSkills})
		skills = skills[:MaxCatalogSkills]
	}

	lines := []string{"<skills>"}
	for _, s := range skills {
		lines = append(lines, s.CatalogLines()...)
	}
	lines = append(lines, "</skills>")

	return strings.Join(lines, "\n")
}

func (sl *SkillsLoader) getSkillMetadata(skillPath string) *SkillMetadata {
	content, err := os.ReadFile(skillPath)
	if err != nil {
		logger.WarnCF("skills", "Failed to read skill metadata",
			map[string]any{
				"skill_path": skillPath,
				"error":      err.Error(),
			})
		return nil
	}

	frontmatter, bodyContent := SplitFrontmatter(string(content))
	dirName := filepath.Base(filepath.Dir(skillPath))
	title, bodyDescription := extractMarkdownMetadata(bodyContent)

	metadata := &SkillMetadata{
		Name:        dirName,
		Description: bodyDescription,
	}
	if title != "" && namePattern.MatchString(title) && len(title) <= MaxNameLength {
		metadata.Name = title
	}

	if frontmatter == "" {
		return metadata
	}

	// Try JSON first (for backward compatibility)
	var jsonMeta struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal([]byte(frontmatter), &jsonMeta); err == nil {
		if jsonMeta.Name != "" {
			metadata.Name = jsonMeta.Name
		}
		if jsonMeta.Description != "" {
			metadata.Description = jsonMeta.Description
		}
		return metadata
	}

	// Fall back to simple YAML parsing
	yamlMeta := sl.parseSimpleYAML(frontmatter)
	if name := yamlMeta["name"]; name != "" {
		metadata.Name = name
	}
	if description := yamlMeta["description"]; description != "" {
		metadata.Description = description
	}
	return metadata
}

var (
	newlineReplacer  = strings.NewReplacer("\r\n", "\n", "\r", "\n")
	mdLinkPattern    = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdInlineReplacer = strings.NewReplacer("`", "", "*", "")
)

// extractMarkdownMetadata returns the first H1 and the first paragraph of a
// markdown body. It is a line scanner, not a parser: fenced code and HTML
// lines are skipped, while setext headings, lists and blockquotes are not
// recognized.
func extractMarkdownMetadata(content string) (title, description string) {
	var para []string
	fence := ""
	inComment := false
	flush := func() {
		if description == "" && len(para) > 0 {
			description = mdInlineText(strings.Join(para, " "))
		}
		para = para[:0]
	}

	for _, line := range strings.Split(newlineReplacer.Replace(content), "\n") {
		if title != "" && description != "" {
			break
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case fence != "":
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		case inComment:
			inComment = !strings.Contains(trimmed, "-->")
			continue
		case strings.HasPrefix(trimmed, "```"), strings.HasPrefix(trimmed, "~~~"):
			flush()
			fence = trimmed[:3]
			continue
		case strings.HasPrefix(trimmed, "<"):
			flush()
			inComment = strings.HasPrefix(trimmed, "<!--") && !strings.Contains(trimmed, "-->")
			continue
		case trimmed == "":
			flush()
			continue
		}

		if hashes := len(trimmed) - len(strings.TrimLeft(trimmed, "#")); hashes > 0 && hashes <= 6 &&
			strings.HasPrefix(trimmed[hashes:], " ") {
			flush()
			if hashes == 1 && title == "" {
				title = mdInlineText(trimmed[hashes:])
			}
			continue
		}
		para = append(para, trimmed)
	}
	flush()
	return title, description
}

// mdInlineText strips the inline markup the metadata fallback cares about
// (links, emphasis, code spans) and collapses whitespace.
func mdInlineText(s string) string {
	s = mdInlineReplacer.Replace(mdLinkPattern.ReplaceAllString(s, "$1"))
	return strings.Join(strings.Fields(s), " ")
}

// parseSimpleYAML parses YAML frontmatter and extracts known metadata fields.
func (sl *SkillsLoader) parseSimpleYAML(content string) map[string]string {
	result := make(map[string]string)

	var meta struct {
		Name        string `yaml:"name"`
		Description string `yaml:"description"`
	}
	if err := yaml.Unmarshal([]byte(content), &meta); err != nil {
		return result
	}
	if meta.Name != "" {
		result["name"] = meta.Name
	}
	if meta.Description != "" {
		result["description"] = meta.Description
	}

	return result
}

func (sl *SkillsLoader) extractFrontmatter(content string) string {
	frontmatter, _ := SplitFrontmatter(content)
	return frontmatter
}

func (sl *SkillsLoader) stripFrontmatter(content string) string {
	_, body := SplitFrontmatter(content)
	return body
}

// SplitFrontmatter splits a leading "---" delimited frontmatter block from the
// markdown body. Content without a closed block is returned as the body.
func SplitFrontmatter(content string) (frontmatter, body string) {
	lines := strings.Split(newlineReplacer.Replace(content), "\n")
	if len(lines) == 0 || lines[0] != "---" {
		return "", content
	}

	end := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			end = i
			break
		}
	}
	if end == -1 {
		return "", content
	}

	frontmatter = strings.Join(lines[1:end], "\n")
	body = strings.Join(lines[end+1:], "\n")
	body = strings.TrimLeft(body, "\n")
	return frontmatter, body
}

var xmlReplacer = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	"\"", "&quot;",
	"'", "&apos;",
)

func escapeXML(s string) string {
	return xmlReplacer.Replace(s)
}
