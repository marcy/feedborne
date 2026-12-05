package main

import (
	"strings"

	"golang.org/x/net/html"
)

// stripHTML converts an HTML fragment (a feed entry description) to
// plain text for terminal display. Block elements become paragraph
// breaks; script and style contents are dropped. Text without any
// markup passes through unchanged apart from trimming.
func stripHTML(s string) string {
	if !strings.Contains(s, "<") {
		return strings.TrimSpace(s)
	}
	doc, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style":
				return
			case "br":
				b.WriteByte('\n')
			}
		}
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "p", "div", "li", "ul", "ol", "tr", "table",
				"h1", "h2", "h3", "h4", "h5", "h6",
				"blockquote", "pre", "section", "article", "header", "footer":
				b.WriteString("\n\n")
			}
		}
	}
	walk(doc)
	return normalizeText(b.String())
}

// normalizeText trims each line and collapses runs of blank lines
// into a single blank line.
func normalizeText(s string) string {
	var out []string
	blank := false
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			if blank {
				continue
			}
			blank = true
			out = append(out, "")
			continue
		}
		blank = false
		out = append(out, line)
	}
	return strings.Trim(strings.Join(out, "\n"), "\n")
}

// wrapText wraps text to at most width runes per line, breaking at
// spaces when possible and hard-wrapping long runs (e.g. Japanese
// sentences without spaces). Existing newlines are preserved.
func wrapText(s string, width int) []string {
	if width < 1 {
		width = 1
	}
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		if para == "" {
			lines = append(lines, "")
			continue
		}
		lines = append(lines, wrapLine(para, width)...)
	}
	return lines
}

func wrapLine(s string, width int) []string {
	runes := []rune(s)
	var lines []string
	for len(runes) > width {
		cut := width
		// Prefer the last space within the width.
		for i := width - 1; i > 0; i-- {
			if runes[i] == ' ' || runes[i] == '　' {
				cut = i
				break
			}
		}
		lines = append(lines, strings.TrimSpace(string(runes[:cut])))
		runes = []rune(strings.TrimLeft(string(runes[cut:]), " 　"))
	}
	if len(runes) > 0 {
		lines = append(lines, string(runes))
	}
	return lines
}
