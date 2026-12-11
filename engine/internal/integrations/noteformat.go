package integrations

import (
	"bytes"
	"html"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

var markdownRenderer = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough, extension.Linkify))

var noteLinkSchemes = []string{"http", "https", "mailto", "tel"}

// notesPolicy allows the formatting Notes stores and drops scripts, styles,
// images, and every other remotely loaded or active content.
var notesPolicy = func() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("div", "p", "br", "h1", "h2", "h3", "h4", "h5", "h6", "b", "strong", "i", "em", "u", "s", "strike", "del",
		"ul", "ol", "li", "blockquote", "pre", "code", "tt", "span", "table", "thead", "tbody", "tr", "th", "td", "hr", "sup", "sub")
	p.AllowAttrs("href").OnElements("a")
	p.AllowURLSchemes(noteLinkSchemes...)
	p.RequireParseableURLs(true)
	p.RequireNoReferrerOnLinks(true)
	p.AddTargetBlankToFullyQualifiedLinks(true)
	return p
}()

// SanitizeHTML removes active and remote content from note or message HTML.
func SanitizeHTML(input string) string { return notesPolicy.Sanitize(input) }

// noteHTML converts client content to sanitized Notes HTML. When title is set it
// becomes the first line, which Notes uses as the note's name.
func noteHTML(content, format, title string) (string, error) {
	var body string
	switch format {
	case "", "markdown":
		var buf bytes.Buffer
		if err := markdownRenderer.Convert([]byte(content), &buf); err != nil {
			return "", err
		}
		body = buf.String()
	case "html":
		body = content
	case "text":
		var b strings.Builder
		for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
			if line == "" {
				b.WriteString("<div><br></div>")
			} else {
				b.WriteString("<div>" + html.EscapeString(line) + "</div>")
			}
		}
		body = b.String()
	}
	return formatNoteBody(body, "html", title, true)
}

var blankLines = regexp.MustCompile(`\n{3,}`)

// Notes normally names a note after its first line, even when its HTML
// represents that line as a paragraph rather than a heading.
func formatNoteBody(input, format, title string, prependTitle bool) (string, error) {
	if format == "html" && title == "" {
		return SanitizeHTML(input), nil
	}
	body := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := xhtml.ParseFragment(strings.NewReader(input), body)
	if err != nil {
		return "", err
	}
	for _, n := range nodes {
		body.AppendChild(n)
	}
	if title != "" && !markNoteTitle(body, title) && prependTitle {
		h := &xhtml.Node{Type: xhtml.ElementNode, DataAtom: atom.H1, Data: "h1"}
		h.AppendChild(&xhtml.Node{Type: xhtml.TextNode, Data: title})
		body.InsertBefore(h, body.FirstChild)
	}
	if format == "markdown" {
		return htmlToMarkdownNode(body), nil
	}
	var out strings.Builder
	for n := range body.ChildNodes() {
		if err := xhtml.Render(&out, n); err != nil {
			return "", err
		}
	}
	return SanitizeHTML(out.String()), nil
}

func markNoteTitle(body *xhtml.Node, title string) bool {
blocks:
	for n := body.FirstChild; n != nil; {
		if n.Type == xhtml.CommentNode || (n.Type == xhtml.TextNode && strings.TrimSpace(n.Data) == "") {
			n = n.NextSibling
			continue
		}
		switch n.DataAtom {
		case atom.Div, atom.P, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		default:
			return false
		}
		// Descend through Notes' wrapping divs, but never turn several
		// paragraphs into one heading or promote a later matching line.
		for child := range n.Descendants() {
			if child.Type != xhtml.ElementNode {
				continue
			}
			switch child.DataAtom {
			case atom.A, atom.Br, atom.Span, atom.B, atom.Strong, atom.I, atom.Em, atom.Font, atom.U,
				atom.S, atom.Strike, atom.Del, atom.Sup, atom.Sub, atom.Code, atom.Tt:
				continue
			}
			if n.DataAtom != atom.Div {
				return false
			}
			n = n.FirstChild
			continue blocks
		}
		if strings.TrimSpace(strings.ReplaceAll(textContent(n), "\u00a0", " ")) != title {
			return false
		}
		if n.DataAtom == atom.Div || n.DataAtom == atom.P {
			n.DataAtom, n.Data = atom.H1, "h1"
		}
		return true
	}
	return false
}

type mdConverter struct {
	out          strings.Builder
	lists        []listState
	escapeInline bool
}

type listState struct {
	ordered bool
	n       int
}

func (c *mdConverter) newline() {
	s := c.out.String()
	if s != "" && !strings.HasSuffix(s, "\n") {
		c.out.WriteString("\n")
	}
}

func (c *mdConverter) blankLine() {
	c.newline()
	if s := c.out.String(); s != "" && !strings.HasSuffix(s, "\n\n") {
		c.out.WriteString("\n")
	}
}

func (c *mdConverter) block(n *xhtml.Node) {
	for child := n.FirstChild; child != nil; child = child.NextSibling {
		c.node(child)
	}
}

func (c *mdConverter) node(n *xhtml.Node) {
	switch n.Type {
	case xhtml.TextNode:
		text := strings.ReplaceAll(n.Data, "\u00a0", " ")
		if c.escapeInline {
			text = markdownInlineEscapes.Replace(text)
		}
		c.out.WriteString(text)
		return
	case xhtml.ElementNode:
	default:
		c.block(n)
		return
	}
	switch n.DataAtom {
	case atom.Script, atom.Style, atom.Head, atom.Title:
		return
	case atom.Br:
		c.out.WriteString("\n")
	case atom.Div, atom.P:
		c.newline()
		c.block(n)
		c.newline()
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		c.blankLine()
		c.out.WriteString(strings.Repeat("#", int(n.Data[1]-'0')) + " ")
		c.out.WriteString(strings.TrimSpace(inlineText(n, c)))
		c.blankLine()
	case atom.B, atom.Strong:
		c.wrap(n, "**")
	case atom.I, atom.Em:
		c.wrap(n, "*")
	case atom.S, atom.Strike, atom.Del:
		c.wrap(n, "~~")
	case atom.Tt, atom.Code:
		if n.Parent != nil && n.Parent.DataAtom == atom.Pre {
			c.block(n)
			return
		}
		c.wrap(n, "`")
	case atom.Pre:
		c.blankLine()
		c.out.WriteString("```\n")
		c.out.WriteString(strings.TrimRight(textContent(n), "\n"))
		c.out.WriteString("\n```")
		c.blankLine()
	case atom.A:
		text := inlineText(n, c)
		if href := markdownLinkDestination(attr(n, "href")); href == "" {
			c.out.WriteString(text)
		} else {
			c.out.WriteString("[" + text + "](" + href + ")")
		}
	case atom.Ul, atom.Ol:
		if len(c.lists) == 0 {
			c.blankLine()
		} else {
			c.newline()
		}
		c.lists = append(c.lists, listState{ordered: n.DataAtom == atom.Ol})
		c.block(n)
		c.lists = c.lists[:len(c.lists)-1]
		if len(c.lists) == 0 {
			c.blankLine()
		}
	case atom.Li:
		c.newline()
		depth := len(c.lists)
		marker := "- "
		if depth > 0 {
			state := &c.lists[depth-1]
			state.n++
			if state.ordered {
				marker = itoa(state.n) + ". "
			}
		} else {
			depth = 1
		}
		c.out.WriteString(strings.Repeat("  ", depth-1) + marker)
		c.block(n)
		c.newline()
	case atom.Blockquote:
		c.blankLine()
		inner := htmlToMarkdownNode(n)
		for _, line := range strings.Split(inner, "\n") {
			c.out.WriteString("> " + line + "\n")
		}
		c.blankLine()
	case atom.Table:
		c.blankLine()
		c.table(n)
		c.blankLine()
	case atom.Hr:
		c.blankLine()
		c.out.WriteString("---")
		c.blankLine()
	case atom.Img, atom.Object:
		c.out.WriteString("[attachment]")
	default:
		c.block(n)
	}
}

var markdownInlineEscapes = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, "*", `\*`, "_", `\_`,
	"`", "\\`", "~", `\~`, "#", `\#`, "&", "&amp;", "<", "&lt;", ">", "&gt;")

var markdownURLEscapes = strings.NewReplacer("&", "&amp;", "<", "%3C", ">", "%3E", `\`, "%5C")

func markdownLinkDestination(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, " \t\r\n") || !slices.Contains(noteLinkSchemes, u.Scheme) {
		return ""
	}
	href := markdownURLEscapes.Replace(u.String())
	if strings.ContainsAny(href, "()") {
		return "<" + href + ">"
	}
	return href
}

func (c *mdConverter) wrap(n *xhtml.Node, marker string) {
	text := inlineText(n, c)
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		c.out.WriteString(text)
		return
	}
	lead := text[:len(text)-len(strings.TrimLeft(text, " "))]
	trail := text[len(strings.TrimRight(text, " ")):]
	c.out.WriteString(lead + marker + trimmed + marker + trail)
}

func (c *mdConverter) table(n *xhtml.Node) {
	var rows [][]string
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type == xhtml.ElementNode && child.DataAtom == atom.Tr {
				var row []string
				for cell := child.FirstChild; cell != nil; cell = cell.NextSibling {
					if cell.Type == xhtml.ElementNode && (cell.DataAtom == atom.Td || cell.DataAtom == atom.Th) {
						text := strings.Join(strings.Fields(strings.ReplaceAll(htmlToMarkdownNode(cell), "\n", " ")), " ")
						row = append(row, strings.ReplaceAll(text, "|", `\|`))
					}
				}
				rows = append(rows, row)
				continue
			}
			walk(child)
		}
	}
	walk(n)
	if len(rows) == 0 {
		return
	}
	width := 0
	for _, row := range rows {
		if len(row) > width {
			width = len(row)
		}
	}
	for i, row := range rows {
		for len(row) < width {
			row = append(row, "")
		}
		c.out.WriteString("| " + strings.Join(row, " | ") + " |\n")
		if i == 0 {
			c.out.WriteString("|" + strings.Repeat(" --- |", width) + "\n")
		}
	}
}

func inlineText(n *xhtml.Node, parent *mdConverter) string {
	sub := &mdConverter{lists: parent.lists, escapeInline: parent.escapeInline}
	switch n.DataAtom {
	case atom.A, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		sub.escapeInline = true
	case atom.Code, atom.Tt:
		sub.escapeInline = false
	}
	sub.block(n)
	return strings.ReplaceAll(sub.out.String(), "\n", " ")
}

func htmlToMarkdownNode(n *xhtml.Node) string {
	sub := &mdConverter{}
	sub.block(n)
	return strings.TrimSpace(blankLines.ReplaceAllString(sub.out.String(), "\n\n"))
}

func textContent(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(node *xhtml.Node) {
		if node.Type == xhtml.TextNode {
			b.WriteString(node.Data)
		}
		if node.Type == xhtml.ElementNode && node.DataAtom == atom.Br {
			b.WriteString("\n")
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			walk(child)
		}
		if node.Type == xhtml.ElementNode && node.DataAtom == atom.Div {
			b.WriteString("\n")
		}
	}
	walk(n)
	return b.String()
}

func attr(n *xhtml.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
