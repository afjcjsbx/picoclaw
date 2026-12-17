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

	"github.com/afjcjsbx/picoclaw/pkg/logger"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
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

type skillRoot struct {
	path   string
	source string
}

type SkillsLoader struct {
	pluginMu     sync.RWMutex
	pluginSkills map[string][]PluginSkill
	workspace    string
	roots        []skillRoot
}

// SkillRoots returns all unique skill root directories used by this loader.
// The order follows resolution priority: workspace roots, global roots, builtin.
func (sl *SkillsLoader) SkillRoots() []string {
	out := make([]string, 0, len(sl.roots))
	seen := make(map[string]struct{}, len(sl.roots))
	for _, root := range sl.roots {
		if _, ok := seen[root.path]; ok {
			continue
		}
		seen[root.path] = struct{}{}
		out = append(out, root.path)
	}
	return out
}

func trimRoot(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

func NewSkillsLoader(workspace string, globalSkills string, builtinSkills string) *SkillsLoader {
	sl := &SkillsLoader{workspace: workspace}
	seen := make(map[string]struct{})
	addRoot := func(path, source string) {
		clean := trimRoot(path)
		if clean == "" {
			return
		}
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		sl.roots = append(sl.roots, skillRoot{path: clean, source: source})
	}

	// Project-level roots: native PicoClaw skills plus the standard
	// Agent Skills (.agents) and Claude (.claude) locations.
	if strings.TrimSpace(workspace) != "" {
		addRoot(filepath.Join(workspace, "skills"), "workspace")
		addRoot(filepath.Join(workspace, ".agents", "skills"), "workspace")
		addRoot(filepath.Join(workspace, ".claude", "skills"), "workspace")
	} else {
		addRoot(filepath.Join(workspace, "skills"), "workspace")
	}

	// Global roots: PicoClaw home plus the same standard user-home locations.
	addRoot(globalSkills, "global")
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		addRoot(filepath.Join(home, ".agents", "skills"), "global")
		addRoot(filepath.Join(home, ".claude", "skills"), "global")
	}

	addRoot(builtinSkills, "builtin")
	return sl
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

	// Priority follows the roots order: workspace > global > builtin.
	for _, root := range sl.roots {
		addSkills(root.path, root.source)
	}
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

	for _, root := range sl.roots {
		skillFile := filepath.Join(root.path, name, "SKILL.md")
		if content, err := os.ReadFile(skillFile); err == nil {
			return stripFrontmatter(string(content)), true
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

	frontmatter, bodyContent, _ := textutil.SplitFrontmatter(string(content))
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

	name, description := parseSkillFrontmatter(frontmatter)
	if name != "" {
		metadata.Name = name
	}
	if description != "" {
		metadata.Description = description
	}
	return metadata
}

var (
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

	for _, line := range strings.Split(textutil.NormalizeNewlines(content), "\n") {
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

func stripFrontmatter(content string) string {
	_, body, _ := textutil.SplitFrontmatter(content)
	return body
}

// parseSkillFrontmatter reads the name and description of a skill frontmatter
// block. JSON is tried first for backward compatibility, then YAML.
func parseSkillFrontmatter(frontmatter string) (name, description string) {
	var meta struct {
		Name        string `json:"name"        yaml:"name"`
		Description string `json:"description" yaml:"description"`
	}
	if json.Unmarshal([]byte(frontmatter), &meta) != nil && yaml.Unmarshal([]byte(frontmatter), &meta) != nil {
		return "", ""
	}
	return meta.Name, meta.Description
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
