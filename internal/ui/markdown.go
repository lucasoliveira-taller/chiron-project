package ui

import (
	"html"
	"html/template"
	"regexp"
	"strings"
)

var (
	codeSpan = regexp.MustCompile("`([^`]+)`")
	bold     = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	heading  = regexp.MustCompile(`^#{1,6} `) // "#123 failed" in a quoted log stays text
)

// renderMarkdown renders the small Markdown subset the summarizers produce
// (headings, lists, task items, fenced code, paragraphs, **bold**, `code`).
// The source is untrusted (it may quote logs or come from an LLM): every line
// is HTML-escaped before any tag is added, and links or raw HTML are kept as
// text, so the output cannot carry markup of its own.
func renderMarkdown(src string) template.HTML {
	var b strings.Builder
	inList, inCode := false, false
	var para []string
	flushPara := func() {
		if len(para) > 0 {
			b.WriteString("<p>" + strings.Join(para, " ") + "</p>\n")
			para = nil
		}
	}
	closeList := func() {
		if inList {
			b.WriteString("</ul>\n")
			inList = false
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			flushPara()
			closeList()
			if inCode {
				b.WriteString("</code></pre>\n")
			} else {
				b.WriteString("<pre><code>")
			}
			inCode = !inCode
			continue
		}
		if inCode {
			b.WriteString(html.EscapeString(line) + "\n")
			continue
		}
		switch {
		case trimmed == "":
			flushPara()
			closeList()
		case heading.MatchString(trimmed):
			flushPara()
			closeList()
			level := len(trimmed) - len(strings.TrimLeft(trimmed, "#"))
			tag := "h" + string(rune('0'+level))
			b.WriteString("<" + tag + ">" + inline(strings.TrimSpace(trimmed[level:])) + "</" + tag + ">\n")
		case strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* "):
			flushPara()
			if !inList {
				b.WriteString("<ul>\n")
				inList = true
			}
			item := trimmed[2:]
			switch {
			case strings.HasPrefix(item, "[ ] "):
				item = "☐ " + inline(item[4:])
			case strings.HasPrefix(item, "[x] "), strings.HasPrefix(item, "[X] "):
				item = "☑ " + inline(item[4:])
			default:
				item = inline(item)
			}
			b.WriteString("<li>" + item + "</li>\n")
		default:
			closeList()
			para = append(para, inline(trimmed))
		}
	}
	flushPara()
	closeList()
	if inCode {
		b.WriteString("</code></pre>\n")
	}
	return template.HTML(b.String()) // every piece of source text went through html.EscapeString
}

// inline escapes s and then applies `code` and **bold**.
func inline(s string) string {
	s = html.EscapeString(s)
	s = codeSpan.ReplaceAllString(s, "<code>$1</code>")
	return bold.ReplaceAllString(s, "<strong>$1</strong>")
}
