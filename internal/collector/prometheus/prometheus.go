// Package prometheus is a core.Collector that replays each alert's PromQL
// expression (taken from its generatorURL) over the incident window with
// query_range and summarises every returned series: value at the start,
// peak, value at the end and when it started to rise.
//
// The expression is queried as is. An alert expression usually ends in a
// comparison (e.g. "> 0.1"), which filters the samples: the series then only
// holds the points where the alert condition was true, so "start" and
// "started rising" describe the first point over the threshold, not the
// baseline, and an empty result can mean the condition never held.
package prometheus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"incidentcopilot/internal/core"
)

const (
	// MaxSummaryBytes caps Evidence.Summary.
	MaxSummaryBytes = 4096
	// targetPoints is the number of samples aimed for per series.
	targetPoints = 120
	minStep      = 15 * time.Second
	// maxResponseBytes bounds how much of a query_range response is read.
	maxResponseBytes = 8 << 20
)

// Collector implements core.Collector against the Prometheus HTTP API.
type Collector struct {
	baseURL string
}

// New returns a Collector for the Prometheus server at baseURL.
func New(baseURL string) *Collector {
	return &Collector{baseURL: strings.TrimRight(baseURL, "/")}
}

// Name implements core.Collector.
func (*Collector) Name() string { return "prometheus" }

// Collect implements core.Collector. It returns one evidence per distinct
// alert expression; alerts sharing an expression are reported under the
// first one. A missing expression or an empty result is evidence, not
// an error; a failed query is an error, joined with the others, and the
// evidence of the queries that succeeded is still returned.
func (c *Collector) Collect(ctx context.Context, inc core.Incident, from, to time.Time) ([]core.Evidence, error) {
	step := stepFor(to.Sub(from))
	var evidence []core.Evidence
	var errs []error
	seen := map[string]bool{}
	for _, a := range inc.Alerts {
		name := a.Labels["alertname"]
		expr := expression(a.GeneratorURL)
		if expr == "" {
			evidence = append(evidence, core.Evidence{
				Source:    core.SourcePrometheus,
				Kind:      "metric_unavailable",
				Title:     fmt.Sprintf("%s: no PromQL expression", name),
				Timestamp: a.StartsAt.UTC(),
				// The URL is left out: it can carry credentials or tokens.
				Summary: truncate(fmt.Sprintf("Alert %s has no PromQL expression in its generatorURL (g0.expr is missing or empty), so its metric was not queried.", name)),
			})
			continue
		}
		if seen[expr] {
			continue
		}
		seen[expr] = true
		series, err := c.queryRange(ctx, expr, from, to, step)
		if err != nil {
			errs = append(errs, fmt.Errorf("alert %s: %w", name, err))
			continue
		}
		evidence = append(evidence, metricEvidence(name, expr, series, from, to, step))
	}
	return evidence, errors.Join(errs...)
}

// expression returns the g0.expr parameter of a Prometheus generatorURL.
// Only the ends are trimmed: whitespace inside label values and regexes is
// part of the query.
func expression(generatorURL string) string {
	u, err := url.Parse(generatorURL)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Query().Get("g0.expr"))
}

// stepFor aims for targetPoints samples over the window, never below minStep.
func stepFor(window time.Duration) time.Duration {
	return max((window / targetPoints).Round(time.Second), minStep)
}

type sample struct {
	t time.Time
	v float64
}

type series struct {
	labels    map[string]string
	samples   []sample // finite samples only
	nonFinite int      // NaN and ±Inf samples left out of samples
}

type apiResponse struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Values [][2]any          `json:"values"`
		} `json:"result"`
	} `json:"data"`
}

func (c *Collector) queryRange(ctx context.Context, expr string, from, to time.Time, step time.Duration) ([]series, error) {
	form := url.Values{
		"query": {expr},
		"start": {strconv.FormatInt(from.Unix(), 10)},
		"end":   {strconv.FormatInt(to.Unix(), 10)},
		"step":  {strconv.FormatFloat(step.Seconds(), 'f', -1, 64)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/v1/query_range", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build query_range request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("query_range: %w", err)
	}
	defer resp.Body.Close()

	var body apiResponse
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&body)
	if resp.StatusCode != http.StatusOK {
		if decodeErr == nil && body.Error != "" {
			return nil, fmt.Errorf("query_range: prometheus returned %s: %s", resp.Status, body.Error)
		}
		return nil, fmt.Errorf("query_range: prometheus returned %s", resp.Status)
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("query_range: decode response: %w", decodeErr)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("query_range: status %q: %s", body.Status, body.Error)
	}
	if body.Data.ResultType != "matrix" {
		return nil, fmt.Errorf("query_range: unexpected result type %q", body.Data.ResultType)
	}

	out := make([]series, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		s := series{labels: r.Metric}
		for _, pair := range r.Values {
			ts, ok1 := pair[0].(float64)
			str, ok2 := pair[1].(string)
			if !ok1 || !ok2 {
				return nil, fmt.Errorf("query_range: malformed sample %v", pair)
			}
			v, err := strconv.ParseFloat(str, 64)
			if err != nil {
				return nil, fmt.Errorf("query_range: parse sample value %q: %w", str, err)
			}
			if math.IsNaN(v) || math.IsInf(v, 0) {
				// e.g. 0/0 or x/0 in a ratio. Kept out of the stats, which
				// must marshal to JSON (encoding/json rejects NaN and ±Inf).
				s.nonFinite++
				continue
			}
			sec, frac := math.Modf(ts)
			s.samples = append(s.samples, sample{t: time.Unix(int64(sec), int64(frac*1e9)).UTC(), v: v})
		}
		out = append(out, s)
	}
	return out, nil
}

// Stats summarises one series over the window.
type Stats struct {
	Labels  map[string]string `json:"labels"`
	Start   float64           `json:"start"`
	StartAt time.Time         `json:"startAt"`
	Peak    float64           `json:"peak"`
	PeakAt  time.Time         `json:"peakAt"`
	End     float64           `json:"end"`
	EndAt   time.Time         `json:"endAt"`
	RiseAt  *time.Time        `json:"riseAt,omitempty"` // nil when the series never rose above its start
	Samples int               `json:"samples"`
	// NonFinite counts the NaN and ±Inf samples left out of the stats.
	NonFinite int `json:"nonFinite,omitempty"`
}

// riseFraction is the share of the start-to-peak climb a sample must exceed
// to mark the moment the series started to rise.
const riseFraction = 0.1

func stats(s series) Stats {
	first, last := s.samples[0], s.samples[len(s.samples)-1]
	st := Stats{Labels: s.labels, Start: first.v, StartAt: first.t, End: last.v, EndAt: last.t, Peak: first.v, PeakAt: first.t, Samples: len(s.samples), NonFinite: s.nonFinite}
	peakIdx := 0
	for i, p := range s.samples {
		if p.v > st.Peak {
			st.Peak, st.PeakAt, peakIdx = p.v, p.t, i
		}
	}
	if st.Peak > st.Start {
		threshold := st.Start + riseFraction*(st.Peak-st.Start)
		for _, p := range s.samples[:peakIdx+1] {
			if p.v > threshold {
				t := p.t
				st.RiseAt = &t
				break
			}
		}
	}
	return st
}

func metricEvidence(alert, expr string, ss []series, from, to time.Time, step time.Duration) core.Evidence {
	ev := core.Evidence{
		Source:    core.SourcePrometheus,
		Kind:      "metric",
		Title:     fmt.Sprintf("%s: %s", alert, expr),
		Timestamp: from.UTC(),
	}
	header := fmt.Sprintf("PromQL of alert %s: %s\n", alert, expr)
	header += fmt.Sprintf("Window %s to %s (UTC), step %s.\n", ts(from), ts(to), step)
	var all []Stats
	empty, onlyNonFinite := 0, 0
	for _, s := range ss {
		switch {
		case len(s.samples) > 0:
			all = append(all, stats(s))
		case s.nonFinite > 0:
			onlyNonFinite++
		default:
			empty++
		}
	}
	if empty > 0 {
		header += fmt.Sprintf("%d series had no samples and are left out.\n", empty)
	}
	if onlyNonFinite > 0 {
		header += fmt.Sprintf("%d series had only NaN/±Inf values and are left out.\n", onlyNonFinite)
	}
	if len(all) == 0 {
		ev.Kind = "metric_unavailable"
		ev.Summary = truncate(header + "The query returned no series with finite values in this window.")
		return ev
	}

	slices.SortStableFunc(all, func(a, b Stats) int { return cmp.Compare(b.Peak, a.Peak) })
	ev.Data = all
	if all[0].RiseAt != nil {
		ev.Timestamp = *all[0].RiseAt
	} else {
		ev.Timestamp = all[0].PeakAt
	}

	var b strings.Builder
	b.WriteString(header)
	fmt.Fprintf(&b, "%d series, highest peak first:\n", len(all))
	shown := 0
	for _, st := range all {
		line := seriesLine(st)
		// Keep room for the "more series" line.
		if b.Len()+len(line)+64 > MaxSummaryBytes {
			break
		}
		b.WriteString(line)
		shown++
	}
	if rest := len(all) - shown; rest > 0 {
		fmt.Fprintf(&b, "... %d more series with lower peaks omitted.\n", rest)
	}
	ev.Summary = truncate(strings.TrimRight(b.String(), "\n"))
	return ev
}

func seriesLine(st Stats) string {
	rise := "never rose above its start value"
	if st.RiseAt != nil {
		rise = "started rising at " + ts(*st.RiseAt)
	}
	if st.NonFinite > 0 {
		rise += fmt.Sprintf("; %d NaN/±Inf samples ignored", st.NonFinite)
	}
	return fmt.Sprintf("- %s: start %s at %s, peak %s at %s, end %s at %s; %s.\n",
		labelString(st.Labels), num(st.Start), ts(st.StartAt), num(st.Peak), ts(st.PeakAt), num(st.End), ts(st.EndAt), rise)
}

func labelString(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s=%q", k, l[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func num(v float64) string { return strconv.FormatFloat(v, 'g', 4, 64) }

// truncate cuts s to MaxSummaryBytes on a rune boundary.
func truncate(s string) string {
	if len(s) <= MaxSummaryBytes {
		return s
	}
	const marker = "…"
	cut := MaxSummaryBytes - len(marker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + marker
}
