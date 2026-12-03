package utils

import (
	"bytes"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

var (
	reSpaces           = regexp.MustCompile(`[ \t]+`)
	reNewlines         = regexp.MustCompile(`\n{3,}`)
	reEmptyListItem    = regexp.MustCompile(`(?m)^[-*]\s*$`)
	reImageOnlyLink    = regexp.MustCompile(`\[!\[\]\(<[^>]*>\)\]\(<[^>]*>\)`)
	reEmptyHeader      = regexp.MustCompile(`(?m)^#{1,6}\s*$`)
	reLeadingLineSpace = regexp.MustCompile(`(?m)^([ \t])([^ \t\n])`)
)

var skipTags = map[string]bool{
	"script": true, "style": true, "head": true,
	"template": true, "button": true,
	"nav": true, "footer": true, "header": true, "form": true, "dialog": true,
}

func isSafeHref(href string) bool {
	lower := strings.ToLower(strings.TrimSpace(href))
	if strings.HasPrefix(lower, "javascript:") || strings.HasPrefix(lower, "vbscript:") ||
		strings.HasPrefix(lower, "data:") {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(href))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "" || scheme == "http" || scheme == "https" || scheme == "mailto"
}

func isSafeImageSrc(src string) bool {
	lower := strings.ToLower(strings.TrimSpace(src))
	if strings.HasPrefix(lower, "data:image/") {
		return true
	}
	return isSafeHref(src)
}

func escapeMdAlt(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `[`, `\[`)
	s = strings.ReplaceAll(s, `]`, `\]`)
	return s
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func normalizeAttr(val string) string {
	val = strings.ReplaceAll(val, "\n", "")
	val = strings.ReplaceAll(val, "\r", "")
	val = strings.ReplaceAll(val, "\t", "")
	return strings.TrimSpace(val)
}

func isHeadingNode(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode || len(n.Data) != 2 || n.Data[0] != 'h' {
		return false
	}
	return n.Data[1] >= '1' && n.Data[1] <= '6'
}

func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	if n.Type == html.TextNode {
		return n.Data
	}
	var b strings.Builder
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if ch.Type == html.ElementNode && (ch.Data == "script" || ch.Data == "style") {
			continue
		}
		b.WriteString(nodeText(ch))
	}
	return b.String()
}

func cleanAnchorText(s string) string {
	s = strings.ReplaceAll(s, "\u200b", "")
	s = strings.ReplaceAll(s, "\ufeff", "")
	return strings.TrimSpace(s)
}

func isPermalinkSymbol(s string) bool {
	switch strings.ToLower(cleanAnchorText(s)) {
	case "", "#", "¶", "§", "🔗", "⚓", "permalink", "link":
		return true
	default:
		return false
	}
}

func hasPermalinkHint(n *html.Node) bool {
	classWords := make(map[string]struct{})
	for _, token := range strings.Fields(strings.ToLower(getAttr(n, "class"))) {
		for _, part := range strings.FieldsFunc(token, func(r rune) bool {
			return r == '-' || r == '_'
		}) {
			classWords[part] = struct{}{}
		}
	}
	for _, word := range []string{
		"anchor", "headerlink", "permalink", "hashlink", "headinglink", "headeranchor", "anchorlink",
	} {
		if _, ok := classWords[word]; ok {
			return true
		}
	}

	for _, attr := range []string{"title", "aria-label", "rel"} {
		hint := strings.ToLower(normalizeAttr(getAttr(n, attr)))
		if strings.Contains(hint, "permalink") ||
			strings.Contains(hint, "link to this heading") ||
			strings.Contains(hint, "link to heading") ||
			strings.Contains(hint, "direct link") ||
			strings.Contains(hint, "anchor link") {
			return true
		}
	}
	return false
}

// anchorWrapsHeading reports whether the anchor is the only meaningful child
// of its heading, which is how many documentation sites build heading
// permalinks.
func anchorWrapsHeading(n *html.Node) bool {
	if n == nil || n.Parent == nil || !isHeadingNode(n.Parent) {
		return false
	}
	for sib := n.Parent.FirstChild; sib != nil; sib = sib.NextSibling {
		if sib == n {
			continue
		}
		if sib.Type == html.TextNode {
			if cleanAnchorText(sib.Data) != "" {
				return false
			}
			continue
		}
		if sib.Type == html.ElementNode && cleanAnchorText(nodeText(sib)) != "" {
			return false
		}
	}
	return true
}

// isStandalonePermalink reports whether an anchor inside a heading is only a
// permalink affordance (a symbol or an empty link), not heading text.
func isStandalonePermalink(n *html.Node) bool {
	if n == nil || n.Parent == nil || !isHeadingNode(n.Parent) || anchorWrapsHeading(n) {
		return false
	}
	if isPermalinkSymbol(nodeText(n)) {
		return true
	}
	return hasPermalinkHint(n)
}

type tocStats struct {
	links         int
	fragmentLinks int
	text          int
	linkText      int
}

func collectTOCStats(n *html.Node, s *tocStats) {
	if n == nil {
		return
	}
	if n.Type == html.TextNode {
		s.text += utf8.RuneCountInString(strings.TrimSpace(n.Data))
		return
	}
	if n.Type != html.ElementNode {
		return
	}
	if n.Data == "script" || n.Data == "style" || n.Data == "template" {
		return
	}
	if n.Data == "a" {
		s.links++
		if strings.HasPrefix(normalizeAttr(getAttr(n, "href")), "#") {
			s.fragmentLinks++
		}
		before := s.text
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			collectTOCStats(ch, s)
		}
		s.linkText += s.text - before
		return
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		collectTOCStats(ch, s)
	}
}

// isTOCList detects a table of contents without relying on site-specific
// classes: it needs several links, mostly same-page fragments, and text that
// is mostly link text rather than prose.
func isTOCList(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode || (n.Data != "ul" && n.Data != "ol") {
		return false
	}
	// Nested lists are part of the parent list; checking only top-level lists
	// keeps the scan linear and avoids dropping a sublist independently.
	if n.Parent != nil && n.Parent.Data == "li" {
		return false
	}
	var stats tocStats
	collectTOCStats(n, &stats)
	if stats.links < 3 {
		return false
	}
	if stats.fragmentLinks*100 < stats.links*80 {
		return false
	}
	if stats.text == 0 || stats.linkText*100 < stats.text*50 {
		return false
	}
	return true
}

// headingLabelsTOC reports whether a heading exists only to label an adjacent
// table of contents, either through ARIA or through a link-heavy list.
func headingLabelsTOC(n *html.Node) bool {
	for sib := n.NextSibling; sib != nil; sib = sib.NextSibling {
		if sib.Type != html.ElementNode {
			continue
		}
		id := normalizeAttr(getAttr(n, "id"))
		if id != "" && sib.Data == "nav" && normalizeAttr(getAttr(sib, "aria-labelledby")) == id {
			return true
		}
		return isTOCList(sib)
	}
	return false
}

func isUnlikelyNode(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}

	// Hidden nodes add no readable content, but can carry duplicated
	// navigation or modal text.
	if hasAttr(n, "hidden") || strings.EqualFold(normalizeAttr(getAttr(n, "aria-hidden")), "true") {
		return true
	}

	// A heading that only labels a table of contents is chrome, and a
	// link-heavy fragment list is the table itself.
	if isHeadingNode(n) && headingLabelsTOC(n) {
		return true
	}
	if isTOCList(n) {
		return true
	}

	// Semantic content containers win over layout class names.
	if n.Data == "main" || n.Data == "article" {
		return false
	}
	switch strings.ToLower(normalizeAttr(getAttr(n, "role"))) {
	case "main", "article":
		return false
	case "navigation", "banner", "contentinfo", "complementary", "search", "dialog", "menu", "menubar":
		return true
	}

	// Match whole class/id tokens. Substring matching drops legitimate content
	// when layout classes such as "sidebar__container" or "skip_popup" contain
	// a noise keyword.
	classTokens := classTokens(n)
	if hasContentClassToken(classTokens) {
		return false
	}
	return hasNoiseClassToken(classTokens)
}

func classTokens(n *html.Node) []string {
	return strings.Fields(strings.ToLower(getAttr(n, "class") + " " + getAttr(n, "id")))
}

func hasContentClassToken(tokens []string) bool {
	for _, token := range tokens {
		switch token {
		case "article", "main", "content":
			return true
		}
	}
	return false
}

func hasNoiseClassToken(tokens []string) bool {
	for _, token := range tokens {
		switch token {
		case "menu",
			"nav",
			"footer",
			"sidebar",
			"cookie",
			"banner",
			"sponsor",
			"advert",
			"popup",
			"modal",
			"newsletter",
			"share",
			"social",
			// Accessibility-only text (skip links, screen-reader labels) is
			// hidden for sighted readers and only adds chrome to extraction.
			"visually-hidden",
			"sr-only",
			"screen-reader-only",
			"screen-reader-text",
			"skip-link",
			"skip-button":
			return true
		}
	}
	return false
}

type converter struct {
	stack      []*bytes.Buffer
	linkHrefs  []string
	linkStates []bool
	emphStack  []string // Tracks "**", "*", "~~" for buffered emphasis
	olCounters []int
	inPre      bool
	listDepth  int
}

func newConverter() *converter {
	return &converter{
		stack: []*bytes.Buffer{{}},
	}
}

func (c *converter) write(s string) {
	c.stack[len(c.stack)-1].WriteString(s)
}

func (c *converter) pushBuf() {
	c.stack = append(c.stack, &bytes.Buffer{})
}

func (c *converter) popBuf() string {
	top := c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	return top.String()
}

func (c *converter) walk(n *html.Node) {
	if n.Type == html.ElementNode {
		if skipTags[n.Data] {
			return
		}
		if isUnlikelyNode(n) {
			return
		}
	}

	if n.Type == html.TextNode {
		text := n.Data
		if !c.inPre {
			text = strings.ReplaceAll(text, "\n", " ")
			text = reSpaces.ReplaceAllString(text, " ")
		}
		if text != "" {
			c.write(text)
		}
		return
	}

	if n.Type != html.ElementNode {
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			c.walk(ch)
		}
		return
	}

	// Opening Tags
	switch n.Data {
	// Buffer emphasis content so we can TrimSpace the inner text,
	// avoiding the regex-across-boundaries bug.
	case "b", "strong":
		c.emphStack = append(c.emphStack, "**")
		c.pushBuf()
	case "i", "em":
		c.emphStack = append(c.emphStack, "*")
		c.pushBuf()
	case "del", "s":
		c.emphStack = append(c.emphStack, "~~")
		c.pushBuf()

	case "a":
		href := normalizeAttr(getAttr(n, "href"))
		if href != "" && !isSafeHref(href) {
			href = "#"
		}
		headingAnchor := isHeadingNode(n.Parent)
		if strings.HasPrefix(href, "#") {
			anchorText := cleanAnchorText(nodeText(n))
			switch {
			case headingAnchor && anchorWrapsHeading(n):
				// Keep the heading text and drop only the permalink wrapper below.
			case headingAnchor && isStandalonePermalink(n):
				return
			case !headingAnchor && isPermalinkSymbol(anchorText) &&
				(anchorText == "" || hasPermalinkHint(n)):
				// Sphinx-style function signatures carry the permalink in a
				// <dt>, not a heading.
				return
			}
		}
		// A same-page wrapper adds no navigation value for the reader.
		selfLink := strings.HasPrefix(href, "#") && headingAnchor
		hasHref := href != "" && !selfLink
		c.linkStates = append(c.linkStates, hasHref)
		if hasHref {
			c.linkHrefs = append(c.linkHrefs, href)
			c.pushBuf()
		}

	case "h1":
		c.write("\n\n# ")
	case "h2":
		c.write("\n\n## ")
	case "h3":
		c.write("\n\n### ")
	case "h4":
		c.write("\n\n#### ")
	case "h5":
		c.write("\n\n##### ")
	case "h6":
		c.write("\n\n###### ")

	case "p":
		c.write("\n\n")
	case "br":
		c.write("\n")
	case "hr":
		c.write("\n\n---\n\n")

	case "ol":
		c.olCounters = append(c.olCounters, 1)
		// Only write leading newline for top-level list.
		if c.listDepth == 0 {
			c.write("\n")
		}
		c.listDepth++
	case "ul":
		if c.listDepth == 0 {
			c.write("\n")
		}
		c.listDepth++
	case "li":
		c.write("\n")
		if c.listDepth > 1 {
			c.write(strings.Repeat("    ", c.listDepth-1))
		}
		if n.Parent != nil && n.Parent.Data == "ol" && len(c.olCounters) > 0 {
			idx := c.olCounters[len(c.olCounters)-1]
			c.write(strconv.Itoa(idx) + ". ")
			c.olCounters[len(c.olCounters)-1]++
		} else {
			c.write("- ")
		}

	case "pre":
		c.inPre = true
		c.write("\n\n```\n")
	case "code":
		if !c.inPre {
			c.write("`")
		}

	case "blockquote":
		c.pushBuf()
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			c.walk(ch)
		}
		inner := strings.TrimSpace(c.popBuf())
		lines := strings.Split(inner, "\n")
		var quoted []string
		for _, l := range lines {
			if strings.TrimSpace(l) == "" {
				quoted = append(quoted, ">")
			} else {
				quoted = append(quoted, "> "+l)
			}
		}
		var deduped []string
		for i, line := range quoted {
			if line == ">" && i > 0 && deduped[len(deduped)-1] == ">" {
				continue
			}
			deduped = append(deduped, line)
		}
		c.write("\n\n" + strings.Join(deduped, "\n") + "\n\n")
		return

	case "img":
		src := normalizeAttr(getAttr(n, "src"))
		if src == "" {
			src = normalizeAttr(getAttr(n, "data-src"))
		}
		if src == "" {
			return
		}
		alt := escapeMdAlt(normalizeAttr(getAttr(n, "alt")))
		if isSafeImageSrc(src) {
			c.write("![" + alt + "](" + src + ")")
		}
		return
	}

	// Traverse Children
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		c.walk(ch)
	}

	// Closing Tags
	switch n.Data {
	// Pop buffer, trim, wrap with the correct marker.
	case "b", "strong", "i", "em", "del", "s":
		if len(c.emphStack) == 0 {
			break
		}
		marker := c.emphStack[len(c.emphStack)-1]
		c.emphStack = c.emphStack[:len(c.emphStack)-1]
		inner := strings.TrimSpace(c.popBuf())
		if inner != "" {
			c.write(marker + inner + marker)
		}

	case "a":
		if len(c.linkStates) == 0 {
			break
		}
		hasHref := c.linkStates[len(c.linkStates)-1]
		c.linkStates = c.linkStates[:len(c.linkStates)-1]
		if !hasHref {
			break
		}
		href := c.linkHrefs[len(c.linkHrefs)-1]
		c.linkHrefs = c.linkHrefs[:len(c.linkHrefs)-1]
		inner := strings.TrimSpace(c.popBuf())
		if strings.Contains(inner, "\n") {
			lines := strings.Split(inner, "\n")
			linked := false
			for i, l := range lines {
				cleanLine := strings.TrimSpace(l)
				if cleanLine != "" && !strings.HasPrefix(cleanLine, "![") && !linked {
					lines[i] = "[" + cleanLine + "](" + href + ")"
					linked = true
				}
			}
			c.write(strings.Join(lines, "\n"))
		} else {
			c.write("[" + inner + "](" + href + ")")
		}

	case "h1",
		"h2",
		"h3",
		"h4",
		"h5",
		"h6",
		"p",
		"div",
		"section",
		"article",
		"header",
		"footer",
		"aside",
		"nav",
		"figure":
		c.write("\n")

	case "ol":
		c.listDepth--
		if len(c.olCounters) > 0 {
			c.olCounters = c.olCounters[:len(c.olCounters)-1]
		}
		if c.listDepth == 0 {
			c.write("\n")
		}
	case "ul":
		c.listDepth--
		if c.listDepth == 0 {
			c.write("\n")
		}

	case "pre":
		c.inPre = false
		c.write("\n```\n\n")
	case "code":
		if !c.inPre {
			c.write("`")
		}
	}
}

type contentMetrics struct {
	text       int
	linkText   int
	paragraphs int
	headings   int
}

type contentCandidate struct {
	node    *html.Node
	metrics contentMetrics
}

type contentCollector struct {
	semantic []contentCandidate
	generic  []contentCandidate
}

func countContentRunes(s string) int {
	count := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			count++
		}
	}
	return count
}

func isSemanticContentRoot(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if n.Data == "main" || n.Data == "article" {
		return true
	}
	switch strings.ToLower(normalizeAttr(getAttr(n, "role"))) {
	case "main", "article":
		return true
	}
	return strings.EqualFold(normalizeAttr(getAttr(n, "itemprop")), "articleBody")
}

func isGenericContentRoot(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	switch n.Data {
	case "div", "section", "td":
		return true
	default:
		return false
	}
}

// isMetricNoise mirrors the static noise filters without the structural TOC
// checks, so measuring a subtree never triggers another full subtree scan.
func isMetricNoise(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if skipTags[n.Data] {
		return true
	}
	if hasAttr(n, "hidden") || strings.EqualFold(normalizeAttr(getAttr(n, "aria-hidden")), "true") {
		return true
	}
	if n.Data == "main" || n.Data == "article" {
		return false
	}
	switch strings.ToLower(normalizeAttr(getAttr(n, "role"))) {
	case "main", "article":
		return false
	case "navigation", "banner", "contentinfo", "complementary", "search", "dialog", "menu", "menubar":
		return true
	}
	tokens := classTokens(n)
	if hasContentClassToken(tokens) {
		return false
	}
	return hasNoiseClassToken(tokens)
}

func (m *contentMetrics) add(other contentMetrics) {
	m.text += other.text
	m.linkText += other.linkText
	m.paragraphs += other.paragraphs
	m.headings += other.headings
}

func measureContent(n *html.Node, col *contentCollector) contentMetrics {
	if n == nil {
		return contentMetrics{}
	}
	if n.Type == html.TextNode {
		return contentMetrics{text: countContentRunes(n.Data)}
	}
	if n.Type != html.ElementNode {
		var m contentMetrics
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			m.add(measureContent(ch, col))
		}
		return m
	}
	if isMetricNoise(n) {
		return contentMetrics{}
	}

	var m contentMetrics
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		m.add(measureContent(ch, col))
	}
	switch n.Data {
	case "a":
		m.linkText = m.text
	case "p":
		if m.text > 0 {
			m.paragraphs++
		}
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if m.text > 0 {
			m.headings++
		}
	}

	if col != nil {
		switch {
		case isSemanticContentRoot(n):
			col.semantic = append(col.semantic, contentCandidate{node: n, metrics: m})
		case isGenericContentRoot(n) && m.text >= 200:
			col.generic = append(col.generic, contentCandidate{node: n, metrics: m})
		}
	}
	return m
}

func linkDensity(m contentMetrics) float64 {
	if m.text == 0 {
		return 0
	}
	return float64(m.linkText) / float64(m.text)
}

// contentScore prefers prose over link-heavy chrome while still rewarding
// structural prose signals (paragraphs and headings).
func contentScore(m contentMetrics) float64 {
	prose := m.text - m.linkText
	if prose < 0 {
		prose = 0
	}
	return float64(prose) + 25*float64(m.paragraphs) + 10*float64(m.headings) - 50*linkDensity(m)
}

func findBody(n *html.Node) *html.Node {
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode && n.Data == "body" {
		return n
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if body := findBody(ch); body != nil {
			return body
		}
	}
	return nil
}

func findFirstContentH1(n *html.Node) *html.Node {
	if n == nil {
		return nil
	}
	if n.Type == html.ElementNode {
		if isMetricNoise(n) {
			return nil
		}
		if n.Data == "h1" {
			return n
		}
	}
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		if h1 := findFirstContentH1(ch); h1 != nil {
			return h1
		}
	}
	return nil
}

func headingAncestors(h1 *html.Node) map[*html.Node]struct{} {
	if h1 == nil {
		return nil
	}
	ancestors := make(map[*html.Node]struct{})
	for n := h1.Parent; n != nil; n = n.Parent {
		ancestors[n] = struct{}{}
	}
	return ancestors
}

func bestSemanticCandidate(
	candidates []contentCandidate,
	h1Ancestors map[*html.Node]struct{},
) (*contentCandidate, bool) {
	var best *contentCandidate
	bestScore := 0.0
	for i := range candidates {
		c := &candidates[i]
		if c.metrics.text == 0 {
			continue
		}
		if h1Ancestors != nil {
			if _, ok := h1Ancestors[c.node]; !ok {
				continue
			}
		}
		score := contentScore(c.metrics)
		if best == nil || score > bestScore {
			best = c
			bestScore = score
		}
	}
	return best, best != nil
}

func selectContentRoot(doc *html.Node) *html.Node {
	body := findBody(doc)
	if body == nil {
		return doc
	}

	col := &contentCollector{}
	total := measureContent(body, col)
	if total.text == 0 {
		return body
	}

	// Keep the first content h1 inside the chosen root. This prevents trimming
	// a title that lives in a sibling wrapper just outside the content div.
	h1 := findFirstContentH1(body)
	h1Ancestors := headingAncestors(h1)
	if best, ok := bestSemanticCandidate(col.semantic, h1Ancestors); ok {
		// Trust a semantic root unless it is a tiny widget next to the real
		// article content.
		if best.metrics.text >= 200 || best.metrics.text*100 >= total.text*20 {
			return best.node
		}
	}

	// A generic root should carry most of the page and be less link-heavy than
	// the whole body, otherwise the body plus the noise filters is safer.
	minGenericText := total.text * 60 / 100
	if minGenericText < 200 {
		minGenericText = 200
	}
	bodyDensity := linkDensity(total)

	var best *contentCandidate
	bestScore := 0.0
	for i := range col.generic {
		c := &col.generic[i]
		if c.metrics.text < minGenericText {
			continue
		}
		if h1Ancestors != nil {
			if _, ok := h1Ancestors[c.node]; !ok {
				continue
			}
		}
		if linkDensity(c.metrics) > bodyDensity {
			continue
		}
		score := contentScore(c.metrics)
		if best == nil || score > bestScore {
			best = c
			bestScore = score
		}
	}
	if best != nil {
		return best.node
	}
	return body
}

func HtmlToMarkdown(htmlStr string) (string, error) {
	doc, err := html.ParseWithOptions(
		strings.NewReader(htmlStr),
		html.ParseOptionEnableScripting(false),
	)
	if err != nil {
		return "", err
	}

	c := newConverter()
	c.walk(selectContentRoot(doc))

	res := c.stack[0].String()

	// Post-processing
	res = reImageOnlyLink.ReplaceAllString(res, "")
	res = reEmptyListItem.ReplaceAllString(res, "")
	res = reEmptyHeader.ReplaceAllString(res, "")

	lines := strings.Split(res, "\n")
	var cleanLines []string
	for _, line := range lines {
		line = strings.TrimRight(line, " \t")
		cleanTest := strings.TrimSpace(line)
		if cleanTest == "[](</>)" || cleanTest == "[](#)" || cleanTest == "-" {
			cleanLines = append(cleanLines, "")
			continue
		}
		cleanLines = append(cleanLines, line)
	}
	res = strings.Join(cleanLines, "\n")

	res = strings.TrimSpace(res)
	res = reNewlines.ReplaceAllString(res, "\n\n")

	// Strip a single leading space from lines that are NOT list indentation.
	// "(?m)^([ \t])([^ \t\n])" matches exactly one space/tab at line start followed
	// by a non-whitespace char, so "    - nested" (4 spaces) is left untouched.
	res = reLeadingLineSpace.ReplaceAllString(res, "$2")

	return res, nil
}
