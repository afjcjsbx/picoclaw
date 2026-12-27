package utils

import (
	"bytes"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"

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

var contentClassTokens = map[string]bool{
	"article": true,
	"main":    true,
	"content": true,
}

var noiseClassTokens = map[string]bool{
	"menu":               true,
	"nav":                true,
	"footer":             true,
	"sidebar":            true,
	"cookie":             true,
	"banner":             true,
	"sponsor":            true,
	"advert":             true,
	"popup":              true,
	"modal":              true,
	"newsletter":         true,
	"share":              true,
	"social":             true,
	"visually-hidden":    true,
	"sr-only":            true,
	"screen-reader-only": true,
	"screen-reader-text": true,
	"skip-link":          true,
	"skip-button":        true,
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

func countContentRunes(s string) int {
	count := 0
	for _, r := range s {
		if !unicode.IsSpace(r) {
			count++
		}
	}
	return count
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
	hint := strings.ToLower(getAttr(n, "class") + " " +
		getAttr(n, "title") + " " + getAttr(n, "aria-label") + " " + getAttr(n, "rel"))
	for _, word := range []string{
		"anchor", "headerlink", "permalink", "hash-link", "heading-link",
		"header-anchor", "anchor-link", "link to this heading", "link to heading", "direct link",
	} {
		if strings.Contains(hint, word) {
			return true
		}
	}
	return false
}

func isTOCList(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode || (n.Data != "ul" && n.Data != "ol") {
		return false
	}
	// Nested lists are part of the parent list; checking only top-level lists
	// keeps the scan linear and avoids dropping a sublist independently.
	if n.Parent != nil && n.Parent.Data == "li" {
		return false
	}

	var links, fragments, text, linkText int
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node == nil {
			return
		}
		if node.Type == html.TextNode {
			text += countContentRunes(node.Data)
			return
		}
		if node.Type != html.ElementNode {
			return
		}
		switch node.Data {
		case "script", "style", "template":
			return
		case "a":
			links++
			if strings.HasPrefix(normalizeAttr(getAttr(node, "href")), "#") {
				fragments++
			}
			before := text
			for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
				walk(ch)
			}
			linkText += text - before
			return
		}
		for ch := node.FirstChild; ch != nil; ch = ch.NextSibling {
			walk(ch)
		}
	}
	walk(n)

	return links >= 3 &&
		fragments*100 >= links*80 &&
		text > 0 && linkText*100 >= text*50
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

func isStaticNoise(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if skipTags[n.Data] {
		return true
	}
	if hasAttr(n, "hidden") || strings.EqualFold(normalizeAttr(getAttr(n, "aria-hidden")), "true") {
		return true
	}
	if style := normalizeAttr(getAttr(n, "style")); style != "" && IsHiddenStyle(style) {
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

	content, noise := false, false
	for _, token := range classTokens(n) {
		if contentClassTokens[token] {
			content = true
		}
		if noiseClassTokens[token] {
			noise = true
		}
	}
	return noise && !content
}

func isUnlikelyNode(n *html.Node) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	if isStaticNoise(n) {
		return true
	}
	if isHeadingNode(n) && headingLabelsTOC(n) {
		return true
	}
	return isTOCList(n)
}

func classTokens(n *html.Node) []string {
	return strings.Fields(strings.ToLower(getAttr(n, "class") + " " + getAttr(n, "id")))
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
			wrapsHeading := headingAnchor && anchorText == cleanAnchorText(nodeText(n.Parent))
			if !wrapsHeading && isPermalinkSymbol(anchorText) &&
				(headingAnchor || anchorText == "" || hasPermalinkHint(n)) {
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

type contentStats struct {
	text     int
	linkText int
}

func (s *contentStats) add(other contentStats) {
	s.text += other.text
	s.linkText += other.linkText
}

type contentPick struct {
	node  *html.Node
	stats contentStats
	score int
}

type contentSelection struct {
	semantic contentPick
	generic  contentPick
}

func (p *contentPick) consider(n *html.Node, stats contentStats) {
	score := stats.text - 2*stats.linkText
	if p.node == nil || score > p.score {
		p.node, p.stats, p.score = n, stats, score
	}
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

func measureContent(n *html.Node, sel *contentSelection) contentStats {
	if n == nil {
		return contentStats{}
	}
	if n.Type == html.TextNode {
		return contentStats{text: countContentRunes(n.Data)}
	}
	if n.Type != html.ElementNode {
		var s contentStats
		for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
			s.add(measureContent(ch, sel))
		}
		return s
	}
	if isStaticNoise(n) {
		return contentStats{}
	}

	var s contentStats
	for ch := n.FirstChild; ch != nil; ch = ch.NextSibling {
		s.add(measureContent(ch, sel))
	}
	if n.Data == "a" {
		s.linkText = s.text
	}

	if sel != nil {
		switch {
		case isSemanticContentRoot(n):
			sel.semantic.consider(n, s)
		case isGenericContentRoot(n) && s.text >= 200:
			sel.generic.consider(n, s)
		}
	}
	return s
}

func linkDensity(s contentStats) int {
	if s.text == 0 {
		return 0
	}
	return s.linkText * 100 / s.text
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
		if isStaticNoise(n) {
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

func containsNode(root, target *html.Node) bool {
	if root == nil {
		return false
	}
	if root == target {
		return true
	}
	for ch := root.FirstChild; ch != nil; ch = ch.NextSibling {
		if containsNode(ch, target) {
			return true
		}
	}
	return false
}

func selectContentRoot(doc *html.Node) *html.Node {
	body := findBody(doc)
	if body == nil {
		return doc
	}

	// Keep the first content h1 inside the chosen root. This prevents trimming
	// a title that lives in a sibling wrapper just outside the content div.
	h1 := findFirstContentH1(body)
	sel := &contentSelection{}
	total := measureContent(body, sel)
	if total.text == 0 {
		return body
	}

	// Trust a semantic root unless it is a tiny widget next to the real
	// article content, or it would drop the page title.
	if c := sel.semantic; c.node != nil &&
		(c.stats.text >= 200 || c.stats.text*100 >= total.text*20) &&
		(h1 == nil || containsNode(c.node, h1)) {
		return c.node
	}

	// A generic root should carry most of the page and be less link-heavy than
	// the whole body, otherwise the body plus the noise filters is safer.
	minText := total.text * 60 / 100
	if minText < 200 {
		minText = 200
	}
	if c := sel.generic; c.node != nil &&
		c.stats.text >= minText &&
		linkDensity(c.stats) <= linkDensity(total) &&
		(h1 == nil || containsNode(c.node, h1)) {
		return c.node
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
