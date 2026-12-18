// Package slack is a core.Notifier that posts Block Kit messages to a Slack
// incoming webhook: one when an incident opens (triage) and one when it
// resolves (postmortem), each with a link to the incident page in the UI.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"incidentcopilot/internal/core"
)

const (
	attempts   = 2 // one try and one retry
	retryDelay = 500 * time.Millisecond
	// Slack Block Kit limits, in characters, of the final (escaped) text.
	maxHeader  = 150
	maxField   = 2000
	maxSection = 3000
)

// Notifier implements core.Notifier.
type Notifier struct {
	webhookURL string // secret: never log it or put it in an error
	publicURL  string
	client     *http.Client
	log        *slog.Logger
}

// New returns a Notifier posting to webhookURL; links point to publicURL.
func New(webhookURL, publicURL string, log *slog.Logger) *Notifier {
	return &Notifier{
		webhookURL: webhookURL,
		publicURL:  strings.TrimRight(publicURL, "/"),
		client:     &http.Client{Timeout: 10 * time.Second},
		log:        log,
	}
}

// Name implements core.Notifier.
func (n *Notifier) Name() string { return "slack" }

// Notify implements core.Notifier. A failed post is logged and retried once;
// the last error is returned so the pipeline records it on the incident.
func (n *Notifier) Notify(ctx context.Context, inc core.Incident, a core.Analysis) error {
	body, err := json.Marshal(message(inc, a, n.publicURL+"/incidents/"+inc.ID))
	if err != nil {
		return fmt.Errorf("slack: encode message: %w", err)
	}
	for i := 1; ; i++ {
		err = n.post(ctx, body)
		if err == nil || i == attempts {
			break
		}
		n.log.WarnContext(ctx, "slack post failed, retrying", "incident", inc.ID, "attempt", i, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("slack: %w", ctx.Err())
		case <-time.After(retryDelay):
		}
	}
	if err != nil {
		return fmt.Errorf("slack: post after %d attempts: %w", attempts, err)
	}
	return nil
}

func (n *Notifier) post(ctx context.Context, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.webhookURL, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid webhook URL") // the error would contain the URL
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := n.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) {
			err = uerr.Err // drop the URL: it is the secret
		}
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)) // drain for reuse; content is irrelevant
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

type text struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type block struct {
	Type   string `json:"type"`
	Text   *text  `json:"text,omitempty"`
	Fields []text `json:"fields,omitempty"`
}

type payload struct {
	Text   string  `json:"text"` // notification fallback
	Blocks []block `json:"blocks"`
}

// message builds the Block Kit payload: triage when the incident opens,
// postmortem when it resolves.
func message(inc core.Incident, a core.Analysis, link string) payload {
	title := inc.CommonLabels["alertname"]
	if title == "" {
		title = inc.GroupKey
	}
	severity := inc.CommonLabels["severity"]
	if severity == "" {
		severity = "unknown"
	}
	var head string
	var fields []text
	var sections []string
	if a.Mode == core.ModePostmortem {
		head = "Resolved: " + title
		dur := time.Since(inc.StartedAt)
		if inc.EndedAt != nil {
			dur = inc.EndedAt.Sub(inc.StartedAt)
		}
		fields = []text{field("Duration", dur.Round(time.Second).String()), field("Severity", severity)}
		sections = []string{section("Postmortem summary", a.Summary)}
	} else {
		head = "Incident: " + title
		fields = []text{field("Severity", severity), field("Status", string(inc.Status))}
		sections = []string{section("Triage", a.Summary), section("Probable cause", a.ProbableCause)}
	}
	blocks := []block{
		// plain_text is not parsed by Slack: no escaping, or the entities would show.
		{Type: "header", Text: &text{Type: "plain_text", Text: truncate(head, maxHeader)}},
		{Type: "section", Fields: fields},
	}
	for _, s := range sections {
		t := mrkdwn(s)
		blocks = append(blocks, block{Type: "section", Text: &t})
	}
	open := mrkdwn("<" + link + "|Open the analysis>")
	blocks = append(blocks, block{Type: "section", Text: &open})
	return payload{Text: escapeClip(head, maxHeader), Blocks: blocks}
}

// field and section build mrkdwn text with a bold title, within Slack's limits.
func field(title, value string) text {
	t := "*" + title + "*\n"
	return mrkdwn(t + escapeClip(value, maxField-len(t)))
}

func section(title, value string) string {
	t := "*" + title + "*\n"
	return t + escapeClip(value, maxSection-len(t))
}

func mrkdwn(s string) text { return text{Type: "mrkdwn", Text: s} }

// escapeClip escapes Slack control characters (&, <, >) in untrusted text,
// which neutralises <!channel> and <url|label>, and cuts the escaped result to
// at most n characters, ending with "…" when cut. It cuts between runes, so it
// never splits an entity or a multi-byte character.
func escapeClip(s string, n int) string {
	var b strings.Builder
	used := 0
	for i, r := range s {
		e := string(r)
		switch r {
		case '&':
			e = "&amp;"
		case '<':
			e = "&lt;"
		case '>':
			e = "&gt;"
		}
		el := utf8.RuneCountInString(e)
		// Keep room for "…" unless this is the last rune.
		if used+el > n || (i+len(string(r)) < len(s) && used+el+1 > n) {
			b.WriteString("…")
			return b.String()
		}
		b.WriteString(e)
		used += el
	}
	return b.String()
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
