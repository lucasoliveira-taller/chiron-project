// Package loki is a core.Collector that gathers the error and warning log
// lines of the incident's workload from Loki, deduplicated by message.
package loki

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"incidentcopilot/internal/core"
)

const (
	// lineFilter keeps lines whose level or text says error/warn, or that
	// mention a panic, fatal error or OOM. (?i) also matches JSON levels
	// such as "level":"ERROR".
	lineFilter = `(?i)(error|warn|panic|fatal|oom)`
	// queryLimit bounds the lines fetched from Loki.
	queryLimit = 5000
	// MaxEntries is the maximum number of distinct messages returned.
	MaxEntries = 50
	// MaxSummaryBytes bounds Evidence.Summary.
	MaxSummaryBytes = 4096
	// maxMessageBytes bounds one message in the summary.
	maxMessageBytes = 300
)

// Collector queries Loki's query_range API at URL.
type Collector struct {
	URL    string       // base URL, e.g. http://loki.logging.svc:3100
	Client *http.Client // nil means http.DefaultClient
}

// Entry is one deduplicated log message.
type Entry struct {
	Message   string    `json:"message"` // first occurrence
	Count     int       `json:"count"`
	FirstSeen time.Time `json:"firstSeen"`
}

// Name implements core.Collector.
func (c Collector) Name() string { return "loki" }

// Collect implements core.Collector.
func (c Collector) Collect(ctx context.Context, inc core.Incident, from, to time.Time) ([]core.Evidence, error) {
	selector, target, err := streamSelector(inc)
	if err != nil {
		return nil, fmt.Errorf("collect loki logs: %w", err)
	}
	query := selector + " |~ " + strconv.Quote(lineFilter)
	lines, err := c.queryRange(ctx, query, from, to)
	if err != nil {
		return nil, fmt.Errorf("collect loki logs: %w", err)
	}
	from, to = from.UTC(), to.UTC()
	window := fmt.Sprintf("between %s and %s", from.Format(time.RFC3339), to.Format(time.RFC3339))

	if len(lines) == 0 {
		return []core.Evidence{{
			Source:    core.SourceLoki,
			Kind:      "log_lines",
			Title:     "No error logs for " + target,
			Timestamp: to,
			Summary:   fmt.Sprintf("Loki: no error/warn log lines for %s %s (UTC).", target, window),
		}}, nil
	}

	entries := dedup(lines)
	distinct := len(entries)
	if len(entries) > MaxEntries {
		entries = entries[:MaxEntries]
	}
	first := entries[0].FirstSeen
	for _, e := range entries {
		if e.FirstSeen.Before(first) {
			first = e.FirstSeen
		}
	}
	header := fmt.Sprintf("Loki: %d error/warn log lines for %s %s (UTC), %d distinct messages, most frequent first:", len(lines), target, window, distinct)
	if len(lines) >= queryLimit {
		header += fmt.Sprintf(" (fetch capped at %d lines)", queryLimit)
	}
	return []core.Evidence{{
		Source:    core.SourceLoki,
		Kind:      "log_lines",
		Title:     "Error logs for " + target,
		Timestamp: first,
		Summary:   summary(header, entries, distinct),
		Data:      entries,
	}}, nil
}

// streamSelector builds the LogQL stream selector from the incident labels:
// namespace plus pod, or else the service/app (Loki's app label). Mapping
// service to app assumes the Service is named after the pods' app label, as
// checkout is.
func streamSelector(inc core.Incident) (selector, target string, err error) {
	ns := label(inc, "namespace")
	if ns == "" {
		return "", "", fmt.Errorf("incident has no namespace label")
	}
	var m string
	switch {
	case label(inc, "pod") != "":
		m = "pod=" + strconv.Quote(label(inc, "pod"))
	case label(inc, "service") != "":
		m = "app=" + strconv.Quote(label(inc, "service"))
	case label(inc, "app") != "":
		m = "app=" + strconv.Quote(label(inc, "app"))
	default:
		return "", "", fmt.Errorf("incident has no pod, service or app label")
	}
	return "{namespace=" + strconv.Quote(ns) + ", " + m + "}", ns + " " + strings.ReplaceAll(m, `"`, ""), nil
}

// label returns key from the common labels, or else from the first alert that has it.
func label(inc core.Incident, key string) string {
	if v := inc.CommonLabels[key]; v != "" {
		return v
	}
	for _, a := range inc.Alerts {
		if v := a.Labels[key]; v != "" {
			return v
		}
	}
	return ""
}

type logLine struct {
	ts   time.Time
	text string
}

type queryResponse struct {
	Status string `json:"status"`
	Data   struct {
		Result []struct {
			Values [][2]string `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (c Collector) queryRange(ctx context.Context, query string, from, to time.Time) ([]logLine, error) {
	q := url.Values{}
	q.Set("query", query)
	q.Set("start", strconv.FormatInt(from.UnixNano(), 10))
	q.Set("end", strconv.FormatInt(to.UnixNano(), 10))
	q.Set("limit", strconv.Itoa(queryLimit))
	q.Set("direction", "forward")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.URL, "/")+"/loki/api/v1/query_range?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("build loki request: %w", err)
	}
	client := c.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query loki: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("query loki: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var r queryResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("decode loki response: %w", err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("query loki: status %q", r.Status)
	}
	var lines []logLine
	for _, s := range r.Data.Result {
		for _, v := range s.Values {
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("decode loki timestamp %q: %w", v[0], err)
			}
			lines = append(lines, logLine{ts: time.Unix(0, ns).UTC(), text: v[1]})
		}
	}
	return lines, nil
}

var (
	uuidRe   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	hexRe    = regexp.MustCompile(`\b[0-9a-fA-F]*[0-9][0-9a-fA-F]*\b`)
	numberRe = regexp.MustCompile(`[0-9]+`)
)

// normalize is the dedup key: ids, numbers and timestamps become placeholders.
func normalize(msg string) string {
	msg = uuidRe.ReplaceAllString(msg, "<id>")
	msg = hexRe.ReplaceAllString(msg, "<n>")
	return numberRe.ReplaceAllString(msg, "<n>")
}

// message extracts "LEVEL msg error=..." from a JSON (slog) line, or returns
// the raw line.
func message(text string) string {
	var j map[string]any
	if json.Unmarshal([]byte(text), &j) != nil {
		return strings.TrimSpace(text)
	}
	msg, _ := j["msg"].(string)
	if msg == "" {
		msg, _ = j["message"].(string)
	}
	if msg == "" {
		return strings.TrimSpace(text)
	}
	if lvl, _ := j["level"].(string); lvl != "" {
		msg = strings.ToUpper(lvl) + " " + msg
	}
	if e, _ := j["error"].(string); e != "" {
		msg += " error=" + e
	}
	return msg
}

// dedup groups lines by normalized message, most frequent first (ties:
// earliest first).
func dedup(lines []logLine) []Entry {
	idx := map[string]int{}
	var entries []Entry
	for _, l := range lines {
		msg := message(l.text)
		key := normalize(msg)
		i, ok := idx[key]
		if !ok {
			idx[key] = len(entries)
			entries = append(entries, Entry{Message: msg, FirstSeen: l.ts})
			i = len(entries) - 1
		}
		entries[i].Count++
		if l.ts.Before(entries[i].FirstSeen) {
			entries[i].FirstSeen = l.ts
			entries[i].Message = msg
		}
	}
	slices.SortStableFunc(entries, func(a, b Entry) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return a.FirstSeen.Compare(b.FirstSeen)
	})
	return entries
}

// summary renders the header and one line per entry, within MaxSummaryBytes.
func summary(header string, entries []Entry, distinct int) string {
	var b strings.Builder
	b.WriteString(header)
	for i, e := range entries {
		line := fmt.Sprintf("\n- %dx, first %s: %s", e.Count, e.FirstSeen.Format(time.RFC3339), truncate(e.Message, maxMessageBytes))
		more := fmt.Sprintf("\n(+%d more messages)", distinct-i)
		if b.Len()+len(line)+len(more) > MaxSummaryBytes {
			b.WriteString(more)
			return b.String()
		}
		b.WriteString(line)
	}
	if distinct > len(entries) {
		b.WriteString(fmt.Sprintf("\n(+%d more messages)", distinct-len(entries)))
	}
	return b.String()
}

// truncate cuts s to at most n bytes without splitting a UTF-8 rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n-3]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "..."
}
