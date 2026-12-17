package ui

import (
	"strings"
	"testing"
)

func TestRenderMarkdown(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{"heading", "# <img src=x onerror=alert(1)>", "<h1>&lt;img src=x onerror=alert(1)&gt;</h1>"},
		{"list item", "- <img src=x>", "<li>&lt;img src=x&gt;</li>"},
		{"task item", "- [ ] <img src=x>", "<li>☐ &lt;img src=x&gt;</li>"},
		{"code span", "`<script>`", "<code>&lt;script&gt;</code>"},
		{"bold", "**<b>x</b>**", "<strong>&lt;b&gt;x&lt;/b&gt;</strong>"},
		{"link stays text", "[x](javascript:alert(1))", "<p>[x](javascript:alert(1))</p>"},
		{"unclosed fence", "```\n<script>", "<pre><code>&lt;script&gt;\n</code></pre>"},
		{"hash without space is text", "#123 failed", "<p>#123 failed</p>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := string(renderMarkdown(tt.src))
			if !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want it to contain %q", got, tt.want)
			}
			if strings.Contains(got, "<script") || strings.Contains(got, "<img") || strings.Contains(got, "<a ") {
				t.Errorf("live tag in %q", got)
			}
		})
	}
}
