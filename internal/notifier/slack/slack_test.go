package slack

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"incidentcopilot/internal/core"
)

func discard() *slog.Logger { return slog.New(slog.NewJSONHandler(io.Discard, nil)) }

// fakeSlack records posted payloads and answers with the given statuses in order
// (the last one repeats).
type fakeSlack struct {
	mu       sync.Mutex
	statuses []int
	bodies   []string
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bodies = append(f.bodies, string(b))
	code := f.statuses[min(len(f.bodies), len(f.statuses))-1]
	w.WriteHeader(code)
}

func TestNotify(t *testing.T) {
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	end := start.Add(7*time.Minute + 30*time.Second)
	inc := core.Incident{ID: "abc123", Status: core.StatusFiring, StartedAt: start,
		CommonLabels: map[string]string{"alertname": "HighErrorRate", "severity": "critical"}}
	resolved := inc
	resolved.Status, resolved.EndedAt = core.StatusResolved, &end

	tests := []struct {
		name      string
		inc       core.Incident
		analysis  core.Analysis
		statuses  []int
		wantPosts int
		wantErr   bool
		wantHead  string   // plain_text header: shown as is, so never escaped
		want      []string // in the mrkdwn blocks
	}{
		{"control sequences in labels are escaped", core.Incident{ID: "abc123", CommonLabels: map[string]string{"alertname": "<!channel>", "severity": "<!here>"}},
			core.Analysis{Mode: core.ModeTriage}, []int{200}, 1, false,
			"Incident: <!channel>", []string{"&lt;!here&gt;"}},
		{"open", inc, core.Analysis{Mode: core.ModeTriage, Summary: "5xx spike on checkout", ProbableCause: "bad <!channel> deploy"},
			[]int{200}, 1, false, "Incident: HighErrorRate",
			[]string{"*Severity*\ncritical", "*Triage*\n5xx spike on checkout", "*Probable cause*\nbad &lt;!channel&gt; deploy", "<https://copilot.example/incidents/abc123|"}},
		{"resolve", resolved, core.Analysis{Mode: core.ModePostmortem, Summary: "Rolled back the deploy"},
			[]int{200}, 1, false, "Resolved: HighErrorRate",
			[]string{"*Duration*\n7m30s", "*Postmortem summary*\nRolled back the deploy", "<https://copilot.example/incidents/abc123|"}},
		{"long text stays within Slack limits", core.Incident{ID: "abc123", CommonLabels: map[string]string{
			"alertname": strings.Repeat("é<", 200), "severity": strings.Repeat("&", 3000)}},
			core.Analysis{Mode: core.ModeTriage, Summary: strings.Repeat("&", 5000), ProbableCause: strings.Repeat("<>ü", 2000)},
			[]int{200}, 1, false, "", []string{"…"}},
		{"retried once then ok", inc, core.Analysis{Mode: core.ModeTriage}, []int{500, 200}, 2, false, "Incident: HighErrorRate", nil},
		{"fails twice", inc, core.Analysis{Mode: core.ModeTriage}, []int{500}, 2, true, "Incident: HighErrorRate", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeSlack{statuses: tt.statuses}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			n := New(srv.URL+"/services/T000/B000/secret", "https://copilot.example/", discard())

			err := n.Notify(context.Background(), tt.inc, tt.analysis)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Errorf("error leaks the webhook URL: %v", err)
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			if len(fake.bodies) != tt.wantPosts {
				t.Fatalf("posts = %d, want %d", len(fake.bodies), tt.wantPosts)
			}
			var p payload
			if err := json.Unmarshal([]byte(fake.bodies[0]), &p); err != nil || len(p.Blocks) == 0 || p.Blocks[0].Type != "header" {
				t.Fatalf("not a Block Kit payload (%v): %s", err, fake.bodies[0])
			}
			head := p.Blocks[0].Text
			if head.Type != "plain_text" || utf8.RuneCountInString(head.Text) > maxHeader || tt.wantHead != "" && head.Text != tt.wantHead {
				t.Errorf("header = %+v, want plain_text %q within %d characters", head, tt.wantHead, maxHeader)
			}
			checkMrkdwn(t, "fallback text", p.Text, maxHeader)
			var texts []string
			for _, b := range p.Blocks[1:] {
				if b.Text != nil {
					checkMrkdwn(t, "section", b.Text.Text, maxSection)
					texts = append(texts, b.Text.Text)
				}
				for _, f := range b.Fields {
					checkMrkdwn(t, "field", f.Text, maxField)
					texts = append(texts, f.Text)
				}
			}
			all := strings.Join(texts, "\n")
			for _, w := range tt.want {
				if !strings.Contains(all, w) {
					t.Errorf("message misses %q:\n%s", w, all)
				}
			}
		})
	}
}

// checkMrkdwn fails when s is over limit characters, or when it carries a
// Slack control sequence or a cut entity. The only "<" allowed is the link
// to the incident.
func checkMrkdwn(t *testing.T, what, s string, limit int) {
	t.Helper()
	if n := utf8.RuneCountInString(s); n > limit {
		t.Errorf("%s has %d characters, limit %d", what, n, limit)
	}
	if !utf8.ValidString(s) {
		t.Errorf("%s is not valid UTF-8", what)
	}
	rest := strings.TrimPrefix(s, "<https://copilot.example/incidents/abc123|Open the analysis>")
	if strings.ContainsAny(rest, "<>") {
		t.Errorf("%s has an unescaped control character: %.80q", what, rest)
	}
	cut := strings.TrimSuffix(rest, "…")
	for _, part := range strings.Split(cut, "&")[1:] {
		if !strings.HasPrefix(part, "amp;") && !strings.HasPrefix(part, "lt;") && !strings.HasPrefix(part, "gt;") {
			t.Errorf("%s has a cut or unknown entity: %.80q", what, rest)
			break
		}
	}
}

func TestEscapeClip(t *testing.T) {
	tests := []struct {
		in   string
		n    int
		want string
	}{
		{"a<b>&c", 100, "a&lt;b&gt;&amp;c"},
		{"abc", 3, "abc"},
		{"abcd", 3, "ab…"},
		{"a&&", 6, "a…"}, // "a&amp;" + "…" would be 7: never cut inside the entity
		{"a&&", 11, "a&amp;&amp;"},
		{"éüö", 2, "é…"},
	}
	for _, tt := range tests {
		if got := escapeClip(tt.in, tt.n); got != tt.want {
			t.Errorf("escapeClip(%q, %d) = %q, want %q", tt.in, tt.n, got, tt.want)
		}
	}
}

func TestNotifyUnreachableHidesURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL + "/services/secret"
	srv.Close() // connection refused
	err := New(url, "", discard()).Notify(context.Background(), core.Incident{ID: "x"}, core.Analysis{})
	if err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatalf("err = %v, want an error without the URL", err)
	}
}
